#!/usr/bin/env bash
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364 S=/legion/scratch/tmp/bc
. $S/ident.sh
N=6059c2243ee15e556ffb98b1935fa4638b328745 T=fba6ece78018983b762b0e2de3a20027591673d7 C2=$(cat $S/C2)
python3 -I - <<'PY'
import re
d='/legion/scratch/tmp/bc/cf/'
p=d+'ARCHITECTURE.md'; s=open(p).read()
m=re.search(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',s,re.S)
mine=m[2].splitlines(True); assert len(mine)==4 and mine[2].startswith('  A step of many owners')
s=s[:m.start()]+''.join(mine[:3])+m[1]+mine[3]+s[m.end():]; open(p,'w').write(s)
p=d+'background_test.go'; s=open(p).read()
s=re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n','\t"math"\n\t"slices"\n\t"strconv"\n',s,count=1,flags=re.S); open(p,'w').write(s)
for f in ('ARCHITECTURE.md','background_test.go'): assert '<<<<<<<' not in open(d+f).read() and '>>>>>>>' not in open(d+f).read()
PY
gofmt -l $S/cf/background_test.go
export GIT_INDEX_FILE=$S/index.m
git -C $R read-tree $T
for p in packages/envoy/ARCHITECTURE.md packages/envoy/internal/dispatch/store/background_test.go; do
	printf '100644 %s\t%s\n' "$(git -C $R hash-object -w $S/cf/$(basename $p))" $p | git -C $R update-index --index-info
done
{ printf 'Merge the newest heads of the two changes this one rests on (INFRA-7364)\n\n'; sed -n '/^Legion-Role/,$p' $S/msg.txt; } > $S/msg-merge.txt
H=$(git -C $R commit-tree $(git -C $R write-tree) -p $C2 -p $N -F $S/msg-merge.txt)
echo "$N $H" > $S/NH; echo "N $N"; echo "H $H"
