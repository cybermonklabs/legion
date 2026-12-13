# GitHub's answers to the results read's GitHub reads

These files hold answers of GitHub's REST API as GitHub gave them, read on 2026-12-10 from the public repository `cybermonklabs/legion` with `gh api`.
`TestResultsReadsSendNoGitHubRequest` in `../../results_reads_e2e_test.go` (build tag `e2e`) has the GitHub stand-in of the real envoy-dispatch answer the results read's GitHub reads, and the delivery reconcile's reads of them, with these bodies.

The test changes no file.
It decodes each body, names the seeded repository in each string that names `cybermonklabs/legion`, starts the title of a pull request with the seeded issue's key, and for an open pull request sets `state` to `open` and `merged_at`, `closed_at`, `merged` and `merged_by` to what an open pull request answers.
It checks, before any state runs, that the files still answer as the states read them: a merged pull request, the list of a commit's pull requests naming it alone, a compare that answers `behind` with the merge commit as its merge base, and check runs of one commit among which `ci-ok` concluded `success`.

Biome formats the files.
Only JSON response bodies were retained; no authentication headers were captured.

| File | Command | sha256 of the answer as captured |
| --- | --- | --- |
| `repository.json` | `gh api repos/cybermonklabs/legion` | `bc686a54b35d341d7d53428113beab1ebd78c37e5fdc0e16832648e237516b9d` |
| `check-runs.json` | `gh api 'repos/cybermonklabs/legion/commits/0b88696a106534a5179b2e1f267f469d4ac35ffb/check-runs?per_page=100'` | `f251fd2c7db2e4b99d9bbd2d48cd42d93c153db867e72366673d33b8a3708183` |
| `pull-request.json` | `gh api repos/cybermonklabs/legion/pulls/2` | `8bbefb5f70a7b94148d2904bbf309b77c11125f15626f6d82df16799e43bfa5e` |
| `commit-pulls.json` | `gh api repos/cybermonklabs/legion/commits/5bb8b17c3936c97a19e56dd441d67c829af36d62/pulls` | `ac5d4ce3f4889044a8697b3a0a1e31f744912e7445257419a2857595f792b17a` |
| `compare.json` | `gh api 'repos/cybermonklabs/legion/compare/main...abb837b466ff5dbc13c4a4a914603552b2b21cdc?per_page=1&page=2'` | `1394d7487e564fe51a8ed4ad42609bfdd20b54355f6f082f58924d6339e913ad` |

- `repository.json` is the repository, whose `default_branch` is `main`.
  The delivery reconcile reads it for an owed default branch.

- `check-runs.json` is the check runs of `0b88696a106534a5179b2e1f267f469d4ac35ffb`, the head of pull request #7136, on one page of 100.
  The results read's check-run read reads it for the state of an open head whose check CI proves names `ci-ok`.

- `pull-request.json` is pull request #2, merged into `main` from a branch of the repository, with the head `5bb8b17c3936c97a19e56dd441d67c829af36d62` and the merge commit `abb837b466ff5dbc13c4a4a914603552b2b21cdc`.
  The delivery reconcile reads it for an owed merged pull request, and the result write reads it, opened, for a pull request an issue links.

- `commit-pulls.json` is the pull requests GitHub names for that head: pull request #2 alone.
  The delivery reconcile reads it for an owed commit's pull requests, as it is for a merged pull request, and opened for a linked one.

- `compare.json` is the compare of `main` with that merge commit, the second page of one commit each, so it lists no commit.
  It answers `behind`: `main`, then at `ecd205863fe5f5778b4f87bb82027163b295f310` (`base_commit`), holds the merge commit.
  The delivery reconcile reads it for an owed commit's place on `main` and for an owed hold of the merge commit by `main`'s head.
