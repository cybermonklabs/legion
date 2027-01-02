import json,subprocess,pathlib,re
W=pathlib.Path('/legion/scratch/tmp/i10462/c-obs')
B='bazel/casecap/fragments/packages/pi-legion/bun_test.tsv'
old=subprocess.run(['git','-C',str(W),'show','HEAD:'+B],capture_output=True,text=True,check=True).stdout.splitlines()
new=(W/B).read_text().splitlines()
gone=[l for l in old if l not in set(new)]; added=[l for l in new if l not in set(old)]
print('rows gone',len(gone),'added',len(added))
names={tuple(json.loads(l.split('\t')[0])) for l in gone}
bun=W/'packages/pi-legion'
left=0
for l in new:
    if 'skill-scenarios' in l and 'catch-up' in l: print('LEFT',l[:220])
for f in ('bazel/test-case-exceptions.tsv','bazel/slow-tests.tsv','bazel/test-size-exceptions.tsv'):
    p=W/f
    if not p.exists(): print('none',f); continue
    s=p.read_text().splitlines(True); keep=[]
    for l in s:
        c=l.rstrip('\n').split('\t')
        hit=False
        if 'pi-legion:bun_test' in c[0]:
            for x in c[1:]:
                try: v=json.loads(x)
                except Exception: continue
                if isinstance(v,list) and tuple(map(str,v)) in names: hit=True; break
        if 'LegionObservation' in l: hit=True
        if not hit: keep.append(l)
    print(f,len(s)-len(keep),'rows out'); p.write_text(''.join(keep))
