# rand.sh V PLAYS [FIRST]: random orders on one old version, kinds and situations
D=/legion/scratch/tmp/t9024/plan360/endings; cd $D/olds/$1/packages/envoy/nativeclient; FIRST=${3:-0} PLAYS=$2 $D/olds/$1.test -test.timeout 20m -test.run TestNoOrderOfLate > $D/olds/rand-$1.txt 2>&1
python3 $D/late/show.py $D/olds/rand-$1.txt 0 0 | cut -c1-200; [ -n "$SEEN" ] && python3 - $1 <<'P'
import re,collections,sys
c=collections.Counter()
for n,w in re.findall(r'^SEEN (\d+) (.*)$',open('/legion/scratch/tmp/t9024/plan360/endings/olds/rand-%s.txt'%sys.argv[1]).read(),re.M): c[w]+=int(n)
for w,n in c.most_common(): print(n,w)
P
true
