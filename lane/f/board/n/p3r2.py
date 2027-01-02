import re
H=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S)
def solve(p,a,b):
    s=open(p).read(); m=H.search(s); assert m[1].count(a)==1,(p,m[1].count(a)); s=s[:m.start()]+m[1].replace(a,b)+s[m.end():]; assert not H.search(s); open(p,'w').write(s)
solve('packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues.json',' the Legion board,','')
solve('packages/envoy/.changes/unreleased/pr2731-Added-20261104-004519.yaml'," `GET /api/v1/projects/{key}/legion/board` serves that project's Legion board from what the sampler recorded.",'')
