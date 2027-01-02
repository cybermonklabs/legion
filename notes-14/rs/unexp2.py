import re,sys
decl=re.compile(r'^(func (\([^)]*\) )?([A-Za-z_]\w*)|(type|var|const) ([A-Za-z_]\w*))')
f=None;L=open(sys.argv[1]).read().split('\n')
i=0
while i<len(L):
    l=L[i]
    if l.startswith('+++ '): f=l[6:]
    if l[:1] in '+ ' and l[1:3]=='//':
        j=i;added=ctx=rem=0
        while j<len(L) and (L[j][1:3]=='//' ):
            added+=L[j][0]=='+';ctx+=L[j][0]==' ';rem+=L[j][0]=='-';j+=1
        k=j
        while k<len(L) and L[k][:1]=='-': k+=1
        m=decl.match(L[k][1:]) if k<len(L) else None
        prev=any(x.startswith('-//') for x in L[max(0,i-12):i])
        if added and not(m and (m.group(3) or m.group(5))[0].isupper()):
            print(f"{f}: +{added} ={ctx} -{rem} prevremoved={prev} | {L[i][:90]} | => {L[k][:80] if k<len(L) else ''}")
        i=j
    i+=1
