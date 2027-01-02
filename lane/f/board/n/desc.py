import subprocess,difflib,re
W='/legion/scratch/tmp/i10462/c-board'; p='packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues.json'
g=lambda c,q=p: subprocess.run(['git','-C',W,'show',f'{c}:{q}'],capture_output=True,text=True).stdout
b,o,t=[g(c) for c in('ec0103ec5a13','2bcc23af363f','98545a4b977c')]
for n,x in(('ours',o),('theirs',t)):
    a=re.split(r'(?<=[ ,;])',b); c=re.split(r'(?<=[ ,;])',x)
    for op in difflib.SequenceMatcher(None,a,c,autojunk=False).get_opcodes():
        if op[0]!='equal': print(n,op[0],repr(''.join(a[max(0,op[1]-8):op[2]+8]))[:700],'->',repr(''.join(c[op[3]:op[4]]))[:500])
