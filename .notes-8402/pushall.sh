cd $TMPDIR/engine-probe; . /dev/null
t=$(sed 's/.*measure //' lines3.ids); bash mini.sh push $t infra-8402/lines-measure
M=$(cat merge.id)
b=$(bash mini.sh commit $M "$(cat msg-b.txt)" $PWD/gb); c=$(bash mini.sh commit $b "$(cat msg-places.txt)" $PWD/g); t=$(bash mini.sh commit $c "scratch: the trial's workflow" $PWD/w)
echo "$M $b $c $t" > fix6.ids; echo "trial: $M $b $c $t"; bash mini.sh push $t infra-8402/engine-trial-full
k=$(bash mini.sh commit $c "scratch: all targets with the controls, each signal traced" $PWD/kw2); echo "kill $k"; bash mini.sh push $k infra-8402/engine-kill
e=e5a83fddeb955d49647eec8d449d543f4e2ab4b4; p=$(bash mini.sh commit $e "scratch: one large paragraph, by kind" $PWD/onlypatch2 $PWD/sw5); echo "paragraphs $p"; bash mini.sh push $p infra-8402/engine-shapes
