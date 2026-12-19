# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- CI chooses its tests from the Bazel graph alone, in the `targets` job of `.github/workflows/ci.yaml`.
  A pull request runs the tests its change reaches, less those tagged `slow` or `merge-group-placement`, once an approving review stands on it (below).
  A test carries `slow` only when it runs longer than 600 s uncached, as `.github/ci/test-times.json` measures it; the tag alone places the test, and no step holds the tag to the table.
  A merge group or authorized train selects every test, those tags included, less those tagged `merge-group-excluded`, and Bazel's test cache answers each cacheable test whose inputs did not change.
  Scheduled full runs every eligible test; full dispatches of `main` also exclude `merge-group-excluded`, so ask-card stays off those dispatches.
  Labels do not change what runs, but for `merge-window:held`, which the merge window writes: while it stands, a pull request's run tests nothing.

- A pull request's test jobs run only on a head that asks to merge: one where an approving review stands, as GitHub reads the ruleset's required review, and the merge window does not hold the pull request.
  Before that, each push runs `gate`, `targets` and `pr-title`, and the run posts no `ci-ok`: its job is named `ci-ok (not tested: needs an approving review at this head)` (or `ci-ok (not tested: a draft)`), and main's required `ci-ok` reads "Expected", which neither a merge nor the queue accepts.
  An approval re-runs the head's run (`.github/workflows/ci-approved.yaml`), which then tests it; the repository keeps an approval through later pushes, so each later push, a merge of `main` among them, tests at once.
  So check each push yourself with the commands of the jobs it reaches, and review a head on its diff and those checks: CI's tests report one run after the approval, and the merge queue still needs them green.
  [The gate's notes](.github/ci-notes/ci-job-targets.md#the-pull-request-gate) give each case and why.

- Start no whole `ci.yaml` run by hand to recover work a pull request skips or to test a head again.
  To check a target locally, run `bazel test` on its label with the target's required configuration, within the pod's limits.
  For a measurement, dispatch only the job being measured using the `job` input; rerun failed jobs only after an infrastructure failure.

- Open a pull request as a draft, since `ci.yaml` runs no suite on a draft: each push to a ready pull request cancels its running CI and starts a new run.
  Mark it ready once, when the task says; a Legion implementer marks it ready before handoff, so the tester and reviewer have the ready run's CI.
  A draft's `ci-ok` fails by design; the run that marking it ready starts decides.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`.
  Each lint check is a Bazel test target, which a leg of a test job of `.github/workflows/ci.yaml` runs on a pull request whose change reaches it, and in every merge group and daily run.
  `//.github/scripts:quality_class_census` refuses an unclassified path, and `//.github/scripts:shellcheck_changed` refuses a ShellCheck error in a shell file the change adds or edits.
  The Gazelle diff, `//:gazelle_test`, holds the whole tree as its data, so every pull request's run that tests runs it.
  The checks that ask Bazel about the whole graph are one command that each run invokes once: in the first leg of `test-arm64` wherever that job runs, but for a pull request's run that tests nothing, and in the `targets` job on a release or other named dispatch.
  On a pull request, including a draft, `pr-title` also runs the quality report, which never fails the job; after the run, `.github/workflows/quality-report-post.yaml` posts the report as the `quality-report` check on the pull request's head.
  No ruleset requires that check, and a pull request from a fork gets none.
  [The lint notes](.github/ci-notes/ci-job-lint.md) describe the checks and the quality report.

- A pull request labelled `priority` is enqueued once it is approved and its head's required `ci-ok` check has passed, without GitHub's jump option (`jump: true` on `enqueuePullRequest`), and the merger then sends a message with its URL and head on the Envoy topic `notifications.role._.owner-proxy`, which asks the owner's proxy, the agent that acts for the repository's owner, to jump it to the front of the queue.
  GitHub refuses to enqueue a head whose required check has not passed, and under the pull-request test gate an approval is what starts the head's tests.
  The message is a request, not a jump: the proxy decides by its own rule.
  When no live session holds the role, the pull request stays enqueued without the jump and the merger does nothing more.
  Only the proxy jumps a pull request, and only for P0 work, for an outage, or within a minute after a rebuild (a group ahead fails or its entry leaves, when the groups behind restart anyway), because each jump cancels and rebuilds every merge group behind it.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  An entry whose own merge group fails stays while a later group that holds it can pass, since the queue's HEADGREEN grouping merges it with that group; otherwise the queue removes it.
  After a removal for a conflict, its author merges `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, resolves it and queues the pull request again.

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
