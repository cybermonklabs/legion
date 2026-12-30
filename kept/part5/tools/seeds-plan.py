"""seeds-plan.py <repository> [form]: with "form", only the form's searches. seeds.txt for seeds.sh on a new snapshot: twelve seeds for each planted fault that a search must find, and
the form's searches with the seeds that broke 2a1b3f4e."""
import json, sys
ms = {m["id"]: m for m in json.load(open(sys.argv[1] + "/tests/models/manifest.json"))["models"] if m["id"].startswith("way-a-")}
rows, seeds = [], ["0x51a7", "0x1", "0x2", "0x3", "0xbeef", "0x2a2a", "0x77", "0xc0de", "0x5eed", "0x1234", "0x4d2", "0xf00d"]
for m in ms.values():
    sim = m["depths"]["ci"].get("simulate")
    for f in m["faults"] if sim and sys.argv[2:] != ["form"] else []:
        if not f.get("tests"):
            rows += [[m["id"], f["name"], m["quint"]["main"], sim["steps"], 1500, s, "-", f["violates"]] for s in sorted({*seeds, sim["seed"]})]
def form(id, seed, samples, init="-"):
    m = ms[id]; rows.append([id + ("" if init == "-" else "-" + (init.split('"') + [""])[1]), "none", m["quint"]["main"], m["depths"]["ci"]["simulate"]["steps"], samples, seed, init] + [p["name"] for p in m["properties"]])
for s in ("0x709a", "0x11", "0x22"): form("way-a-open-both-1", s, 4000)
form("way-a-renewals", "0x11", 4000)
for i, init in (("way-a-loss", "any { s::initMboxLoss, s::initCaughtUp }"), ("way-a-moves-1", "s::initNoRestore")):
    for s in ("0x11", "0x22", "0x33"): form(i, s, 4000, init)
for s in ("0x8797", "0xa41f", "0x15b9", "0xd3af", "0xc921"): form("way-a-row-loss-1", s, 1500, 'm::initBegan("rowRestored")')
for p in ("rowLoss", "rowLossZero"):
    for s in ("0x77", "0x78"): form("way-a-row-loss-1", s, 1500, f'm::initRowLoss("{p}")')
open("/legion/scratch/tmp/p5work/seeds.txt", "w").write("".join("\t".join(map(str, r)) + "\n" for r in rows)); print(len(rows), "searches")
