import sys
J='/legion/scratch/tmp/i10462/f/board/n/j20302/'
import os
for pat in sys.argv[1:]:
    for f in sorted(os.listdir(J)):
        if not f.endswith('.merged') or pat not in f: continue
        print('#####',f.replace('__','/')[:-7]); on=False
        L=open(J+f,errors='replace').read().split('\n')
        for i,l in enumerate(L):
            if l.startswith('<<<<<<< '): on=True; print(f'--- {i+1}', *L[max(0,i-2):i], sep='\n')
            if on: print(l[:230])
            if l.startswith('>>>>>>> '): on=False
