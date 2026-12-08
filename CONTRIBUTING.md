# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests from a fork

You can propose a change from a fork of this repository, with no write access to it.
The project runs Legion on this repository, and automated Legion agents do most of the steps that need write access.
The project's Legion controller is the automated maintainer agent that handles pull requests from forks.
The repository's owner and the other maintainers do the remaining steps.
The end of this section lists each step that you cannot do, and who does it.

### Fork, build, test and open the pull request

1. Fork `cybermonklabs/legion` on GitHub.
   Clone your fork, and make a branch from `main`.

2. Install Bun and Go at the versions that the [Development](README.md#development) section of `README.md` names.
   That section also lists the commands that build, lint and test each package.

3. Make your change.
   Run those commands for each package that you changed.

4. Push the branch to your fork.

5. Open a pull request from that branch against `main` of `cybermonklabs/legion`.
   Follow [Pull requests and merging](#pull-requests-and-merging) for its title and for a changelog fragment.
   Where that section says to add a label, ask for the label in a comment instead.

### Held runs and the first decision

GitHub holds each CI run of your pull request until a maintainer approves it.
The settings of this repository require that approval for all outside contributors.
The controller gives that approval, and you cannot approve your own runs.

Before it approves a run, the controller reads the whole diff of your pull request.
It reads the diff as data: it builds and runs none of your code.
Then it makes its first decision on the head of your pull request, which is its newest commit:

- The controller approves the held runs.

- Or the controller writes a comment that names the condition that blocks them.
  When the comment asks for a new push, push again to your branch.

The controller makes its first decision within 24 hours after you open the pull request.
The project can pause the process that this section describes.
The 24-hour limit applies only while that process runs.

### What a run from a fork can use

A run from a fork uses `.github/workflows/ci-fork.yaml`, and each of its jobs sets `cache-mode: none`.
So the run restores nothing from the GitHub Actions cache, and saves nothing to it.
Its `GITHUB_TOKEN` can read this repository, but it cannot write to it.
The run gets no stored secret, and no credential for a cloud account or a remote cache.

The controller approves no run of a pull request that changes a path under `.github/`.
This applies to the whole pull request, also when only one of its paths is under `.github/`.
A pull request that changes no path under `.github/` follows the normal steps of this section.

The workflows under `.github/` decide what each run can use, and one of them sets the `cache-mode: none` above.
A pull request's run uses the workflow files as that pull request changes them.
So a change under `.github/` could remove the `cache-mode: none` limit from its own run.
For this reason, no change under `.github/` runs from a fork.

### How a change under `.github/` can merge

The controller's comment on such a pull request explains this refusal and names the two ways to go on.
To go on in your own pull request, remove those paths and push again.
For the change under `.github/` itself, the comment points to the maintainer route below.
That route starts only when the repository's owner asks for the change: then the controller files a maintainer task for it.
A maintainer task is an item of work in the project's own tracker, done through the project's normal process for new code.
You do not need to make the task, and you cannot do its steps.
A Legion implementer agent does that task:

1. The implementer reads your files only as data, and it runs none of them.

2. Before its first push, the implementer records a static safety read in the maintainer task.
   This is a review of your proposal, made before any of its code runs.
   The read names your head's SHA, a hash of your diff, and a hash of the workflow changes that it will push.

3. The implementer writes the change again on a branch of `cybermonklabs/legion`.

4. The implementer opens a new pull request that credits you and links to your pull request.
   Your pull request also gets a link to the new one.

This move is a trust transition, not a fork sandbox.
The new pull request comes from a branch of `cybermonklabs/legion`, so GitHub does not hold its runs.
Its CI runs with the trust of any maintainer's pull request, with the same cache and the same permissions.
These runs start when the implementer pushes: after the static safety read, and before the owner approves the final head.
The static safety read comes before these runs, and no sandbox isolates them.
The controller still approves none of the runs of your own pull request.

The new pull request keeps the review rule of a pull request from a fork.
No review or approval of your pull request applies to it.
Its exact head needs a fresh technical review, then the owner's approving review.
Both come before any other approving review and before the merge.
Each new head of the new pull request needs both again.

You cannot push to its branch, but you can comment on it.
After the new pull request merges, Legion's merger agent closes your pull request as superseded.

### Technical review, owner approval and merge

Each review and approval in this part applies to one exact head: one commit, which its SHA names.

1. A Legion reviewer agent that wrote no part of the change reviews the exact head.
   The controller posts that technical review on the pull request as a comment.
   The technical review is never an approving review.

2. After the technical review, the controller asks the repository's owner to review that same head.
   The owner's approving review of that exact head comes first.
   No approving review from anyone else, a maintainer or an agent, and no merge come before it.

3. The controller then checks the current head.
   The owner's approval, a technical review of that head and passing required checks (`ci-ok` and `pr-title`) must all apply to that head.
   Where `.github/CODEOWNERS` names a path that the pull request changes, a code owner's approval of that head must apply too.
   When they do, the controller sends that head to the project's merge path, which squashes it into one commit on `main`, as [Pull requests and merging](#pull-requests-and-merging) says.

To fix a failed check or a problem that the technical review names, push again to your branch.
Each change of the head commit makes a new head: a new commit, a rebase, a force-push, or a merge of `main`.
A new head needs a new decision on its runs, a new technical review and a new approval from the owner.
A review or an approval of an earlier head does not apply to the new head.

### Labels, and who does each step you cannot

You cannot add labels to a pull request in this repository.
The technical review names each label that your change needs, such as a `lane:<output>` label of [Pull requests and merging](#pull-requests-and-merging).
Ask for those labels in a comment on the pull request, and a maintainer adds them.
The controller adds no labels.

These are the steps that you cannot do, and who does each one:

- The controller approves the held runs.

- A Legion reviewer agent that wrote no part of the change writes the technical review, and the controller posts it.

- The repository's owner approves the exact head.

- A maintainer adds a label, on request.

- The controller sends an approved head to the merge path.

- Once the owner asks for a change under `.github/`, a Legion implementer agent writes it again, on a branch of `cybermonklabs/legion`.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- Every merge-group run requests every required target, including build-only targets.
  An ordinary pull-request run requests the configured targets except the sixteen held-back slow suites and the worker image's targets.
  A `lane:<suite>` label enables that suite's held-back targets; a trusted approval of a large pull request requests every held-back suite.
  No label, lane or approval adds the worker image's targets to a pull request's run; a merge group requests them.
  The remote cache decides which requested targets run, with the same flags and keys in each event.
  `.github/ci-notes/ci.md` lists the lanes, their request rules and the cache contract.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: the `lint` job refuses a path with no class, and a ShellCheck error in a shell file the change adds or edits.
  The `quality-report` check lists each standard linter's new and fixed findings on the change and refuses nothing; the repository variable `QUALITY_REPORT=off` turns it off.
  `.github/ci-notes/ci.md` says how both work.

- A pull request labelled `priority` merges first: the `priority-conflicts` check fails any other pull request, and any merge group, that would conflict with one that is approved or in the merge queue.
  When it names one, wait for that pull request to merge, then merge `main` and resolve the conflict.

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

- A package that code imports goes in the manifest of the workspace whose directory holds the importing file, and code under `scripts/` takes it from `scripts/package.json`; an inline `bun -e` that imports one runs from that workspace's directory.
  The root `package.json` lists no runtime dependency and pins `@types/bun` to one exact version: Bun's isolated install links into a workspace's `node_modules` only what its own manifest lists, and a Bun target holds of another workspace's manifest only its read fields (`docs/testing.md`, "Running tests with Bazel").

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
