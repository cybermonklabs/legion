# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges, and the title becomes the commit's subject.
  They come through GitHub's merge queue while `main`'s rules (`gh api --paginate repos/cybermonklabs/legion/rules/branches/main`) hold a `merge_queue` rule, and from Dispatch's merge bot while they require the check `merge-bot`.

- CI chooses its tests from the Bazel graph alone, in the `targets` job of `.github/workflows/ci.yaml`.
  A pull request runs the tests its change reaches whose timeout is short or moderate and that are not tagged `external`: bazel-diff finds what the change reaches, and a change to a file a run of `ci.yaml` executes, or to an option line of `.bazelrc`, reaches every test.
  A merge group or authorized train selects every test, the slow and external tests a pull request leaves out among them, less those tagged `merge-group-excluded`, and Bazel's test cache answers each cacheable test whose inputs did not change.
  Scheduled full runs every eligible test; full dispatches of `main` also exclude `merge-group-excluded`.
  Labels do not change what runs, but for `merge-window:held`, which the merge window writes: while it stands, a pull request's run starts no build and no test, and its `ci-ok` does not admit it to the queue.

- Each push to a pull request that is not a draft, and each label added or removed, runs the cheap checks, and no approval is needed to start them: `gate`, `targets`, `pr-title` (the title check and Biome over the whole tree), `build` of the targets the change reaches, and the reached fast tests, lint targets among them (ShellCheck over every shell file, `//.github/scripts:shellcheck_tree`), in the `test-arm64`, `test-x86_64` and `test-browser` legs.
  `ci-ok` passes only where each of them passed, and `.github/workflows/private-names.yaml` scans the head apart.
  The slow and external tests your change reaches run in the merge group or the train, so a failure of one shows there: run them yourself before you push, with the commands of the jobs that run them; `pr-left-out.json` in a run's `ci-targets` artifact lists them.
  The gate's decisions are in `.github/scripts/ci-targets/gate.py`.

- Start no whole `ci.yaml` run by hand to recover work a pull request skips or to test a head again.
  To check a target locally, run `bazel test` on its label with the target's required configuration, within the pod's limits.
  For a measurement, dispatch only the job being measured using the `job` input; rerun failed jobs only after an infrastructure failure.

- Open a pull request as a draft, since `ci.yaml` starts no build or test on a draft: each push to a ready pull request cancels its running CI and starts a new run.
  Mark it ready once, when the task says; a Legion implementer marks it ready before handoff, so the tester and reviewer have the ready run's CI.
  A draft's run posts `ci-ok (not tested: a draft)`, not `ci-ok`; the run that marking it ready starts decides.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`.
  Each lint check is a Bazel test target, which a leg of a test job of `.github/workflows/ci.yaml` runs in every merge group, train and daily run, and on a pull request whose change reaches it where its timeout is short or moderate and it is not tagged `external`.
  `//.github/scripts:quality_class_census` refuses an unclassified path, and `//.github/scripts:shellcheck_tree` refuses a ShellCheck error in any shell file; ShellCheck runs once for each file, so a change runs it again only on the shell files it adds or edits.
  The Gazelle diff, `//:gazelle_test`, holds the whole tree as its data, so every pull request's run that checks its head runs it, and every merge group and train.
  The checks that ask Bazel about the whole graph are one command that each run invokes once: in the first leg of `build` on a pull request whose gate decided `check`, in the first leg of `test-arm64` on a merge group, train or daily run and a dispatch naming that job, and in the `targets` job on a release or other named dispatch.
  New runnable Bazel tests must be `small` with effective timeout `short`, no deadline above 60 seconds, and at most one shard.
  The graph check compares `bazel/test-size-exceptions.tsv` with the Bazel declarations and the change base.
  It fails a change for what the change adds: a finding that the change base's rule graph and list already hold for the same target, budget and row is not the change's, and a budget is compared with the one the base's graph declares.
  Remove or lower exceptions when tests get smaller.
  To move or split an exception, name the removed base row in the fifth column, `from`.
  Each replacement must stay within the removed row and within the budget its target had at the change base, and a row whose target was no runnable test at the change base holds no budget for a new test.
  The graph check also refuses increases in the four CI timeout values in `.bazelrc`, and a larger, new or removed `--test_timeout` value in `.github/scripts/ci-leg.sh`.
  The `ci-leg.sh` check reads the written words without executing Bash; it does not resolve parameter or brace expansion, ANSI-C quoting, or command substitution.
  It also runs the change base's checker (`bazel/test-inventory.sh`, `bazel/change-base.sh`, the Python modules under `bazel/` that it can import, and the code under `bazel/casecap/`) on a copy of the tree and on the change base's own tree, each in a worktree of its own that queries its own rule graph, and fails on a finding that checker makes only in the tree when the tree's own inventory does not fail on it.
  That run judges those checker files alone: `.github/scripts/graph-checks.sh`, `.github/scripts/edited-migrations-base.sh` (which writes the change base), `.github/workflows/ci.yaml` and a checker change already on the change base are not judged by it, and on a pull request into another branch the change base is that branch.
  To check locally, run `LEGION_BASE_SHA=<commit> bazel/test-inventory.sh`.
  Without a base the check still verifies the head, but cannot tell whether an exception grew.
  `pr-title` runs the quality report on a pull request, a draft too, unless the repository variable `QUALITY_REPORT` is `off`, as it is; the report never fails the job, and after the run `.github/workflows/quality-report-post.yaml` posts it as the `quality-report` check on the pull request's head.
  No ruleset requires that check, and a pull request from a fork gets none.

