# usage: funcs.py <commit>; the newest definition of each function of a name that the eight old queues or refs_forms_owed stand in
import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; P='packages/envoy/internal/dispatch/store/migrations/'; c=sys.argv[1]
env={'PATH':'/usr/bin:/bin','GIT_CONFIG_COUNT':'1','GIT_CONFIG_KEY_0':'core.deltaBaseCacheLimit','GIT_CONFIG_VALUE_0':'8m'}
q_=r'\b(block_grammar_owed|refs_(?:decisions_forms|decisions_forms_seed|grammar|one_source|one_source_seed|result_forms|store_forms|forms)_owed|refs_one_source_seed_cursor)\b'
names=subprocess.run(['git','--git-dir='+G,'grep','-lE','block_grammar_owed|refs_[a-z_]*_owed',c,'--',P],capture_output=True,text=True,env=env).stdout.split()
names=[n.split(':',1)[1] for n in names if n.endswith('.up.sql')]
base='20261231211518_baseline.up.sql'
names=sorted((n for n in names if n.split('/')[-1]>=base or '/20261230200' in n),key=lambda n:(n.split('/')[-1]!=base,n)); print('-- files:',*[n.split('/')[-1] for n in names])
pat=re.compile(r'create\s+(?:or\s+replace\s+)?function\s+(?:public\.)?"?([a-z_0-9]+)"?\s*\(([^)]*)\)(.*?)\bas\s+(\$[a-z_]*\$)(.*?)\4(.*?);',re.S|re.I)
new={}
for n in names:
    s=subprocess.run(['git','--git-dir='+G,'show',c+':'+n],capture_output=True,text=True,env=env).stdout
    for part in re.split(r'(?im)^(?=create (?:or replace )?function )',s)[1:]:
        m=re.match(r'create (?:or replace )?function (?:public\.)?"?([a-z_0-9]+)',part,re.I); d=re.search(r'as\s+(\$[a-z_]*\$)',part,re.I)
        if not d: continue
        e=part.find(d[1],d.end()); e=part.find(';',e)+1; new[m[1]]=(n.split('/')[-1],part[:e])
    for m in re.finditer(r'drop function (?:if exists )?(?:public\.)?([a-z_0-9]+)\(',s): new.pop(m[1],None)
q=r'\b(block_grammar_owed|refs_(?:decisions_forms|decisions_forms_seed|grammar|one_source|one_source_seed|result_forms|store_forms|forms)_owed|refs_one_source_seed_cursor)\b'
for k,(f,b) in sorted(new.items()):
    hit=sorted(set(re.findall(q,b)))
    if hit: print('-- ##',k,'|',f,'|',' '.join(hit)); print(b); print()
