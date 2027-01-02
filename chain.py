import os,re,subprocess,sys,collections,tempfile
W=os.environ['LEGION_WORKSPACE']; name,base,tip,chain=sys.argv[1:5]
WORD=re.compile(r'[A-Za-z_][A-Za-z0-9_]{6,}'); PATHS=re.compile(r'/api/v[12]/[A-Za-z0-9_{}/.-]{4,}')
def stream(*a):
    p=subprocess.Popen(['git','-C',W,*a],stdout=subprocess.PIPE)
    for raw in p.stdout: yield raw.decode('utf8','replace').rstrip('\n')
    p.wait(); assert p.returncode in (0,1),(a[0],p.returncode)
minus,plus=set(),set()
for l in stream('diff','-U0','--no-renames',base,tip):
    if l.startswith(('--- ','+++ ')): continue
    if l[:1]=='-': minus|=set(WORD.findall(l))|set(PATHS.findall(l))
    elif l[:1]=='+': plus|=set(WORD.findall(l))|set(PATHS.findall(l))
cand=sorted(minus-plus)
def present(rev,names):
    if not names: return set()
    with tempfile.NamedTemporaryFile('w',dir=os.environ['TMPDIR'],delete=False) as f: f.write('\n'.join(names)+'\n')
    want=set(names); got=set()
    for l in stream('grep','--threads=1','-I','-h','-o','-w','-F','-f',f.name,rev,'--','.',':!*/migrations/*',':!*CHANGELOG.md',':!*/.changes/*'):
        if l in want: got.add(l)
    os.unlink(f.name); return got
gone=sorted(set(cand)-present(tip,cand))
print('%s: %d candidate names, %d gone from its own tree'%(name,len(cand),len(gone)))
open('save/gone-%s.txt'%name,'w').write('\n'.join(gone)+'\n')
left=present(chain,gone)
print('  still in the chain: %d'%len(left))
for n in sorted(left):
    for l in list(stream('grep','--threads=1','-I','-n','-w','-F','-e',n,chain,'--','.',':!*/migrations/*',':!*CHANGELOG.md',':!*/.changes/*'))[:4]: print('   ',n,'|',l.split(':',1)[1][:220])
