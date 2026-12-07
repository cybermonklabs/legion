---
title: Dispatch live frames
parent: dispatch-server
depends_on: []
paths: [packages/envoy/dispatchwire/live]
---
`dispatchwire/live` holds the Go declarations of the frames that an open page and Dispatch send each other over `GET /ws/live`, the page's one live socket.
They mirror the `Live*` and `DeliveryLive*` frames of `packages/contracts/src/dispatch-api.ts`.
The package imports only the standard library, so any Go client of the socket can import its frames without the server.
The server package `internal/dispatch/api` (`dispatch-api`) keeps the socket's behaviour: it reads and answers each frame, and holds the frames that carry the server's own types.
