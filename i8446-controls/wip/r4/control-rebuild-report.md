# Round-4 control rebuild: builder ready, final run waits on the parent's params

The builder `/legion/scratch/tmp/i8446/r4/rebuild-controls.py` (sha256 `a7c93ccbcb3182ecbeb86b0a97fac75a0789676a0f46ce9f28081aaffc564122`) does three things:

- rebuilds every round-3 arm on its round-4 tree;
- adds 4 new plant arms: W6's non-live plant (a base and a head arm), `claim-closeclient-keeper-stuck` and `plant274`;
- writes a new tree with fresh `manifest.tsv` and `inputs.tsv` hashes.

No final run was made, because the final head and the six tagged base commits do not exist yet. The latest dry run read the main workspace's working copy at about 15:46Z, with every file Main listed as moved (about 15:36–15:37Z). It built 51 arms (4 of them new), blocked 6 on pending params, and found no problems. This is source and patch evidence only. Nothing was compiled or run, so no arm has a behavioural result.

Everything I wrote is under `/legion/scratch/tmp/i8446/r4/`: the builder, this report, and the new directory `ctlrebuild/`. No repository file, no `r4ctl` file, no commit, tag, Job or Dispatch write.

## What changed since the first report (Main's second request)

1. **Two new plant arms.** Both are planted bases on the head, want exit 1, and have no unplanted head arm, as asked.

   | id | overlay (rebuilt from the head) | test | env | guard | timeout | recorded text |
   |---|---|---|---|---|---|---|
   | `claim-closeclient-keeper-stuck` | `claim-plants/claim-closeclient-keeper-stuck.patch` (sha256 `d0e98364…`) applied to the head's `internal/bus/keeper.go` (+2 −2: both `return`s after a stop become `select {}`) and `publish_physical_payload_test.go` (+1: the `t.Error("FORCED …")` line) | `TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote`, `internal/bus` | `GOFLAGS=-parallel=2`, as the other bus arms | `no-guard` | `3m` | `gave up waiting for the NATS client to close and its stream keeper to end within 10s, once the test had failed` |
   | `plant274` | `controls/plant274/known_jetstream.go` carried onto the head's `internal/session/known_jetstream.go` (+3 −1: the planted return) and `plant_export.go` added byte-identical (`5667f62d…`) as `internal/bus/plant_export.go` | `TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet`, `cmd/listener` | `ENVOY_TEST_GO_OVERLAY=@overlay` | `no-guard` | `3m` (the give-up comes at 2m30s, as in `plant274/plant.log`) | `gave up waiting for the listener test-machine to log "envoy-listener /v1 open"` |

   - **Hashes.** Both rows' file hashes are in `inputs.tsv`. Each plant's sha256 is in the log and in `transforms.tsv`.
   - **keeper source facts.** The builder checks these at the head, so a later rewording of the text stops the build:
     - `keeper_test.go` holds `const what = "the NATS client to close and its stream keeper to end"`.
     - `keeper_test.go` holds `t.Errorf("gave up waiting for %s within %s, once the test had failed", what, testwait.CleanupShare)`.
     - testwait holds `CleanupShare = Margin / 3`, `Margin = margin` and `margin = 30 * time.Second`.
   - **plant274 source facts:**
     - `startup_test.go` holds `listener.WaitForOutput(t, "envoy-listener /v1 open")`.
     - `cmdtest.go` holds `fmt.Sprintf("%s to log %q", p.name, line)`.
     - `internal/bus` declares `clientOwning`, `(*Client).jetStreamWait` and `JetStreamOn`.
     - `internal/bus` does not yet hold `PlantedOwningJetStreamWait`.
   - **plant274's source is 3bd920b6.** `known_jetstream.go` is unchanged from 3bd920b6 to the head, and the plant's copy differs from it only in the planted return. The old overlay keys under `i8446-ws-step4` are not used: the runner writes each overlay JSON from the run tree.
   - **Guard: both arms are `no-guard`.** plant274 prints no FORCED line. The keeper plant prints `FORCED claim-closeclient-keeper-stuck: the test fails before…`, and forced-run.sh's guard counts only a line that ends with `FORCED <id>` (forced-run.sh:71). With the guard on, the arm would read exit 2.
   - **Arm name.** The planted arm is named `base`, as unit-wrong-subscription's planted base is.

