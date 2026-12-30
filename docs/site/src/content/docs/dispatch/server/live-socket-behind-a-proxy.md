---
title: The live socket behind a proxy
---
## The live socket behind a proxy

Keep the browser-facing proxy's HTTP/2 extended CONNECT setting disabled (`SETTINGS_ENABLE_CONNECT_PROTOCOL`, RFC 8441).
Over HTTP/1.1, Chrome pools WebSockets separately from its six ordinary HTTP connections per host, so Dispatch's live socket does not occupy a request slot.
Extended CONNECT lets Chrome put the socket inside an HTTP/2 session instead; a session marked going away can then retain a request slot for the stream's lifetime and eventually leave ordinary requests waiting.

Run `bun scripts/e2e/lib/h2-settings.ts https://<dispatch>` after a proxy change.
Exit 1 means the proxy advertises extended CONNECT; exit 0 means it does not, or negotiates no HTTP/2; exit 2 means a usage error, no answer or a failed TLS or HTTP/2 session, not a safe proxy.

