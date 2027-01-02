import re,sys
lim=int(sys.argv[1])
for p in sys.argv[2:]:
    s=open(p).read().split('\n'); i=0; n=0
    print('=====',p.split('dispatch/api/')[-1])
    while i<len(s):
        if s[i].startswith('<<<<<<< '):
            j=i
            while not s[j].startswith('>>>>>>> '): j+=1
            n+=1; print(f'--- {i+1}-{j+1}'); 
            b=s[i:j+1]
            out=b if len(b)<=lim else b[:lim//2]+[f'   ... {len(b)-lim} lines']+b[-lim//2:]
            print('\n'.join(x[:190] for x in out)); i=j
        i+=1
