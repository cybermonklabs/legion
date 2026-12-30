Not captured: octokit/webhooks' JSON schema of the shared definition `common/simple-pull-request.schema.json`, at the commit the recorded payloads were read at, copied byte for byte.

# simple-pull-request.schema.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-schemas/api.github.com/common/simple-pull-request.schema.json
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the octokit/webhooks commit of every recorded payload under packages/envoy/scripts/fixtures/github/recorded (each one's note).
- License: [MIT](../../LICENSE), copied from the same octokit/webhooks commit.
- Read: 2026-12-07T13:26:54Z (`date -u +%FT%TZ` beside the copy), from `git clone -q --filter=blob:none --no-checkout https://github.com/octokit/webhooks.git` and `git checkout -q aa80c24a3f55354465b8b1438d33dd5602956d0d -- payload-schemas`, which wrote the file at `payload-schemas/api.github.com/common/simple-pull-request.schema.json`; `cp` copied it here.
- Why it is here: A schema of a derived pair reaches it by `$ref`, directly or through another definition here; this directory holds every file those schemas reach and no other, so the check needs no network.
- sha256 of this file: `5ed9ea4390a5eb1b3c3286144a2dc8da83cd0df1cc02e3d052b3ef1039a016f5`

## Redactions

None: the file is octokit's, byte for byte.
