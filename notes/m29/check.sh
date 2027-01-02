unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; cd /legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; N=$(cat fin12); M=$(cat main29); F=$(cat fin11); L=$(cat lkc4)
export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x@x GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x@x
echo "ours, changed by the merge:"; git --git-dir=$G diff --name-only $F $N -- $P/migrations | grep 2027010114200
echo "migrations over main:"; git --git-dir=$G diff --name-status $M $N -- $P/migrations | cat
for o in "$L $N" "$N $L"; do set -- $o; t=$(git --git-dir=$G merge-tree --write-tree $M $1) || echo "first conflicts"; c=$(git --git-dir=$G commit-tree "$t" -p $M -m first); git --git-dir=$G merge-tree --write-tree $c $2 | head -3; done; git --git-dir=$G rev-parse $N^{tree}
