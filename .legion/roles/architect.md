## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Daemon, Envoy, Dispatch, plugin or script change | `skill://brainstorming` for the spec, then `skill://writing-plans` for the plan |
| Role prompt, skill or task agent file change (`packages/pi-legion/agents/` for task agents) | Use `skill://brainstorming`. Name `skill://writing-skills` on each task that writes the text. |

- **Architecture sources:** Before designing, read the affected `.dispatch/architecture/<id>.md` notes named or linked in the root and affected components' `ARCHITECTURE.md` files.
  Give the spec, those notes, `STRATEGY.md` and the root and affected components' `ARCHITECTURE.md` files to the spec's fresh reader.
  List these sources in the planner's assignment as inputs for the planner's review of the finished plan.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.

  - If the design changes any of these, require the same pull request to update the package's `ARCHITECTURE.md`.
    Put the requirement in the spec.

  - If the design changes a component's code layout or dependencies, require a `.dispatch/architecture/<id>.md` update in the spec.
    The same pull request updates the affected front matter fields (`paths`, `parent`, `depends_on`).
    The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.

  - If the design changes the repository's design principles, require an update to the root `ARCHITECTURE.md` in the spec.

- **Daemon API change** (`packages/daemon/internal/api`): Name the required contract entry by ID in the spec (`CONTRIBUTING.md`).
  Give it a task in the plan.

- **CI evidence:** When CI proves a check, set `ci_check` to the pull request check's name, not its run ID.
  Exclude `ci-ok`.
  When the CI check has `when="before_merge"`, also exclude test jobs and test legs (for example, `test-arm64 (3)`).

  - On a pull request, `ci` runs the vets of the changed Go modules, the small, non-manual tests of each changed Bazel package, and the tests of other packages that `.github/scripts/ci-required.py` selects.
    It runs no other test that the change reaches, so a green run does not show that those pass, whatever their size.
    No pull request label changes these filters.

  - Find a test result by Bazel label in the run's `bazel-bep` artifact, or in `bazel-bep-<part>` for a package part, not by leg.

  - For a `before_merge` check whose proof is a named test that `ci` runs on the pull request (a small, non-manual test of a package the change touches, or a test that `.github/scripts/ci-required.py` selects for it), set `ci_check="bazel://<package>:<target>#<TestCase>"` and `negative_control`, and write no `run`.
    Dispatch takes the check's result at each head from that head's own `ci` run (`docs/site/src/content/docs/dispatch/merge-bot.md`).
    If the test is medium, first put it in a small part: a `test_membership/<group>/<TestName>` file in `packages/envoy/internal/dispatch/api/tests/<pkg>`, or a small `go_test_part`.
    Write `run` only for a check that no test in `ci` can prove: a browser drive on a real server, a comparison of two builds, a stack, a reading or a live read.
    For such a check, set `run` to its command at the pull request head, use the configuration from `CONTRIBUTING.md`, and specify execution in the issue pod.
    If the pod cannot run the test, specify `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with its full pushed commit ID and Bazel label.

- **Live proof:** Use a `scripts/e2e/` script that exercises the launch, pod or daemon behavior.
  See its requirements in `scripts/e2e/docs/`.

- **Public repository:** Use placeholders for private deployment infrastructure in specs and plans.

- **On the train route, an approved pull request can land before your acceptance.**
  The train route applies while `main` requires `ci` and not `merge-bot`.
  There the merge train can land an approved pull request with no hold as soon as its required `ci` passes at its head.
  If your issue's change deletes or rewrites production data, or must land after another change, hold its pull request before any approval, or at once if it is already approved: send the holder of the Envoy role `_.infra-7964-train` the line `hold #<number> until <condition>`, and record the line, exactly and in backticks, and the train's answer in the issue's comments.
  The train answers a hold with one line, `hold #<number> recorded`.
  Send the hold again only if no answer comes within 10 minutes.
  End the hold with `READY #<number> <full head>` once the condition is met at the current head and the issue's comments give no other reason to wait.
  The train takes a `READY` for that head alone: after each later push, the merger or you send a new one for the new head.
  The issue's architect, merger or implementer may send the hold or the `READY`, and the train follows the latest line from the issue: the merger's `READY` also ends a hold that you sent.
  Nobody holds another owner's pull request, and nobody holds a family of pull requests by branch prefix without the word of each owner.

- **A merge of `main` into an approved pull request.**
  This repository dismisses no review on push, and the merge train accepts an approval of an earlier head.
  Read `reviewDecision` at the new head.
  If GitHub requires a fresh approval, or the earlier approval does not cover all of the pull request's own changes, use the ordinary review procedure at that head and include the resolution in that review.
  Otherwise, ask for no new approval.
  A clean merge needs no separate review.
  On the train route and the merge bot's route, wait for no review of a join by hand.
  If it changes program code in a way that its author is not sure of, give the reviewer its head for a comment-only review beside the landing (`COMMENT`, never `REQUEST_CHANGES`), so that nothing of that review holds the head, and have what it finds repaired, after the landing if it landed first.

- **Base merge across a structural move:** Use `legion-carry` (see the README in `tools/moves/`).
