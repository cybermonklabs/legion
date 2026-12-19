# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- CI chooses its tests from the Bazel graph alone, in the `targets` job of `.github/workflows/ci.yaml`.
  A merge group or authorized train selects every test, and Bazel's test cache answers each cacheable test whose inputs did not change; the scheduled full run selects every eligible test.
  No tag or label keeps a test off those runs, and a slow test is made fast at its cause.
  Labels do not change what runs, but for `merge-window:held`, which the merge window writes: while it stands, a pull request's `ci-ok` does not admit it to the queue.

- A pull request's run starts no test job: the merge queue or an authorized train tests the head once, before it merges (dispatch://INFRA-6469/ask/b2cd254b-6b29-4fc0-a624-058720bb4d12).
  Each push, and each label added or removed, runs `gate`, `targets`, which checks the route and selects nothing, and `pr-title`, which checks the title and also runs the quality report; `ci-ok` judges those three jobs and the merge window's hold, and `.github/workflows/private-names.yaml` scans the head apart.
  So a test failure shows in the merge group or the train, not on the pull request: check each push yourself with the commands of the jobs it reaches, and review a head on its diff and those checks.
  [The gate's notes](.github/ci-notes/ci-job-targets.md#the-pull-request-gate) give each case and why.

- Start no whole `ci.yaml` run by hand to recover work a pull request skips or to test a head again.
  To check a target locally, run `bazel test` on its label with the target's required configuration, within the pod's limits.
  For a measurement, dispatch only the job being measured using the `job` input; rerun failed jobs only after an infrastructure failure.

- A draft's run posts `ci-ok (not tested: a draft)`, not `ci-ok`, and checks no title; marking it ready starts the run whose `ci-ok` the queue reads.
  Mark it ready once, when the task says; a Legion implementer marks it ready before handoff.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`.
  Each lint check is a Bazel test target, which a leg of a test job of `.github/workflows/ci.yaml` runs in every merge group, train and daily run; a pull request's run starts no test job.
  `//.github/scripts:quality_class_census` refuses an unclassified path, and `//.github/scripts:shellcheck_changed` refuses a ShellCheck error in a shell file the change adds or edits.
  The Gazelle diff, `//:gazelle_test`, holds the whole tree as its data, so every merge group and train runs it.
  The checks that ask Bazel about the whole graph are one command that each run invokes once: in the first leg of `test-arm64` wherever that job runs, which no pull request's run does, and in the `targets` job on a release or other named dispatch.
  On a pull request, including a draft, `pr-title` also runs the quality report, which never fails the job; after the run, `.github/workflows/quality-report-post.yaml` posts the report as the `quality-report` check on the pull request's head.
  No ruleset requires that check, and a pull request from a fork gets none.
  [The lint notes](.github/ci-notes/ci-job-lint.md) describe the checks and the quality report.

- A pull request labelled `priority` is enqueued once it is approved and its head's required `ci-ok` check has passed, without GitHub's jump option (`jump: true` on `enqueuePullRequest`), and the merger then sends a message with its URL and head on the Envoy topic `notifications.role._.owner-proxy`, which asks the owner's proxy, the agent that acts for the repository's owner, to jump it to the front of the queue.
  GitHub refuses to enqueue a head whose required check has not passed.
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
