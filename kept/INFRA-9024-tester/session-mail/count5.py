import sys,glob,collections
import xml.etree.ElementTree as ET
root,names=sys.argv[1],[l.strip() for l in open(sys.argv[2]) if l.strip()]
st=collections.defaultdict(collections.Counter); where=collections.defaultdict(set); subs=collections.defaultdict(set)
for f in glob.glob(root+'/**/test.xml',recursive=True):
    for c in ET.parse(f).getroot().iter('testcase'):
        n=c.get('name'); top=n.split('/')[0]
        r='fail' if c.find('failure') is not None or c.find('error') is not None else 'skip' if c.find('skipped') is not None else 'pass'
        if n==top: st[top][r]+=1; where[top].add(f.split('/')[-2])
        else: subs[top].add((n,r))
bad=0
for n in names:
    s=subs[n]; notpass=[x for x in s if x[1]!='pass']
    ok=st[n]['pass']>0 and not st[n]['fail'] and not st[n]['skip'] and not notpass
    bad+=not ok
    print('ok ' if ok else 'BAD',n,dict(st[n]),'parts',len(s),notpass[:3],sorted(where[n])[:2])
print('named',len(names),'bad',bad,'other tests',sorted(set(st)-set(names)))
