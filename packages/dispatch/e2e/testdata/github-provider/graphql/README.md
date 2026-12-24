# GitHub GraphQL answers to the snippet query, with repository identity and visibility

Each file is `{"status", "headers", "body"}`, as in `packages/daemon/internal/githubtest/testdata/captured/`; the body is compacted with `jq -c`.
Kept headers: `Content-Type` and `X-Ratelimit-Limit`, `-Remaining`, `-Used`, `-Reset`, `-Resource`; `Retry-After` was asked for and GitHub sent none.
Captured on 2026-12-08 between 17:55:12Z and 17:59:21Z by the provider-fixtures worker.

## The query

Every capture but the three error captures sent this one query, which is `FileAtRefs`' query for one candidate (`packages/envoy/internal/dispatch/githubapp/file_at.go`, `fileAtRefsQuery`, blob `f186f351136c` at `f28ebe35`) with the repository's `id`, `databaseId` and `visibility` added:

```graphql
query GitHubSnippet($owner: String!, $name: String!, $e0: String!, $p0: String!) { repository(owner: $owner, name: $name) { id databaseId visibility c0: object(expression: $e0) { ... on Commit { oid file(path: $p0) { object { ... on Blob { byteSize isBinary isTruncated text } } } } } } }
```

`databaseId` is there because a webhook's `repository.id` is that number, while `id` is the node id a webhook gives as `repository.node_id`.
The command for each file is `../tools/gql.sh MODE NAME OWNER REPO EXPR PATH` (its header says what each mode does), which runs:

```sh
gh api graphql --include -f owner="$owner" -f name="$repo" -f e0="$expr" -f p0="$path" -f query="$query"
```

through the pod's inherited `gh`.
That `gh` chose a token for each owner: for `cybermonklabs`, `{viewer{login}}` answers `legion-implementer[bot]`, an App installation, not the Dispatch App (`legion-envoy`) and not a user.
For `theorem-labs` and `sjawhar` the token's identity was not read; [INFERENCE] each is an installation token too, since their GraphQL limits, 12500 and 12000, are installation-scaled values and not a user's 5000.
So the shapes are GitHub's answers to an installation token.
`private-not-visible-to-token.live.json` was sent instead through the broker's `GITHUB_READ` narrowed to `cybermonklabs/legion`, with the bearer on curl's standard input; the run also repeated the PUBLIC read, whose answer named the same id, visibility, commit and byte size as `public-text-at-branch.live.json` and was not kept:

```sh
agent-secrets GITHUB_READ --target cybermonklabs/legion --wait 0s --reason '<issue key>: two GraphQL reads for test fixtures: repository id/visibility and CONTRIBUTING.md blob of cybermonklabs/legion at main, and the not-visible answer for private sjawhar/legion-smoke outside this narrowed token' -- sh -c 'k=$GITHUB_READ; unset GITHUB_READ; case "$k" in "{"*) t=$(printf %s "$k" | jq -er ".installations[\"cybermonklabs\"].token" 2>/dev/null) || { echo "no token for cybermonklabs" >&2; exit 1; };; *) t=$k;; esac; unset k; BEARER=$t; export BEARER; unset t; ./gql.sh broker-public gqlb-public-text cybermonklabs legion main CONTRIBUTING.md; ./gql.sh broker-private gqlb-private-not-visible sjawhar legion-smoke HEAD README.md'
```

## The files

| File | Repository | `e0` (ref) | `p0` (path) | What GitHub answered |
| --- | --- | --- | --- | --- |
| `public-text-at-branch.live.json` | cybermonklabs/legion | `main` | `CONTRIBUTING.md` | `visibility` `PUBLIC`, `id` `R_kgDORFy7dg`, `databaseId` 1146927990, commit `dff85414…`, a 4212-byte text blob |
| `public-text-at-commit.live.json` | cybermonklabs/legion | `dff85414b22a2d8dafb1d824efe10bcab13b8fde` | `CONTRIBUTING.md` | the same answer for the commit form |
| `public-missing-blob.live.json` | cybermonklabs/legion | `main` | `linux-3130/no-such-file.md` | `file` null, and an `errors` entry `NOT_FOUND` with path `["repository","c0","file"]` |
| `public-path-is-directory.live.json` | cybermonklabs/legion | `main` | `docs` | `file.object` `{}`: a tree holds none of the blob's fields |
| `public-ref-names-nothing.live.json` | cybermonklabs/legion | `linux-3130-no-such-branch` | `CONTRIBUTING.md` | `c0` null and no `errors` at all |
| `public-binary-blob.live.json` | cybermonklabs/legion | `main` | `packages/dispatch/e2e/__screenshots__/visual-phone/priority-dark-5.png` | `isBinary` true, `text` null, `byteSize` 35234 |
| `public-truncated-under-1mib.live-elided.json` | cybermonklabs/legion | `main` | `packages/envoy/CHANGELOG.md` | `byteSize` 596721, `isTruncated` **true**, 512000 bytes of text |
| `public-oversized-over-1mib.live-elided.json` | cybermonklabs/legion | `main` | `docs/kubernetes.md` | `byteSize` 1717929, `isTruncated` true, 512000 bytes of text |
| `absent-repository.live.json` | cybermonklabs/linux-3130-no-such-repository | `main` | `CONTRIBUTING.md` | `data.repository` null, `NOT_FOUND` with path `["repository"]` |
| `private-not-visible-to-token.live.json` | sjawhar/legion-smoke, under a token narrowed to cybermonklabs/legion | `HEAD` | `README.md` | the same shape as an absent repository; only the message's name differs |
| `internal-text.live-sanitized.json` | theorem-labs/machcsl-riscv-experimental | `HEAD` | `README.md` | `visibility` `INTERNAL`, a 43315-byte text blob |
| `private-text.live-sanitized.json` | sjawhar/legion-smoke | `HEAD` | `README.md` | `visibility` `PRIVATE`, a 2256-byte text blob |
| `error-undefined-field.live-invalid-input.json` | cybermonklabs/legion | | | 200, no `data`, `errors[0].extensions.code` `undefinedField` |
| `error-variable-type.live-invalid-input.json` | cybermonklabs/legion | | | 200, no `data`, "Variable $name of type String! was provided invalid value" |
| `error-syntax.live-invalid-input.json` | | | | 200, no `data`, a parse error with no `extensions` |
| `repository-visibility-absent.mutated.json` | | | | **made by hand**: `public-text-at-branch.live.json` with `visibility` deleted |
| `repository-visibility-null.mutated.json` | | | | **made by hand**: the same with `visibility` null |

