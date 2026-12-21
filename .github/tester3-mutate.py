import json, sys
mid = sys.argv[1]
for m in json.load(open(".github/tester3-mutations.json")):
    if m["id"] == mid:
        s = open(m["file"]).read()
        assert s.count(m["old"]) == 1, (mid, s.count(m["old"]))
        open(m["file"], "w").write(s.replace(m["old"], m["new"]))
        print("applied", mid, "to", m["file"])
