---
title: Architecture importer
parent: dispatch-server
depends_on: {dispatch-auth: build, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-store: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/architecture, packages/envoy/cmd/architecture-check, .github/actions/architecture-check]
---
The importer reads the architecture notes of a project (`.dispatch/architecture/*.md`) from its source repository on GitHub and checks the note set as a whole (`notes.Parse`). It stores a valid note set as an immutable snapshot and in the component tables. It refuses an invalid note set whole, and the previous model stays in place. The command `cmd/architecture-check` and the composite action `.github/actions/architecture-check` apply the same rules to the notes of a checkout. So the CI of a repository judges its notes as the importer does.
