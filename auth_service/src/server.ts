import { betterAuth } from "better-auth";
import { toNodeHandler } from "better-auth/node";
import { bearer } from "better-auth/plugins";
import { jwt } from "better-auth/plugins/jwt";
import { username } from "better-auth/plugins/username";
import cors from "cors";
import type { Request, Response } from "express";
import express from "express";
import { Pool } from "pg";
import { isOriginAllowed, postgresDsn, resolveClientIp, secureCookiesFor } from "./helpers";

function fatal(message: string): never {
  console.error(`FATAL: ${message}`);
  process.exit(1);
}

const jwtSecret = process.env["JWT_SECRET"];
if (!jwtSecret) {
  fatal("JWT_SECRET environment variable must be set");
}

// DB_PASS has no fallback: a default here would be a credential every reader
// of this repository knows.
const dsn = postgresDsn({
  host: process.env["DB_HOST"] || "localhost",
  port: process.env["DB_PORT"] || "5432",
  database: process.env["DB_NAME"] || "authservice",
  user: process.env["DB_USER"] || "postgres",
  password: process.env["DB_PASS"] ?? "",
  sslmode: process.env["DB_SSLMODE"] || "require",
});
const baseURL = process.env["BETTER_AUTH_BASE_URL"];

const allowedOrigins = process.env["ALLOWED_ORIGINS"]
  ? process.env["ALLOWED_ORIGINS"].split(",")
  : ["http://localhost:7050", "http://localhost:7051"];

// Derived from the base URL's scheme, not NODE_ENV, so a TLS deployment with an
// http:// baseURL cannot silently issue cookies without the Secure flag.
const useSecureCookies = secureCookiesFor(baseURL);

export const databasePool = new Pool({
  connectionString: dsn,
  // Fail a request when no connection can be had, instead of waiting forever
  // on a database that is down.
  connectionTimeoutMillis: 5000,
});

// pg emits "error" on the pool when an idle connection drops, for example when
// Postgres restarts. With no listener Node treats it as uncaught and exits.
databasePool.on("error", (error) => {
  console.error("idle database connection failed:", error.message);
});

export const auth = betterAuth({
  baseURL,
  // The secret must be this top-level option; the jwt plugin's options are not
  // consulted for it, and better-auth's fallback chain ends in a usable default
  // constant rather than an error. assertStartupConfig verifies it applied.
  secret: jwtSecret,
  advanced: {
    useSecureCookies,
  },
  database: databasePool,
  plugins: [
    bearer(),
    jwt(),
    username({
      maxUsernameLength: 30,
      usernameValidator: (username: string) => username !== "admin",
    }),
  ],
  emailAndPassword: {
    enabled: true,
  },
  // Throttle credential endpoints: a correct password guess here yields a token
  // hot_storage will exchange for a key share. Rule keys must exactly match
  // better-auth route paths, or the rule silently never applies.
  rateLimit: {
    enabled: true,
    window: 60,
    max: 100,
    customRules: {
      "/sign-in/email": { window: 60, max: 5 },
      "/sign-in/username": { window: 60, max: 5 },
      // Per-IP budget shared by everyone behind one address (office NAT, CI
      // runner); too tight locks out legitimate users rather than attackers.
      "/sign-up/email": { window: 3600, max: 30 },
      "/request-password-reset": { window: 3600, max: 5 },
      "/reset-password": { window: 3600, max: 5 },
    },
  },
  trustedOrigins: allowedOrigins,
});

// The secret encrypts the JWKS signing key at rest, so running on the library's
// published default constant would let anyone with a database copy mint tokens.
// The library only refuses the default in production mode; assert it here
// regardless of environment.
const BETTER_AUTH_DEFAULT_SECRET = "better-auth-secret-12345678901234567890";

