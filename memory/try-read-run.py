"""try-read-run.py <out dir>: read-run.py over made readings of two web servers and two workers: one good run, and one fault a time that it must find."""
import copy, json, os, subprocess, sys

out, here = sys.argv[1], os.path.dirname(os.path.abspath(__file__))
os.makedirs(out, exist_ok=True)
WEB, WORKER = 24 * 2**30, 47 * 2**30


def process(name, limit, used):
    readings = [{"at": f"2027-01-02T10:{m:02d}:{s:02d}Z", "working_set": used, "limit": limit} for m in range(60) for s in (0, 15, 30, 45)]
    return {"name": name, "first": readings[0]["at"], "last": readings[-1]["at"], "ended": "running", "readings": readings}


good = {"measured": {"from": "2027-01-02T10:00:00Z", "to": "2027-01-02T11:00:00Z"},
        "processes": [process("run-dispatch-68974cd6f5-aaaaa", WEB, WEB // 2), process("run-dispatch-68974cd6f5-bbbbb", WEB, WEB // 2),
                      process("run-dispatch-worker-556dd4b6ff-ccccc", WORKER, WEB), process("run-dispatch-worker-556dd4b6ff-ddddd", WORKER, WEB)]}
drive = {"documents": [0] * 350, "sockets": [0] * 490, "closes": {}, "connect_failures": 0}
cases = {"good": (0, lambda s, d: None),
         "web server one byte above 80%": (1, lambda s, d: s["processes"][0]["readings"][99].update(working_set=WEB * 4 // 5 + 1)),
         "web server one byte below": (0, lambda s, d: s["processes"][0]["readings"][99].update(working_set=WEB * 4 // 5)),
         "worker above 80%": (1, lambda s, d: s["processes"][3]["readings"][99].update(working_set=WORKER * 4 // 5 + 1)),
         "web server with a worker's limit": (1, lambda s, d: [r.update(limit=WORKER) for r in s["processes"][0]["readings"]]),
         "restart": (1, lambda s, d: s["processes"][1].update(ended="restart")),
         "a worker is missing": (1, lambda s, d: s["processes"].pop()),
         "a fifth process of no kind": (1, lambda s, d: s["processes"].append(process("other-1", WEB, 1))),
         "a reading is missing": (1, lambda s, d: s["processes"][2]["readings"][7].update(working_set=None)),
         "a refused page": (1, lambda s, d: d["closes"].update({"4503": 1})),
         "59 minutes": (1, lambda s, d: s["measured"].update(to="2027-01-02T10:59:00Z"))}
bad = 0
for name, (want, change) in cases.items():
    s, d = copy.deepcopy(good), copy.deepcopy(drive)
    change(s, d)
    json.dump(s, open(f"{out}/series.json", "w")); json.dump(d, open(f"{out}/open-docs.json", "w"))
    run = subprocess.run([sys.executable, "-I", f"{here}/read-run.py", "--open-docs", f"{out}/open-docs.json", "--series", f"{out}/series.json",
                          "--kind", "web", r"-dispatch-(?!worker-)", str(WEB), "2", "--kind", "worker", "-dispatch-worker-", str(WORKER), "2"], capture_output=True, text=True)
    lines = [l for l in run.stdout.splitlines() if l.startswith("FINDING")]
    bad |= run.returncode != want or len(lines) != want
    print(f"{name}: exit {run.returncode}, want {want}; {lines or ''}{run.stderr[-300:]}")
raise SystemExit(bad)
