set -uo pipefail
T=/work/tmp/uw; mkdir -p $T/bin $T/src $T/run
export GOWORK=off CI=
echo "$D" | base64 -d | gunzip > $T/drive.py
H=$(git rev-parse HEAD); FLOOR=@FLOOR@; NEWEST=@NEWEST@
tree() { mkdir -p $T/src/$1 && git archive $2 packages/contracts packages/envoy $(git ls-tree --name-only $2 dispatch) | tar -x -C $T/src/$1 || exit 70; }
for c in $FLOOR $NEWEST; do git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git $c || git cat-file -e $c || exit 70; done
tree head $H; tree floor $FLOOR; tree newest $NEWEST
build() { (cd $T/src/$1/packages/envoy && go build -buildvcs=false -ldflags "-X main.buildCommit=$2" -o $T/bin/$1 ./cmd/dispatch) && echo "BUILT $1 $2" || { echo "NOT BUILT $1"; exit 71; }; }
build floor $FLOOR; build newest $NEWEST; build head $H
export ADMIN_DSN="$DISPATCH_TEST_DATABASE_URL"; bad=0
one() { python3 -I $T/drive.py $T/bin/$1 $T/bin/head $T/run/$2 "$2" || bad=1; }
one floor @FLOORLABEL@-beside-head
one newest @NEWESTLABEL@-beside-head
echo "ALL RUNS bad=$bad"; exit $bad
