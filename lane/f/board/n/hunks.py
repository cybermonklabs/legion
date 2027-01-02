import sys,re
W='/legion/scratch/tmp/i10462/c-board/'
for p in sys.argv[1:]:
    L=open(W+p,errors='replace').read().split('\n')
    print('#####',p)
    i=0;n=0
    while i<len(L):
        if L[i].startswith('<<<<<<< '):
            j=i
            while not L[j].startswith('>>>>>>> '): j+=1
            n+=1
            print('@@ hunk',n,'lines',i+1,'-',j+1, '| before:',L[i-1][:120] if i else '')
            for x in L[i:j+1]: print(x[:330])
            i=j
        i+=1
