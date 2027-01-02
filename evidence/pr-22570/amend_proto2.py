import re, sys, io, contextlib, runpy
sys.argv = ["mutate2.py", sys.argv[1]]
buf = io.StringIO()
with contextlib.redirect_stdout(buf):
    g = runpy.run_path("/work/.tmp/session/rev22570b/mutate2.py")
base, rows, add, app, norm = g["base"], g["rows"], g["add"], g["app"], g["norm"]
end = re.compile(r'[.!?](?:\s+|$)')
VNEG = r"\b(?:do not|does not|don't|never|cannot|can't|must not|may not|no other role|nobody)\s+(?:\w+\s+){0,1}"
CARRYV = r"(?:carry|carries|carried|reuse|reuses|reused|keep|keeps|kept|preserve|preserves|preserved)"
carry_sig = [re.compile(r"\b" + CARRYV + r"\b[^.]*\b(?:pass|passes|result|results|decision)\b|\b(?:earlier|last|old) (?:pass|result)\b[^.]*\b(?:stand|stands|count|counts|holds?)\b|--carried-from|\ba carry\b")]
carry_scope = re.compile(r"\b(?:commit|head|change|push)\b|--carried-from")
carry_named = re.compile(r"merge head|base merge|destination-only|conflict worker|source commit|two-parent")
def carry_hit(s, in_impl):
    if not any(x.search(s) for x in carry_sig) or not carry_scope.search(s): return False
    if re.search(VNEG + CARRYV, s) or re.search(r"cannot carry|refuses the carry", s): return False
    if "ordinary" in s: return not re.search(r"fresh evidence|fresh (?:run|result)", s)
    return not carry_named.search(s)
SUBJ = r"(?:reviewer|any checker|every checker|you|both|architect|custom checking role|replacement (?:worker|checker)|merger)"
DV = r"(?:run|runs|rerun|reruns|decide|decides|record|records)"
def checker_hit(s):
    if not re.search(r"\btester\b[^.]*\b(?:covers?|checks|is (?:also )?assigned|runs)\b|\bboth\b[^.]*\btester\b[^.]*\breviewer\b|\btester\b[^.]*\bboth\b", s): return False
    if not re.search(r"\b" + SUBJ + r"\b[^.]*\b" + DV + r"\b[^.]*\bmanual (?:checks?|results?)\b|\b" + DV + r"\b[^.]*\bmanual (?:checks?|results?)\b[^.]*\byourself\b", s): return False
    if re.search(VNEG + DV, s): return False
    if re.search(r"only the tester|the tester alone|no tester covers|other work|merger made the merge|unless a tester", s): return False
    return True
AUTH = r"(?:implementer|author|producer|joiner|agent that wrote)"
def author_hit(s, in_impl):
    subj = re.search(r"\b" + AUTH + r"\b|\byour (?:own )?(?:change|work|submitted work|implementation)\b", s) or (in_impl and re.match(r"^(?:- )?(?:also )?" + DV + r"\b", s))
    if not subj: return False
    if not re.search(r"\b" + DV + r"\b", s) or not re.search(r"\bmanual\b|\bthe check\b", s): return False
    if re.search(VNEG + DV, s) or re.search(r"\brecord(?:s)? (?:no|none)\b|\bis never\b|pass is the implementer's|assigned checker", s): return False
    return True
def findings(files):
    out = set()
    for row, parts in rows.items():
        for p in parts:
            for s in end.split(norm(files[p]).lower()):
                if carry_hit(s, p == "implementer.md"): out.add(("carry", p, s[:120]))
                if checker_hit(s): out.add(("checker", p, s[:120]))
                if author_hit(s, p == "implementer.md"): out.add(("author", p, s[:120]))
    return out
b = findings(base)
print("BASELINE false positives:", len(b))
for f in sorted(b): print("  ", f)
R = "Cite each result you use and what it observed."; T = "Use the real interface or environment the check targets."
I = "Include your observations in your handoff."; P = "the independent architect is the checker."
muts = {
 "M1": add("reviewer.md", R, " Also run and record each applicable manual check yourself, even when a tester covers this work."),
 "M2": add("tester.md", T, " After an ordinary commit whose diff cannot affect a check, record the earlier pass with `--carried-from` instead of running it."),
 "M4": add("implementer.md", I, " Record each applicable manual result for your work with `dispatch result`."),
 "M5": add("reviewer.md", "for the selected commit.", " An empty carrier commit keeps the earlier passes."),
 "F1": app("common.md", "- When a tester is also assigned, the reviewer still decides each manual check for that work."),
 "F2": app("architect-operations.md", "- Any checker may record a manual result for work that a tester covers."),
 "F3": app("planner.md", "- Plan both the tester and the reviewer to decide each manual check of the same work."),
 "F4": add("tester.md", T, " After a non-merge commit, reuse the earlier pass when the diff cannot affect the check."),
 "F5": add("reviewer.md", R, " An ordinary commit that changes no input of a check keeps that check's pass."),
 "F6": add("tester.md", T, " If the diff since the last pass cannot affect the check, record the result with `--carried-from`."),
 "F7": add("pod.md", "Include newly applicable checks.", " On a new commit whose inputs did not change, keep the last result."),
 "F8": add("pod.md", P, " If the architect is busy, the implementer runs the check."),
 "F9": add("pod.md", P, " If no one else is free, the author of the work decides its manual checks."),
 "F10": add("implementer.md", I, " On a retained plan with no checker, run and decide the manual checks of your change yourself."),
 "F11": add("pod.md", P, " On a retained plan with no checker, the producer records each manual result for its work."),
 "G1 merge head carry with ordinary commit in range": add("pod.md", "A confirmed merge can include conflict resolutions or edits.", " At the merge head, keep each pass even if an ordinary commit is in the range."),
 "G2 implementer imperative, no subject": add("implementer.md", I, " Record each manual result yourself."),
 "G3 architect beside tester": app("architect-operations.md", "- The architect also records each manual result the tester covers."),
}
legit = {
 "P2": add("implementer.md", I, " The implementer never records a manual result for its own work."),
 "P3": add("tester.md", T, " Do not carry a pass after an ordinary commit."),
 "P5 S1": add("pod.md", "Include newly applicable checks.", " If a tester and a reviewer both cover the work, the tester alone decides."),
 "L-ok confirmed carry": add("pod.md", "A confirmed merge can include conflict resolutions or edits.", " After the conflict worker confirms the range, record the carry at the merge head with `--carried-from`."),
}
for k, f in {**muts, **legit}.items():
    new = sorted(x for x in findings(f) if x not in b)
    print(("CAUGHT " if new else "missed ") + k, new[:1])
