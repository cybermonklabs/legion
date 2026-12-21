set -euo pipefail
out=/work/results
mkdir -p "$out" /work/bazel-tools
head=$(git rev-parse HEAD)
printf 'candidate %s\nbaseline %s\n' "$head" 4c2642ada30957fca36ebe9f8eb4a63e134266ab | tee "$out/identity.txt"
base=${RT_SECOND_ROOT:?second pinned checkout is required}
test "$(git -C "$base" rev-parse HEAD)" = 4c2642ada30957fca36ebe9f8eb4a63e134266ab
curl -fsSL --retry 3 --max-time 120 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o /work/bazel-tools/bazel
printf '%s\n' '37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /work/bazel-tools/bazel' | sha256sum -c
chmod 0755 /work/bazel-tools/bazel
export PATH="/work/bazel-tools:$PATH" BAZELISK_HOME=/work/cache/bazelisk BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
python3 - "$base" <<'PY'
import json, os, pathlib, subprocess, sys, xml.etree.ElementTree as ET
out=pathlib.Path('/work/results')
root=pathlib.Path.cwd()
base=pathlib.Path(sys.argv[1])
labels=[
'//packages/envoy/internal/ciphertoken:ciphertoken_test',
'//packages/envoy/internal/cipher/api:api_test',
'//packages/envoy/internal/cipher/oauth:oauth_test',
'//packages/envoy/internal/cipher/oauthwire:oauthwire_test',
'//packages/envoy/internal/ratelimit:ratelimit_test',
'//packages/envoy/internal/cipher/oauthstore:oauthstore_test',
'//packages/envoy/cmd/cipherd:cipherd_test',
'//packages/envoy/internal/cipher/natscallout:natscallout_plain_test',
'//packages/envoy/internal/cipher/natscallout:natscallout_test',
'//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test',
'//packages/envoy/internal/ciphertoken:formal_model_revocation',
'//packages/envoy/internal/ciphertoken:ciphertoken_revocation_test',
'//packages/envoy/internal/cipher/jws:jws_test',
'//packages/envoy/internal/cipher/proof:proof_test',
'//packages/envoy/internal/cipher/record:record_test',
'//packages/envoy/internal/cipher/machine:machine_test',
'//packages/envoy/internal/cipherclient:cipherclient_test',
'//packages/envoy/internal/cipher/store:store_test',
'//packages/envoy/internal/cipher/identity/boot:boot_test',
'//packages/envoy/internal/cipher/identity/github:github_test',
'//packages/envoy/internal/cipher/identity/google:google_test',
'//packages/envoy/internal/cipher/identity/kubernetes:kubernetes_test',
'//packages/envoy/internal/cipher/requests:requests_test',
'//packages/envoy/internal/cipher/secrets:secrets_test',
'//packages/envoy/internal/cipher/proxy:proxy_test',
'//packages/envoy/internal/cipher/proxyrules:proxyrules_test',
'//:gazelle_test']
extra=['//tools/models/internal/runner:runner_nested_command_test','//packages/envoy/cmd/listener:listener_natslive_test','//packages/envoy/infra/gcp:gcp_natslive_test']
all_labels=labels+extra
def quoted(items):
    return ' '.join('"'+s.replace('\\','\\\\').replace('"','\\"')+'"' for s in items)
universe='deps(set('+quoted(all_labels)+'))'
common=['bazel','--host_jvm_args=-Xmx4096m','query','--noshow_progress']
def query_args(name,text):
    path=out/(name+'.query')
    path.write_text(text+'\n')
    return ['--query_file='+str(path)]
with open(out/'deps.xml','w') as f:
    subprocess.run(common+['--output=xml','--noxml:default_values']+query_args('deps',universe),stdout=f,check=True)
xml=ET.parse(out/'deps.xml').getroot()
nodes={e.attrib['name']:e for e in xml if 'name' in e.attrib}
reverse={}
for name,e in nodes.items():
    for inp in e.findall('rule-input'):
        reverse.setdefault(inp.attrib['name'],set()).add(name)
def dependents(source):
    seen={source}; todo=[source]
    while todo:
        for item in reverse.get(todo.pop(),()):
            if item not in seen: seen.add(item); todo.append(item)
    return sorted(set(all_labels)&seen)
def files(tree):
    return set(subprocess.check_output(['git','-C',str(tree),'ls-files'],text=True).splitlines())
old,new=files(base),files(root)
changed=[]
for p in sorted(old|new):
    a,b=base/p,root/p
    if p not in old or p not in new or a.is_symlink()!=b.is_symlink(): changed.append(p); continue
    if a.is_symlink():
        if os.readlink(a)!=os.readlink(b): changed.append(p)
    elif a.read_bytes()!=b.read_bytes(): changed.append(p)
def label_for(path):
    parent=pathlib.PurePosixPath(path).parent
    while str(parent)!='.' and not any((root/parent/b).is_file() for b in ('BUILD.bazel','BUILD')):
        parent=parent.parent
    package='' if str(parent)=='.' else str(parent)
    relative=path[len(package)+1:] if package else path
    return '//'+package+':'+relative
rows=[]; sources=[]; absent=[]
for p in changed:
    source=label_for(p)
    if source in nodes:
        sources.append(source)
        rows.append({'file':p,'source_label':source,'labels':dependents(source)})
    else:
        absent.append({'file':p,'source_label':source})
        rows.append({'file':p,'source_label':source,'labels':[],'not_in_input_closure':True})
query='rdeps('+universe+',set('+quoted(sources)+')) intersect set('+quoted(all_labels)+')'
rdeps=subprocess.check_output(common+['--output=label']+query_args('rdeps',query),text=True).splitlines()
via_graph=sorted({lab for row in rows for lab in row['labels']})
assert sorted(rdeps)==via_graph,(rdeps,via_graph)
positive='//packages/envoy/internal/ciphertoken:brokertoken.go'
positive_query='rdeps('+universe+','+quoted([positive])+') intersect set('+quoted(all_labels)+')'
positive_result=subprocess.check_output(common+['--output=label']+query_args('positive',positive_query),text=True).splitlines()
assert '//packages/envoy/internal/ciphertoken:ciphertoken_test' in positive_result,positive_result
assert '//packages/envoy/cmd/cipherd:cipherd_test' in positive_result,positive_result
result={'changed_files':changed,'labels':labels,'extra_labels':extra,'by_file':rows,'reached_labels':via_graph,'not_in_input_closure':absent,'positive_control':{'source':positive,'rdeps':sorted(positive_result)},'rdeps_agrees_with_file_walk':True}
(out/'scope.json').write_text(json.dumps(result,indent=2)+'\n')
(out/'changed-files.txt').write_text('\n'.join(changed)+'\n')
print('changed files',len(changed),'reached v16 labels',len(set(labels)&set(via_graph)))
for label in via_graph: print('REACHED',label)
print('POSITIVE',positive,sorted(positive_result))
for row in rows:
    if row['labels']: print('FILE',row['file'],'=>',','.join(row['labels']))
PY
bazel --host_jvm_args=-Xmx4096m shutdown
