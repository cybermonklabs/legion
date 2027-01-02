# usage: start.sh <name> <commit> <label file> [option]... ; one Bazel job on the cluster, client output in <name>.client
set -u; cd $TMPDIR/impl9; n=$1; c=$2; f=$3; shift 3
"$LEGION_REMOTE_TEST" --ref $c $(sed 's/^/--bazel /' $f) --deadline 7200 --out $TMPDIR/impl9/$n.log "$@" > $n.client 2>&1
echo "$n exit $?"; grep -v '^legion-remote-test' $n.client | tail -5 | cut -c1-300
