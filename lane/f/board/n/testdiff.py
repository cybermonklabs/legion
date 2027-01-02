import re,subprocess
W='/legion/scratch/tmp/i10462/c-board'; g=lambda *a: subprocess.run(['git','-C',W,*a],capture_output=True,text=True).stdout
a,b='700908f6c86f','HEAD'
d=g('diff','--name-status','--no-renames',a,b,'--','*_test.go','*.test.ts','*.test.tsx')
def names(rev,f):
    t=g('show',f'{rev}:{f}')
    return set(re.findall(r'^func (Test\w+)\(',t,re.M)) if f.endswith('.go') else set(re.findall(r'\b(?:test|it)(?:\.each\([^)]*\))?\(\s*["`\']([^"`\']+)',t))
A,B={},{}
for l in d.split('\n'):
    if not l: continue
    s,f=l.split('\t')
    if s!='A':
        for n in names(a,f): A[n]=f
    if s!='D':
        for n in names(b,f): B[n]=f
new=sorted(set(B)-set(A)); gone=sorted(set(A)-set(B))
D='/legion/scratch/tmp/i10462/f/board/n/'
open(D+'new5.txt','w').write('\n'.join(f'{n}\t{B[n]}' for n in new)); open(D+'gone5.txt','w').write('\n'.join(f'{n}\t{A[n]}' for n in gone))
print(len(new),'new',len(gone),'gone'); print('\n'.join(f'+ {n}  {B[n].split("/")[-1]}' for n in new))
