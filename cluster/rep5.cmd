cd packages/daemon
go test -tags e2e -vet=off -gcflags=-e -run XXX ./internal/record ./internal/admit ./internal/blockers ./internal/projection ./internal/intake ./internal/dispatch ./internal/testrank ./internal/workflow ./internal/api ./internal/daemon ./cmd/legion > /work/out/types.log 2>&1; echo "types $?"
grep -aE '^(internal|cmd)|^FAIL' /work/out/types.log | cut -c1-210 | head -70
go vet -tags e2e ./... > /work/out/vet.log 2>&1; echo "vet $?"; grep -v '^#\|downloading' /work/out/vet.log | cut -c1-210 | head -30
