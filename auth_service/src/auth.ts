import { betterAuth } from "better-auth";
import { bearer } from "better-auth/plugins";
import { jwt } from "better-auth/plugins/jwt";
import { username } from "better-auth/plugins/username";
import { Pool } from "pg";
import { postgresDsn, secureCookiesFor } from "./helpers";

export function fatal(message: string): never {
  console.error(`FATAL: ${message}`);
  process.exit(1);
}

export const jwtSecret = process.env["JWT_SECRET"];
if (!jwtSecret) {
  fatal("JWT_SECRET environment variable must be set");
}

const dsn = postgresDsn({
  host: process.env["DB_HOST"] || "localhost",
  port: process.env["DB_PORT"] || "5432",
  database: process.env["DB_NAME"] || "authservice",
  user: process.env["DB_USER"] || "postgres",
  password: process.env["DB_PASS"] ?? "",
  sslmode: process.env["DB_SSLMODE"] || "require",
});
export const baseURL = process.env["BETTER_AUTH_BASE_URL"];

export const allowedOrigins = process.env["ALLOWED_ORIGINS"]
  ? process.env["ALLOWED_ORIGINS"].split(",")
  : ["http://localhost:7050", "http://localhost:7051"];

// Derived from the base URL's scheme, not NODE_ENV, so a TLS deployment with an
// http:// baseURL cannot silently issue cookies without the Secure flag.
export const useSecureCookies = secureCookiesFor(baseURL);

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
