import sys,re
p=sys.argv[1]; deps=sys.argv[2:]; s=open(p).read()
i=s.index('    name = "cipherd_test",'); j=s.index('\n)\n',i); b=s[i:j]
d=b.index('    deps = ['); pre,b=b[:d],b[d:]
for x in deps:
    l='        "%s",\n'%x; assert b.count(l)<=1,(x,b.count(l)); b=b.replace(l,'')
n=0
def f(m):
    global n
    items=re.findall(r'"([^"]+)"',m[2])
    if not items: return m[0]
    n+=1; items=items+[x for x in deps if x not in items]
    key=lambda x:(0 if x.startswith(':') else 1 if x.startswith('//') else 2, x.replace(':','!'))
    srt=sorted(items,key=key)
    assert [x for x in srt if x not in deps]==[y for y in re.findall(r'"([^"]+)"',m[2])],'order'
    return m[1]+''.join('            "%s",\n'%x for x in srt)+m[3]
b=re.sub(r'(        "@rules_go//go/platform:\w+": \[\n)(.*?)(        \],\n)',f,b,flags=re.S)
print('lists',n); s=s[:i]+pre+b+s[j:]; open(p,'w').write(s)
