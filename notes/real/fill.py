import os,sys
T=os.environ['TMPDIR']; H=open(T+'/head').read().strip()
s=open(T+'/pr-body.md').read()
r={'@MAIN@':'`f8b7841f7116`','@CUTRUN@':'20270102T094810Z-5e645c737cb4-6c91','@OWNRUN@':'20270102T103222Z-7b9197f78171-dde4','@HEAD@':'`'+H+'`',
'@CHAIN@':'Chain: based on `legion/INFRA-10147.next-cut` (#21983), starting commit `77da914969b86e07455346ef46d4f9982261bbdb`.\n\n'}
for a in sys.argv[1:]:
    k,v=a.split('=',1); r['@'+k+'@']=v
for k,v in r.items(): s=s.replace(k,v)
open(T+'/body.out.md','w').write(s)
import re; print('open:',sorted(set(re.findall(r'@[A-Z]+@',s))))
