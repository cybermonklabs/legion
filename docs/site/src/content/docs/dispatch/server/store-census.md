---
title: Node and tuple store census
---

Run `envoy-dispatch census --store` to compare the node and tuple store with the tables that project it.
It reads `DATABASE_URL`, applies no migrations and writes nothing.
Exit 0 means the census passed, 1 means the report found a refusal, and 2 means the census could not complete.

The rule of which documents give up their address to the next document is defined by `graphcensus.removableDocument` in the [project census](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/graphcensus/projects.go): the rows that the removal of an untouched document takes away, in this build ([`removeArtifact`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/artifact_removal.go)) and in a build before the deleted mark; a build of the deleted mark keeps the row and marks it deleted.
A change that lets a physical removal take another shape of row must update that predicate too.

## Growth and backlog

`envoy-dispatch census --store --sizing` adds a growth report over the same snapshot.

Size and backlog measurements do not cause a refusal.
`--store --sizing` exits 1 when the store census refuses and 2 when it cannot complete a read.
A completed growth report ends with `census: sizing ok` even if the store census refuses.
Use the report's block-index backlog together with its write rate to decide whether reconciliation is keeping pace.

