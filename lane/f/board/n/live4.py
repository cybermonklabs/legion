A='packages/envoy/internal/dispatch/'
def one(t,a,b):
    assert t.count(a)==1,(a[:90],t.count(a)); return t.replace(a,b)
def fixtures(t,m):
    return one(m,'\ntype LiveApplied struct {\n\tKind string\n\tBody map[string]any\n}\n','')
def build(t,m):
    return one(m,'        "//packages/envoy/clock",\n','')
def readme(t,m):
    m=one(m,"In the two Legion views they are the rows of a build: of a project's board (`ReadLegionBoard`) and of an issue's Legion part (`ReadLegionIssue`).\nBoth functions take the pool from their caller, and a route gives them the system pool.\n","In the Legion view they are the rows of a build of an issue's Legion part (`ReadLegionIssue`).\nThat function takes the pool from its caller, and a route gives it the system pool.\n")
    m=one(m,'and so is each snapshot of a Legion view.','and so is each snapshot of the Legion view.')
    return one(m,"An issue's priority is such a question, because it can come from a hidden issue above: on the request pool the board reads it once more as the owner (`resolvePriorities`), and leaves out whose it is.\n",'')
SOLVE={A+'api/apitest/delivery_live_diff.go':fixtures,A+'api/tests/legion/BUILD.bazel':build,A+'store/README.md':readme}
