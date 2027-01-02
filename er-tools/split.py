"""Builds the clean history: one commit for each block of the plan, from the tree of FINAL over BASE.
usage: split.py <checkout> <base commit> <final commit>   prints each commit"""
import subprocess,sys,os,re,tempfile
co,base,final=sys.argv[1:4]
def git(*a,inp=None,env=None):
    r=subprocess.run(['git','-C',co,*a],input=inp,capture_output=True,env={**os.environ,**(env or {})})
    if r.returncode: sys.exit('git %s: %s'%(a[0],r.stderr.decode()[:400]))
    return r.stdout
R='packages/proof-editor/src/edit-rules/'
def rules(*names): return [R+n+'.ts' for n in names]
D='packages/envoy/internal/dispatch/docs/'
changed=[l.split('\t') for l in git('diff','--name-status','--no-renames',base,final).decode().splitlines()]
QUOTES=rules(*'anchors cells copies crossing delete fits matches quotes removal retype shape spans'.split())+[
 'packages/contracts/src/dispatch-block-ref.ts','packages/contracts/.changes/unreleased/INFRA-8402-item-block-kind-Added-20270102-113500.yaml',
 'packages/envoy/internal/dispatch/pmdoc/testdata/block-pointer-values.json','packages/envoy/internal/dispatch/pmdoc/decision_reading_test.go',
 'packages/proof-editor/src/block-pointers.ts','packages/proof-editor/src/block-schema.ts','packages/proof-editor/src/tests/block-schema.test.ts',
 'packages/proof-editor/docs/copied-files.md','packages/proof-editor/src/typed-content.ts','packages/proof-editor/src/quote-anchor.ts']
WRITTEN=rules(*'broken-blocks fragment go-errors insert move read-back reader-refusals sent-texts'.split())+['packages/proof-editor/src/read-back.ts']
REPLACE=rules('alone','new-text','placing','replace')
MESSAGES_GO=[D+'editcompare/refusal_json_test.go',D+'editcompare/testdata/ruled.json',D+'editcompare/testdata/answers.jsonl']
def block_of(path):
    if path in QUOTES: return 2
    if path in WRITTEN: return 3
    if path in REPLACE: return 4
    if path.startswith('packages/proof-editor/') or path in MESSAGES_GO: return 0
    return 1
ROWS=['delete_column','delete_row']
OPS=[ROWS,ROWS,ROWS+['delete','retype'],ROWS+['delete','retype','insert','move'],None]
INDEX=R+'index.ts'; RULED=D+'editcompare/testdata/ruled.json'; TEST='packages/proof-editor/tests/edit-rules.test.ts'
def show(path): return git('show',f'{final}:{path}').decode()
def index_for(ops):
    s=show(INDEX)
    if ops is None: return s
    names=dict(re.findall(r'^  (\w+): (\w+),$',s[s.index('const RULES'):s.index('};')],re.M))
    for op,name in names.items():
        if op in ops: continue
        s=re.sub(r'^  %s: %s,\n'%(op,name),'',s,flags=re.M)
        s=re.sub(r'\b%s\b, |, \b%s\b'%(name,name),'',s) if re.search(r'import \{[^}]*,[^}]*\b%s\b|import \{[^}]*\b%s\b[^}]*,'%(name,name),s) else re.sub(r'^import \{ %s \} from .*\n'%name,'',s,flags=re.M)
    return s
def main():
    messages=open(os.path.join(os.path.dirname(os.path.abspath(__file__)),'messages.txt')).read().split('\n=====\n')
    parent=base
    for at,ops in enumerate(OPS):
        with tempfile.NamedTemporaryFile(dir='/legion/scratch/tmp',prefix='er-index-') as f: index=f.name
        env={'GIT_INDEX_FILE':index}
        git('read-tree',parent,env=env)
        lines=[]
        for status,path in changed:
            if block_of(path)!=at: continue
            if status=='D': lines.append(f'0 {"0"*40}\t{path}'); continue
            mode,_,sha=git('ls-tree',final,path).decode().split('\t')[0].split()
            lines.append(f'{mode} {sha}\t{path}')
        for path,text in ((INDEX,index_for(ops)),(RULED,show(RULED) if ops is None else '["'+'", "'.join(sorted(ops,key=['delete_row','delete_column','delete','retype','insert','move'].index))+'"]\n')):
            sha=git('hash-object','-w','--stdin',inp=text.encode()).decode().strip()
            lines.append(f'100644 {sha}\t{path}')
        if at<4:
            s=show(TEST); i=s.index('type Block = ReturnType<typeof paragraph>;')
            s=s[:i].rstrip('\n')+'\n'
            s=re.sub(r'^import (?:type )?\{[^}]*\} from "\.\./src/edit-rules/(?:index|messages)\.js";\n','',s,flags=re.M)
            if 'expect(' not in s: s=s.replace('import { beforeAll, describe, expect, test }','import { beforeAll, describe, test }')
            sha=git('hash-object','-w','--stdin',inp=s.encode()).decode().strip(); lines.append(f'100644 {sha}\t{TEST}')
        else:
            lines.append('100644 %s\t%s'%(git('rev-parse',f'{final}:{TEST}').decode().strip(),TEST))
        git('update-index','--index-info',inp=('\n'.join(lines)+'\n').encode(),env=env)
        tree=git('write-tree',env=env).decode().strip(); os.unlink(index)
        parent=git('commit-tree',tree,'-p',parent,inp=messages[at].encode()).decode().strip()
        print(parent,messages[at].split('\n')[0],flush=True)
    left=git('diff','--name-only',parent,final).decode().split()
    print('left over:',left)
if __name__=='__main__':
    if len(sys.argv)>4:
        for ops in OPS[:4]: print(index_for(ops)[:1500]); print('--------')
    else: main()
