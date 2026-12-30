"""ends-plan.py <repository>: ends.txt for ends.sh: each fault with scripted runs, with its files, runs and samples."""
import json, sys
rows = []
for m in json.load(open(sys.argv[1] + "/tests/models/manifest.json"))["models"]:
    for f in m["faults"] if m["id"].startswith("way-a-") else []:
        if f.get("tests"):
            for t in m["quint"]["tests"]:
                rows.append([f["name"], m["id"], f["violates"], t, "^(" + "|".join(f["tests"]) + ")$", str(m["depths"]["ci"].get("test", {}).get("samples", 200))])
open("/legion/scratch/tmp/p5work/ends.txt", "w").write("".join("\t".join(r) + "\n" for r in rows)); print(len(rows), "rows,", len({r[0] for r in rows}), "faults")
