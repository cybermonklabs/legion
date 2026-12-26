---
title: Keyword fill of past text versions
parent: dispatch-search
depends_on: {dispatch-api: runtime, dispatch-duty: build, dispatch-events: build, dispatch-store: build, dispatch-versions: build}
paths: [packages/envoy/internal/dispatch/textversions]
---

The fill runs only in `worker`. Application assembly supplies its pause function and the
process's shared event horizon through API background services, which accounts for the
runtime `dispatch-api` edge. Its wake still comes from the API events channel.
Both fills use `textversions`' database-load reader and independent pause sampling state;
the BM25 runner takes the function without importing this package.
