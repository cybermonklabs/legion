[ -w /proc/$PPID/fd/1 ] && [ -z "${DIRECT:-}" ] && { export DIRECT=1; exec >/proc/$PPID/fd/1 2>&1; }
bash .impl9/step_build.sh
echo "== tests $(date -u +%H:%M:%S)"
cd packages/envoy
go test -tags testhooks -p 3 -timeout 50m -json $(grep -v '^#' ../../.impl9/tests.txt) 2>/work/tmp/tests.err | python3 -I ../../.impl9/stream.py
tail -5 /work/tmp/tests.err
