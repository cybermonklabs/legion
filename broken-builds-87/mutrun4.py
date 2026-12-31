#!/usr/bin/env python3
"""mutrun3.py TREE OUT.jsonl MUT.json [ids...]: build each broken build as an overlay and run its package, JOBS at a time.

One line per entry in OUT: id, verdict, the tests that failed, and the first lines of the named test's failure.
Verdicts: FOUND (the named test fails), ELSEWHERE (another test fails), MISSED (all pass), PANIC, HANG,
BUILD (does not compile or vet), TEXT (an old text is not unique), NONE (no edits given).
"""
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

tree, out, muts, only = Path(sys.argv[1]), Path(sys.argv[2]), Path(sys.argv[3]), set(sys.argv[4:])
pkg = tree / "packages/envoy"
skip = os.environ.get("SKIP", "TestEveryFaultRun")
runs = ["-test.run", os.environ["RUN"]] if os.environ.get("RUN") else []
env = {**os.environ, "GOFLAGS": "-p=2", "GOWORK": "off"}


def run(entry):
    if not entry["edits"]:
        return {"verdict": "NONE"}
    tags = ["-tags", entry["tags"]] if entry.get("tags") else []
    with tempfile.TemporaryDirectory() as d:
        texts, replace = {}, {}
        for e in entry["edits"]:
            path = tree / e["file"]
            if path not in texts and not path.exists():
                return {"verdict": "TEXT", "detail": f"{e['file']} is gone"}
            text = texts.get(path) or path.read_text()
            if text.count(e["old"]) != 1:
                return {"verdict": "TEXT", "detail": f"{e['file']}: {text.count(e['old'])} times: {e['old'][:80]!r}"}
            texts[path] = text.replace(e["old"], e["new"])
        for i, (path, text) in enumerate(texts.items()):
            f = Path(d) / f"{i}_{path.name}"
            f.write_text(text)
            replace[str(path)] = str(f)
        overlay = Path(d) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": replace}))
        binary = Path(d) / "m.test"
        name = entry.get("pkg") or ("natsdial" if all("/natsdial/" in e["file"] for e in entry["edits"]) else "nativeclient")
        b = subprocess.run(["go", "test", "-c", "-vet=off", "-overlay", str(overlay), *tags, "-o", str(binary), "./" + name], cwd=pkg, env=env, capture_output=True, text=True)
        if b.returncode or not binary.exists():
            return {"verdict": "BUILD", "detail": (b.stdout + b.stderr)[-600:]}
        got = play(entry, binary, name, ["-test.run", entry["test"]])
        if got["verdict"] != "FOUND" and not os.environ.get("NAMED_ONLY"):
            got = {**play(entry, binary, name, runs), "named": got["verdict"]}
        return got


def play(entry, binary, name, runs):
    try:
        r = subprocess.run([str(binary), "-test.v", "-test.timeout=280s", f"-test.skip={skip}", *runs], cwd=pkg / name, capture_output=True, text=True, timeout=300)
    except subprocess.TimeoutExpired:
        return {"verdict": "HANG", "detail": "300 seconds"}
    text = r.stdout + r.stderr
    failed = re.findall(r"(?m)^--- FAIL: (\S+)", text)
    tops = [p.strip("()").split("/")[0] for p in entry["test"].split("|")]
    named = [t for t in failed if any(re.search(p, t) for p in tops)]
    if re.search(r"(?m)^panic: ", text):
        kind = re.search(r"(?m)^panic: .*", text)[0][:200]
        return {"verdict": "HANG" if "timed out" in kind else "PANIC", "failed": failed, "detail": kind, "log": text[-3000:]}
    detail = ""
    if named:
        at = text.find(f"--- FAIL: {named[0]}")
        lines = [l.strip() for l in text.splitlines() if re.match(r"\s+\w+_test\.go:\d+: ", l)]
        block = text[max(0, text.rfind(f"=== RUN   {named[0]}", 0, at)):at + 1500]
        lines = [l.strip()[:260] for l in block.splitlines() if re.match(r"\s+\w+_test\.go:\d+: ", l)] or lines[:3]
        detail = " || ".join(lines[:3])
    return {"verdict": "FOUND" if named else "ELSEWHERE" if failed else "MISSED", "failed": failed, "detail": detail}


from concurrent.futures import ThreadPoolExecutor

entries = [e for e in json.loads(muts.read_text()) if not only or e["id"] in only]
with out.open("a") as f, ThreadPoolExecutor(max_workers=int(os.environ.get("JOBS", "1"))) as pool:
    for entry, got in zip(entries, pool.map(run, entries)):
        result = {"id": entry["id"], "case": entry["case"], "broken": entry["broken"][:200], "test": entry["test"], **{k: v for k, v in got.items() if k != "log"}}
        f.write(json.dumps(result) + "\n")
        f.flush()
        print(result["id"], result["verdict"], ",".join(result.get("failed", []))[:120], "|", result.get("detail", "")[:160].replace("\n", " "), flush=True)
