# loaded.sh: the target that ran out of its time in a job of 224 tests, alone
bash $TMPDIR/real/part.sh $(cat $TMPDIR/head) $TMPDIR/loaded //packages/envoy/cmd/dispatch:dispatch_twobuild_release_one_a_base_retry_takes_a_waiting_retry_of_release_one_over_test
tr '\r' '\n' < $TMPDIR/loaded.log | grep -a "base migration and first boot" | cut -c1-160
