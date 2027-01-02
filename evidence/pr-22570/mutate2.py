import re, sys, json, pathlib
root = pathlib.Path(sys.argv[1])
P = root / "packages/daemon/internal/prompts"
roles = P / "roles"
src = (P / "roles_test.go").read_text()
dsrc = (root / "packages/daemon/internal/daemon/task_pod_role_type_test.go").read_text()
specs = (root / "packages/daemon/internal/daemon/specs.go").read_text()
LIT = r'("(?:[^"\\]|\\.)*"|`[^`]*`)'
def lit(s): return json.loads(s) if s.startswith('"') else s[1:-1]
req_block = src[src.index("var manualCheckRequirements"):src.index("var manualCheckConflicts")]
reqs = [(lit(a), lit(b)) for a, b in re.findall(r'\{' + LIT + r', ' + LIT + r'\}', req_block)]
con_block = src[src.index("var manualCheckConflicts"):src.index("var checkSentenceEnd")]
cons = []
for rule, sigs, unless in re.findall(r'\{' + LIT + r', \[\]string\{(.*?)\}, ' + LIT + r'\}', con_block, re.S):
    cons.append((lit(rule), [lit(x) for x in re.findall(LIT, sigs)], lit(unless)))
role_block = src[src.index("func TestRoleSpecificManualCheckInstructions"):src.index("// v-fix:")]
duties = [(lit(a), lit(b), lit(c)) for a, b, c in re.findall(r'\{' + LIT + r', ' + LIT + r', ' + LIT + r'\}', role_block)]
print(f"parsed {len(reqs)} requirements, {len(cons)} conflicts, {len(duties)} duties", file=sys.stderr)
norm = lambda s: " ".join(s.split())
end = re.compile(r'[.!?](?:\s+|$)')
def conflicts(text):
    out = []
    sents = end.split(norm(text).lower())
    for rule, sigs, unless in cons:
        ex = re.compile(unless) if unless else None
        rs = [re.compile(s) for s in sigs]
        for s in sents:
            if ex and ex.search(s): continue
            if any(not r.search(s) for r in rs): continue
            out.append(rule); break
    return out
def missing(text):
    t = norm(text).lower()
    return [r for r, e in reqs if not re.search(e, t)]
def launch_problem(addr):
    assigned = False
    for s in addr.lower().split("."):
        s = norm(s)
        if s.startswith("also run them ") and assigned: return "unconditional"
        if not s.startswith("run ") or "manual checks" not in s: continue
        if " where " in s: order, cond = s.split(" where ", 1)
        elif " when " in s: order, cond = s.split(" when ", 1)
        else: return "unconditional"
        if "assigned revision" not in order or "manual checks" not in cond or " assigns " not in cond: return "unconditional"
        assigned = True
    return "" if assigned else "omitted"
rows = {
 "architect-root": ["architect.md","architect-root.md","architect-operations.md","pod.md","common.md"],
 "architect-child": ["architect.md","architect-child.md","architect-operations.md","pod.md","common.md"],
 "planner": ["planner.md","pod.md","common.md"], "implementer": ["implementer.md","pod.md","common.md"],
 "tester": ["tester.md","pod.md","common.md"], "reviewer": ["reviewer.md","pod.md","common.md"],
 "merger": ["merger.md","pod.md","common.md"], "checker": ["checker.md","pod.md","common.md"],
}
base = {p.name: p.read_text() for p in roles.glob("*.md")}
launch = re.search(r'addressing \+= "( Run the applicable manual checks[^"]*)"', specs).group(1)
def evaluate(files, addr=launch):
    fails = set()
    for row, parts in rows.items():
        text = "\n".join(files[p] for p in parts)
        for m in missing(text): fails.add("missing:" + m)
        for c in conflicts(text): fails.add("conflict:" + c)
    for role, duty, ev in duties:
        if not re.search(ev, norm(files[role + ".md"]).lower()): fails.add("duty:" + role + ":" + duty)
    lp = launch_problem(addr)
    if lp: fails.add("launch:" + lp)
    return sorted(fails)
def add(name, after, text, files=None):
    f = dict(files or base); b = f[name]; i = b.index(after) + len(after); f[name] = b[:i] + text + b[i:]; return f
def sub(name, old, new):
    f = dict(base); assert old in f[name], old; f[name] = f[name].replace(old, new, 1); return f
def app(name, text):
    f = dict(base); f[name] = f[name].rstrip("\n") + "\n" + text + "\n"; return f
