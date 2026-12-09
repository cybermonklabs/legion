---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane]
---
`lint` runs the real services inventory beside the target inventory.
A job keeps a PostgreSQL or NATS declaration only for the exact clients annotated beneath its service key.
Eligible clients are a measured waiting PostgreSQL Go target, a real non-Go test, or a `go_binary`.
A step of that same job must run the `go_binary` with the service's URL.
The program route requires the binary kind and execution by its exact label or a binary built from its real package.
The executing step's environment must hold the URL.

Non-Go tests inherit only their actual URL variables on their own targets.
`.bazelrc` passes PostgreSQL URLs only when measured waiting Go targets need them and passes no NATS URLs.
Job images, browser-owned servers and approved image-subject pulls remain distinct from the checksum-pinned target archives.
