# cluster.sh <commit> <out dir>: c-facts and c-done, each with its control, and a web build, on the build cluster. Exit 0 of a run: the check passed and its control failed.
H=${1:?commit} O=${2:?out dir}; D=$(cd "$(dirname "$0")" && pwd); mkdir -p "$O"
run() { "$LEGION_REMOTE_TEST" --ref "$H" --sh "$(cat "$D/cluster-$1.cmd")" "${@:2}" --cpus 8 --mem 16Gi --out "$O/$1.log" > "$O/$1.out" 2>&1; echo "== $1: runner exit $?"; sed 's/\x1b\[[0-9;]*m//g' "$O/$1.log" | grep -E '^## |^--- |✓|✘|[0-9] (passed|failed)|Expected|Received|^[0-9a-f]{40}$' | cut -c1-230; }
run facts & run done --browser & run web --artifacts /work/webdist & wait; grep -h 'artifacts: stored' "$O/web.log"
