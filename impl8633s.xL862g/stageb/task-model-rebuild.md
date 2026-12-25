# The delivery-promise model's rebuild after a restore

Workspace: /legion/scratch/tmp/ws-model (jj workspace `model`, at the pushed stage-b head the parent names). Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you, including the comment rule, the report form and background pushes without `--allow-new`. Read tests/models/README.md and tests/models/delivery-promise's own README before editing.

The pod has 2 CPUs. Run no exhaustive model check and no replay in the pod. Run a quint typecheck or a single short `quint run` locally under the build lock (/legion/scratch/tmp/impl8633s.xL862g/build.lock). Run every model check, trace generation and replay at a pushed head in a builds Job (remote-go-test.sh, or `"$LEGION_REMOTE_TEST" --help` for a script or Bazel mode), one Job at a time.

## Why

Our pull request owns tests/models/delivery-promise now, by INFRA-7180's architect's ruling. INFRA-8631 is done. The model must state the corrected rebuild that ResolverRest builds in Go, so that modelreplay/deliverypromise (`//packages/envoy/modelreplay/deliverypromise:deliverypromise_test`) and fan-out's replay agree at the head. The rule is spec v98, plus draft v99 when it is stored. Read the newest with `dispatch doc-read --issue INFRA-8633 --artifact spec`. Its R5 restore and rebuild text is the authority. The architect's decisions, Envoy 2026-12-24 17:32Z to 18:10Z:
- **Through**, the rebuild's boundary, is ENVOY_NOTIFICATIONS' last sequence, read at its leader when the recovery is read after a restore, and never below After. It is read only after the landing wait: every value envoy_context_records held at the restore has landed in ENVOY_NOTIFICATIONS, or a notifications restore lost it and it does not land again.
- The owner copies every source up to Through in source order, rebuilt or new. Only then does it store rebuild_complete into each mailbox registered at Through.
- The rebuild's decision (identity, After, Through, the recovery ids it owes, its owed gaps) is stored in the checkpoint before the first marker write. The partition's next owner, after a restart or a takeover, keeps it until the rebuild has passed Through and no stored hold position lies at or below Through.
- A later restore read before the partition passes the boundary replaces the rebuild. The boundary moves to the later read, and the earlier restore never writes its rebuild_complete. Only the newest link of each chain writes rebuild_complete, so at most 3.
- A registration whose record a notifications restore lost and that lands again gets its registration marker at its new pair, before rebuild_complete. One that does not land again gets stream_replaced and no registration marker.
- A held session gets no rebuild_complete before its release. A session released before the boundary is passed gets rebuild_complete when the partition passes it, not at its release. At a release after the boundary, rebuild_complete follows the replayed copies and markers up to the boundary.

## Sites the architect named

In tests/models/delivery-promise (line numbers at e0f6bc98; find the same places at your head):
- the restarted owner's bound (:620) and its registered set (:382);
- the live-restore sites (:728, :757, :779);
- the run expectations (:983, :1036, :1046, :1117);
- the fault patches forced-restart-keeps-pre-stop-position, rebuild-from-newer-checkpoint and rebuild-stores-held-copy;
- the model's README.

Read each site and change what the rules above require. Where a site needs no change, say why. Where the rules need a site the list misses, change it too, and name it.

## Proof

- **Model invariants.** The model's own checks hold, run as tests/models/README.md says.
- **Faults.** Each fault patch still fails its invariant or run, now against the new rule. Rewrite a patch that no longer applies so that it plants the same fault.
- **Replay.** modelreplay/deliverypromise passes at the head: its traces decode and its expectations hold. Fan-out's replay (`//packages/envoy/internal/fanout/replay:replay_test`) runs once ResolverRest's code is on the same head. The parent arranges that, so report whether your traces are ready for it.
- **Controls.** One wrong-model control for each new rule: rebuild_complete before every source up to Through is copied, the boundary not kept across a restart, an earlier restore's rebuild_complete still written, and a held session's rebuild_complete at its release before the boundary. Each must fail.

## Report

Each site and what changed, each command with its outcome and the run or Job that ran it, every path changed, and the pushed wip branch.
