---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api]
---

The `/ws/live` `document` kind names one `artifact_id` and takes no resume (`live_document.go`, `startDocumentView`).
It sends `document_start` once, then `document` whenever the text token or editor count changes, each with the text read's `token`, `unsettled` and nullable `version`, and nullable `editors`.
`textDocument` is shared with the text read, and the view's refusal codes are `contracts.LiveDocumentRefusalCodes`.
Each process shares one `documentWatch` per watched document and stops it with its last subscription.
`docs.WatchDocument` wakes it on document and editor notices and listener reconnects; it coalesces wakes for 50 ms and rereads every 5 s.
The timed read compares the stored stamp and resident-room mark before rendering, so an edit not yet appended by the room is still found.
The subscription keeps one state slot, made stale by each wake; the socket writer calls `documentViewSub.take` through a deferred stream entry and sends only a fresh state that differs from the last sent pair, with no database read on that write path.
A confirmed missing artifact or non-document ends the subscription; another failed reread is logged and leaves it waiting for the next wake.

`POST /api/v2/issues/{key}/quoted-comments` and `/api/v2/artifacts/{id}/quoted-comments` are v2-only routes (`quoted_comments.go`).
Their `quotedCommentInput` replaces the comments route's `anchor` with required `quoted`: the document, quote and exactly one of a text token with `place`, or a stored version with `place` or zero-based `occurrence`.
`readQuotedAnchor` checks the token's form alone; the current place is resolved even when that token equals the current text's.
`quotedAnchorResolver` runs through `writeComment`, using `docs.Service.MarkPlace` to search and mark in one joined mutation.
The version form first proves the quoted place in the version; an occurrence derives whole-block context, and an endpoint without an id that survives an edit is found by its whole text.
No match is `409 QUOTE_PLACE_NOT_FOUND`, several are `409 QUOTE_PLACE_AMBIGUOUS`, and a quote the version does not prove is `409 QUOTE_NOT_IN_VERSION`; each refusal writes no comment, mark or version.
A build without the routes refuses them rather than applying the older comments route's current-text anchor rule.

Current-text reads with `Dispatch-Trees: 1` serve `model.CurrentTextTree` (`artifacts.go`, `v2_documents.go`), not a document-specific tree stored under a text hash.
`displayTreeReader.currentText` records each document's live sources separately from the shared text slot, and `resolveCurrentTextSources` reads missing `text_tree_sources` rows together.
A missing source row or tree is parsed once with `pmdoc.DisplayJSONWithSourcesOf` and stored before the answer, outside a held transaction.
`currentTextField.stamp` applies `pmdoc.StampTopLevelBlockIDs` and `StampAnchorMarks` to the answer, pairing by markdown byte ranges rather than equal words.
It adds anchor marks only for a request that also sends `Dispatch-Marks: 1` (`contracts.DispatchMarksHeader`, `wantsAnchorMarks`), which each of these routes names in `Vary`; every other tree read takes only the top-level ids, written into the tree's bytes (`pmdoc.StampTopLevelBlockIDsJSON`), and a server of a build before the header serves no anchor mark.
The comment-row read shares `readableCommentRows` with the comment read; only marks with readable rows are served, enriched with resolution or suggestion state and their live margin record's creation time.
Neither live ids nor anchor marks enter the text-keyed cache or form part of `DisplayTreeVersion`.
An unloadable-history read that renders a stored version again to remove ask attributes cannot prove live sources: it keeps only ids written in that markdown, adds no anchor mark and logs the omission (`docs.storedAskedText`).