2. **Runner change needed (outside my scope).** Neither `r4jobs/dev-command.sh` nor `job.sh` substitutes anything in the env column today. I used the word `ENVOY_TEST_GO_OVERLAY=@overlay`. The runner must replace `@overlay` with the arm's own overlay JSON (`$json`) before the call. For example, after `read -r -a envs <<<"$env"` in `control()`, add `envs=("${envs[@]//@overlay/$json}")`.
   - The `env -u ENVOY_TEST_GO_OVERLAY` that comes before the call stays, so no other arm inherits the variable (v24's planted-run clause).
   - Without the change, the child build gets the literal path `@overlay` and fails. That run ends as a build failure (invalid) or exit 2, never as a catch.

3. **W6 non-live text.** The recorded text is now `on the other session's relay subject`, as Main asked. My earlier `want no responders` would no longer be printed, because the test now checks the server's subscription list right after the barrier and before the request. The builder checks that the head's test holds that text.

4. **The moved working copy still builds cleanly.** Every round-3 hook still applied, and every check passed.
   - The only drift: unit-wrong-subscription's relocated trailing context is now the reworded barrier comment ("…before its next pong, so the reads below cannot overtake…").
   - The joinWorker failed-test text now ends "once the test had failed". It still starts `gave up waiting for <what> within`, so every zz never-mode substring and budget-observer-never's text still match (checked by the builder).
   - c413-routes-api and c413-routes-keep take the restated `api_test.go` and `role_keep_test.go` with only their FORCED line. Their dropped-function check still finds nothing.
   - The bus both/ copies take the restated `publish_physical_payload_test.go` and `window_size_check_test.go`.
   - `send_route_acceptance_test.go` and the live Row 2 comment are in no overlay.

## Final invocation (parent, once params exist)

```sh
cp /legion/scratch/tmp/i8446/r4/ctlrebuild/params.example.txt /legion/scratch/tmp/i8446/r4/ctlrebuild/params.txt   # fill each <...>
python3 /legion/scratch/tmp/i8446/r4/rebuild-controls.py \
  --repo /legion/workspaces/cybermonklabs/legion/infra-8446 \
  --head <final head, 40 hex> \
  --merge-base c2d5629723e750109bab17842fb8af5263079aa8 \
  --params /legion/scratch/tmp/i8446/r4/ctlrebuild/params.txt \
  --out /legion/scratch/tmp/i8446/r4/ctlrebuild/i8446-controls
# add --remote to also check that origin's legion/INFRA-8446 and each tag hold the same commits
```

- Exit 0 writes the tree to `--out`. Exit 1 leaves it at `<out>.staging` with each `PROBLEM:` line in `<out>.build.log`.
- A final run refuses a `pending` param and any blocked arm.
- `--out` must be a new directory. The builder refuses a path inside `r4ctl/`, inside `--old` or inside the repository, and it refuses to replace a directory it did not write.
- One run takes about 25 s. It uses one `git cat-file --batch` process plus one `git` or `patch` process at a time.

## Params still pending (keys and form as r3s7/params.txt)

`ctlrebuild/params.example.txt` holds the template with the tag names the builder expects. `<F12>` is the first 12 hex digits of the final head:

| key | commit the parent makes | tag the builder requires | check the builder runs on it |
|---|---|---|---|
| `final_head` | the final head | – | must equal `--head` |
| `merge_base` | `c2d5629723e750109bab17842fb8af5263079aa8` | – | must equal `--merge-base`; must be an ancestor of the head |
| `join_old` | `74a34f89692e2a9581320efed9597b15ef2b4957` | – | must be an ancestor of the head |
| `c413_api_base`, `c413_keep_base` | merge base plus one change to `cmd/listener/api.go` | `C-413-routes-{api,keep}-base-c2d5629723e7` | parent is the merge base; only api.go changes; the diff removes 2 `refuseTooLargeToPublish(` calls and adds none |
| `b1755_base` / `b1755_head_base` | merge base / final head, `session_relay.go` only | `1755-restart-mark-base-c2d5629723e7` / `1755-restart-mark-head-base-<F12>` | the diff moves exactly two `unlock()` lines |
| `c217_late_base` | merge base plus the two test files | `C-217-late-base-c2d5629723e7-<F12>` | `rig_helpers_test.go` equals the head's; `session_relay_reply_session_test.go` differs from it |
| `c5701_request_base` | final head minus W1's request size verdict | `C-5701-request-base-<F12>` | parent is the head; only async.go changes; its async.go must equal the head's with exactly the request's `sizeErr := w.checkPayload(msg)` line and its `if sizeErr != nil { return nil, sizeErr }` block removed. The `w.expired()` check between them stays. Any other base is refused, and the test is not touched. |

## How each copy is made

The round-3 tree is snapshotted and bound by hash in `ctlrebuild/old/`:

- From `r4ctl/i8446-controls` at H=3bd920b6: `manifest.tsv` `0a6273e3…`, `inputs.tsv` `1dde17ee…`, `carried.tsv` `643c46fe…`, `forced-run.sh` `84e1ce39…` and `files/`.
- `inputs-carried.tsv` `ccb6bcd5…`: the tester's input rows for the 9 carried base arms. Their copies came from `r3s7/i8446-controls.work/`, and `sha256sum -c` confirmed each one.

The builder pins these hashes. Before it builds anything, it re-checks each round-3 copy and each round-3 tree file against its recorded sha256 (53 arms, 91 copies).

| kind | rule | arms |
|---|---|---|
| hooks carried | The delta between the round-3 copy and its own tree's file is applied to the new tree's file with GNU `patch -p1 -F0 -N`, `--dry-run` first. Offsets are allowed; fuzz is refused. Each hunk's old side must occur exactly once in the new file. The new copy must add and remove exactly the round-3 lines, as a multiset. | 584 base and head; unit-wrong-subscription, P584-queue, P584-upgrade and P584-upgrade-refused planted-head bases; all 9 cleanup/budget heads; 5200-notfound and 5200-reforge base and head; 274 base and head; 1755-restart-mark head (`session_relay.go`) |
| tree file unchanged | The new tree's file is byte-equal to the old one, so the round-3 copy is kept as it is. | all 9 cleanup/budget bases at join_old; 1755 head's `recipients_lost_lane_test.go` |
| added file | The round-3 bytes are kept and the file is checked absent from the new tree. | each `zz_socket_cleanup_control_test.go`; 1755's `i8446_forced_1755_test.go`; C-132's `watcher_stop_test.go`, checked absent at both the merge base and the head |
| both/ | One copy that both arms run: the head's file plus that arm's `t.Log("FORCED <id>")` line, or the head's file as it is where the round-3 copy had no FORCED line (C-413-routes-keep's `api_test.go`). The builder classifies each round-3 copy against 3bd920b6's file and refuses any other kind. | c413-routes-api, c413-routes-keep, c5734-forward, c5701-rawwrite, c5701-window, c5701-request, 132 |
| plant (the `PLANTS` table) | A patch is split into one part per file, using each hunk header's line counts. Each part is applied to the head's file under the same patch rules, and the copy must differ from the head's file by exactly the patch's lines. A plant copy is carried against its file at 3bd920b6, as a round-3 copy is. Each plant's source facts are checked at the head. | `w6-nonlive-unflushed-sub` (base and head), `claim-closeclient-keeper-stuck`, `plant274` |
| no overlay | Empty overlay. | unit-wrong-subscription head, P584-* heads, c217-late head, w6-nonlive head |

