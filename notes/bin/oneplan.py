import sys
W=sys.argv[1]+'/packages/envoy/internal/dispatch/store/'
def sub(f,*prs):
    t=open(W+f).read()
    for a,b in prs: assert t.count(a)==1,(f,a,t.count(a)); t=t.replace(a,b)
    open(W+f,'w').write(t)
sub('row_security_one_plan.go',
 ('var onePlanFunctions = slices.Concat(firstOnePlanFunctions, []string{"check_result_supersessions_row_security_stamp()"})\n',
  'var onePlanFunctions = withoutDroppedTables(slices.Concat(firstOnePlanFunctions, []string{"check_result_supersessions_row_security_stamp()"}))\n'),
 ('func markOnePlan(classes RowSecurityList, marked bool) {\n',
  'func withoutDroppedTables(functions []string) []string {\n\treturn slices.DeleteFunc(functions, func(function string) bool {\n\t\ttable, stamp := strings.CutSuffix(function, "_row_security_stamp()")\n\t\t_, dropped := droppedTables[table]\n\t\treturn stamp && dropped\n\t})\n}\n\nfunc markOnePlan(classes RowSecurityList, marked bool) {\n'),
 ('\tclasses := beforeUnseenReaders(RowSecurityClasses)\n\tfor _, name := range tables {\n','\tclasses := beforeUnseenReaders(RowSecurityClasses)\n\tmaps.Copy(classes, droppedTables)\n\tfor _, name := range tables {\n'),
 ('\t\ttable.OneArtifactSearch = installed.OneArtifactSearch\n','\t\ttable.OneArtifactSearch = installed.OneArtifactSearch\n\t\ttable.onePlan, table.primaryKeyRead = true, true\n'))
sub('row_security_content.go',('Parents: from{documentOf("artifact_id")}, Unkeyed: true, Surface: "content", Activated: true}','Parents: from{documentOf("artifact_id")}, Surface: "content", Activated: true}'))
