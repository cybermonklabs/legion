---
title: Text extraction and diff
parent: dispatch-server
paths: [packages/envoy/internal/dispatch/text]
---
Mention extraction, the component-id slug pattern the file names in this directory must match, rune-safe truncation for previews, and Markdown diffing. A leaf: it imports no other package of the server.

`HeadRefs` cuts a preview at a boundary that keeps references whole where it can, looking ahead by up to the exported `LongestWholeReferenceRunes` (1,024).
The reference graph uses that constant to bound how much of a comment or message body it reads for an excerpt (`dispatch-refs`).
