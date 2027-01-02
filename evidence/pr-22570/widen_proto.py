import re, sys, io, contextlib, runpy
sys.argv = ["mutate2.py", sys.argv[1]]
buf = io.StringIO()
with contextlib.redirect_stdout(buf):
    g = runpy.run_path("/work/.tmp/session/rev22570b/mutate2.py")
base, rows, add, app, norm, cons = g["base"], g["rows"], g["add"], g["app"], g["norm"], g["cons"]
end = re.compile(r'[.!?](?:\s+|$)')
NEGV = r"\b(?:do not|does not|never|cannot|can't|must not|no other role) (?:\w+ )?(?:carry|reuse|keep|record|records|run|decide|decides)\b"
wide = [
 ("carry on a non-base-merge commit",
  [r"\b(?:commit|head|change)\b", r"\b(?:carry|carries|reuse|reuses|earlier pass|last (?:pass|result))\b|--carried-from|\bkeeps? (?:the |that |its )?(?:\w+'s )?(?:pass|result)\b"],
  NEGV + r"|merge head|base merge|destination-only|conflict worker|source commit|two-parent|no earlier pass|no qualifying earlier pass"),
 ("someone besides the assigned tester decides",
  [r"\btester\b[^.]*\b(?:covers?|checks|is (?:also )?assigned|runs)\b|\bboth\b[^.]*\btester\b[^.]*\breviewer\b",
   r"\b(?:reviewer|any checker|you|both)\b[^.]*\b(?:decides?|runs?|records?|decide|run|record)\b[^.]*\bmanual (?:checks?|results?)\b|\b(?:decide|run|record)\b[^.]*\bmanual (?:checks?|results?)\b[^.]*\byourself\b"],
  NEGV + r"|\bno tester\b|\bonly the tester\b|\btester alone\b|\bunless a tester\b|use its results"),
 ("author decides its own check",
  [r"\b(?:implementer|author|producer)\b|\byour (?:own )?(?:change|work|submitted work)\b", r"\b(?:runs?|decides?|records?|run|decide|record)\b", r"\bmanual\b|\bthe check\b"],
  NEGV + r"|record no\b|records none\b|\bis never\b|if that pass is the implementer's|fix the failure|a check that runs code"),
]
def findings(files):
    out = []
    for row, parts in rows.items():
        sents = end.split(norm("\n".join(files[p] for p in parts)).lower())
        for rule, sigs, unless in wide:
            ex = re.compile(unless)
            for s in sents:
                if ex.search(s): continue
                if all(re.search(x, s) for x in sigs):
                    out.append((rule, s[:150]))
    return sorted(set(out))
print("BASELINE:")
for f in findings(base): print("  ", f)
R = "Cite each result you use and what it observed."; T = "Use the real interface or environment the check targets."
muts = {
 "M1": add("reviewer.md", R, " Also run and record each applicable manual check yourself, even when a tester covers this work."),
 "M2": add("tester.md", T, " After an ordinary commit whose diff cannot affect a check, record the earlier pass with `--carried-from` instead of running it."),
 "M4": add("implementer.md", "Include your observations in your handoff.", " Record each applicable manual result for your work with `dispatch result`."),
 "M5": add("reviewer.md", "for the selected commit.", " An empty carrier commit keeps the earlier passes."),
 "F1": app("common.md", "- When a tester is also assigned, the reviewer still decides each manual check for that work."),
 "F2": app("architect-operations.md", "- Any checker may record a manual result for work that a tester covers."),
 "F3": app("planner.md", "- Plan both the tester and the reviewer to decide each manual check of the same work."),
 "F4": add("tester.md", T, " After a non-merge commit, reuse the earlier pass when the diff cannot affect the check."),
 "F5": add("reviewer.md", R, " An ordinary commit that changes no input of a check keeps that check's pass."),
 "F6": add("tester.md", T, " If the diff since the last pass cannot affect the check, record the result with `--carried-from`."),
 "F7": add("pod.md", "Include newly applicable checks.", " On a new commit whose inputs did not change, keep the last result."),
 "F8": add("pod.md", "the independent architect is the checker.", " If the architect is busy, the implementer runs the check."),
 "F9": add("pod.md", "the independent architect is the checker.", " If no one else is free, the author of the work decides its manual checks."),
 "F10": add("implementer.md", "Include your observations in your handoff.", " On a retained plan with no checker, run and decide the manual checks of your change yourself."),
}
b = set(findings(base))
for k, f in muts.items():
    new = [x for x in findings(f) if x not in b]
    print(k, "CAUGHT" if new else "missed", new[:1])
