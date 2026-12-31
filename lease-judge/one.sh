# one.sh NUMBER FROM [BINARY]: one random order from the second FROM on, short.
O=/legion/scratch/tmp/t9024/plan360/endings/olds; cd $O/part-a794700e13af/packages/envoy/nativeclient; ONE=$1 timeout 30 $O/${3:-part-final16b.test} -test.v -test.run TestNoOrderOfLate 2>&1 | python3 -c "
import re,sys
f=float(sys.argv[1])
for l in sys.stdin:
    l=l.rstrip(); m=re.match(r'\s*([\d.]+) ',l)
    if not m or float(m[1])<f: continue
    l=re.sub(r'\{\"protocol\":1,\"result\":\"(\w+)\"(.*)\}',lambda m:m[1]+(' '+e[1] if (e:=re.search(r'\"holder_epoch\":(\d+)',m[2])) else '')+(' OTHER' if 'fdad' in m[2] else ' MINE' if 'fe01' in m[2] else ' THIRD' if 'bbb0' in m[2] else ' FOURTH' if 'ccc0' in m[2] else ''),l)
    print(l[:120])
" $2
