import json,sys,urllib.request,urllib.parse
obj,out=sys.argv[1:3]
r=urllib.request.Request('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',headers={'Metadata-Flavor':'Google'})
t=json.load(urllib.request.urlopen(r,timeout=20))['access_token']
u='https://storage.googleapis.com/storage/v1/b/theorem-build-io/o/'+urllib.parse.quote(obj,safe='')+'?alt=media'
with urllib.request.urlopen(urllib.request.Request(u,headers={'Authorization':'Bearer '+t}),timeout=40) as a, open(out,'wb') as f:
    while (b:=a.read(65536)): f.write(b)
