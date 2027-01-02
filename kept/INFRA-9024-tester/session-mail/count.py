import sys,os,glob,json,collections
import xml.etree.ElementTree as ET
root=sys.argv[1]
st=collections.defaultdict(list); n=collections.Counter(); targets=set()
for f in glob.glob(root+'/**/test.xml',recursive=True):
    t=os.path.relpath(f,root).split('nativeclient/',1)[-1].replace('/test.xml','')
    targets.add(t.split('/')[0])
    for c in ET.parse(f).getroot().iter('testcase'):
        r='fail' if c.find('failure') is not None or c.find('error') is not None else 'skip' if c.find('skipped') is not None else 'pass'
        st[c.get('name')].append([t,r]); n[r]+=1
json.dump(st,open(sys.argv[2],'w'))
print(len(targets),'targets',dict(n))
for k,v in st.items():
    for t,r in v:
        if r!='pass': print(r,t,k)
import re
named=sorted(set(re.findall(r'Test[A-Za-z]+_?[A-Za-z0-9_]*',open(sys.argv[3]).read())))
for k in named: print(st.get(k,'MISSING'),k)
