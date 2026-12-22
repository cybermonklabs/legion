# ryl

Ryl checks YAML style and syntax with [`.ryl.toml`](../../.ryl.toml).

## When the Bazel check is added

The check will take version 0.30.0 from `.github/ci-tools.yaml`.
It will read tracked paths with `quality-class=yaml` in `.gitattributes`.
No target change is needed when a YAML file is added or deleted. Run
`bazel run //lint/ryl:ryl.update` to rewrite `baseline.json` after fixing or
removing listed findings, and review the diff.
