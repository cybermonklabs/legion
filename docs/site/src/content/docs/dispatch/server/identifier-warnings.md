---
title: Identifier warnings
---
## Identifier warnings

A write whose identifier field holds a lone carriage return (a CR that no line feed follows) is handled as before: its status, stored bytes, trims and comparisons stay as they were, and Dispatch rewrites no stored identity.
The server only warns of it.
The covered fields are the ones the write routes pass to [`warnOfALoneCR`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/line_feeds.go), with the values as sent, before any trim could remove a CR.
A CR LF or a line feed causes no warning, and existing field validation still applies.

The warning is one log line naming the mounted route (method and pattern) and the field.
It never logs the value, an escaped spelling of it, the request path, the address or the User-Agent.
Its message says that a later release refuses the lone CR and tells the caller to remove it.

The routes of one server share one [`auth.CallerLog`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/auth/caller_log.go) and the server's clock.
So one server logs at most one such line per caller, a forwarded address and a User-Agent, every `callerLogWindow`, across all routes and fields.
Holding a line back changes nothing else in the request.
The log remembers at most `callerLogBound` callers and clears those whose window has passed once a window.
A caller it cannot remember gets no line until a sweep makes room.

The previous-shared-token line (`MatchesSharedAgentToken`) is limited by a `CallerLog` of its own, which logs a caller it cannot remember on each request while it is full.
