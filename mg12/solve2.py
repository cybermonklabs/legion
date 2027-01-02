# mg12/solve2.py: takes the last names of the removed command out of the joined tree; prints the new tree
import subprocess,os
S='/legion/scratch/tmp/sc/'; G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git','-c','core.packedGitLimit=48m','-c','core.packedGitWindowSize=4m','-c','core.deltaBaseCacheLimit=16m']
env=dict(os.environ,GIT_INDEX_FILE=S+'mg12/index'); env.pop('GIT_DIR',None)
def g(*a,inp=None): return subprocess.run(G+list(a),input=inp,capture_output=True,check=True,env=env).stdout
T=open(S+'mg12/tree1').read().strip(); E='packages/envoy-client/src/'; R={}
R[E+'dispatch-http.ts']=[('  type SpecSource,\n','')]
R[E+'dispatch-commands/api.ts']=[('    ["/api/v1/projects/{key}/spec-sources/{owner}/{repo}", ["PUT", "DELETE"]],\n','')]
t=g('show',f'{T}:{E}__tests__/dispatch-command-execute.test.ts').decode()
i=t.index('\n  test("spec-source prints each of 201 sources once'); j=t.index('\n  });\n',i)+len('\n  });\n')
R[E+'__tests__/dispatch-command-execute.test.ts']=[(t[i:j],'')]
R[E+'__tests__/dispatch-config-concurrency.test.ts']=[
 ('      if (path.startsWith("/api/v2/projects/CORE/spec-sources?"))\n        return { status: 200, payload: { items: [], total: 0, limit: 200, offset: 0 } };\n',''),
 ('    "/api/v2/projects/CORE/spec-sources?limit=200&offset=0",\n',''),
 ('  expect(rows.find((row) => row.setting === "spec-sources")?.value).toEqual([]);\n','')]
R[E+'__tests__/dispatch-config-shapes.test.ts']=[
 ('''    for (const setting of ["architecture-sources", "spec-sources"]) {
      sources[setting] = Object.fromEntries(names.map((name) => [name, "main"]));
      await expectValue(
        setting,
        names.map((repo) => ({ repo, branch: "main" }))
      );
    }
''','''    sources["architecture-sources"] = Object.fromEntries(names.map((name) => [name, "main"]));
    await expectValue(
      "architecture-sources",
      names.map((repo) => ({ repo, branch: "main" }))
    );
'''),
 ('    expect(rows.find((row) => row.setting === "spec-sources")?.value).toHaveLength(201);\n','')]
g('read-tree',T)
for f,rs in R.items():
    s=g('show',f'{T}:{f}').decode()
    for a,b in rs: assert s.count(a)==1,(f,a); s=s.replace(a,b)
    b=g('hash-object','-w','--stdin',inp=s.encode()).decode().strip(); g('update-index','--cacheinfo',f'100644,{b},{f}')
t=g('write-tree').decode().strip(); open(S+'mg12/tree2','w').write(t); print('tree',t)
