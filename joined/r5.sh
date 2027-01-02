set -uo pipefail; cd packages/envoy; git rev-parse HEAD; export GOFLAGS="${GOFLAGS:-} $(./scripts/nats-server-stamp.sh | paste -sd' ')"
W=/work/tmp/joined; cp $W/zz_undelivered_test.go $W/zz_unseen_test.go $W/zz_emptyentry_test.go rolescenarios/
python3 $W/plant.py ${R5:-private hiddenreceipt mentions unseenrecord publicnamed faults}
