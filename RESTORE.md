# Scratch of INFRA-7179's planner (not for merge)

Scripts, notes and plan texts that the filling of the CI record, its readings and the serve need. No logs, no checkouts, no copies of production's data.

The scripts hold absolute paths, so put everything back at the old place:

```bash
B=/legion/scratch/tmp/plan7179.2aKQ; mkdir -p $B /legion/scratch/tmp/planreview31.98j1i1he $B/ai/bin
git clone -q --filter=blob:none --no-checkout https://github.com/theorem-labs/agent-infra $B/ai/agent-infra
git -C $B/ai/agent-infra fetch -q origin legion/INFRA-7179.scratch-planner
git -C $B/ai/agent-infra archive FETCH_HEAD out | tar -x -C $B
git -C $B/ai/agent-infra archive FETCH_HEAD planreview | tar -x --strip-components=1 -C /legion/scratch/tmp/planreview31.98j1i1he
```

**Clones and programs that `kernel/gate.sh` and the rehearsal want:**

```bash
git -C $B/ai/agent-infra sparse-checkout set envoy-cluster legion/projects shared
git -C $B/ai/agent-infra worktree add --detach $B/ai/agent-infra-main origin/main      # the gate's source, GATE_SRC
git -C $B/ai/agent-infra checkout -q bccb7b4cceb55ab9e92f5fc652efb3d10cf0ac97           # what the rehearsal took last
git clone -q --bare --filter=blob:none https://github.com/cybermonklabs/legion $B/ai/legion-commits.git
cd $B/ai/agent-infra-main/envoy-cluster && for p in hub-jetstream-state ci-copies-gate; do GOWORK=off go build -o $B/ai/bin/$p.main ./$p; done
```

**The count of old and new records** (`out/v187/count`): done, results in `result-mix.txt` and `result-broad.txt`. To run it again, make worktrees of legion at `9405a008`, `b19cafb0` and the new release beside it (`w-<sha>`), put the programs of `src/` into `packages/envoy/cmd/`, and build them into `bin/`.

Start Python with `python3 -I`. The kernel's helpers: `O='/legion/scratch/tmp/plan7179.2aKQ/out/'; exec(open(O+'kernel/helpers.py').read())`.

**First thing in a new pod (2 January):** restore, build the two gate programs, and run `kernel/gate.sh <folder>` once as a trial. The real gate is due when the release 103.0.0 of Dispatch (with `a6bf8d45ada`) runs on every server, between 08:00Z and 10:00Z. Read the planner's notes first (dispatch://INFRA-7179/artifact/planner-next-version-notes-md): they hold the list for INFRA's pause. Then read whether the event store was ever more than five minutes behind since 04:18Z: `series.sh` with `envoy_consumer_oldest_unacked_age_seconds` for both readers.
