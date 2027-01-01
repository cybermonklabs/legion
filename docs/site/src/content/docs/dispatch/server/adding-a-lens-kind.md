---
title: Adding a lens kind
---
### Adding a lens kind

Run `envoy-dispatch lens-kind-add --id <slug> --words <text> --source <text> --reference <text>` to add a lens kind.
A signed-in caller then reads the new kind, its source and its reference in `lens_kinds` of `GET /api/v2/schema`, without a restart of the server.
