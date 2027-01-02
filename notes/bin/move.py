"""usage: move.py <git dir> <tree> <out dir>; moves busyBesideDrops to the untagged file"""
import re,subprocess,sys,os
G,C,W=sys.argv[1:]; S='packages/envoy/internal/dispatch/store/'; os.makedirs(W,exist_ok=True)
run=lambda *a: subprocess.run(['git','--git-dir='+G,*a],check=True,capture_output=True).stdout.decode()
a,b=S+'migration_lock_forms_generator_test.go',S+'migration_lock_forms_test.go'; ta,tb=run('show',f'{C}:{a}'),run('show',f'{C}:{b}')
f=re.search(r'func \(l lockTrace\) busyBesideDrops\(.*?\n}\n\n',ta,re.S).group(0); ta=ta.replace(f,'')
at=re.search(r'func \(l lockTrace\) several\(.*?\n}\n\n',tb,re.S); tb=tb[:at.end()]+f+tb[at.end():]
open(W+'/a.go','w').write(ta); open(W+'/b.go','w').write(tb); open(W+'/edits.tsv','w').write(f'{a}\t{W}/a.go\n{b}\t{W}/b.go\n')
