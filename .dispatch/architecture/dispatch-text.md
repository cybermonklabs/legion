---
title: Text extraction and diff
parent: dispatch-server
paths: [packages/envoy/internal/dispatch/text]
---
Mention extraction, the component-id slug pattern the file names in this directory must match, rune-safe truncation for previews, and Markdown diffing. A leaf: it imports no other package of the server.

`PrepareMentions` scans a body for explicit references, short ids and bare candidates without a resolver.
`PreparedMentions.Resolve` uses the caller's resolver to look up those candidates without scanning the body again.
`PreparedMentions.Offsets` gives the block index the byte offsets of every candidate before resolution.
