from reach import *

# Remove each candidate junction, not an entire row of downstream tests.
# Report only observed labels that have no alternate input path.
relevant=upstream(leaf)
for n in sorted(relevant):
    if n not in nodes: continue
    cl=nodes[n].get('class','')
    if cl in {'go_srcs','tree_files','go_test','go_library','go_binary','static_binaries','go_source_tree','filegroup','bun_source_overlay'} or n in tests:
        hits=(upstream(n)&tests)
        if not hits: continue
        remaining=upstream(leaf,omit={n})
        drop=base-remaining-{n}
        if len(drop)>=2 or cl in {'go_srcs','static_binaries','go_source_tree'} and not n.endswith(':go_tree_srcs'):
            print(f'{len(hits):4} {len(drop):4} {cl:19} {n}')
            if 1<len(drop)<60:
                print('   ', ' '.join(sorted(drop)))

for n in sorted(tests):
    if n not in nodes: continue
    if n not in own and not n.startswith('//packages/envoy/internal/dispatch/') or '--all' in sys.argv:
        deps=sorted(relevant&forward[n]);
        print('frontier',n,nodes[n].get('class'), ' '.join(deps))

collectors={p for p in relevant if p in nodes and nodes[p].get('class') in {'go_srcs','tree_files','go_source_tree','static_binaries'}}
source_collectors={p for p in collectors if nodes[p].get('class')!='static_binaries'}
aggregates={p for p in relevant if re.search(r':(?:go_tree|go_subtree|tree|context_tree|all_files|test_files|context_files|go_files)$',p)}
comp=tests&upstream(model,omit=source_collectors|aggregates)
print('route breakdown: compile including built binary',len(comp),'only sources',len(base-comp),'source + compile',len(comp & (upstream(leaf,omit={model})|set().union(*(upstream(p) for p in source_collectors|aggregates)))))
for t in sorted(base-comp):
    print('only sources:',t,' > '.join(path(t,leaf)))
print('only source direct roots:')
roots=Counter(d for t in base-comp for d in forward[t]&relevant)
for d,c in roots.most_common():
    print(c,d)
