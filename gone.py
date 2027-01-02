import json,re,tarfile,subprocess,os,sys
d=json.load(open('cmp-d25.json'))
idr=re.compile(r'[A-Za-z_][A-Za-z0-9_]{5,}')
rem,keep=set(),set()
for f in d['files']:
    n=f['filename']
    if n.endswith(('.json','.md','.yaml','.tsv')) or '/casecap/' in n: continue
    for l in (f.get('patch') or '').split('\n'):
        if l[:1]=='-': rem|=set(idr.findall(l[1:]))
        elif l[:1] in '+ ': keep|=set(idr.findall(l[1:]))
cand=rem-keep; here=set()
for m in (t:=tarfile.open('head.tar')):
    if m.isfile() and m.size<3000000 and '/migrations/' not in m.name and m.name.endswith(('.go','.ts','.tsx','.sql','.txt')):
        here|=set(x.decode() for x in re.findall(rb'[A-Za-z_][A-Za-z0-9_]{5,}',t.extractfile(m).read()))&cand
gone=cand-here
tables={'search_term_queue','search_term_stats','search_term_totals','embedding_window_states','server_process_rank_lock_order','server_process_keyword_spec_vectors','server_process_version_forms','server_process_fence_protocols','server_process_excerpts_owed_by_document','server_process_mergeable_barriers'}
open('save/gone-names.txt','w').write('\n'.join(sorted(gone))+'\n')
W=gone|tables; print(len(gone),'names stand nowhere at our head; also',len(tables),'tables')
p=subprocess.Popen(['git','-C',os.environ['LEGION_WORKSPACE'],'diff','-U0','--no-renames',sys.argv[1],sys.argv[2],'--','packages/envoy','dispatch','packages/dispatch/e2e'],stdout=subprocess.PIPE)
cur='';n=0;k=0
for raw in p.stdout:
    l=raw.decode('utf8','replace')
    if l.startswith('+++ '): cur=l[6:].strip(); continue
    if l[:1]!='+': continue
    n+=1
    h=set(idr.findall(l))&W
    if h and not cur.endswith(('.json','.md')):
        k+=1
        if k<=70: print(cur.replace('packages/envoy/internal/dispatch/',''),'|',','.join(sorted(h)),'|',l.strip()[:150])
print('added lines:',n,'hits:',k,'git exit',p.wait())