W7 joins: in `relay_socket_test.go` and `relay_socket_fixture_test.go`, each head line `joinWorker(t, <what>, <done>)` replaces the old `testwait.Receive(t, <what>, <done>)` line wherever that old line appears in a delta's context. The hooks therefore land right after the release and close lines and right before `joinWorker`. The builder checks that every `socketCleanupJoin(...)` line in a head copy is directly followed by a `joinWorker(` line.

For each cleanup or budget head arm, it also checks the zz file's `gave up waiting for <what>` substring and budget-observer-never's recorded text. Each `<what>` must be a `joinWorker(t, "<what>", ...)` call at the head, and `joinWorker`'s failed-test text must start with `gave up waiting for %s within`.

## Transformations, conflicts and rulings

Two round-3 hunks did not apply with plain 3-line context. Neither hook was dropped. Each now goes through an explicit table entry in the builder, and the parent should accept or reject both:

1. **RELOCATE, unit-wrong-subscription base, `relay_socket_test.go`.**
   - Cause: W6 replaced the flush that followed the subscription-count check with the unsub/ping/pong barrier.
   - Rule: the hunk keeps its unique leading context (the `NumSubscriptions` check) and takes the head's next three lines as trailing context.
   - Result: the round-3 plant (its own Subscribe plus `FlushWithContext`, +10 lines) sits right after the count check and before the barrier, where W6's own plant sits too. The next check is now the server list, whose failure holds the recorded text.
   - Without this rule, the arm is blocked.
