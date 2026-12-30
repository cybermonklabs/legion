import sys,glob
left=set(open('carry/left-out.txt').read().split())
done=set()
out={'plain':[], 'held':[]}
src=[('plain','2.1.355-plain.txt'),('held','2.1.355-held.txt'),('plain','retry-stop.txt')]+[(('held' if 'held' in f else 'plain'),f) for f in sorted(glob.glob('matrix-9-*.txt')+glob.glob('matrix-ctl-*.txt'))]
for kind,f in src:
    for l in open(f):
        l=l.rstrip('\n')
        if not l.strip(): continue
        c=l.split('|'); keep=[r for r in c[5].split() if r in left and r not in done]
        if not keep: continue
        done|=set(keep); c[5]=' '.join(keep); c[0]='rest-'+c[0]; out[kind].append('|'.join(c))
for k in out: open(f'matrix-rest-{k}.txt','w').write('\n'.join(out[k])+'\n'); print(k,len(out[k])); print('\n'.join(out[k]))
print('missing',left-done)
