import os,sys,re
T=os.environ['TMPDIR']; s=open(T+'/answers.md').read()
r={'@C@':'`d5e227711b`','@G@':'`339a5177f8`','@S@':'`5e645c737c`','@W@':'`b934759236`',
'@CTRLC@':'Off the pod, two scratch databases were there when the signal came and none after it (run `20270102T091532Z-e56f2c68c27f-aa24`). Since that run, only texts that the command prints changed.'}
for a in sys.argv[1:]:
    k,v=a.split('=',1); r['@'+k+'@']=v
for k,v in r.items(): s=s.replace(k,v)
open(T+'/answers.out.md','w').write(s); print('open:',sorted(set(re.findall(r'@[A-Z]+@',s))))
