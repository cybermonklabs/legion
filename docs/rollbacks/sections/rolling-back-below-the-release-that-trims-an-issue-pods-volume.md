# Rolling back below the release that trims an issue pod's volume

The release that added the cache trimmer added one architect notice kind, `volume-near-full`, and one member of the notice payload, `volume`.
It is daemon API contract 160, the release whose `packages/daemon/internal/api/version.go` carries the entry for `INFRA-2009`.
So the release before it is whichever release of `main` precedes that entry, and the rule below applies to a rollback to it.
A daemon of any release without that entry knows neither, and it decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`), so a `volume-near-full` row still queued when that image is pinned can never be decoded.

**That row does not fail alone, and that is the part worth knowing before the rollback.**
`WaitingNotices` reads every waiting notice row of the project, a row on its retry backoff included (`record/store_outbox_readers.go`), `pacedCatchUps` returns on the first row it cannot decode (`daemon/daemon_state.go`), and its one caller is the daemon's state read.
So one such row fails `GET /legion/v1/state` for the whole project — the state the controller reads, the state `legion state` prints, and the state every architect's `read_state` and every after-merge check depend on — and it fails on every attempt, since the row has no attempt cap and no dead letter.
This is the chain `store/migrations/20261109060737_drop_awaiting_slot_notice.up.sql` records as this repository's own incident; the trimmer is on by default and writes this notice on exactly the pods that are in trouble, so a deployment that has run it is likely to hold such a row.
The same row breaks one more reader of that set: `releaseWaiting` (`daemon/notice_exceptions.go` on the earlier release), which releases the notices a ready architect is owed, returns on the first row it cannot decode as well, so every release for the architects that became ready since the last one logs `release the notices waiting for ready architects` at Error for the whole project, and the notices it would have released wait out their own backoff instead.
Delivery itself is not held, since `earlierNoticeFor` passes over a row it cannot decode, and the delete below ends both effects.

The way back in the header of `20261111090000_volume_trim_notices.up.sql` deletes these notices and their pods' count rows.
Run it with the daemon stopped, in its place among [the ways back of the rollback](../../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), before the earlier image is pinned.

The statement deletes those rows and, in the same statement, every row of `pod_volume_notices` for each pod one of them was of: the counts the daemon's bounds on this notice read (`store/volume_notices.go`), which a daemon of the earlier release never reads or deletes.
A pod the rollback leaves running keeps its trimmer and the identifier that trimmer minted, so without the second half that pod's next report, once the newer release is pinned again, would be counted against a notice that never reached its architect, and the three-notice bound or the hour could hold it back.
`psql` answers `DELETE` with the number of count rows the statement deleted, not the number of notices.
With the counts gone, nothing of these notices need come back except one kind: a notice of a filling volume is reported again by its trimmer at its next sweep that ends above the low mark once the newer release is pinned again, but the notice that a trimmer switched itself off is not, since that trimmer sends nothing more until its roles container restarts.
The trimmer itself needs no statement either — `runtime.kubernetes.volume_trim` is a key an earlier loader refuses by name, so take the block out of `legion.yaml` before pinning that image, and a pod of the earlier release's own worker image runs no trimmer at all.
