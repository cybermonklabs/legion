# markdownlint

Markdownlint checks Markdown against [`.markdownlint.jsonc`](../../.markdownlint.jsonc).

## When the Bazel check is added

The check will use markdownlint-cli2 0.24.2 and its JSON formatter 0.0.10
from the root `package.json` and `bun.lock`. It will copy the tracked
`quality-class=markdown` paths and the check's configuration into a staging
directory. Markdownlint also looks for settings
beside its input files, so it must not see other configuration files in the
checkout. The `settings` check will refuse a new nested `.markdownlint*`
configuration; set the rules in the root configuration instead.

A document joins or leaves as its tracked path enters or leaves the Markdown
class in `.gitattributes`; do not add a target per document. Run
`bazel run //lint/markdownlint:<name>.update`, using the `name` in `targets.bzl`,
to rewrite `baseline.json` after fixing or removing listed findings. Review the
diff.
