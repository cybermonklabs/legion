#!/usr/bin/env bash
# usage: queue21.sh; the shipped server's key fill after a restore, on the join of jg/b2, once the vets of queue20.sh are placed
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
W=$(cat $D/jg/b2); C=packages/envoy/cmd/dispatch; cd $D/sf; rm -f sf.* s1
git --git-dir=$G show eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882:packages/envoy/internal/dispatch/store/key_fill.go > base.go.txt
printf '%s\t%s\n' $C/zz_shipped_fill_test.go $D/sf/zz_shipped_fill_test.go $C/testdata/zz_base_key_fill.go.txt $D/sf/base.go.txt $C/testdata/zz_shipped_fill.sh $D/sf/run.sh > edits.tsv
printf 'Scratch: the shipped server ends its key fill after a restore\n' > msg
bash $D/bin/mk.sh $W edits.tsv msg $W > s1; [ -s s1 ] || { echo "no commit"; exit 1; }
cat s1; started vu
cd /legion/workspaces/cybermonklabs/legion/infra-10507; there $(cat $D/sf/s1) scratch/INFRA-10507-shipped-fill
"$LEGION_REMOTE_TEST" --ref $(cat $D/sf/s1) --cpus 12 --mem 24Gi --out $D/sf/sf.log --sh "bash $C/testdata/zz_shipped_fill.sh" > $D/sf/sf.out 2>&1
echo "the run: exit $?"; grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/sf/sf.out | tail -1
grep -aE '^== |ZZ |--- |^(ok|FAIL|panic)|does not end|^builds|change exit|\.go:[0-9]+' $D/sf/sf.log | cut -c1-600 | head -60
