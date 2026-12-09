# GitHub provider fixtures

The fake GitHub (`e2e/fake-github.ts`, `e2e/fake-github-oauth.ts`) answers with these bodies and headers, and the event rows (`e2e/github-events.ts`) post these webhook bodies.
They were collected for LINUX-3130 on 2026-12-08, before any production parser of them was written.
The last part of each file name before `.json` says what the file is; each directory's README says it in full:

| Directory | What it holds |
| --- | --- |
| `graphql/` | GitHub's GraphQL answers to the snippet query with the repository's `id`, `databaseId` and `visibility`: PUBLIC, PRIVATE and INTERNAL answers are live captures with private values replaced; the error answers are live answers to deliberately invalid input. Rate-limited answers are hand-made from GitHub's documentation, not captured. |
| `oauth/` | GitHub's user-authorization answers. The error answers are live answers to deliberately invalid client secrets, codes, verifiers and tokens. Every success (code exchange, refresh, `GET /user`) is a provider example or a body built from GitHub's documented fields: **no OAuth success here is a live capture**, and its token values are replacement markers. |
| `events/` | Webhook bodies for repository, installation and authorization events, byte-for-byte octokit payload examples (and one mutated `repository.deleted`), and delivery headers signed with a throwaway secret. No body is a live delivery. |
| `tools/` | The scripts that made the captures and the signed headers, kept so a capture can be repeated. |

Each tool runs from `packages/dispatch`, and its header says what each argument means:

- `bash e2e/testdata/github-provider/tools/gql.sh MODE NAME OWNER REPO EXPR PATH` makes one GraphQL capture of `graphql/` (`graphql/README.md` gives each file's arguments).

- `bash e2e/testdata/github-provider/tools/mkevents.sh` copies the event bodies of `events/` and signs their delivery headers (`events/README.md`).

- `sh e2e/testdata/github-provider/tools/mkfix.sh RAW OUT HEADER...` writes one file of `oauth/` from the headers and body of one `curl -D` and `-o` capture, keeping only the named headers.

A live OAuth exchange, refresh, `GET /user` and user-token GraphQL success still need the existing App's client-secret reference, its one registered callback and a real test user's authorization.
Until those are captured, a row here proves Dispatch against GitHub's documented shapes, not against a measured success.
