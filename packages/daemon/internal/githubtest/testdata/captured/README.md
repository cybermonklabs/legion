# GitHub's answers, captured for the fake GitHub

These files hold answers of GitHub's REST API as GitHub gave them.
`TestTheFakeAnswersEachShapeAsGitHubAnswered` in `../../gitrepo_test.go` has one row for each file.
The files of the sections below "The branch state" are `GitRepository`'s, and those of the section "The World's captures" are `World`'s (`../../world.go`).
The rows of each fake run in the order its captures were made, on one repository.
A row of `GitRepository` puts the fake in the branch state of its capture, sends the fake the request of the capture, and compares the answer with the file.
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
The pull request answers of the same document are not here: `GitRepository` serves no pull request. The World's are in the last section.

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

## The World's captures

`World` is the stand-in GitHub of the answer loop's proof: a repository's files, pull requests, reviews and issue comments, and GitHub App installation tokens that may write one owner and only read another, each reaching the repositories of its owner that its request names.
Its rows give the World the repository of the capture, send it the request of the capture with a token of an App that may write that owner, and compare the answer with the file.
A row compares the HTTP status, the value of each field the daemon and the proof read where the World holds the same value (a repository's `name`, `full_name`, `owner.login`, `private`, `visibility` and `default_branch`; a file's `name`, `path`, `size`, `sha`, `type`, `encoding` and decoded `content`; a pull request's `number`, `state`, `title`, head ref and sha and base ref; a review's `state`, `body` and `commit_id`; a comment's `body`; the count of a list; and the `message`, `documentation_url` and `status` of a refusal), and the JSON type of each other field they read (each `id`, `user.login` and `html_url`, a file's `download_url`, a comment's `created_at`, and a pull request's `updated_at`, `closed_at`, `merged_at`, `mergeable`, `mergeable_state`, `merge_commit_sha`, `requested_reviewers` and `requested_teams`).
The refusal row sends its write with a token of an App that may only read that owner.

No file here holds GitHub's answer to a token outside the repositories it names, so the World's token scope rows (`checkTokenScope` in `world_test.go`) hold it to GitHub's scoping of installation tokens, not to a capture: a private repository the token does not reach answers 404 `Not Found`, a write to a public one the refusal of `issue-comment-create-refused`, and a read of a public one 200.
The World can also mint a token for a list of repositories, but refuses a name the installation does not hold, as GitHub does (422). The daemon's token source does not send a list: its leases reach the whole installation.

The implementer of INFRA-204 captured these answers on 2026-12-18, between 07:08Z and 07:29Z, from the private repository `cybermonklabs/legion-verdict-scratch`, the first repository of the plan's list that `gh api /installation/repositories --jq '.repositories[].full_name'` listed.
Every request but the refusal went through the capturing session's own `gh` (2.106.0), with the GitHub App installation token the secrets broker minted for that session, at the REST API version `2022-11-28`; no App private key was read.
The files have the form of the files above.
Two fields of two answers held a short-lived credential, which is replaced by `REMOVED-CREDENTIAL`: the `temp_clone_token` of `repo-get-200` and the `token` query of the `download_url` of `contents-get-200`.
No field a row compares changes.

Each command below ran in the order of this file, with `R=repos/cybermonklabs/legion-verdict-scratch`, `S=20261218T070559Z`, `P=legion-capture/$S`, `M=d83810d32ff304e0fc48a4163f313623fd250cc2` (the head of `main`), `N=1` and `H=f0dde72bd941f20928322446b087e4811357c130`.
Before them, the branch `$P/notes` was made at `M`, the file `capture-$S/NOTES.md` was added on it (commit `H`), holding the line `The capture of 20261218T070559Z for the stand-in GitHub: FACT-capture-20261218T070559Z.`, and pull request `N` was opened from `$P/notes` into `main`:

```sh
gh api -X POST $R/git/refs -f ref=refs/heads/$P/notes -f sha=$M
gh api -X PUT $R/contents/capture-$S/NOTES.md -f message="capture $S: the file the contents read returns" -f content="$(printf 'The capture of %s for the stand-in GitHub: FACT-capture-%s.\n' $S $S | base64 -w0)" -f branch=$P/notes
gh api -X POST $R/pulls -f head=$P/notes -f base=main -f title="capture $S: the pull request the stand-in GitHub's captures read" -f body="Opened for the captures of INFRA-204; closed and its branch deleted after them."
```

`repo-get-200.json` is the read of the repository, the read the leak guard makes to learn whether a repository is public.
The status was 200.

```sh
gh api -i $R
```

`contents-get-200.json` is the read of the file at the branch.
The status was 200, with the file's content in base64.

```sh
gh api -i "$R/contents/capture-$S/NOTES.md?ref=$P/notes"
```

`contents-get-404.json` is the read of a path the branch lacks.
The status was 404, with the message `Not Found`.

```sh
gh api -i "$R/contents/capture-$S/MISSING.md?ref=$P/notes"
```

`pull-get-200.json` is the read of the pull request.
The status was 200.

```sh
gh api -i $R/pulls/$N
```

`pull-review-create-200.json` is the create of a review of the pull request at its head.
The status was 200.
The review was made with no `event`, so it stayed pending (`state` `PENDING`, no `submitted_at`), which is the one kind of review GitHub lets its author delete.

```sh
gh api -i -X POST $R/pulls/$N/reviews -f commit_id=$H -f body="capture $S: a review the captures make, deleted after them"
```

`pull-reviews-200.json` is the list of the pull request's reviews, which held that review.
The status was 200.

```sh
gh api -i $R/pulls/$N/reviews
```

`issue-comment-create-201.json` is the create of a comment on the pull request's conversation.
The status was 201.

```sh
gh api -i -X POST $R/issues/$N/comments -f body="capture $S: a comment the captures make, deleted after them"
```

`issue-comments-200.json` is the list of that conversation's comments, which held that comment.
The status was 200.

```sh
gh api -i $R/issues/$N/comments
```

`issue-comment-create-refused.json` is the same create with an installation token that may only read: the read-only token the secrets broker mints for the owner (`gh-app-token --owner cybermonklabs --read-only agent`, contents and metadata read), held in a shell variable and given to gh 2.98.0 as `GH_TOKEN`, never printed or written.
It was taken at 07:28Z, after the cleanup below, on the closed pull request.
Before the write, the same token was shown to be a GitHub App installation token: its first four characters were `ghs_`, and `GET /installation/repositories`, which only an installation token may read, answered 200 with it.
A read of a file with it answered 200 too, so the refusal is of the write, not of the token.
The status was 403, with the message `Resource not accessible by integration`, and the conversation held no comment after it.

```sh
tok="$(gh-app-token --owner cybermonklabs --read-only agent)"
GH_TOKEN="$tok" gh api -i /installation/repositories
GH_TOKEN="$tok" gh api -i -X POST $R/issues/$N/comments -f body="capture $S: a write the read-only token cannot make"
```

Take this refusal again with a token of the App, as here. Do not send it to a repository of an owner the App is not installed on: an agent's `gh` sends a person's token for such an owner, and the write is made. A first attempt of this capture, a comment on issue 2 of `cli/cli`, was made so at 07:11Z, as a person's comment, and was deleted at 07:13Z.

After the captures, the comment and the pending review were deleted, the pull request was closed (GitHub deletes no pull request), and the branch `$P/notes` was deleted:

```sh
gh api -X DELETE $R/issues/comments/7833128574
gh api -X DELETE $R/pulls/$N/reviews/6406178351
gh api -X PATCH $R/pulls/$N -f state=closed
gh api -X DELETE $R/git/refs/heads/$P/notes
```
