import subprocess,re,os,sys
W=os.environ['LEGION_WORKSPACE']; T='chain-tree/'
E=dict(os.environ,GIT_CONFIG_COUNT='2',GIT_CONFIG_KEY_0='core.packedGitLimit',GIT_CONFIG_VALUE_0='64m',GIT_CONFIG_KEY_1='core.deltaBaseCacheLimit',GIT_CONFIG_VALUE_1='16m')
p=subprocess.Popen(['git','-C',W,'show','6bb2e825fbb:bazel/test-case-exceptions.tsv'],stdout=subprocess.PIPE,env=E,text=True)
import collections
by=collections.defaultdict(set); seen=collections.Counter()
for l in p.stdout:
    c=l.rstrip('\n').split('\t')
    if len(c)<3 or not c[0].startswith('//packages/envoy'): continue
    seen[(c[0],c[2])]+=1
    m=re.match(r'(Test\w+|Fuzz\w+|Example\w*)',c[2].strip('"[ '))
    if m: by[c[0][2:].split(':')[0]].add(m[1])
print('packages',len(by),'double rows',[k for k,v in seen.items() if v>1][:5])
n=0
for pkg,names in sorted(by.items()):
    have=set(); d=T+pkg
    if not os.path.isdir(d): print('NO DIRECTORY',pkg,len(names)); continue
    for f in os.listdir(d):
        if f.endswith('_test.go') or f.endswith('.go'):
            have|=set(re.findall(r'^func (Test\w+|Fuzz\w+|Example\w*)\(',open(d+'/'+f,errors='replace').read(),re.M))
    for x in sorted(names-have): print('GONE',pkg,x); n+=1
print('gone',n)