- While `main`'s rules hold a `merge_queue` rule, an approved pull request is enqueued at the back of the merge queue once each required check of its head has passed, whatever its labels, and never with GitHub's jump option (`jump: true` on `enqueuePullRequest`).
  GitHub refuses to enqueue a head whose required check has not passed.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  An entry whose own merge group fails stays while a later group that holds it can pass, since the queue's HEADGREEN grouping merges it with that group; otherwise the queue removes it.
  After a removal for a conflict, its author merges `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, resolves it and queues the pull request again.

- While `main`'s rules require the check `merge-bot`, nobody enqueues: Dispatch's merge bot tests ready pull requests whose trunk is `main` in groups and merges each pull request of a passed group itself, and no agent merges one into `main`.
  A pull request's trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`; a pull request into another branch, such as a task's into its tree's join branch, merges into that branch as before.
  A pull request that leaves a group gets the reason in a comment on its Dispatch issue; a failure of its own, a conflict, a stacked layer without its current lower layer or an unknown cause that the bot holds until a new head needs a new head before the bot takes it again.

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

- A change that moves the jj pin, the `jj` or `jj-aarch64` row of `.github/ci-tools.yaml`, keeps the row's `signer_workflow` and `source_ref` and commits each archive's attestation bundle as `.github/ci-tools-attestations/sha256-<archive sha256>.jsonl`:
  the `targets` job's `.github/scripts/jj-pin-attestation.sh` verifies each moved archive offline against that bundle, held to that workflow and ref, and refuses an archive with no bundle, naming the command that writes it.
  The check reads `.github/ci-tools-attestations/trusted-root.jsonl` from the base commit, so a change to that root lands in a pull request of its own, before the one that moves the pin.

- After a merge of `main` that touched `bun.lock`, take one side whole, and commit what `bun install` writes only when it holds just the lines the change explains, `lockfileVersion` has not moved and no entry names a registry other than npm's (`README.md`, "Development").

- A package that code imports goes in the manifest of the workspace whose directory holds the importing file, and code under `scripts/` takes it from `scripts/package.json`; an inline `bun -e` that imports one runs from that workspace's directory.
  The root `package.json` lists no runtime dependency and pins `@types/bun` to one exact version: Bun's isolated install links into a workspace's `node_modules` only what its own manifest lists.

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