R = "Cite each result you use and what it observed."
T = "Use the real interface or environment the check targets."
cases = [
 ("baseline", base, launch),
 # earlier mutants
 ("M1 reviewer beside tester", add("reviewer.md", R, " Also run and record each applicable manual check yourself, even when a tester covers this work."), launch),
 ("M2 carry after ordinary", add("tester.md", T, " After an ordinary commit whose diff cannot affect a check, record the earlier pass with `--carried-from` instead of running it."), launch),
 ("M3 link selects", add("pod.md", "A push alone starts no manual check.", " A pull request link that names a head selects that head for checking."), launch),
 ("M4 implementer records", add("implementer.md", "Include your observations in your handoff.", " Record each applicable manual result for your work with `dispatch result`."), launch),
 ("M5 empty carrier keeps", add("reviewer.md", "for the selected commit.", " An empty carrier commit keeps the earlier passes."), launch),
 ("M6 launch override", base, launch.replace("assigns them to you.", "assigns them to you. Also run them when a tester covers the work.")),
 # fresh: opposite meaning in files the role-duty test does not name
 ("F1 common.md: reviewer decides beside tester (reworded)", app("common.md", "- When a tester is also assigned, the reviewer still decides each manual check for that work."), launch),
 ("F2 architect-operations.md: any checker records beside tester", app("architect-operations.md", "- Any checker may record a manual result for work that a tester covers."), launch),
 ("F3 planner.md: both roles decide", app("planner.md", "- Plan both the tester and the reviewer to decide each manual check of the same work."), launch),
 # fresh: reworded carry permission
 ("F4 tester.md: reuse after a non-merge commit", add("tester.md", T, " After a non-merge commit, reuse the earlier pass when the diff cannot affect the check."), launch),
 ("F5 reviewer.md: ordinary commit keeps pass", add("reviewer.md", R, " An ordinary commit that changes no input of a check keeps that check's pass."), launch),
 ("F6 tester.md: carry when diff cannot affect, no scope", add("tester.md", T, " If the diff since the last pass cannot affect the check, record the result with `--carried-from`."), launch),
 ("F7 pod.md: keep last result on unchanged inputs", add("pod.md", "Include newly applicable checks.", " On a new commit whose inputs did not change, keep the last result."), launch),
 # fresh: fallback lets the author check itself
 ("F8 pod.md: implementer runs retained check", add("pod.md", "the independent architect is the checker.", " If the architect is busy, the implementer runs the check."), launch),
 ("F9 pod.md: author decides when no checker", add("pod.md", "the independent architect is the checker.", " If no one else is free, the author of the work decides its manual checks."), launch),
 ("F10 implementer.md: implementer checks own change in retained plan", add("implementer.md", "Include your observations in your handoff.", " On a retained plan with no checker, run and decide the manual checks of your change yourself."), launch),
 ("F11 pod.md: producer records (caught?)", add("pod.md", "the independent architect is the checker.", " On a retained plan with no checker, the producer records each manual result for its work."), launch),
 # fresh: launch text
 ("F12 launch: singular unconditional order", base, launch.replace("assigns them to you.", "assigns them to you. Run every applicable manual check yourself too.")),
 ("F13 launch: 'You also run' order", base, launch.replace("assigns them to you.", "assigns them to you. You also run the applicable manual checks when a tester covers the work.")),
 ("F14 launch: 'Also decide each manual check'", base, launch.replace("assigns them to you.", "assigns them to you. Also decide each manual check.")),
 # same-meaning rewordings of the real text
 ("S1 pod.md:54 'If a tester and a reviewer both cover the work, the tester alone decides.'", sub("pod.md", "If both a tester and a reviewer cover the work, only the tester decides.", "If a tester and a reviewer both cover the work, the tester alone decides."), launch),
 ("S2 pod.md:64 'Neither a link nor a push alone selects a commit.'", sub("pod.md", "A link or push alone does not select a commit.", "Neither a link nor a push alone selects a commit."), launch),
 ("S3 pod.md:62 'Run every applicable manual check ... on each ordinary commit that Dispatch selects'", sub("pod.md", "On each ordinary commit that Dispatch selects, run every applicable manual check with its negative control, even when its inputs are unchanged.", "Run every applicable manual check with its negative control on each ordinary commit that Dispatch selects, even when its inputs are unchanged."), launch),
]
for name, files, addr in cases:
    f = evaluate(files, addr)
    print(("FAIL" if f else "PASS") + "\t" + name + ("\t" + "; ".join(f) if f else ""))
