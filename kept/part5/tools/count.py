"""count.py <repository>...: in how many ci targets each planted fault and each run of the form is."""
import collections, json, re, sys
seen = []
for repo in sys.argv[1:]:
    models = [m for m in json.load(open(f"{repo}/tests/models/manifest.json"))["models"] if m["id"].startswith("way-a-")]
    legs = set(re.findall(r'(?m)^    "(way-a[^"]*)"', open(f"{repo}/tests/models/way_a_legs.bzl").read()))
    faults, runs, text, targets = collections.Counter(), collections.Counter(), {}, 0
    for m in models:
        for leg in m["depths"]["ci"].get("legs") or [None]:
            name = m["id"] + ("/" + leg["name"] if leg else ""); targets += 1
            assert name in legs, name
            part = leg and leg.get("part")
            tests = not leg or part == "scripted" or "test" in leg.get("stages", [])
            search = not leg or part == "faults" or "simulate" in leg.get("stages", [])
            for f in m["faults"]:
                if (tests and f.get("tests") or search and not f.get("tests")) and f["name"] in (leg or {}).get("members", [f["name"]]):
                    faults[f["name"]] += 1
            for t in m["quint"]["tests"] if tests else []:
                body = open(f"{repo}/{m['dir']}/{t}").read()
                for r in re.finditer(r"(?ms)^  run (\w+)(.*?)(?=^  (?:run|//|def|val|action|pure)|^\})", body):
                    if r[1].endswith("Test"): k = r[1] + re.sub(r"\s+", "", r[2]); runs[k] += 1; text[k] = r[1]
    n = lambda c: dict(sorted(collections.Counter(c.values()).items()))
    print(f"{repo.split('/')[-1]}: {len(models)} models, {targets} targets of {len(legs)}; {len(faults)} faults, in so many targets: {n(faults)}; {len(runs)} runs on the form, in so many targets: {n(runs)}")
    seen.append((set(faults), text))
for k, v in (text.items() if len(seen) else ()):
    if list(text.values()).count(v) > 1: print("same name:", k[:90])
if len(seen) == 2: print("same faults", seen[0][0] == seen[1][0], "| same runs with the same text", seen[0][1] == seen[1][1])
