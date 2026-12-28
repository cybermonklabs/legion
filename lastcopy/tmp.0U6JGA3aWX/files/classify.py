from reach import *
from functools import cache
imports = cache(imports)
path0 = path
path = cache(path0)

D='//packages/envoy/internal/dispatch/'
record='//packages/daemon/internal/record:record'
body='//packages/envoy/dispatchbody:dispatchbody'
pmdoc=D+'pmdoc:pmdoc'
vet='//packages/envoy:go_vet_command'
vetcases={f'//packages/envoy:go_vet_cipher_no_{x}' for x in ('github','google','kubernetes')}|{'//packages/envoy:go_vet_moto_cipher','//packages/envoy:go_vet_modellive_agentloop'}

# The public wrapper may use the owning package's Go test through an inner runner or generated file.
def local_go_test(t):
    q=deque([t]); seen=set()
    while q:
        n=q.popleft()
        if n in seen: continue
        seen.add(n)
        if nodes[n].get('class')=='go_test':
            yield n
        elif nodes[n].get('class') not in {'go_srcs','go_library','go_binary','filegroup','static_binaries'}:
            q.extend(d for d in forward[n] if d.split(':')[0]==t.split(':')[0])

def own_sources(t):
    # Partition validators list the binary's test names; its code is not their own assertions.
    if t.endswith('_shards_test'): return set()
    return {x for n in local_go_test(t) if model in forward[n] for x in at(n,'srcs') if x.endswith('.go') and imports(x)}

sources={t:own_sources(t) for t in tests}
direct={t for t, xs in sources.items() if xs}
print('own sources',len(direct),'same package',len(samepkg),'by wrapper',Counter(nodes[t].get('class') for t in direct))
assert not (direct & samepkg)
assert all(t in via for t in direct)
assert '//packages/envoy/internal/dispatch/telemetry:telemetry_test' in direct
assert '//packages/daemon/internal/record:record_test' not in direct

collectors={p for p in upstream(leaf) if nodes[p].get('class') in {'go_srcs','tree_files','go_source_tree'}}
agg={p for p in upstream(leaf) if re.search(r':(?:go_tree|go_subtree|tree|context_tree|all_files|test_files|context_files|go_files)$',p)}
compile_=tests&upstream(model,omit=collectors|agg)
print('compile route',len(compile_),'only source',len(tests-compile_))

def stats(title, edges):
    assert all(b in forward[a] for a,b in edges),set(edges)-{(a,b) for a,b in edges if b in forward[a]}
    removed=tests-upstream(leaf,edges=edges)
    print(title,len(removed),'direct imports lost',len(removed & direct))
    for t in sorted(removed): print('  ',t)
    return removed

lost={}
lost['record']=stats('record -> dispatchbody', [(record,body)])
lost['pmdoc']=stats('pmdoc -> model only: ceiling, not proposal',[(pmdoc,model)])
lost['vet']=stats('target-specific vet wrapper hypothetical cut',[(v,vet) for v in vetcases])
bundle='//packages/envoy:dispatch_e2e_binaries'
print('browser bundle model readers:', sorted(forward[bundle]&upstream(model)))
print('browser bundle immediate paths',[(d,len(tests&upstream(d))) for d in sorted(forward[bundle]&upstream(model))])
print('READ MIX',Counter('same package' if t in samepkg else 'own import' if t in direct else 'compile non-own' if t in compile_ else 'source only' for t in tests))

(scratch/'report_rows.tsv').write_text('target\tclassification\town-source(s)\tpath to model.go\tdirect parent(s) of model reached\tcut scenarios losing reach\n'+''.join('\t'.join([t,'same package' if t in samepkg else 'own import' if t in direct else 'compile non-own' if t in compile_ else 'source only',' '.join(sorted(sources[t])), ' > '.join(path(t,leaf)), ' '.join(sorted(p for p,group in parents.items() if t in group)), ' '.join(k for k,v in lost.items() if t in v)])+'\n' for t in sorted(tests)))
