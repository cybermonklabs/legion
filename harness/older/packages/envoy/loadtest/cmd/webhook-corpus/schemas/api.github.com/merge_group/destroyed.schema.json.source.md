Not captured: octokit/webhooks' JSON schema of the `merge_group` event, action `destroyed`, at the commit the recorded payloads were read at, copied byte for byte.

# destroyed.schema.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-schemas/api.github.com/merge_group/destroyed.schema.json
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the octokit/webhooks commit of every recorded payload under packages/envoy/scripts/fixtures/github/recorded (each one's note).
- License: [MIT](../../LICENSE), copied from the same octokit/webhooks commit.
- Read: 2026-12-07T13:26:54Z (`date -u +%FT%TZ` beside the copy), from `git clone -q --filter=blob:none --no-checkout https://github.com/octokit/webhooks.git` and `git checkout -q aa80c24a3f55354465b8b1438d33dd5602956d0d -- payload-schemas`, which wrote the file at `payload-schemas/api.github.com/merge_group/destroyed.schema.json`; `cp` copied it here.
- Why it is here: The generator's derived payload of `merge_group` `destroyed` is checked against it (derived.go, `derivations`), and the corpus is refused when it fails.
- sha256 of this file: `ae7b025708683a1b354989e9231484cabe47ab4c6c7f0c507d125a142f863f92`

## Redactions

None: the file is octokit's, byte for byte.
