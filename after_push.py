import sys,os,subprocess
head,main=sys.argv[1],sys.argv[2]
d=os.environ['TMPDIR']+'/rec'
open(d+'/head24.txt','w').write(head); open(d+'/main18.txt','w').write(main)
subprocess.run(['python3','-I',d+'/fill47.py',d,head],check=True)
