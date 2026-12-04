---
title: Keyword fill of past text versions
parent: dispatch-server
depends_on: {dispatch-api: build, dispatch-duty: build, dispatch-events: build, dispatch-store: build}
paths: [packages/envoy/internal/dispatch/textversions]
---
`internal/dispatch/textversions` is the keyword fill: from the event log, it writes `search_text_versions`, the keyword table of each past version of the searchable text, and the cursor row of the fill in `search_text_versions_fill`. It is the one writer of both tables, and a keyword search at a past time reads them through `store.TextVersionsAt`. One serving process at a time runs the fill, under the hold `search-text-versions-fill`, and the other processes stand by.
