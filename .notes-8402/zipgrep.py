import zipfile,re,sys
z=zipfile.ZipFile(sys.argv[1]); pat=sys.argv[2]
for n in z.namelist():
    rel=n.split('@',1)[1].split('/',1)[1]
    if '/' in rel or rel.endswith('_test.go') or not rel.endswith(('.go','.cc','.h')): continue
    s=z.read(n).decode(errors='replace').splitlines()
    for i,l in enumerate(s,1):
        if re.search(pat,l,re.I): print(rel,i,l.strip()[:190])
