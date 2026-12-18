# Pinned by digest: a tag can be repointed at a different image at any time.
FROM node:24.24.0-alpine3.24@sha256:0a86784c21bbebb1d901d01fcfb06659da580c0d7e81a712d93e4fa2fb3a89f0

# An exact version: an unpinned install takes whatever is latest at build time.
RUN npm install -g http-server@14.1.1

WORKDIR /app

COPY . .

USER node
ENTRYPOINT [ "http-server", "." ]
