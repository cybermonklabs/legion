"""Summarizes one `go test -json` output. Usage: python3 -I summarize.py <file> <label>
Prints one STATUS line: BUILD-FAILED, RED (failing tests, or a package that failed without a
failing test), UNKNOWN (no test ran) or GREEN, with counts, then up to 3 message lines per failing
test."""
import json
import sys

path, label = sys.argv[1], sys.argv[2]
status = {}
outputs = {}
pkg_fail = []
build_fail = False
other = []
for raw in open(path, errors="replace"):
    raw = raw.rstrip("\n")
    try:
        ev = json.loads(raw)
    except ValueError:
        other.append(raw)
        if "[build failed]" in raw or "setup failed" in raw:
            build_fail = True
        continue
    if not isinstance(ev, dict):
        continue
    action, test = ev.get("Action"), ev.get("Test")
    if action == "build-fail":
        build_fail = True
    if action == "build-output":
        other.append(ev.get("Output", "").rstrip("\n"))
    if action == "output":
        text = ev.get("Output", "")
        if "[build failed]" in text or "[setup failed]" in text:
            build_fail = True
        if test:
            outputs.setdefault(test, []).append(text.rstrip("\n"))
    if action in ("pass", "fail", "skip"):
        if test:
            status[test] = action
        elif action == "fail":
            pkg_fail.append(ev.get("Package", "?"))
top = {t: s for t, s in status.items() if "/" not in t}
sub = {t: s for t, s in status.items() if "/" in t}
failed = sorted(t for t, s in status.items() if s == "fail")
counts = "top pass=%d fail=%d skip=%d; sub pass=%d fail=%d" % (
    sum(s == "pass" for s in top.values()), sum(s == "fail" for s in top.values()), sum(s == "skip" for s in top.values()),
    sum(s == "pass" for s in sub.values()), sum(s == "fail" for s in sub.values()))
if build_fail:
    verdict = "BUILD-FAILED"
elif failed:
    verdict = "RED"
elif pkg_fail:
    verdict = "RED(package failed with no failing test: %s)" % ",".join(pkg_fail)
elif not top:
    verdict = "UNKNOWN(no test ran)"
else:
    verdict = "GREEN"
print("[%s] STATUS %s %s failed=%s" % (label, verdict, counts, ",".join(failed) if failed else "-"))
skipped = sorted(t for t, s in top.items() if s == "skip")
if skipped:
    print("[%s] skipped=%s" % (label, ",".join(skipped)))
for t in failed:
    lines = [l for l in outputs.get(t, []) if (".go:" in l or "panic" in l) and "--- FAIL" not in l][:3]
    for l in lines:
        print("[%s] msg %s: %s" % (label, t, l.strip()[:400]))
if build_fail or (pkg_fail and not failed):
    for l in other[-15:]:
        print("[%s] out %s" % (label, l[:400]))
    if pkg_fail and not failed:
        for t, ls in list(outputs.items())[-3:]:
            for l in ls[-5:]:
                print("[%s] out %s: %s" % (label, t, l[:400]))
