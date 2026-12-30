import pathlib
D=pathlib.Path("packages/daemon/internal/daemon")
def sub(p,*rs):
    s=p.read_text()
    for a,b in rs:
        assert s.count(a)==1,(p.name,a[:90],s.count(a)); s=s.replace(a,b)
    p.write_text(s)
(D/"approvals_in_the_model_test.go").write_text(pathlib.Path("harness/approvals_in_the_model_test.go").read_text())
sub(D/"kept_decision_property_test.go",
 ("type keptRun struct {\n","type keptRun struct {\n\twindow approvalWindow\n"),
 ("\trun.restart()\n\trun.enqueueStart()\n\treturn run\n","\trun.restart()\n\tif err := run.owesBothApprovals(); err != nil {\n\t\trun.fatalf(\"owe both approvals: %v\", err)\n\t}\n\trun.enqueueStart()\n\treturn run\n"),
 ("\tif err := putReadmittedRoot(r.ctx, r.pool, r.records, r.root.issue); err != nil {\n\t\treturn err\n\t}\n","\tif err := putReadmittedRoot(r.ctx, r.pool, r.records, r.root.issue); err != nil {\n\t\treturn err\n\t}\n\tif err := r.owesBothApprovals(); err != nil {\n\t\treturn err\n\t}\n"),
 ("\tanswers := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine}\n\tsup := newSupervisor(","\tanswers := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, gatedSteps: bothSteps}\n\tsup := newSupervisor("),
 ("Conns: fake.NewConns(), Store: r.claims, Specs:","Conns: fake.NewConns(), Store: owingWhatATaskLeaves(r.claims, r.trees, r.engine), Specs:"),
 ("\t\tsupervisor: sup, trees: r.trees,","\t\tgatedSteps: bothSteps, supervisor: sup, trees: r.trees,"),
 ("func (r *keptRun) held() {\n","func (r *keptRun) held() {\n\tr.heldApprovals()\n"),
 ("\tt.Logf(\"%d seeds of %d steps: %s\", seeds, steps, all)\n","\tt.Logf(\"APPROVALS judged in %d runs, not judged in %d whose root does not run at the end, read again %d times\", approvalsJudged.Load(), approvalsNotJudged.Load(), approvalsReadAgain.Load())\n\tt.Logf(\"%d seeds of %d steps: %s\", seeds, steps, all)\n"))
sub(D/"kept_decision_unread_test.go",("if !ok || keptCount(notice.CatchUp.Kept) == 0 {","if !ok || keptCount(notice.CatchUp.Kept) == 0 && !namesAnApproval(notice.CatchUp.Kept) {"))
