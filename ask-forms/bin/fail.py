import os,re,sys
L=open(sys.argv[1],errors='replace').read().split('\n')
idx=[n for n,l in enumerate(L) if re.match(r'(FAIL|TIMEOUT): //',l)]
for want in sys.argv[2:]:
    for i in [n for n in idx if want in L[n]]:
        marks=[n for n in range(i,min(len(L),i+60000)) if L[n].startswith('='*18)]
        e=marks[1] if len(marks)>1 else len(L)
        seg=L[i:e]; print('##',L[i][:110],len(seg)); k=0
        for l in seg:
            if re.search(r'--- FAIL|gave up|SQLSTATE|panic:|took [\d.]+ s; cap|exit status|deadline exceeded',l) or (re.search(r'_test\.go:\d+:',l) and re.search(r'want|did not|never|expected|got |error|failed',l)):
                if re.search('cloned from|goroutine stacks|collateral|Executing test',l): continue
                print('  >',l.strip()[:380]); k+=1
                if k>=18: break
