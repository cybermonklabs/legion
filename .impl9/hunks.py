# hunks.py <tree> <file>...: prints the conflict hunks with two lines around
import subprocess,sys,re
T=sys.argv[1]
for p in sys.argv[2:]:
    t=subprocess.run(['git','-C','/legion/scratch/tmp/impl9/clone','show',f'{T}:{p}'],capture_output=True,text=True).stdout.split('\n'); print('#####',p,len(t))
    i=0
    while i<len(t):
        if t[i].startswith('<<<<<<< '):
            j=i
            while not t[j].startswith('>>>>>>> '): j+=1
            for k in range(max(0,i-2),min(len(t),j+3)): print(f'{k+1}:{t[k][:330]}')
            print('--'); i=j
        i+=1
