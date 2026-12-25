# GitHub pull_request webhook bodies for the flow-membership fixture

`writeFlowEnvelopeFixture` in `../flow_fixture_test.go` builds each body of `packages/daemon/internal/daemon/testdata/flow-membership.json` from these two files, and `TestFlowFixtureEnvelopesAreNormalizerOutput` requires each body to carry every key of the example of its action.
No body here is a live delivery.

## Bodies

Each `pull_request.*.provider-example.json` is a byte-for-byte copy of a payload example of octokit/webhooks, pinned at commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the pin of `packages/dispatch/e2e/testdata/github-provider/events/README.md` (still its `main` when read, 2026-12-25T09:05:26Z):

```sh
git ls-remote https://github.com/octokit/webhooks refs/heads/main      # aa80c24a3f55354465b8b1438d33dd5602956d0d
curl -sS -o pull_request.<action>.provider-example.json "https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/<action>.payload.json"
```

| File | Source path under `payload-examples/api.github.com/` | Git blob |
| --- | --- | --- |
| `pull_request.opened.provider-example.json` | `pull_request/opened.payload.json` | `b034d617192bb6498746d834743b731bad6807d4` |
| `pull_request.closed.provider-example.json` | `pull_request/closed.payload.json` | `09505f357f71beb02e660a61d84d07b07dbdcaa1` |

`git hash-object <file>` gives the blob that `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/pull_request/<action>.payload.json?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq .sha` names.

What the examples show:

- `closed.payload.json` is an unmerged close: `merged` is false and `merged_at` is null, but `merge_commit_sha` holds GitHub's test merge commit.
- Both carry `installation` and `sender`, and both name `master` as `base.ref` and as the repository's `default_branch`.

## What the fixture sets

For each event, `writeFlowEnvelopeFixture` reads the example of the event's action and sets only these values of the scenario.
Every other field keeps the example's value.

- `action` and `number`.
- In `pull_request`: `number`, `title`, `user.login` (the author), `html_url`, `state`, `merged` and `updated_at`; `closed_at` on a close; `merged_at` and `merge_commit_sha` on a merge.
- `head.ref` and `head.sha`.
- `full_name`, `name`, `owner.login` and `default_branch` (`main`) of `head.repo`, `base.repo` and `repository`. The head repository is the pull request's own; the base repository and `repository` are `acme/widgets`.
- `base.ref`: `main`, the default branch of the daemon test's repository.
