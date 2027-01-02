set -uo pipefail; cd packages/envoy; git rev-parse HEAD; export GOFLAGS="${GOFLAGS:-} $(./scripts/nats-server-stamp.sh | paste -sd' ')"
W=/work/tmp/joined; cp $W/zz_undelivered_test.go $W/zz_unseen_test.go $W/zz_emptyentry_test.go rolescenarios/
go test -tags natslive,testhooks -count=1 -v -timeout 1200s -run '^TestZZ(APushAndAWake|AMessageThatNobody|AnUndelivered|AHolderThatLost)' ./rolescenarios > /work/tmp/s.out 2>&1; echo "UNSEEN exit $?"; grep -E '^ *--- |^ok |^FAIL|_test.go:|^#' /work/tmp/s.out | grep -v 'testnats:' | cut -c1-330
