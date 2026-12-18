# GitHub's answers, captured for the fake GitHub

These files hold answers of GitHub's REST API as GitHub gave them.
`TestTheFakeAnswersEachShapeAsGitHubAnswered` in `../../gitrepo_test.go` has one row for each file.
The rows run in the order the captures were made, on one repository.
A row puts the fake (`GitRepository`) in the branch state of its capture, sends the fake the request of the capture, and compares the answer with the file.
It compares the HTTP status, the `status`, `ahead_by` and `behind_by` of a compare, the `message` of a 404, 409 and 422, and the absence of a body for a 204.
The fake makes its own commits, so the row reads the SHAs of an answer as relations: the `sha` of `merge-201` is the new head of the base, its `parents` are the heads of the base and of the head before the merge, in that order, and the `object.sha` of `ref-create-201` is the SHA of the request.

The planner of INFRA-4113 captured the answers on 2026-11-28, between 18:54Z and 18:55Z, from the private repository `sjawhar/legion-smoke`.
The requests went through `gh` with a GitHub App installation token, at the REST API version `2022-11-28`.
The source is dispatch://INFRA-4113/artifact/github-captures-md version 1.
Each file holds the HTTP status, the `Content-Type` and `X-Github-Api-Version-Selected` headers, and the body exactly as GitHub sent it, compacted with `jq -c`.
In the four compare captures, the GitHub App identity of the commits' author and committer is replaced by `example-legion-implementer`, and that of a second App in their `Co-authored-by` trailers by `example-legion-reviewer`, since the repository these files are kept in is public; no field the test compares changes.
The answer of `merge-204` has no body and no `Content-Type`, so its file has neither.
Every other header was dropped.
No request carried a credential, and no answer holds one.
The pull request answers of the same document are not here: the fake serves no pull request.

## The branch state

Each command below ran in the order of this file, with `R=repos/sjawhar/legion-smoke`, `M=6d843f28732dd82163065cb4d2248e488f68ca0b` (the head of `main`) and `P=legion-capture/20261128T185413Z`.
The branches `$P/a`, `$P/b`, `$P/c` and `$P/d` were made at `M`, and deleted after the capture.
`$P/a` added `capture-20261128T185413Z/x.txt` holding `a` (commit `12d00e75c239ebdb14235d3cf88b4b3f7dee9eef`).
`$P/b` added `capture-20261128T185413Z/y.txt` holding `b` (commit `10d7b94a87006718ebb56ca830bd04d4b6ec736b`).
`$P/c` added the same `x.txt` holding `c` (commit `d019481c4fba16123e40ef5b4f04ecd044e8f74b`), so its merge into `$P/a` conflicts.
`$P/d` stayed at `M`.

## The files

`ref-create-201.json` is the create of `$P/a` at `M`, which did not exist yet.
The status was 201.

```sh
gh api -i -X POST $R/git/refs -f ref=refs/heads/$P/a -f sha=$M
```

`ref-create-exists-422.json` is the same create again, of a branch that exists.
The status was 422, with the message `Reference already exists`.

```sh
gh api -i -X POST $R/git/refs -f ref=refs/heads/$P/a -f sha=$M
```

`ref-get-404.json` is the read of a branch that does not exist.
The status was 404, with the message `Not Found`.

```sh
gh api -i $R/git/ref/heads/$P/missing
```

`merge-201.json` is the merge of `$P/b` into `$P/a`, each at its own commit.
The status was 201, with a merge commit on `$P/a` whose parents are the heads of `$P/a` and of `$P/b`, in that order.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/b -f commit_message=capture 20261128T185413Z: join the work of b
```

`merge-204.json` is the same merge again, after `merge-201`, when `$P/a` holds `$P/b`.
The status was 204, with no body.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/b -f commit_message=capture 20261128T185413Z: join the work of b again
```

`merge-409.json` is the merge of `$P/c` into `$P/a`, whose commits give `x.txt` two contents.
The status was 409, with the message `Merge conflict`.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/c -f commit_message=capture 20261128T185413Z: join the work of c
```

`merge-404.json` is the merge into `$P/a` of a branch that does not exist.
The status was 404, with the message `Head does not exist`.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/missing -f commit_message=capture 20261128T185413Z: join the work of missing
```

`compare-ahead.json` is the compare of `M` with `$P/b`, which has one commit that `M` lacks.
The status was 200, with the `status` `ahead`, `ahead_by` 1 and `behind_by` 0.

```sh
gh api -i $R/compare/$M...$P/b
```

`compare-behind.json` is the compare of `$P/b` with `M`.
The status was 200, with the `status` `behind`, `ahead_by` 0 and `behind_by` 1.

```sh
gh api -i $R/compare/$P/b...$M
```

`compare-identical.json` is the compare of `M` with `$P/d`, which stands at `M`.
The status was 200, with the `status` `identical`, `ahead_by` 0 and `behind_by` 0.

```sh
gh api -i $R/compare/$M...$P/d
```

`compare-diverged.json` is the compare of `$P/b` with `$P/c`, each with one commit that the other lacks.
The status was 200, with the `status` `diverged`, `ahead_by` 1 and `behind_by` 1.

```sh
gh api -i $R/compare/$P/b...$P/c
```
