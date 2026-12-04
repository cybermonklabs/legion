---
title: Architecture importer
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/internal/dispatch/architecture, packages/envoy/dispatchwire/architecture, packages/envoy/dispatchwire/events/architecture.go]
---
The architecture module imports a project's architecture notes into Dispatch's component graph.
Its layer in the module order is `L3`.
The platform owns the more specific `internal/dispatch/architecture/notes` parser package, and the shared `architecture-check` note holds the CI command and composite action.

The importer reads `.dispatch/architecture/*.md` from a project's source repository, validates the file set whole (`notes.Parse`), and projects it into immutable snapshots and the components tables.
The parser returns one error naming every problem, so an invalid set is refused and the previous model stays up.
A push of a source's branch drives `Importer.Pushed` through the delivery intake (`dispatch-delivery`).
The importer starts one worker per enabled source on the repository (matched regardless of case) and branch (matched exactly), without waiting for the import.
Each worker imports again if a push arrived after its last head lookup; a push before that lookup is already covered.
A manual sync route imports on request, and the five-minute ticker repairs missed pushes (`duty.RunJittered`, at most five minutes and more than four and a half between passes; lease `architecture-import`, period four and a half minutes).
In one process, callers of the same source share one sync (`singleflight`).
The importer holds no lock during a GitHub call, so a slow source does not hold up another source.
Each write locks the source row and commits only while its version (`xmin`) matches the version loaded before the fetch.
`internal/dispatch/architecture/notes` has no database or network dependency and decides which directory entries are notes (`IsNote`), bounds each note to 1 MiB (`CheckSize`), and parses the set (`Parse`).
The importer uses `notes.Parse`, and the GitHub client's `Dir` and `DirFiles` use the same note rule and size bound.
The shared architecture checker uses that package too, so a repository's CI and the importer agree on which notes to accept.
