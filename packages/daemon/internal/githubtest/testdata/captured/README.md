# GitHub's answers, captured for the fake GitHub

These files hold answers of GitHub's REST API as GitHub gave them.
`TestTheFakeAnswersEachShapeAsGitHubAnswered` in `../../gitrepo_test.go` has one row for each file.
The rows run in the order the captures were made, on one repository.
A row puts the fake (`GitRepository`) in the branch state of its capture, sends the fake the request of the capture, and compares the answer with the file.
It compares the HTTP status, the `status`, `ahead_by` and `behind_by` of a compare, the `message` of a 404, a 409 and the 422 of the create of a ref that exists, the `message`, `errors`, `documentation_url` and `status` of a 422 that refuses the open of a pull request (`errors[].message` says why), and the absence of a body for a 204.
Of a pull request it compares the `state`, `title`, `draft`, `merged`, `merged_at` and the branch of each end, of an opened or a listed one also the `body`, the `closed_at` and the label and repository of each end, and of the opened one its `merge_commit_sha`.
The fake makes its own commits and numbers its own pull requests, so the row reads the SHAs and the number of an answer as relations: the `sha` of `merge-201` is the new head of the base, its `parents` are the heads of the base and of the head before the merge, in that order, the `object.sha` of `ref-create-201` is the SHA of the request, the `head.sha` and `base.sha` of `pull-create-201` are the heads of its two branches, and its `number` is the number the later rows (`pull-list`, `pull-close-200`) name the pull request by, where GitHub gave 1038.

The planner of INFRA-4113 captured the answers on 2026-11-28, between 18:54Z and 18:55Z, from the private repository `sjawhar/legion-smoke`.
The requests went through `gh` with a GitHub App installation token, at the REST API version `2022-11-28`.
The source is dispatch://INFRA-4113/artifact/github-captures-md version 1.
Each file holds the HTTP status, the `Content-Type` and `X-Github-Api-Version-Selected` headers, and the body exactly as GitHub sent it, compacted with `jq -c`.
In the four compare captures, the GitHub App identity of the commits' author and committer is replaced by `example-legion-implementer`, and that of a second App in their `Co-authored-by` trailers by `example-legion-reviewer`, since the repository these files are kept in is public; no field the test compares changes.
The answer of `merge-204` has no body and no `Content-Type`, so its file has neither.
Every other header was dropped.
No request carried a credential, and no answer holds one.
The pull request answers hold the accounts they name as they were captured: the owner of the repository and the GitHub App that opened the pull request, the same App that `merge-201` names in its commit.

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
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/b -f commit_message="capture 20261128T185413Z: join the work of b"
```

`merge-204.json` is the same merge again, after `merge-201`, when `$P/a` holds `$P/b`.
The status was 204, with no body.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/b -f commit_message="capture 20261128T185413Z: join the work of b again"
```

`merge-409.json` is the merge of `$P/c` into `$P/a`, whose commits give `x.txt` two contents.
The status was 409, with the message `Merge conflict`.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/c -f commit_message="capture 20261128T185413Z: join the work of c"
```

`merge-404.json` is the merge into `$P/a` of a branch that does not exist.
The status was 404, with the message `Head does not exist`.

```sh
gh api -i -X POST $R/merges -f base=$P/a -f head=$P/missing -f commit_message="capture 20261128T185413Z: join the work of missing"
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

`pull-create-201.json` is the open of a pull request of `$P/b` against `main`, the state the rows before it left: `$P/b` holds one commit that `main` lacks, and has no pull request.
The status was 201, with the pull request `open`, its title and body as the request gave them, and its two ends on `sjawhar/legion-smoke`.

```sh
gh api -i -X POST $R/pulls -f base=main -f head=$P/b -f title="capture 20261128T185413Z: b" -f body="A capture of GitHub's answers for INFRA-4113 (cybermonklabs/legion); closed at once."
```

`pull-create-exists-422.json` is the same open again, of a head that has an open pull request.
The status was 422, with the message `Validation Failed` and, in `errors[].message`, `A pull request already exists for sjawhar:$P/b.`

```sh
gh api -i -X POST $R/pulls -f base=main -f head=$P/b -f title="capture 20261128T185413Z: b again" -f body="A capture of GitHub's answers for INFRA-4113 (cybermonklabs/legion); closed at once."
```

`pull-create-nocommits-422.json` is the open of a pull request of `$P/d`, which stands at `main`.
The status was 422, with the message `Validation Failed` and, in `errors[].message`, `No commits between main and $P/d`.
The two 422 answers of a create differ in that message alone, which is how a caller tells a pull request that exists from a branch that holds nothing to open one for.

```sh
gh api -i -X POST $R/pulls -f base=main -f head=$P/d -f title="capture 20261128T185413Z: d" -f body="A capture of GitHub's answers for INFRA-4113 (cybermonklabs/legion); closed at once."
```

`pull-list.json` is the list of the pull requests of `$P/b` in any state, after `pull-create-201`.
The status was 200, with one pull request, `open`, whose `head.ref` is `$P/b`.
A listed pull request has no `merged`, which the read of one has.

```sh
gh api -i -X GET $R/pulls -f head=sjawhar:$P/b -f state=all
```

`pull-close-200.json` is the close of that pull request.
The status was 200, with the pull request `closed` at a time (`closed_at`).

```sh
gh api -i -X PATCH $R/pulls/1038 -f state=closed
```
