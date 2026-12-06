# Fixtures for `gh-read.test.sh`

What the real gh printed, which `.github/scripts/gh-read.sh#gh_read` reads a failed attempt's status from.
The other answers the harness reads come from the real gh and the real git, run against its stand-in GitHub (`gh-read-stand-in.py`), so they need no fixture.

## Source commands

- `gh-run-list-404.stderr`: the stderr of `gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1`, run with gh 2.98.0 on 2026-12-04, which exited 1 and printed nothing on stdout.
  It is the `HTTP <code>: ` shape gh prints for a command other than `gh api`, the form in which the run lists of `cancel-started-act.sh` reach `gh_read`.
  The case "a gh run list answered `HTTP 404: …` makes one request" has a stand-in gh print it.

## Runs-route refusals

On 2026-12-05, gh 2.98.0 ran `gh run list --repo o/r --workflow ci.yaml --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt` against `.github/scripts/gh-read-stand-in.py`.
The workflow lookup succeeded with id 7; the runs route answered 401, 403 or 404.
Each invocation exited 1 and printed `failed to get runs: HTTP <code>: <message> (http://api.github.localhost/repos/o/r/actions/workflows/7/runs?event=merge_group&exclude_pull_requests=true&per_page=100)`.
The 401 also printed `Try authenticating with:  gh auth login -h github.localhost`.
The regression runs the real gh against that stand-in, so it needs no stderr fixture.
[gh 2.98.0's run-list implementation](https://github.com/cli/cli/blob/v2.98.0/pkg/cmd/run/list/list.go#L146) adds that prefix to the HTTP error.

## GraphQL error types

`.github/scripts/gh-read.sh#_gh_read_graphql_kind` reads the `type` fields of GraphQL's `errors` array, not the error messages or fields in `data`.
The permanent types come from gh 2.98.0's handling of GitHub's answers:

- `NOT_FOUND`: [the repository lookup](https://github.com/cli/cli/blob/v2.98.0/api/queries_repo.go#L299-L312) uses it for a repository that cannot be resolved; [the issue lookup](https://github.com/cli/cli/blob/v2.98.0/pkg/cmd/issue/shared/lookup.go#L175-L182) reads it for a missing issue.
- `FORBIDDEN`: [the status command](https://github.com/cli/cli/blob/v2.98.0/pkg/cmd/status/status.go#L446-L455) records it as an authorization error; [the issue lookup](https://github.com/cli/cli/blob/v2.98.0/pkg/cmd/issue/shared/lookup.go#L181-L190) drops project-card nodes the token cannot read.
- `INSUFFICIENT_SCOPES`: [the project queries](https://github.com/cli/cli/blob/v2.98.0/pkg/cmd/project/shared/queries/queries.go#L1713-L1725) read the token's missing scopes from it.

A retry with the same query and token changes none of those causes.
`RATE_LIMITED` stays on the rate path, including the existing wait from the answer's headers.
[GitHub's GraphQL rate-limit documentation](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#exceeding-the-rate-limit) describes the HTTP 200 refusal and its `x-ratelimit-remaining`, `x-ratelimit-reset` and `retry-after` headers.
Every other type stays on the network ladder.
