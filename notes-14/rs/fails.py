import re,sys
t=open(sys.argv[1],errors='replace').read(); t=re.sub(r'\x1b\[[0-9;]*m|\x16|\r','',t)
parts=re.split(r'(?m)^FAIL: (//\S+) .*$',t)
for i in range(1,len(parts),2):
    body=parts[i+1]
    f=re.findall(r'(?m)^\s*--- FAIL: (\S+) \(([\d.]+)s\)',body)
    to=re.findall(r'(?m)^panic: (.*)$',body)
    coll=body.count('this give-up is collateral'); give=len(re.findall(r'(?m)^testwait: .*gave up',body))
    print(parts[i].split(':')[-1],'| fails',len(f),'| gave up',give,'collateral',coll,'|',(to[:1] or [''])[0][:140])
    for n,s in f[:5]: print('     ',n[:150],s)
