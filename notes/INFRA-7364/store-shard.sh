# usage: store-shard.sh <clone> <test> <commit>...
C=$1 T=$2; shift 2; L=$(mktemp); G="git -C $C"; P=packages/envoy/internal/dispatch/store
for c in "$@"; do
  $G grep -nE '^(func Test[A-Z0-9_]|//go:build)' $c -- "$P/*_test.go" | grep -vE "$P/[^:]*/" > $L
  python3 -I - $c $L $T <<'PY'
import re,sys
rows=[l.split(':',3) for l in open(sys.argv[2])]; files={}
for _,f,n,t in rows: files.setdefault(f,[]).append(t)
tests=[]; out=[]
for f in sorted(files):
    b=[t for t in files[f] if t.startswith('//go:build')]
    if b and not re.fullmatch(r'//go:build (testhooks|linux|unix|!windows)\s*',b[0]): out.append((f.split('/')[-1],b[0].strip())); continue
    tests+=[re.match(r'func (\w+)',t).group(1) for t in files[f] if t.startswith('func') and 'TestMain(' not in t]
i=tests.index(sys.argv[3])+1
print(sys.argv[1][:10],len(tests),'tests; place',i,'-> shard',(i-1)%30+1,'left out:',out[:5])
PY
done