async function assertStartupConfig(): Promise<void> {
  if (!baseURL) {
    fatal(
      "BETTER_AUTH_BASE_URL must be set. Without it the issued JWTs carry " +
        "empty iss/aud claims, which hot_storage rejects.",
    );
  }
  if (!useSecureCookies) {
    console.warn(
      `[warn] BETTER_AUTH_BASE_URL is not https (${baseURL}); session cookies are ` +
        "issued WITHOUT the Secure flag. Acceptable for local development only.",
    );
  }
  const resolved = (await auth.$context).secret;
  if (resolved === BETTER_AUTH_DEFAULT_SECRET) {
    fatal(
      "better-auth resolved to its default secret. JWT_SECRET was not applied. " +
        "Pass it as the top-level `secret` option.",
    );
  }
  if (resolved !== jwtSecret) {
    fatal(
      "the resolved better-auth secret does not match JWT_SECRET. " +
        "Check for a competing BETTER_AUTH_SECRET/AUTH_SECRET in the environment.",
    );
  }
  if (resolved.length < 32) {
    fatal(`JWT_SECRET must be at least 32 characters (got ${resolved.length}).`);
  }
}

const app = express();
app.disable("x-powered-by");

app.use(
  cors({
    origin: allowedOrigins,
    methods: ["GET", "POST", "PUT", "DELETE"],
    credentials: true,
  }),
);

// Rate limiting is keyed on the client IP, which better-auth reads from
// x-forwarded-for and requires to be a single valid address -- anything it
// cannot resolve falls back to ONE bucket shared by every caller, so a forged
// or absent header either evades the limit or lets one attacker exhaust it for
// everyone. resolveClientIp rewrites the header to the one address that can be
// trusted for the deployment shape (see .env.example for TRUST_PROXY).
const trustProxy = process.env["TRUST_PROXY"] === "true";

app.use((req, _res, next) => {
  const rawForwardedFor = req.headers["x-forwarded-for"];
  const forwardedFor = Array.isArray(rawForwardedFor) ? rawForwardedFor.join(",") : rawForwardedFor;
  const clientIp = resolveClientIp(forwardedFor, req.socket.remoteAddress, trustProxy);
  if (clientIp) {
    req.headers["x-forwarded-for"] = clientIp;
  } else {
    delete req.headers["x-forwarded-for"];
  }
  next();
});

const authHandler = toNodeHandler(auth);

app.all("/api/auth/*splat", authHandler);

app.get("/.well-known/jwks.json", (req: Request, res: Response) => {
  req.url = "/api/auth/jwks";
  authHandler(req, res);
});

// Origin validation endpoint for nginx auth_request subrequest.
// Nginx sends X-Request-Origin header; returns 200 if allowed, 403 if not.
// Also returns X-Allowed-Origins header for CSP frame-ancestors.
app.get("/v1/projects/validate-origin", (req: Request, res: Response) => {
  // A missing header is refused outright. Substituting a default domain here
  // would validate every referrer-suppressed load the moment that domain is
  // added to the allow-list.
  const requestOrigin = req.headers["x-request-origin"] as string | undefined;

  if (isOriginAllowed(requestOrigin, allowedOrigins)) {
    res.set("X-Allowed-Origins", allowedOrigins.join(" "));
    res.sendStatus(200);
  } else {
    res.sendStatus(403);
  }
});

app.get("/health", (_req: Request, res: Response) => {
  res.json({ status: "ok" });
});

// With HOST unset the server listens on every interface.
const HOST = process.env["HOST"];
const PORT = Number(process.env["PORT"] || 3000);

// In-flight requests get this long to finish after SIGTERM. Docker sends
// SIGKILL 10 seconds after the signal by default, so this stays under it.
const SHUTDOWN_GRACE_MS = 8000;

// Only listen when this module is the entry point. migrate.ts imports it for
// the auth configuration; binding a port on import would make the service
// appear reachable during migrations and start a listener nothing owns.
if (require.main === module) {
  void (async () => {
    try {
      await assertStartupConfig();
    } catch (err) {
      console.error("FATAL: startup checks could not run:", err);
      process.exit(1);
    }
    const onListening = () => {
      console.log(`Better Auth server running on http://${HOST ?? "0.0.0.0"}:${PORT}`);
    };
    const server = HOST ? app.listen(PORT, HOST, onListening) : app.listen(PORT, onListening);

    // Node does not act on SIGTERM when it runs as PID 1 in a container, so
    // without this handler every stop waits for the SIGKILL and drops whatever
    // was in flight.
    const shutdown = () => {
      setTimeout(() => process.exit(1), SHUTDOWN_GRACE_MS).unref();
      server.close(() => {
        void databasePool.end().finally(() => process.exit(0));
      });
    };
    process.once("SIGTERM", shutdown);
    process.once("SIGINT", shutdown);
  })();
}
