# diff.sh OLD NEW: which orders are judged otherwise in the table NEW than in OLD, and how many are wrong per version
python3 - $1 $2 <<'P'
import re,sys
D='/legion/scratch/tmp/t9024/plan360/endings/olds/'
r=lambda f:{l[:62].strip():[c=='-' for c in l[62:].split()] for l in open(D+f) if re.match(r'[A-Z]\d',l)}
a,b=r(sys.argv[1]),r(sys.argv[2]); V=['856d466f','#15040','4bb1f62b','55e728e1','19397a65']
for k in b:
    if k in a and a[k]!=b[k]: print('changed:',k,'| wrong now:',[V[i] for i in range(5) if a[k][i] and not b[k][i]],'| right now:',[V[i] for i in range(5) if b[k][i] and not a[k][i]])
    if k not in a: print('new:',k,'| wrong:',[V[i] for i in range(5) if not b[k][i]])
print({V[i]:sum(not x[i] for x in b.values()) for i in range(5)},'of',len(b))
P
