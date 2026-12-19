// Package live declares the frames that an open page and Dispatch send each other over Dispatch's
// GET /ws/live socket: the frames a page sends to subscribe to a view, resume it and unsubscribe,
// and the snapshots, deltas, event frames, endings, errors and heartbeats that Dispatch answers.
// Their TypeScript counterparts are in packages/contracts/src/dispatch-api-live.ts. The package
// imports only the standard library, so a Go client of the socket, such as the load test, reads
// the server's own declarations without importing the server. The frames that hold a server type,
// DeliveryLiveFreshness and LiveAgentFrame, stay in internal/dispatch/api, which keeps the
// socket's behaviour.
package live