2. **CONTEXT=1, 1755-restart-mark `session_relay.go`.**
   - Cause: main rewrote `apply`'s doc comment.
   - Rule: the delta uses 1 context line, which is what the round-3 patch itself anchored on.
   - Result: both hunks apply (offsets 69 and 100), and each old side is unique in the file.

Recorded texts:

- No round-3 recorded text changed, and no zz file changed. Main's notes say both joinWorker failed-test wordings ("in the cleanup of a failed test", now "once the test had failed") keep every old `gave up waiting for <what>` substring. That replaces the brief's ask to switch the zz checks to new words.
- New texts: W6 non-live `on the other session's relay subject`; keeper and plant274 as in the table above.

Per W4/W6, a pod run of a `cmd/listener` plant without `-race` counts as no catch, and the counted run is `-race` in a builds Job. The manifest has no race column, so the runner decides. If `mutations.tsv` also lists W6's non-live plant, keeper-stuck or plant274, the parent should keep one listing of each.

Live wrongsub: the builder does not touch `controls/step2/patches/control-wrongsub-plant.patch`. Its unflushed replacement `plants/w6-live-unflushed-sub.patch` is for the hosted live controls, which are not in this manifest.

Dropped functions: none. Against the merge base `c2d56297`, the both/ copies use no name the base lacks, and the base's replaced files declare nothing that its other files need. The c413 check ran on the merge base while c413_*_base is pending; c5701-request's ran on the head. The final run repeats the check on the real bases.

`transforms.tsv` holds one row per copy: old tree, old tree-file sha256, old copy sha256, new tree, new tree-file sha256, new copy sha256, sha256 of the delta actually applied, added and removed line counts, and notes. `ctlrebuild/review-dryrun.diff` holds every copy's diff against its tree file. Line counts:

- 584 base and head: +11 each.
- unit-wrong-subscription base: +10. P584-queue base: +3 −1. P584-upgrade base: +1. P584-upgrade-refused base: +1 −1.
- cleanup heads: +4 and +1 −1. Cleanup bases: +2 and +1 −1. budget-observer-never: head +5, base +3.
- 5200-notfound: +13 per arm. 5200-reforge: +30 per arm. 274: +5 −1 per arm.
- 1755 head: +6 and +1.
- W6 base: +6. keeper-stuck: +2 −2 and +1. plant274: +3 −1, plus one added file.
- Each both/ copy: +1, its FORCED line. C-413-routes-keep's `api_test.go`: 0.

## Output tree (dry run: `ctlrebuild/dryrun-worktree/`, marked DRY-RUN)

