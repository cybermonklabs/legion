import re,sys
log=open(sys.argv[1],encoding='utf-8',errors='replace').read(); new,old={},{}; cur=None
for l in log[log.rindex('== output and time'):].split('\n'):
    if l.startswith('-- '): cur = old if '_temp/main' in l else new
    m=re.match(r'TIME (.+?): 1,000 / 5,000 / 20,000 take (.+) ms',l)
    if m: cur[m[1]]=m[2]
rows=['lines','lines with a blank at the end','links','breaks','escapes','code spans','marks','slanted words','struck words','their signs','stars that close nothing','lines of one quote','quotes','nested items','paragraphs']
name={'marks':'bold words','their signs':'groups of eight different signs'}
t='| One block of | `main` | This change |\n|---|---|---|\n'+'\n'.join(f'| {name.get(r,r)} | {old.get(r,"?")} ms | {new.get(r,"?")} ms |' for r in rows)
print(t)
