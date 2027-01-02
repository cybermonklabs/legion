# the folders of each group of the tool's runs, and the pieces
E=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd) W=${MOVER_WORKTREE:-$TMPDIR/c/call-mover} A=packages/envoy/internal/dispatch/api
declare -A F; while read -r n rest; do F[$n]=$rest; done < $E/cut.txt
export GIT_NO_LAZY_FETCH=1
