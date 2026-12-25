# Scratch only, never merged: spliced by scratch-10266-timing.sh into a copy of
# jj-pin-attestation.test.sh, before its summary, as the body of `python3 - <log> <total ms>`.
import collections
import sys

log, total = sys.argv[1], int(sys.argv[2])
cases, steps, archives, execs = [], [], [], []
with open(log, encoding="utf-8", errors="replace") as handle:
    for line in handle:
        fields = line.rstrip("\n").split("\t")
        kind, rest = fields[0], fields[1:]
        if kind == "CASE":
            cases.append((int(rest[0]), rest[1]))
        elif kind == "STEP":
            steps.append((int(rest[0]), rest[1], rest[2], rest[3]))
        elif kind == "ARCHIVE":
            archives.append((int(rest[0]), rest[1], rest[2], rest[3]))
        elif kind == "EXEC":
            execs.append((rest[0], int(rest[1]), rest[2], rest[3], rest[4] if len(rest) > 4 else ""))


def out(text=""):
    print(f"PROFILE {text}")


out(f"whole harness: {total} ms")
runs_in = collections.Counter(case for _, kind, _, case in steps if kind == "run_script")
out()
out("case groups, slowest first: ms, share, script runs, label")
for ms, label in sorted(cases, reverse=True):
    out(f"  {ms:6d} {100 * ms / total:5.1f}% {runs_in[label]:3d}  {label[:150]}")

script_ms = [ms for ms, kind, _, _ in steps if kind == "run_script"]
outer = collections.defaultdict(int)
pending = None
for ms, kind, name, case in steps:
    if kind == "run_script":
        pending = (ms, name)
        continue
    nested = pending[0] if pending and pending[1] == name else 0
    outer[kind] += ms - nested
    pending = None
out()
out(f"script runs: {len(script_ms)}, {sum(script_ms)} ms, mean {sum(script_ms) // max(len(script_ms), 1)} ms")
out(f"harness work around them (run_case, rerun, hide, hide_rows, less their script run): " + ", ".join(f"{kind} {ms} ms" for kind, ms in outer.items()))
out("slowest script runs: ms, name, case")
for ms, kind, name, case in sorted((s for s in steps if s[1] == "run_script"), reverse=True)[:12]:
    out(f"  {ms:6d} {name}  [{case[:80]}]")

built = [a for a in archives if a[1] == "built"]
cached = [a for a in archives if a[1] == "cached"]
out()
out(f"archive(): {len(built)} built, {sum(a[0] for a in built)} ms; {len(cached)} cached, {sum(a[0] for a in cached)} ms")

if execs:
    def python_class(what):
        args = what.split(" [")[0].split()
        if "[LINE_READER]" in what:
            return "jj-pin-attestation.sh: decision (line reader)"
        if "[CI_TOOLS_ROW]" in what:
            return "ci-tools.sh: ci_tools_row (PyYAML)"
        if "[CI_TOOLS_SECOND]" in what:
            return "ci-tools.sh: second-source names"
        if args[:2] == ["-I", "-"]:
            return "jj-pin-attestation.sh: member_check"
        if args[:1] == ["-"] and "/releases/" in what:
            return "harness: archive build"
        return f"other: {what[:50]}"

    out()
    out("process starts: tool, where, count, total ms, mean ms (gh includes its own jq and sha256sum)")
    groups = collections.defaultdict(list)
    for tool, ms, case, step, what in execs:
        where = "script run" if step.startswith("run_script") else "harness"
        label = python_class(what) if tool == "python3" else tool
        groups[(label, where)].append(ms)
    for (label, where), values in sorted(groups.items(), key=lambda item: -sum(item[1])):
        out(f"  {label:48s} {where:10s} {len(values):5d} {sum(values):7d} {sum(values) // len(values):5d}")
    per_run = collections.Counter(tool for tool, _, _, step, _ in execs if step.startswith("run_script"))
    out("starts per script run: " + ", ".join(f"{tool} {count / max(len(script_ms), 1):.1f}" for tool, count in per_run.most_common()))
