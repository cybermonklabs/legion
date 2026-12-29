---
title: Converting a pre-mortem
---
### Converting a pre-mortem

Run `envoy-dispatch premortem-convert --issue <KEY> --artifact <slug> --prevented-by <file> --dry-run` to check the conversion, then omit `--dry-run` to apply it.
`envoy-dispatch premortem-convert --help` prints the map file's format.
The conversion takes the owner locks of the issue and of each check that its lines name before it reads them, so that neither a retirement nor the index pass can commit between its read of a check and its commit.

