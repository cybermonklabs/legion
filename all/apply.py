"""usage: python3 -I apply.py <worktree>: part 2 and then part 3 on a tree that has part 1."""
import os,subprocess,sys
H=os.path.dirname(os.path.abspath(__file__))
for part in ('part2','part3','agent'): subprocess.run([sys.executable,'-I',H+'/'+part+'/apply.py',sys.argv[1]],check=True)
