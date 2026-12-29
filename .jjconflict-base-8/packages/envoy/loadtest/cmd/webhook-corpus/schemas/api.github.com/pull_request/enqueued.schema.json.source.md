Not captured: octokit/webhooks' JSON schema of the `pull_request` event, action `enqueued`, at the commit the recorded payloads were read at, copied byte for byte.

# enqueued.schema.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-schemas/api.github.com/pull_request/enqueued.schema.json
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the octokit/webhooks commit of every recorded payload under packages/envoy/scripts/fixtures/github/recorded (each one's note).
- License: [MIT](../../LICENSE), copied from the same octokit/webhooks commit.
- Read: 2026-12-07T13:26:54Z (`date -u +%FT%TZ` beside the copy), from `git clone -q --filter=blob:none --no-checkout https://github.com/octokit/webhooks.git` and `git checkout -q aa80c24a3f55354465b8b1438d33dd5602956d0d -- payload-schemas`, which wrote the file at `payload-schemas/api.github.com/pull_request/enqueued.schema.json`; `cp` copied it here.
- Why it is here: The generator's derived payload of `pull_request` `enqueued` is checked against it (derived.go, `derivations`), and the corpus is refused when it fails.
- sha256 of this file: `520f32de9add212100bdf9dd51db4e5dc3c86f9cf34cb94a5af7149649345a51`

## Redactions

None: the file is octokit's, byte for byte.
