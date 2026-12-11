# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- A pull request runs the fast checks, and the merge queue runs a slow suite when Bazel (`bazel/affected.sh`, running bazel-diff) reaches one of its targets against the queue's base.
  Add a `lane:<output>` label, which runs that one slow suite on the pull request, only for a need the pull request's body names: a `ci_check` of the issue names its job, a test only that suite runs is the change's proof, or the change fixes that suite's failure that took the pull request out of the queue.
  No label runs every slow suite: before the approval of a change to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**`, add the `lane:<output>` label of each suite the changes job's log says the run held back, and the merge queue runs every other reached suite on the tree that lands.
  `.github/ci-notes/ci.md` says when to take a lane label off.

- A Verification check's `ci_target` selects the Bazel target whose records determine the result, not its reporting job's conclusion.
  An optional `ci_test` selects one exact reported case, and an optional `ci_config` selects one exact set of declared `--config` flags.
  A blank or space-only `ci_config` means no selector, so any configuration can supply a pass; a `ci_config` that names `ci`, alone or in a set, is refused, naming the attribute and its value.
  A nonempty selector names an exact nonempty configuration set; plain reports still carry `configuration: ""` and cannot satisfy a `race` selector.
  The three attributes (`ci_target`, `ci_test`, `ci_config`) are readable in schema 16 and creatable from schema 17, the next release; schema 17 also first creates `plan_role` and `ci_repo`.
  Until then a write that adds one of them to a document that does not already hold it is refused, naming the first such element in document order and, within a typed block, the first in its type's declared attribute order.
  `ci_target` excludes `ci_check`, keeps the other rules of a check CI proves (no `run`, `when` of `before_merge`, a negative control and no recorded result) and permits `ci_repo`, which requires `ci_check` or `ci_target`.
  A document write that breaks one is refused with `400 INVALID_CI_CHECK` and the message `check <id> (<attribute> "<value>"): <rule>`, which names the responsible selector, `ci_target` over `ci_check`, or `ci_test` or `ci_config` where its own rule breaks; it judges each check block the write adds and each one whose `ci_check`, `ci_target`, `ci_test`, `ci_config`, `ci_repo`, `run`, `when` or `negative_control` it changes.
  A browser's edit is never refused: settlement removes every CI selector and `ci_repo` from a block whose selector breaks a rule, or `ci_repo` alone where only its repository rule breaks, and posts one `block.invalid`.
  To find a target's CI lane, read the job and unit patterns that `bazel/bazel-select.sh units` extracts from the workflows, and match the target against those patterns with the unit's declared configuration flags.
  Use the `lane:<output>` label for that job when the target needs a slow lane on a pull request, and state the reason in the pull request body.
  This mapping changes neither target selection nor cache reuse.

- `.github/actions/dispatch-results/README.md` describes target reports, selection snapshots and the report POST's missing-route compatibility rule.
  A Verification check can instead name a CI job with `ci_check`; `.github/ci-notes/ci.md` says how both work.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: the `lint` job refuses a path with no class, and a ShellCheck error in a shell file the change adds or edits.
  The `quality-report` check lists each standard linter's new and fixed findings on the change and refuses nothing; the repository variable `QUALITY_REPORT=off` turns it off.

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

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
