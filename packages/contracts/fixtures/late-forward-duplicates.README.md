# late-forward-duplicates.json

The pairs of frames of one message that the Envoy listener's late-forward rows hand one role holder, as the listener sent them, in the order the holder got them.
A role publish whose forward the stream stored past its fence is withdrawn, and the send goes on past the withdrawal to the role's holder.
A later send of the same message meets that forward as a duplicate of a late frame, since the forward carries the withdrawn frame's `issued_at`.
It stores the frame's takeover copy on the role's kept lane, where the copy stands, and the lane's handover can hand the holder that copy as a second frame.
The second frame carries the first frame's `event_id` under a dedupe key of its own.

Each case is named for the listener test and the check that saw the pair.
`delivery-dedupe.test.ts` in `packages/envoy-client` drives each pair through the host's dedupe, `createDeliveryDedupe`, and holds that the host shows the message once: it drops the second frame.

`shownOnceByItsHost` (`packages/envoy/cmd/listener/role_late_forward_helpers_test.go`) holds each pair a row sees to its case here, by what the dedupe reads of each frame: its `source`, its `dedupe_key` with what each run makes new written as `<uuid>`, `<hex>` and `<n>`, whether its `event_id` is the first frame's, and whether it carries `kept_at`.
A row that sees no second frame checks nothing here.

The command that writes the file, from `packages/envoy`:

```sh
go test -count=1 -run '^(TestARetryOfAWithdrawnLateForwardReachesTheRolesHolderOnce|TestAKeyReusedForAnotherRoleMeetsTheFirstRolesWithdrawnFrame|TestASecondLateSendOfOneFrameForwardsPastItsWithdrawal)$' ./cmd/listener/ -update
```

The command names its tests with `-run` because the listener package's one `-update` flag also has `TestRecipientCountsEqualMainsOverOneThousandPublishes` write `packages/envoy/cmd/listener/testdata/recipient-counts-at-main.json`.
A check sees its second frame only where the lane's handover hands it before the check's quiet ends, so run the command again until every case the rows can see is in the file.
