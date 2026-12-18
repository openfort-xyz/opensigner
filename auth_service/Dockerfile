# Pinned by digest: a tag can be repointed at a different image at any time.
FROM node:24.24.0-alpine3.24@sha256:0a86784c21bbebb1d901d01fcfb06659da580c0d7e81a712d93e4fa2fb3a89f0 AS deps

WORKDIR /app

RUN corepack enable && corepack prepare pnpm@10.28.2 --activate

# Manifests only, so the dependency layer stays cached across source edits.
# .npmrc must be present or the install will not honour the supply-chain
# settings it carries.
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml .npmrc ./
RUN pnpm install --frozen-lockfile

# ---------------------------------------------------------------------------

FROM deps AS builder

COPY . .

# Compile ahead of time so the runtime image executes plain node with no
# TypeScript loader in the request path.
RUN pnpm build

# ---------------------------------------------------------------------------
# Production dependencies and the compiled output, as an unprivileged user.
# The migration and the server both run from this stage, so they cannot differ
# in better-auth version and neither carries the compiler or dev dependencies.
FROM node:24.24.0-alpine3.24@sha256:0a86784c21bbebb1d901d01fcfb06659da580c0d7e81a712d93e4fa2fb3a89f0 AS prod

WORKDIR /app

RUN corepack enable && corepack prepare pnpm@10.28.2 --activate

COPY package.json pnpm-lock.yaml pnpm-workspace.yaml .npmrc ./
RUN pnpm install --frozen-lockfile --prod

COPY --from=builder /app/dist ./dist

# Several library safety checks -- including the refusal to boot on a default
# secret -- are gated on production mode, so set it in the image rather than
# relying on the deployment to supply it.
ENV NODE_ENV=production

RUN addgroup -S appgroup && adduser -S appuser -G appgroup \
    && chown -R appuser:appgroup /app

USER appuser

# ---------------------------------------------------------------------------
# Migration: applies the schema that this build of better-auth expects.
FROM prod AS migrate

ENTRYPOINT ["node", "dist/migrate.js"]

# ---------------------------------------------------------------------------
# Runtime. Last, so a build without --target produces the server.
FROM prod AS runtime

EXPOSE 3000

ENTRYPOINT ["node", "dist/server.js"]
