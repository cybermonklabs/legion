import sys,re
W=sys.argv[1]+'/packages/envoy/internal/dispatch/store/'
p=W+'row_security_materialize_test.go'; t=open(p).read()
a=t.index('var droppedTables = sync.OnceValues('); b=t.index('func requireNoOtherContentFile('); t=t[:a]+t[b:]
t=t.replace(' && !matchesWithoutDroppedTables(t, string(held), rendered)','')
for l in ('\t"regexp"\n','\t"sync"\n','\t"github.com/sjawhar/envoy/internal/pgmigrate"\n'): assert t.count(l)==1,l; t=t.replace(l,'')
open(p,'w').write(t)
p=W+'row_security_content.go'; t=open(p).read()
h='var droppedTables = RowSecurityList{\n'; assert t.count(h)==1
t=t.replace(h,h+'\t"doc_conditional_edit_queue": {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true, Surface: "content", Activated: true},\n\t"project_role_holder_marks": {Class: RowSecurityProject, Placed: projectsOwn, Surface: "content", Activated: true},\n')
open(p,'w').write(t)
