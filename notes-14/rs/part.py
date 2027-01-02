import re,sys
t=open(sys.argv[1],errors='replace').read(); t=re.sub(r'\x1b\[[0-9;]*m|\x16|\r','',t)
parts=re.split(r'(?m)^FAIL: (//\S+) .*$',t)
for i in range(1,len(parts),2):
    if parts[i].endswith(':'+sys.argv[2]):
        body=parts[i+1].split('\n')
        pat=sys.argv[3] if len(sys.argv)>3 else None
        if pat:
            for n,l in enumerate(body):
                if re.search(pat,l): print(n,l[:int(sys.argv[4]) if len(sys.argv)>4 else 400])
        else:
            i0=next((n for n,l in enumerate(body) if l.startswith('=====') and n>5),len(body))
            print(len(body),i0); print('\n'.join(l[:300] for l in body[max(0,i0-25):i0+2]))
