---
title: The live socket behind a proxy
---
## The live socket behind a proxy

A page's live updates ride one WebSocket per tab, `GET /ws/live`, over HTTP/1.1.
A browser pools WebSockets apart from its six HTTP connections per host, so a socket that stays open for its whole age never holds one of the slots ordinary requests need (`docs/solutions/dispatch-web/a-never-ending-http-request-from-a-browser-page-pins-chromes-six-connections-once-its-cert-verifier-updates-INFRA-258.md`).
That holds only while the front proxy the browser reaches (the load balancer or ingress) does not advertise HTTP/2 extended CONNECT (RFC 8441, `SETTINGS_ENABLE_CONNECT_PROTOCOL`).
A browser that sees it runs the live socket as a stream of its HTTP/2 session instead, a session the browser marks going away stays open while that stream lasts, and the hang that document describes can return.
`bun scripts/e2e/lib/h2-settings.ts https://<dispatch>` checks it:
it prints the HTTP/2 SETTINGS the proxy sends as one JSON line, and exits 1 when they advertise extended CONNECT, 0 when they do not or the proxy negotiates no HTTP/2, and 2 on a usage error or when it gets no answer (`scripts/e2e/docs/lib/h2-settings.md`).
Run it after any change to the proxy.

