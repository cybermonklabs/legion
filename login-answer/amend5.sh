cd /legion/scratch/tmp/impl; g() { git -C w-lossj "$@"; }; o=$(g rev-parse refs/keep/login-part5-main); P=$(g rev-parse "$o^"); F=packages/envoy/cmd/cipherd/connection_cut_test.go; d=$(mktemp -d)
sed 's/login := &loginDatabase{Database: &logindb.Database{}}/login := \&natslogin.Database{Database: \&logindb.Database{}}/' login-answer/j5/cct.go > $d/f; diff login-answer/j5/cct.go $d/f; gofmt -l $d/f
GIT_INDEX_FILE=$d/ix g read-tree $o; printf '100644 %s\t%s\n' "$(g hash-object -w $d/f)" $F | GIT_INDEX_FILE=$d/ix g update-index --index-info
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
c=$(g log -1 --format=%B $o | g commit-tree "$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok)" -p $P); g update-ref refs/keep/login-part5-main $c; rm -f $d/f $d/ix; rmdir $d
g push -q -f origin "$c:refs/heads/legion/INFRA-9351.wip-part5-main" 2>&1 | grep -v ^remote; echo "push ${PIPESTATUS[0]} $c on $P"; echo $c > login-answer/part5-head
