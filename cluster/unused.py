import re,subprocess,sys,os
root='/legion/scratch/tmp/pcw/dsrc'
fs=subprocess.run("git -C %s diff --name-only 1312523ae3 -- '*.go'; git -C %s ls-files -o --exclude-standard -- '*.go'"%(root,root),shell=True,capture_output=True,text=True).stdout.split()
for f in sorted(set(fs)):
    p=root+'/'+f
    if not os.path.exists(p): continue
    t=open(p).read()
    m=re.search(r'^import \((.*?)^\)',t,re.S|re.M)
    block=m.group(1) if m else '\n'.join(re.findall(r'^import (.*)$',t,re.M))
    body=t[m.end():] if m else t
    body=re.sub(r'//[^\n]*','',body)
    for l in block.splitlines():
        l=l.strip()
        mm=re.match(r'(?:(\S+) )?"([^"]+)"',l)
        if not mm: continue
        name=mm.group(1) or re.sub(r'^v\d+$','',mm.group(2).split('/')[-1]) or mm.group(2).split('/')[-2]
        name={'jetstream':'jetstream','nats.go':'nats'}.get(name,name)
        if name in('_','.'): continue
        if not re.search(r'\b'+re.escape(name)+r'\.',body): print(f,l)
