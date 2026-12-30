# lib/two-tree-seed.go.txt

The source of the program that seeds the late-completion fixture in the store of an older release.
`two_tree_build` (in [the build helper](two-tree-completion.md)) materializes three templates into its archived tree under `packages/daemon/cmd/two-tree-seed/`: this base template as `main.go`, the native adapter selected for the release commit as `native.go`, and the engine form selected for its contract as `engine.go`.
The selected tree's Go metadata determines the import prefix.
Only parsed import literals change, before the materialized source is hashed; canonical templates, other strings and comments remain unchanged.
It builds them with that release's own Go module, so the fixture uses the release's own store, record, workflow and pause APIs, never H's migrations or claim-row reader.
Every template uses a `.txt` suffix so that H's own module build does not compile them.
`two_tree_build` reads the release commit's daemon API contract number with `scripts/daemon-contract.sh` before it prepares the seed, and a commit with no such number fails the run there.
A release commit the helper lists by name takes its own adapter (`two-tree-seed-native-<n>.go.txt`).
Any other commit takes adapter 324 below contract 358 and adapter 358 from that contract on.

The engine form (`two-tree-seed-engine-<n>.go.txt`) builds the release's `workflow.Engine` and gives the context that the seed's transaction opens with; the contract number alone selects it.
Below contract 371, form 279 calls the three-argument `workflow.New` and opens the transaction on the plain context.
From contract 371, `workflow.New` takes a fourth argument, the `CoreDoor` that it calls at once, so form 371 passes `workflowtest.Core`.
That core takes the fact lock as the seed's fact settles, and the lock requires a connection counted in the facts class, so form 371 opens the transaction with `pg.InClass(ctx, pg.ClassFacts)`.
From contract 386 the seed binds the pool to its project and opens the transaction under the exclusive workflow lock.
The engine records the start with the release's normal launch accounting and has no live reads before a process exists.
The first real daemon launch supplies its role profile.

The program reads one private JSON input file that the driver writes and removes:
the database, the project, the issue and its title, head, rank, pull request number and last Dispatch sequence,
and the unrelated issue with its sequence.
It writes the issue in implementing with its open, mergeable, clean pull request,
the unrelated issue in implementing, the issue's admission slot and its workflow-owned tree lifecycle.
The native adapter writes each issue and the release's own default plan, and uses its run-start API where one exists.
Below contract 358 it writes each issue through the store's `PutIssue`.
From contract 358 the store has no `PutIssue`, so adapter 358 writes each issue through `recordtest.SeedAt`, which stands it at its phase through the plan rows and runs that the release reads where an issue stands from; at implementing that seed writes the release's default plan.
Releases below contract 312 keep their native retro-before-merge ordering; newer releases keep their retro beside the merge.
The release's `workflow.Engine.StartArchitect` queues the root architect's ordinary admission start,
then `StartPromotedWorker` queues the implementer's existing work in the same transaction.
The architect stays on real OMP in both host modes; only the implementer, tester, reviewer and merger use the selected backend.
The architect calls the real plugin's `sign_off`, which starts the selected backend's merger through the normal workflow.
The seed writes no claim and no boot token: the daemon launches each pane and mints its credentials.
Before the first daemon starts, the seed creates the real initial project pause through its release's `Store.Pause` and `pause.StopRow`.
The selected daemon loads that pause, probes its own plugins and resumes through its own operator HTTP route after the declared launch plugins are selected.

In `build.json`, each `seedSources` entry records its canonical template path, materialized file path and the materialized file's SHA-256.
The build also records the hash of the three materialized files concatenated as `seed-source`, and the built binary's hash as `seed-binary`.
A release whose module cannot build the program fails the run with `release-owned-seed-prerequisite`, naming the ref, and the compiler output is above that line.
The row stays unproven; the driver has no H-schema fallback.
