import subprocess,sys
from collections import Counter
R=('116232992d4a7fbf35fbba6da31041265d601f1f','3b431b2ebaef27743b818f97a2c88713ce91c1c8'); F=('d61a40279a','HEAD')
def adds(a,b,p):
    o=subprocess.run(['git','diff','-U0',a,b,'--',p],capture_output=True,text=True).stdout.splitlines()
    return [l for l in o if l[:1] in '+-' and l[:3] not in ('+++','---')]
for p in sys.argv[1:]:
    q=p if '/' in p else 'packages/daemon/internal/daemon/'+p+'_test.go'
    cx,cy=Counter(adds(*R,q)),Counter(adds(*F,q))
    print('##',p)
    for l in adds(*R,q):
        if (cx-cy)[l]: print('  R',l[:220])
    for l in adds(*F,q):
        if (cy-cx)[l]: print('  F',l[:220])
