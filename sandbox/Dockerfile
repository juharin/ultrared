# The image the agent's tools run in. Build it with `task sandbox`; `task run` uses it.
#
# The executor starts the container with no network (unless -net), all
# capabilities dropped, and the host user's UID. So everything a tool needs
# must already be in the image, and nothing may assume a home directory.

# Node.js: whatever release line is the current LTS when the image is built.
# `task sandbox` pulls the newest one; `task sandbox --force` rebuilds to move up.
FROM node:lts-bookworm-slim AS node

FROM golang:1.27-bookworm

# git comes with the base image; ripgrep is for `rg` (and the planned grep tool).
RUN apt-get update \
    && apt-get install -y --no-install-recommends ripgrep \
    && rm -rf /var/lib/apt/lists/*

# Node and npm from the official image. Both stages are Debian bookworm, so the
# binary finds the glibc it was built against. npm and npx are symlinks, as in
# the node image.
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx

# Point HOME and the Go and npm caches at a writable place (the host UID has no
# home directory here), and never try to download another Go toolchain offline.
ENV HOME=/tmp \
    GOCACHE=/tmp/go-build \
    GOPATH=/tmp/go \
    GOTOOLCHAIN=local \
    npm_config_cache=/tmp/.npm \
    npm_config_update_notifier=false

# What the image has, with the versions it was built with. The CLI reads this
# file into the system prompt, so the model doesn't have to probe for tools.
RUN mkdir -p /etc/ultrared && { \
      echo "- $(go version | cut -d' ' -f3 | sed 's/^go/Go /')"; \
      echo "- Node.js $(node --version) (LTS) with npm $(npm --version) and npx"; \
      echo "- $(git --version)"; \
      echo "- ripgrep $(rg --version | head -1 | cut -d' ' -f2) (rg)"; \
      echo "- curl, wget, make, gcc"; \
    } > /etc/ultrared/sandbox.md