- `manifest.tsv` and `inputs.tsv` use round 3's columns.
- `carried.tsv` holds only the header.
- `files/<id>/<arm|both>/…`, plus the unchanged `forced-run.sh` and `final-head.txt`.
- `transforms.tsv`, `dropped.tsv` and `blocked.tsv`.
- `rebuild-controls.txt` records the mode, the builder's sha256, the invocation, the head, the round-3 table hashes and the params.
- `OUTPUT.sha256` covers every file. This run's digest is `a8073e6d…`, and `sha256sum -c OUTPUT.sha256` passed.
- Head arms' tree and ref read `WORKTREE` in a worktree dry run, so no Job can fetch them.

The parent adds `job.sh`, `gvisor-skips.txt` and the row-132 caller lists; I copied only `forced-run.sh`. Before writing, the builder re-checks:

- every copy's and tree file's sha256, or the file's absence;
- that each both/ id runs one copy at both arms;
- that every `files/` entry is in inputs;
- that every round-3 arm is built or listed in `blocked.tsv`.

Blocked (pending params only): c217-late base; c413-routes-api base and c413-routes-keep base (their both/ copies are built); c5701-request base (its both/ copy is built); 1755-restart-mark base and head-base.

## Commands run and their result lines

- Dry run on the main working copy at about 15:46Z:
  ```
  rebuild-controls.py --repo …/infra-8446 --head 2d61dfcf… --merge-base c2d56297… --params ctlrebuild/params.dryrun.txt --out ctlrebuild/dryrun-worktree --dry-run --head-worktree …/infra-8446
  ```
  Exit 0. `arms 51 built (4 of them new), 6 blocked, 53 in round 3; overlay inputs 86; dropped functions 0; OUTPUT.sha256 sha256 a8073e6d…`
- Before I fixed `split_patch`, that run stopped with a problem on the keeper plant ("can't find file to patch"): the first split appended the second file's header to the first file's part. The current split reads each hunk by its header's line counts, and both files now apply.
- Wrong input, the merge head `2d61dfcf` as a commit: exit 1, 15 problems. Among them:
  - the W6 plant does not apply (no barrier at that head);
  - the keeper facts are absent (that head's `keeper_test.go` has neither the `what` constant nor the "once the test had failed" text);
  - `declares no joinWorker … W7 is not in this head`, plus one problem per cleanup/budget head.
- Wrong input, merge base `74a34f89`: exit 1, 12 problems.
  - 584 and 274 base hunks do not apply.
  - Reached helpers lack names (`watchHandleFor`, `newListenerDeliveryHarnessAt`, `.outcome`).
  - Unreached tests are dropped with their names (`bustest.Fixture`, `setupSessionsTestAt`, `checkEnvelopePayload`).
  - Drops that would leave an import unused are refused.
- Each of these refused at once with exit 1: final mode with pending params; `--out` inside `r4ctl`; `--head-worktree` without `--dry-run`.
- I exercised `without_size_verdict` on the integrated async.go. It removes only the four sizeErr lines, and it returns None on 3bd920b6's async.go.

## Not done, and what I am not sure of

- No compile, vet, test, gofmt, forced-run or Job was run, so no arm has an observed outcome. The pilot owes every arm's run, cleanup/budget bases included.
- `--remote` and a final-mode build were not exercised, because the tags and params do not exist yet.
- plant274's arm needs the runner's `@overlay` substitution described above, which is not my file.
- The base-name check reads Go text and does not type-check it. It cannot see a changed signature, or a new method whose name the base already uses elsewhere. The base arm's compile in the pilot is the final word.
- The dry-run head was the working copy at about 15:46Z. The final run must use the committed final head.
- The parent should accept or reject the RELOCATE and CONTEXT rules and the `no-guard` choice for both new claim arms.
- Scratch left for reading:
  - `ctlrebuild/dryrun-worktree.work/`: each applied delta and its patch output;
  - each dry run's `*.stdout` and `*.build.log`;
  - `params.dryrun.txt` and `params.wrongbase.txt`.

  The failed runs' staging trees were deleted. No process is left running.
