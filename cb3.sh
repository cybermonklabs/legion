F=$(bash $TMPDIR/st/b3files.sh | sort -u)
(cd $TMPDIR/b3; gofmt -l $(echo "$F" | grep '\.go$'))
bash $TMPDIR/st/commit.sh $TMPDIR/b3 $1 $TMPDIR/st/b3msg.txt $2 $F 2>&1 | tail -1 | tee $TMPDIR/st/checks.head
