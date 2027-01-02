#!/bin/sh
# codegraph-query on PATH in the worker image, at /opt/codegraph/bin/codegraph-query: the hosted CodeGraph query
# service for pushed code (serve, build-job, ask, help). packages/daemon/docker/worker.Dockerfile installs its code,
# packages/daemon/docker/codegraph/query/src, to /opt/codegraph/libexec/codegraph-query/src, and it runs on the
# image's Node (/opt/codegraph/node), the Node that runs CodeGraph.
exec /opt/codegraph/node /opt/codegraph/libexec/codegraph-query/src/main.mjs "$@"
