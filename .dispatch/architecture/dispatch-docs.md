---
title: Proof document service
parent: dispatch-documents
depends_on: [contracts, dispatch-duty, dispatch-events, dispatch-model, dispatch-platform, dispatch-pmdoc, dispatch-refs, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/docs]
---
`Docs.Join` bounds a caller's document operations through the context it returns.
`WriteRequestBound` is 45 s from the moment the API marks the request with `WithCallerRequest`, not from the start of document work.
`WithCallerRequest` records that deadline through `store.WithCallerWriteDeadline`.
The store's read-phase owner locks and `LockProjectArtifacts` use the same deadline, including waits before `Docs.Join`.
`WriteRequestBoundPassed` recognizes those deadline errors as the end of the caller's request.

The ledger's `Discard` releases the deadline's timer.
Immediately before commit, `commitConsuming` checks the context the caller passed to `Commit`.
On most routes this is the request's context, without the document-operation deadline.
A write whose commit context ended is refused rather than committed, and a write that committed is answered.

The work's role determines its bound, not whether its context has a `Done` channel.
A caller's write keeps its deadline mark under `context.WithoutCancel` or a separate deadline, and remains bounded from the request's start.
The server's own work carries no caller mark or removes it with `store.WithoutCallerWriteDeadline`, as the close's ask sweep does.
That work uses only its own context and any deadline of its own.
`BoundWriteWait` uses the same request start for `WriteWaitBound` (15 s), which bounds the API's write-slot wait (`dispatch-write-limit`).

`CommentMarkRecord` (`marks.go`) is the margin record that every comment route projects through `ProjectMark`.
The cold-read cache holds a fixed 256 MiB per process, independent of the Go memory limit (`documentReadBudget`).
