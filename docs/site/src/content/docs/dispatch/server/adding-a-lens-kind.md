---
title: Adding a lens kind
---
### Adding a lens kind

`envoy-dispatch lens-kind-add --id <slug> --words <text> --source <text> --reference <text>` adds one lens kind with its source; the usage text is in the command (`lens_kind_add.go`).
It writes, in one transaction through `graphstore.AddLensKind`, the `lens_kind` node `dispatch://lens_kind/<slug>` with its words, a `constraint` node holding the source and its reference, and the one `constrained_by` tuple between them, the shape the seed of migrations `20261123174710` and `20261123174720` writes.
The store's transaction declares both nodes before it takes either node's row, while the command keeps the per-kind advisory lock that serializes two adds of the same id.
An id the catalogue holds is refused, exit 1, and nothing is written; every server answers the new kind on its next `GET /api/v1/schema/blocks` and takes it on a lens's `has_kind`, with no restart and no block schema version moved.

