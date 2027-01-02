"""usage: join.py <git dir> <merge tree with markers> <out dir> <last version before mine>; writes the joined files and edits.tsv (path, file or '-' for a removal)"""
import re,subprocess,sys,os
G,T,W,LAST=sys.argv[1:]
S='packages/envoy/internal/dispatch/store/'
os.makedirs(W,exist_ok=True)
def show(p): return subprocess.run(['git','--git-dir='+G,'show',f'{T}:{p}'],check=True,capture_output=True).stdout.decode()
out={}
def get(p): return out[p] if p in out else show(p)
def put(p,t):
    assert '<<<<<<<' not in t and '>>>>>>>' not in t,p
    out[p]=t
def sides(t,pick):
    def f(m): return pick(m.group(1),m.group(2))
    return re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',f,t,flags=re.S)
def rep(t,a,b,n=1):
    assert t.count(a)==n,(t.count(a),a[:90]); return t.replace(a,b)
new={'20270101133001':'20270101142001','20270101133002':'20270101142002','20270101133003':'20270101142003','20270101133004':'20270101142004','20270101133006':'20270101142006'}
def renumber(t):
    for a,b in new.items(): t=t.replace(a+'_',b+'_')
    return t

def lockforms(mine,theirs):
    lines=theirs.splitlines(); m=mine.splitlines()
    assert len(lines)==2 and len(m)==3 and 'md5(p.polqual' in lines[0] and m[1].endswith('tgisinternal),') and 'confrelid' in m[2]
    return '\n'.join([lines[0],m[1],m[2]])+'\n'
p=S+'migration_lock_forms_test.go'; put(p,sides(get(p),lockforms))
p=S+'row_security_generated_functions_test.go'; put(p,sides(get(p),lambda a,b:b+a))
p=S+'row_security_insert_pass.go'; put(p,rep(sides(get(p),lambda a,b:b),'\t"maps"\n',''))
def oneplan(a,b):
    if 'var onePlanFunctions' in a:
        return ('var onePlanFunctions = withoutDroppedTables(slices.Concat(firstOnePlanFunctions, []string{"check_ins_row_security_stamp()", "check_result_supersessions_row_security_stamp()",\n'
                '\t"comments_direct_row_security_stamp()"}))\n')+b.split('\n',2)[2]
    return b+'\tmaps.Copy(classes, droppedTables)\n'
p=S+'row_security_one_plan.go'; t=sides(get(p),oneplan)
put(p,rep(t,'		table, stamp := strings.CutSuffix(function, "_row_security_stamp()")\n','		table, stamp := tableOfStamp(function)\n'))
p=S+'testdata/lock_form_migrations.txt'
t=renumber(sides(get(p),lambda a,b:a+b)); put(p,'\n'.join(sorted(t.rstrip('\n').split('\n')))+'\n')

p=S+'row_security_direct_posts_migrations.go'; t=get(p)
t=rep(t,'''	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeDirectPosts(RowSecurityClasses))))
}
''','''	classes := contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeDirectPosts(RowSecurityClasses))))
	maps.Copy(classes, droppedTables)
	return classes
}

func contentWithDirectPosts() RowSecurityList {
	classes := contentNewestRegistry()
	maps.Copy(classes, droppedTables)
	return classes
}
''')
t=rep(t,'''// standingContentTables leaves out the tables that an earlier file drops.
func standingContentTables() []string {
	return slices.DeleteFunc(contentSQLTables(), func(name string) bool {
		_, dropped := droppedTables[name]
		return dropped
	})
}

''','')
t=rep(t,'standingContentTables()','contentMigrationTables()',2)
t=rep(t,'contentBeforeDirectPosts(), contentNewestRegistry()','contentBeforeDirectPosts(), contentWithDirectPosts()',2)
put(p,t)

names=subprocess.run(['git','--git-dir='+G,'grep','-lE','|'.join(k+'_' for k in new),T,'--','packages','docs'],check=True,capture_output=True).stdout.decode().split()
for n in names:
    p=n.split(':',1)[1]
    if '/migrations/' in p: continue
    put(p,renumber(get(p)))
p=S+'drop_repo_projects_migration_test.go'; put(p,rep(get(p),'const repoProjectsDropVersion = 20270101133004','const repoProjectsDropVersion = 20270101142004'))
p=S+'row_security_triggers_test.go'; put(p,rep(get(p),'const lastWithTheEditQueue = 20270101125500','const lastWithTheEditQueue = '+LAST))

gone=[]
for n in subprocess.run(['git','--git-dir='+G,'ls-tree','--name-only',T,S+'migrations/'],check=True,capture_output=True).stdout.decode().split():
    b=n.rsplit('/',1)[1]
    if b[:14] in new:
        gone.append(n); put(S+'migrations/'+renumber(b),renumber(show(n)))
assert len(gone)==5,gone

def function(t):
    m=re.search(r'create or replace function public\.artifacts_row_security_propagate\(\).*?\n\$\$;\n',t,re.S); return m.group(0)
newest=function(show(S+'migrations/20270101140020_direct_post_stamps.up.sql'))
newest=rep(newest,", 'doc_conditional_edit_queue'",'')
blocks=re.findall(r"if \((?:(?!\nif \().)*?'doc_conditional_edit_queue' = any\(started\)\) then\n.*?\nend if;\nend if;\n",newest,re.S)
assert len(blocks)==2 and all(b.count('update public.')==1 for b in blocks),[len(b) for b in blocks]
for b in blocks: newest=rep(newest,b,'')
assert 'doc_conditional_edit_queue' not in newest
p=S+'migrations/20270101142001_key_fill_leaves_two_tables.up.sql'; t=out[p]; put(p,t.replace(function(t),newest)); assert newest in out[p]

with open(W+'/edits.tsv','w') as f:
    for i,(p,t) in enumerate(sorted(out.items())):
        q=f'{W}/f{i:02d}'+os.path.splitext(p)[1]; open(q,'w').write(t); f.write(f'{p}\t{q}\n')
    for p in gone: f.write(f'{p}\t-\n')
print(len(out),'files,',len(gone),'removed')
