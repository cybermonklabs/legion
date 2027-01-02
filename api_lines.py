import json,re,sys
cmp=json.load(open(sys.argv[1])); out=[]
for f in cmp['files']:
    for l in (f.get('patch') or '').split('\n'):
        if l[:1] in '+-' and l[:1]:
            t=re.sub(r'[ \t]+',' ',l[1:])
            if t not in ('',' '): out.append(f"{f['filename']}\t{l[0]}\t{t}")
    if not f.get('patch'): print('no patch:',f['status'],f['filename'],f['additions'],f['deletions'])
out.sort(key=lambda s:s.encode()); open(sys.argv[2],'w').write('\n'.join(out)+'\n'); print(len(out),'lines')
