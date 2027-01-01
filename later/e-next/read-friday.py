import sys, glob, json, os
# python3 -I read-friday.py <RUN>...   from $F: each row's verdict, its programs, and the counts that a green can hide
def lines(p):
    with open(p, errors="replace") as f:
        for l in f:
            try: yield json.loads(l)
            except ValueError: print("   unreadable line in", p)
for run in sys.argv[1:]:
    print("=====", run)
    for job in sorted(glob.glob(f"run-{run}/tester-*")):
        print("==", os.path.basename(job))
        for v in sorted(glob.glob(job+"/evidence/**/verdict.json", recursive=True)):
            d = json.load(open(v)); why = d.get("reason") or d.get("error") or d.get("message") or ""
            print("  ", d.get("name"), d.get("verdict"), str(why)[:500].replace("\n"," "))
        for p in sorted(glob.glob(job+"/evidence/**/launched-with.jsonl", recursive=True)):
            pins = ["%s%s" % ("B:" if "omp-base" in str(x.get("omp")) else "H:", x.get("ompPin")) for x in lines(p)]
            print("   started", "/".join(p.split("/")[-4:-1])[-70:], " > ".join(x.replace("-sami.","~") for x in pins))
        for p in sorted(glob.glob(job+"/evidence/**/killed-at-the-take.jsonl", recursive=True)):
            for x in lines(p):
                print("   killed", x.get("first"), ">", x.get("other"), "alone" if x.get("isFirstGone") else "beside", "rowsLater", x.get("rowsLater"), "atEnd", x.get("rowsWhenTheRetryEnded"), "cards", x.get("cards"), "again", x.get("timesTheFirstCameAgain"))
        for p in sorted(glob.glob(job+"/evidence/**/return.jsonl", recursive=True)):
            for x in lines(p): print("   return", json.dumps({k:x[k] for k in x if k not in ("words","delivery")})[:260])
