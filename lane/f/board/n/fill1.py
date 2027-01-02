import re
s=open('/tmp/r.obsb',errors='replace').read()
g={}
for m in re.finditer(r'PROBE (GET|POST) (/api/v2\S*): (\d+) (\S+) (\{.*\})',s): g[m.group(1)]=m
p='body/observations.md'; b=open(p).read()
ind='  '
t='```text\n'+ind+'GET '+g['GET'].group(2)+'\n'+ind+g['GET'].group(3)+' '+g['GET'].group(4)+'\n'+ind+g['GET'].group(5)+'\n\n'+ind+'POST '+g['POST'].group(2)+'\n'+ind+g['POST'].group(3)+' '+g['POST'].group(4)+'\n'+ind+g['POST'].group(5)+'\n'+ind+'```'
assert b.count('@@BODY410@@')==1
b=b.replace('@@BODY410@@',t)
open(p,'w').write(b)
print(t[:3000])
