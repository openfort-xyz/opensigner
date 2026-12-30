# Pinned by digest: a tag can be repointed at a different image at any time.
FROM node:26.15.0-alpine3.24@sha256:5ad993aa6dbdfde1ee44f2e9d3cfba127e9985815965d4269b7ade77b54a8392 AS deps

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
FROM node:26.15.0-alpine3.24@sha256:5ad993aa6dbdfde1ee44f2e9d3cfba127e9985815965d4269b7ade77b54a8392 AS prod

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

FROM prod AS migrate

ENTRYPOINT ["node", "dist/migrate.js"]

# Runtime. Last, so a build without --target produces the server.
FROM prod AS runtime

EXPOSE 3000

ENTRYPOINT ["node", "dist/server.js"]
