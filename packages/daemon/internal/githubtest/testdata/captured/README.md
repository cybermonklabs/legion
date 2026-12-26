# GitHub's refusal, captured for the World

`issue-comment-create-refused.json` holds an answer of GitHub's REST API as GitHub gave it, for `World`, the stand-in GitHub in `../../world.go`.
It holds the HTTP status, the `Content-Type` and `X-Github-Api-Version-Selected` headers, and the body exactly as GitHub sent it, compacted with `jq -c`.
Every other header was dropped.
Its row in `worldRows` (`../../world_test.go`) runs in `TestAChangedRouteFailsItsRow`, on a World as GitHub answers and on one with `AllowAll`, and `TestTheRealGhReachesTheWorldThroughTheShim` holds the refusal gh prints to it.

## The World's captures

`World` is the stand-in GitHub of the answer loop's proof: a repository's files, pull requests, reviews and issue comments, and GitHub App installation tokens that may write one owner and only read another, each reaching the repositories of its owner that its request names.
The row gives the World the repository of the capture, sends it the request of the capture with a token of an App that may only read that owner, and compares the HTTP status and the `message`, `documentation_url` and `status` of the refusal with the file.

No file here holds GitHub's answer to a token outside the repositories it names, so the World's token scope rows (`checkTokenScope` in `world_test.go`) hold it to GitHub's scoping of installation tokens, not to a capture: a private repository the token does not reach answers 404 `Not Found`, a write to a public one the refusal of `issue-comment-create-refused`, and a read of a public one 200.
The World can also mint a token for a list of repositories, but refuses a name the installation does not hold, as GitHub does (422). The daemon's token source does not send a list: its leases reach the whole installation.

The implementer of INFRA-204 captured this answer on 2026-12-18 from the private repository `cybermonklabs/legion-verdict-scratch`, the first repository of the plan's list that `gh api /installation/repositories --jq '.repositories[].full_name'` listed, at the REST API version `2022-11-28`; no App private key was read.

The commands below ran in the order of this file, with `R=repos/cybermonklabs/legion-verdict-scratch`, `S=20261218T070559Z`, `P=legion-capture/$S`, `M=d83810d32ff304e0fc48a4163f313623fd250cc2` (the head of `main`), `N=1` and `H=f0dde72bd941f20928322446b087e4811357c130`.
Before them, the branch `$P/notes` was made at `M`, the file `capture-$S/NOTES.md` was added on it (commit `H`), holding the line `The capture of 20261218T070559Z for the stand-in GitHub: FACT-capture-20261218T070559Z.`, and pull request `N` was opened from `$P/notes` into `main`:

```sh
gh api -X POST $R/git/refs -f ref=refs/heads/$P/notes -f sha=$M
gh api -X PUT $R/contents/capture-$S/NOTES.md -f message="capture $S: the file the contents read returns" -f content="$(printf 'The capture of %s for the stand-in GitHub: FACT-capture-%s.\n' $S $S | base64 -w0)" -f branch=$P/notes
gh api -X POST $R/pulls -f head=$P/notes -f base=main -f title="capture $S: the pull request the stand-in GitHub's captures read" -f body="Opened for the captures of INFRA-204; closed and its branch deleted after them."
```

`issue-comment-create-refused.json` is the create of a comment on the pull request's conversation with an installation token that may only read: the read-only token the secrets broker mints for the owner (`gh-app-token --owner cybermonklabs --read-only agent`, contents and metadata read), held in a shell variable and given to gh 2.98.0 as `GH_TOKEN`, never printed or written.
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

The same session's other captures made a pending review and a comment on the pull request; their answers are not kept here. After them, the comment and the pending review were deleted, the pull request was closed (GitHub deletes no pull request), and the branch `$P/notes` was deleted:

```sh
gh api -X DELETE $R/issues/comments/7833128574
gh api -X DELETE $R/pulls/$N/reviews/6406178351
gh api -X PATCH $R/pulls/$N -f state=closed
gh api -X DELETE $R/git/refs/heads/$P/notes
```
