"""series.py <drive document> <out dir>: rebuild the series of the recorded one-hour run at ten times from that document's tables, and the changed copies that the control judges."""
import copy, json, os, re, sys

text, out = open(sys.argv[1]).read(), sys.argv[2]
LIMIT = int(sys.argv[3]) if len(sys.argv) > 3 else 24 * 2**30  # production's memory limit of a server process, in bytes
os.makedirs(out, exist_ok=True)
part = text[text.index("## The drive alone at multiple 10 for an hour"):text.index("## The negative controls")]
documents = [{"at": a, "all": int(n), "drive": int(d)} for a, d, n in re.findall(r"^\| (20\S+Z) \| (\d+) \| (\d+) \| \d+%", part, re.M)]
readings = [{"at": a, "working_set": int(w), "limit": int(m)} for a, w, m in re.findall(r"^\| (20\S+Z) \| (\d{6,}) \| (\d{6,}) \| [\d.]+%", part, re.M)]
name = re.search(r"^\| (\S+) \| running \|", part, re.M).group(1)
first, last = re.search(r"Measured from (\S+) to (\S+),", part).groups()
run = {"schema": 1, "kind": "run", "source": "the tables of the recorded run", "cadence_s": {"memory": 15, "documents": 15}, "target": 350,
       "measured": {"from": first, "to": last},
       "drive": {"caller_prefix": "", "seeded_at": readings[0]["at"], "started": readings[0]["at"], "warmup_s": 300, "duration_s": 3600, "sockets": 490, "lines_missing": 0},
       "documents": documents, "processes": [{"name": name, "first": readings[0]["at"], "last": readings[-1]["at"], "ended": "running", "readings": readings}]}
assert len(documents) == len(readings) == 261, (len(documents), len(readings))
middle, above = readings[len(readings) // 2]["at"], LIMIT * 4 // 5 + 1


def write(label, limit=None, working_set=None):
    made = copy.deepcopy(run)
    for reading in made["processes"][0]["readings"]:
        if limit:
            reading["limit"] = limit
        if working_set and reading["at"] == middle:
            reading["working_set"] = working_set
    json.dump(made, open(f"{out}/{label}.json", "w"))


write("1-as-recorded")
write("2-production-limit", LIMIT)
write("3-one-reading-above", LIMIT, above)
write("4-one-reading-just-below", LIMIT, above - 1)
write("5-above-but-rig-limit", None, above)
judge = part[part.index("cadence: memory"):]
open(f"{out}/recorded-judge.txt", "w").write(judge[:judge.index("verdict: pass")] + "verdict: pass\n")
