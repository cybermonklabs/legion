---
title: Text extraction and diff
parent: dispatch-lib
paths: [packages/envoy/internal/dispatch/text, packages/envoy/internal/dispatch/text/mentions, packages/envoy/internal/dispatch/text/nuljson]
---
Mention extraction, the component-id slug pattern the file names in this directory must match, rune-safe truncation for previews, and Markdown diffing.
The mention reader and the head cut that splits no reference are the subpackage `text/mentions`, which imports `text`.
The finder of a U+0000 in a JSON value or a caller's name is the subpackage `text/nuljson`.
Of the other packages of the server, `text` imports only `internal/weborigin`, `mentions` imports only `text`, and `nuljson` imports none.
