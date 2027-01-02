# amend3.sh: the three platform entries of cipherd_test into row 3's own commit, and the commit as login-start-3p
W=/legion/scratch/tmp/impl; L=$W/login-answer; g() { git -C $W/w-lossj "$@"; }; p=packages/envoy/cmd/cipherd/BUILD.bazel; d=$(mktemp -d); r=refs/keep/login-start-3n
g show $r:$p > $d/b; python3 $L/gz.py $d/b //packages/envoy/internal/cipher/sessionpath //packages/envoy/testpool || exit 1; gr=$(g show $r:$p | grep -c signinlog); echo "signinlog $gr"
GIT_INDEX_FILE=$d/ix g read-tree $r; printf '100644 %s\t%s\n' "$(g hash-object -w --path=$p $d/b)" $p | GIT_INDEX_FILE=$d/ix g update-index --index-info; t=$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$(g log -1 --format=%B $r | g commit-tree "$t" -p "$(g rev-parse refs/keep/login-start-2n)"); g update-ref refs/keep/login-start-3p "$c"; echo "login-start-3p $c"; g diff --stat $r "$c" | cat; rm -f $d/b $d/ix; rmdir $d
