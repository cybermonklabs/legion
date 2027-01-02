import sys
out=[]
for line in sys.stdin:
    if line.startswith(('<<<<<<< ','>>>>>>> ')) or line=='=======\n': continue
    out.append(line)
sys.stdout.write(''.join(out))
