def one(*ab):
    def f(t):
        for a,b in ab:
            assert t.count(a)==1,(a,t.count(a)); t=t.replace(a,b)
        return t
    return f
EDIT={'packages/envoy/internal/dispatch/api/tests/sight/live_visibility_test.go':one(
("// drop the refusal of holdSubsLocked and have contentPool give each view the system pool, and he is sent\n// the Legion view.\n","// drop the refusals of holdSubsLocked and ReadLegionIssue and have contentPool give each view the system\n// pool, and he is sent the Legion view.\n"),
("that its subscriber no\n// longer sees, have contentPool give each view the system pool, and carol is not refused.\n","that its subscriber no\n// longer sees and ReadLegionIssue's, have contentPool give each view the system pool, and carol is not\n// refused.\n"))}
