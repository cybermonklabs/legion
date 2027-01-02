cd $TMPDIR/ow/videos-ws
python3 -I $TMPDIR/ow/ed43.py go | cut -c1-200
python3 -I $TMPDIR/ow/cond43.py go
gofmt -l packages/envoy/internal/dispatch/api packages/envoy/internal/dispatch/graphstore packages/envoy/internal/dispatch/model packages/envoy/internal/dispatch/toolspec
LEGION_WORKSPACE=$PWD; export LEGION_WORKSPACE
sed "s#\$LEGION_WORKSPACE#$PWD#g" $TMPDIR/ow/types3.sh > $TMPDIR/ow/types43.sh
bash $TMPDIR/ow/types43.sh 2>&1 | tail -40 | cut -c1-260
for p in contracts envoy-client; do echo "== typecheck $p"; (cd packages/$p && bun run typecheck 2>&1 | tail -8 | cut -c1-240); done
