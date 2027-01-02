#!/bin/bash
# pushes the scratch notes to infra-8402/notes-14
set -e
N=$TMPDIR/notes14; cd $TMPDIR/rs; cp *.sh *.py *.msg body_stored.md stored_comment.md cmdtests HEAD1 M0 looppod $N/notes-14/rs/ 2>/dev/null || true
cp $TMPDIR/c/push.sh $TMPDIR/c/paths.sh $TMPDIR/c/packages/envoy/zz_*.sh $N/notes-14/c/ 2>/dev/null || true
echo 'scratch: notes of the implementer of reading-stored' > $TMPDIR/rs/notes.msgfile
cd $N; WT=$N bash $TMPDIR/rs/commit_wt.sh $(git ls-remote https://github.com/cybermonklabs/legion refs/heads/infra-8402/reading-stored | cut -f1) $TMPDIR/rs/notes.msgfile infra-8402/notes-14 $(find notes-14 -type f) | tail -2
