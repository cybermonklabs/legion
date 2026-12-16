# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- CI chooses its tests from the Bazel graph alone, in the `targets` job of `.github/workflows/ci.yaml`.
  A pull request runs the tests its change reaches, less those tagged `slow` or `merge-group-placement`.
  A test carries `slow` only when `.github/ci/test-times.json` measures its uncached time above 600 s, and the `targets` job refuses the tag on any other test.
  A merge group or authorized train selects every test, those tags included, less those tagged `merge-group-excluded`, and Bazel's test cache answers each cacheable test whose inputs did not change.
  Scheduled full runs every eligible test; full dispatches of `main` also exclude `merge-group-excluded`, so ask-card stays off those dispatches.
  No run selects a test tagged `native-envoy-go`, every test of which a native envoy-go job of `ci.yaml` runs.
  Labels do not change what runs.

- Start no whole `ci.yaml` run by hand to recover work a pull request skips or to test a head again.
  To check a target locally, run `bazel test` on its label with the target's required configuration, within the pod's limits.
  For a measurement, dispatch only the job being measured using the `job` input; rerun failed jobs only after an infrastructure failure.

- Push to a draft pull request while you iterate, since `ci.yaml` runs no suite on a draft: each push to a ready pull request cancels its running CI and starts a new run.
  Mark it ready once, when the task says; a Legion implementer marks it ready before handoff, so the tester and reviewer have the ready run's CI.
  A draft's `ci-ok` fails by design; the run that marking it ready starts decides.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`.
  Each lint check is a Bazel test target, which a leg of a test job of `.github/workflows/ci.yaml` runs on a pull request whose change reaches it, and in every merge group and daily run.
  `//.github/scripts:quality_class_census` refuses an unclassified path, and `//.github/scripts:shellcheck_changed` refuses a ShellCheck error in a shell file the change adds or edits; it measures above 600 s, so it is tagged `slow` and runs in merge groups and the daily run, not on a pull request.
  `//scripts:check_comment_citations` refuses a comment line that the change adds to a Go, TypeScript or JavaScript file outside the `test-data` and `history` classes when it cites a Dispatch issue or a pull request of this repository (`scripts/check-comment-citations.ts`).
  The Gazelle diff, `//:gazelle_test`, holds the whole tree as its data, so every pull request runs it.
  The checks that ask Bazel about the whole graph are one command that each run invokes once: in the first leg of `test-arm64` wherever that job runs, and in the `targets` job on a release or other named dispatch.
  On a pull request, including a draft, `pr-title` also runs the quality report, which never fails the job; after the run, `.github/workflows/quality-report-post.yaml` posts the report as the `quality-report` check on the pull request's head.
  No ruleset requires that check, and a pull request from a fork gets none.
  [The lint notes](.github/ci-notes/ci-job-lint.md) describe the checks and the quality report.

- A pull request labelled `priority` merges first: the `priority-conflicts` step of the `targets` job fails on any other pull request, and any merge group, that would conflict with one that is approved or in the merge queue, and its failure fails `targets` and so `ci-ok`.
  When it names one, wait for that pull request to merge.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and resolve it.

- A change worth a changelog line adds a changie fragment to each package it changes that `.github/changelog-packages` lists, and never edits a `CHANGELOG.md`:
  a release renders the fragments into its notes.

- A change to the daemon API (`packages/daemon/internal/api`, mirrored in `packages/contracts/src/legion-api.ts`) adds one contract entry and edits no contract number:
  `bash scripts/daemon-contract-entry.sh <slug>` writes `packages/daemon/internal/api/contract_<id>_<slug>.go`, whose id is the UTC second the script ran, and the change writes there the entry's text (what it does to the contract, and why) and every row it adds to a table the daemon serves from.
  Then `go test ./internal/api -update`, run in `packages/daemon`, writes the entry's fixture, `packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json`.
  A build's contract number is 275 plus its count of entries, and an entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`.
  `legion version --contracts` prints each entry's number in the build it runs from.
  So a pull request, a document or a changelog fragment names a new entry by its id, and the contract check refuses a numbered entry added to `internal/api/version.go`.
  A merged entry and its fixture are never renamed or deleted, and a change of what an entry means, a revert among them, is a new entry.
  An entry that changes a key another entry added must follow that entry: its branch stacks on the other's branch, and where its id is the earlier of the two, the script is run again for a new id.

- Changing Bun, a CI image (copied or built here) or a CI tool follows the order in `.github/ci-images.yaml`'s header.

- After a merge of `main` that touched `bun.lock`, take one side whole, and commit what `bun install` writes only when it holds just the lines the change explains, `lockfileVersion` has not moved and no entry names a registry other than npm's (`README.md`, "Development").

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.

## Pull requests from a fork

You can contribute without write access to this repository.
Fork it and make your change on a branch of your fork.
Build and test it with the commands in `README.md`.
Then open a pull request against `main`.
Below, the head is the newest commit of your pull request.

- GitHub holds each workflow run of a pull request from an outside contributor until someone with write access approves it.
  The project's Legion controller reads the whole diff of the head, and either approves the held runs or posts a comment that says what in the diff stops the approval.
  It decides within 24 hours of the pull request's opening, and within 24 hours of each later push.

- A run from a fork gets no secret, no token that writes and no remote cache.
  GitHub gives it a read-only token and none of the repository's secrets.
  So its Bazel jobs build and test without the shared Bazel remote cache, and they take longer than a run of a branch of this repository.
  The run can read GitHub's Actions cache of `main`, and it saves entries for its own pull request alone.

- The controller approves no run of a change under `.github/`, and says so in a comment.
  A pull request's run uses the workflow files of that pull request, so such a change could change what the run does and where it runs.
  The owner decides whether the project wants the change; if so, a Legion implementer reads your change as text and makes it again on a branch of this repository.
  Its pull request credits you and links yours, and it gets the review and the approval below.
  Yours is closed once it merges.

- A Legion reviewer reads each head whose checks pass, and posts its review as a comment, never as an approval.
  Then the repository's owner, `sjawhar` on GitHub, approves that exact head, naming its full SHA in the approval, or asks for changes.
  No agent approves or merges your pull request before the owner approves its current head.
  A merge also needs each approval that `.github/CODEOWNERS` asks for.
  The controller then sends that head to the project's merge path, which tests it together with the changes ahead of it, with this repository's secrets and caches.
  A push after the owner's approval needs a new review and a new approval, and the controller dismisses the old approval.

- An outside contributor cannot add labels: a maintainer adds any label that the review asks for.
