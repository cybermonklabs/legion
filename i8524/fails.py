import sys,re
L=[re.sub(r'[\x00-\x08\x0e-\x1f]','',l) for l in open(sys.argv[1],errors='replace').read().split('\n')]
starts=[i for i,l in enumerate(L) if l.startswith('FAIL: //')]+[len(L)]
for a,b in zip(starts,starts[1:]):
    seg=L[a:b]; fails=[re.search(r'--- FAIL: (\S+)',l)[1] for l in seg if '--- FAIL: ' in l]; passes=[re.search(r'--- PASS: (\S+)',l)[1] for l in seg if '--- PASS: ' in l]
    why=[l.strip()[:230] for l in seg if re.search(r'cap \d+ s|no tests|Encountered error|panic:|must run|selected|matches|ran none|ran no|filter',l)]
    print('##',re.search(r':(\S+)',seg[0][7:])[1],'| fail',[f for f in fails if '/' not in f],'| pass',[p for p in passes if '/' not in p][:4],'|',why[:3])
