import pathlib,re,subprocess,urllib.parse
W=pathlib.Path('/legion/scratch/tmp/i10462/c-obs')
A=W/'packages/envoy/internal/dispatch/api'
def sub(p,pairs):
    p=W/p if not isinstance(p,pathlib.Path) else p
    s=p.read_text()
    for a,b in pairs:
        assert s.count(a)==1,(str(p),s.count(a),a[:90])
        s=s.replace(a,b)
    p.write_text(s)
for f in ['legion/legion_observations.go','legion/route_api_v2_projects_{key}_legion_observations+get.go','apicode/legion_observation_window_invalid_condition.go','apitest/testserver/legion_observations_privacy.go','tests/legion/legion_observations_privacy_test.go']:
    (A/f).unlink()
(W/'packages/envoy/cmd/dispatch/legion_observations_process_test.go').unlink()
sub(A/'legion/BUILD.bazel',[('        "legion_observations.go",\n',''),('        "route_api_v2_projects_{key}_legion_observations+get.go",\n','')])
sub(A/'apitest/testserver/BUILD.bazel',[('        "legion_observations_privacy.go",\n','')])
sub(A/'tests/legion/BUILD.bazel',[('        "legion_observations_privacy_test.go",\n','')])
sub(A/'apicode/BUILD.bazel',[('        "legion_observation_window_invalid_condition.go",\n','')])
sub(A/'legion/bridge_legion_testhooks.go',[('type LegionObservationItemForTest = legionObservationItem\n\nconst LegionObservationsBatchForTest = legionObservationsBatch\n\n','')])
s=(A/'apitest/testserver/module_legion.go').read_text()
s,n=re.subn(r'\t"GET /api/v2/projects/\{key\}/legion/observations": \{\n.*?\n\t\},\n','',s,flags=re.S); assert n==1
(A/'apitest/testserver/module_legion.go').write_text(s)
sub(A/'apitest/testserver/sight_calls.go',[('strings.HasSuffix(pattern, "/legion/observations"), ','')])
sub(A/'apitest/testserver/auth_gates.go',[('\t"repeated_observations",\n','')])
def lines(p,pred,want):
    s=p.read_text().splitlines(True); k=[l for l in s if not pred(l)]
    assert len(s)-len(k)==want,(str(p),len(s)-len(k)); p.write_text(''.join(k))
lines(A/'testdata/caller_answers/legion.json',lambda l:'/legion/observations"' in l,2)
s=(A/'tests/access/auth_gates_test.go').read_text()
s,n=re.subn(r'\t\t\{What: "a person\'s read of what a Legion daemon reported".*?nil\)\},\n','',s,flags=re.S); assert n==1
(A/'tests/access/auth_gates_test.go').write_text(s)
lines(A/'tests/routes/conditional_reads_test.go',lambda l:'/legion/observations' in l,1)
s=(A/'tests/routes/snapshot_grants_legion_test.go').read_text()
i=s.index('// TestLegionObservationsHoldToTheGrantsOfTheirOwnSnapshot')
assert s[i:].count('\nfunc ')==1
(A/'tests/routes/snapshot_grants_legion_test.go').write_text(s[:i].rstrip('\n')+'\n')
R=W/'packages/envoy/internal/dispatch/routes/v2'
n=urllib.parse.quote('GET /api/v2/projects/{key}/legion/observations',safe='')
print(n,(R/'going'/n).read_text())
subprocess.run(['git','-C',str(W),'mv',str(R/'going'/n),str(R/'ended'/n)],check=True)
(R/'ended'/n).write_text('GET /api/v2/issues/{key}/steps\n')
