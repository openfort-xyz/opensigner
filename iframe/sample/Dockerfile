# Pinned by digest: a tag can be repointed at a different image at any time.
FROM node:26.15.0-alpine3.24@sha256:5ad993aa6dbdfde1ee44f2e9d3cfba127e9985815965d4269b7ade77b54a8392

RUN npm install -g http-server@14.1.1

WORKDIR /app

COPY . .

USER node
ENTRYPOINT [ "http-server", "." ]
