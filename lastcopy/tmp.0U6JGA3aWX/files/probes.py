from reach import *
reach=upstream(leaf)
for group in ['//packages/envoy/cmd/cipher:cipher','//packages/envoy/cmd/cipherd:cipherd','//packages/envoy/cmd/cipher-helper:cipher-helper','//packages/envoy/agentloop:agentloop','//packages/envoy/internal/cipher/api:api','//packages/envoy/cmd/event-jobs:event-jobs_test','//packages/envoy/internal/dispatch/telemetry/telemetrytest:telemetrytest','//packages/envoy:dispatch_e2e_binaries','//packages/envoy:envoy_stack_binaries']:
    print(group, 'model edges', sorted(forward[group]&reach))
    print(' path:', ' > '.join(path(group,leaf)))
for parent, child in [('//packages/envoy/cmd/cipher-refgen:cipher-refgen_test', '//packages/envoy:go_tree'),('//packages/envoy/cmd/event-jobs:event-jobs_test','//packages/envoy/internal/dispatch/telemetry/telemetrytest:telemetrytest')]:
    print(parent, 'actual path:', ' > '.join(path(parent,leaf)))
    for p in [parent]+[d for d in forward[parent] if d.split(':')[0]==parent.split(':')[0]]:
        if child in forward[p]:
            print('    cut',p,child,'loses',sorted(tests-upstream(leaf,edges=[(p,child)])))
for group in [n for n in nodes if n.startswith('//packages/envoy/cmd/event-jobs:') and nodes[n].get('class')=='go_test']:
    print('event test',group,'deps',at(group,'deps'),'sources', [x.split(':')[1] for x in at(group,'srcs')])
