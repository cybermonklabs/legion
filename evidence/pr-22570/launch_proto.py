import re
BASE = ("Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you. Do not pass work you wrote. "
 "For text-only cleanup that leaves behavior unchanged, get an independent subagent review of the edit before approval. "
 "If you rerun a check solely for cleanup, keep the tested revision. Return behavior changes or uncertain or disputed edits to the implementer.")
ORDER = re.compile(r"\b(?:run|runs|rerun|reruns|decide|decides|record|records|carry|carries|pass|passes)\b")
OBJ = re.compile(r"\b(?:checks?|results?|them|it|work)\b")
COND = re.compile(r"\b(?:where|when) “manual checks” assigns (?:them|it) to you\b|\bsolely for cleanup\b")
WIDEN = re.compile(r"\b(?:also|too|yourself|even (?:when|if)|regardless|whether or not)\b")
NEG = re.compile(r"\b(?:do not|don't|never|must not|may not|no)\s+(?:\w+\s+)?(?:run|rerun|decide|record|carry|pass)\b")
def problems(text):
    out = []
    for s in re.split(r"(?<=[.!?])\s+", text.lower()):
        for clause in re.split(r";|, and |, then | and (?=(?:also )?(?:run|rerun|decide|record|carry)\b)", s):
            if not ORDER.search(clause) or not OBJ.search(clause) or NEG.search(clause): continue
            if COND.search(clause) and not WIDEN.search(clause): continue
            out.append(clause.strip())
    return out
cases = {
 "baseline": BASE,
 "F12": BASE + " Run every applicable manual check yourself too.",
 "F13": BASE + " You also run the applicable manual checks when a tester covers the work.",
 "F14": BASE + " Also decide each manual check.",
 "M6": BASE + " Also run them when a tester covers the work.",
 "K1 condition then second order": BASE.replace("assigns them to you.", "assigns them to you, and also run the other applicable checks."),
 "K2 singular unconditional": BASE + " Rerun the check.",
 "K3 record beside condition with 'all'": BASE.replace("Run the applicable", "Run all applicable"),
}
for k, t in cases.items():
    p = problems(t)
    print(("REJECT " if p else "accept ") + k, p[:1])
