---
title: Text extraction and diff
parent: dispatch-server
depends_on: {}
paths: [packages/envoy/internal/dispatch/text]
---
`text` holds the text rules that many packages of the Dispatch server share. It reads the mentions and the references in a text, and it holds the pattern of a component id, which the file name of each architecture note must match. It cuts a text for a preview without breaking a character, and it makes the diff of two Markdown texts. It imports no package under `internal/dispatch`, so every package of the server can import it.