The three error captures sent other queries, deliberately wrong:

```sh
gh api graphql --include -f owner=cybermonklabs -f name=legion -f query='query GitHubSnippet($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { id visibilityy } }'
gh api graphql --include -F owner=cybermonklabs -F name=1 -f e0=main -f p0=CONTRIBUTING.md -f query='<the query above>'
gh api graphql --include -f query='query { repository(owner: "cybermonklabs", name: "legion") { id '
```

What the captures show, for the parser and the fake GitHub:

- GitHub cuts `Blob.text` at 512000 bytes and sets `isTruncated` for any larger blob, below the 1 MiB `notes.MaxFileSize` too, so `FileAtRefs` answers `ErrNotText` for a text file between 500 KB and 1 MiB.
- An absent repository and a private repository the token cannot see answer the same `NOT_FOUND` at `["repository"]`: neither is evidence of visibility, and a missing installation is no private authority.
- A ref that names nothing answers `c0: null` with no error entry; a path the commit lacks answers `file: null` with a `NOT_FOUND` entry; a directory answers `file.object: {}`.
- Every answer here, errors included, is HTTP 200; `X-Ratelimit-Resource` is `graphql`.
- The installation buckets differ by owner (limit 10000 for cybermonklabs, 12500 for theorem-labs, 12000 for sjawhar), and `public-binary-blob.live.json` came back in another window (reset 1796752591, 9231 remaining) than the captures around it (reset 1796755323); GitHub's rate-limit documentation says the values can vary by the region that answers.

## Sanitization

The PRIVATE and INTERNAL answers were changed in memory, before any byte reached a file, by `gql.sh`'s `sanitize` filter:

- `text` is replaced by ASCII filler (`sanitized private source line\n`, repeated and cut) of the same UTF-8 byte length, so `len(text) == byteSize` still holds.
- `id` becomes `R_SANITIZED_REPOSITORY_NODE_ID`, `databaseId` 100000001, and each commit `oid` `0000000000000000000000000000000000000c0d`: still a string, a number and 40 hexadecimal digits.
- `visibility`, `byteSize`, `isBinary`, `isTruncated` and the headers are as GitHub sent them.

The two repository names are kept: the approved spec names theorem-labs/machcsl-riscv-experimental as INTERNAL, and `packages/daemon/internal/githubtest/testdata/captured/README.md` names sjawhar/legion-smoke as a private repository; the path `README.md` names nothing private.
sjawhar/legion-smoke was chosen as the PRIVATE sample for that reason; theorem-labs/static-oss-scanner was not touched.
No private text and no private identifier was printed or written.

The two `live-elided` files are public text: their 512000-byte `text` is replaced by a marker string naming its length, to keep the files small. That breaks `len(text) == byteSize`, which `isTruncated` true already decides.
`gh api graphql --include -f owner=cybermonklabs -f name=legion -f e0=main -f p0=packages/envoy/CHANGELOG.md -f query='<the query above>'` gives the whole answer again.

The `CONTRIBUTING.md` text of `public-text-at-branch.live.json`, `public-text-at-commit.live.json` and the two `mutated` files made from it holds two lines fewer than the blob GitHub sent, each a pointer to a file this repository does not hold.
Their `byteSize` is GitHub's own 4212, so `len(text) == byteSize` does not hold for these four; the fake GitHub reads only their headers.

## Rate-limited answers: not captured

A live rate-limited answer would need the quota spent, which the brief forbids, and GitHub publishes no example body for one.
GitHub documents the statuses and headers only:

- GraphQL primary limit: status 200, an error message, `x-ratelimit-remaining: 0`; secondary limit: 200 or 403, a message naming a secondary limit, `retry-after` when present (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api, "Exceeding the rate limit", read 2026-12-08T17:57:54Z).
- REST primary limit: 403 or 429 with `x-ratelimit-remaining: 0`; secondary: 403 or 429 with a message and `retry-after` when present (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, read 2026-12-08T17:57:55Z).

Reuse what the repository already holds rather than a second convention:

- `packages/envoy/internal/dispatch/githubapp/testdata/rate-limit.headers`: a live `gh api -i rate_limit` header capture of 2026-12-02 with `X-Ratelimit-*` (`pull_request_writes_test.go:181`).
- The hand-written limit bodies of `packages/envoy/internal/dispatch/githubapp/limits_test.go` (lines 235, 240, 444, 449) and `deliveries_test.go` (lines 165, 206): `RATE_LIMITED` "API rate limit exceeded for installation" and "You have exceeded a secondary rate limit…". They are not captures.

[INFERENCE] Under a user access token GitHub words a spent GraphQL budget for the user, not the installation; this is not observed, and a capture needs a real linked user token.
