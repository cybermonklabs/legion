import glob, os, re, sys
for run in sys.argv[1:]:
    root = f"/legion/scratch/tmp/tester/cfinal/run-{run}/"
    for d in sorted(glob.glob(root + "*topics-asked-by-name*")):
        found = {}
        for f in glob.glob(d + "/**/*", recursive=True):
            if not os.path.isfile(f) or os.path.getsize(f) > 12_000_000: continue
            t = open(f, errors="replace").read()
            for _ in range(5): t = t.replace("\\\\", "\\").replace('\\"', '"').replace("\\n", " ")
            for m in re.finditer(r'\{\s*"(?:added|removed)":\s*\[[^{}]*(?:\{[^{}]*\}[^{}]*)*\}', t):
                s = re.sub(r"\s+", "", m.group(0)).replace("notifications.dispatch.issue.", "")
                s = re.sub(r"UNSB-(\d+)isthe.*?UNSB\.UNSB-\1(?=[\";])", r"OLD-FORM(\1)", s)
                if '"kept"' in s or '"already"' in s: found.setdefault(s, set()).add(os.path.basename(f))
        print("==", run, os.path.basename(d), len(found), "different answers")
        for s, fs in sorted(found.items(), key=lambda p: ("removed" not in p[0], p[0])): print("   ", s[:330], sorted(fs)[:2])
