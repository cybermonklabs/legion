cd $TMPDIR/engine-probe; M=$(cat merge.id); e=e5a83fddeb955d49647eec8d449d543f4e2ab4b4; main=f93ce8bcf82d1f9cf26cc48c68de27a303edc8bd
b=$(bash mini.sh commit $M "$(cat msg-b.txt)" $PWD/gb) && c=$(bash mini.sh commit $b "$(cat msg-places.txt)" $PWD/g) && t=$(bash mini.sh commit $c "scratch: the trial's workflow" $PWD/w) && k=$(bash mini.sh commit $c "scratch: all targets with the controls, each signal traced" $PWD/kw2) || exit 1
echo "$M $b $c $t" > fix6.ids; echo "trial $M $b $c $t; kill $k"
p=$(bash mini.sh commit $e "scratch: one large paragraph, by kind" $PWD/onlypatch2 $PWD/sw5) && q=$(bash mini.sh commit $e "scratch: 24 paragraphs in one request" $PWD/onlypatch2 $PWD/sw6) || exit 1
echo "paragraphs $p; batch $q"; echo $q > batch.id
l=$(bash mini.sh commit $main "$(cat msg-lines.txt)" $TMPDIR/lines2-branch) && m=$(bash mini.sh commit $l "scratch: compare main with this change" $TMPDIR/lines-measure) || exit 1
echo "lines $l measure $m" | tee lines3.ids
export GIT_NO_LAZY_FETCH=1; r=refs/heads/infra-8402
for i in $(seq 1 40); do git -C mini.git -c pack.threads=1 -c pack.window=0 push -q -f origin $t:$r/engine-trial-full $k:$r/engine-kill $p:$r/engine-shapes $q:$r/engine-batch $m:$r/lines-measure 2>push.err && { echo "pushed all at try $i"; exit; }; tail -1 push.err | cut -c1-150; sleep 4; done
