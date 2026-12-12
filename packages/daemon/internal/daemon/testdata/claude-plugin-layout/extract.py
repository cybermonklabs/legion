#!/usr/bin/env python3
import hashlib
import json
from pathlib import Path
import sys

DEST = Path(__file__).resolve().parent
RUNS = (
    ("head", "49001597658", "150732529143", "16630409023", "6beed10234bba85f804eac8ddc1b9a1e57b65d69"),
    ("control", "49001957975", "150733559908", "16631150545", "01c1b5d370383b81e23bb50512939293536fcb2c"),
)
NAMES = ("A-new-older", "A-resumed-older", "C-new-head")


def sha(body):
    return hashlib.sha256(body).hexdigest()


def project(source, relative, entries, select=None, prefix=0):
    original = (source / relative).read_bytes()
    retained = []
    offset = 0
    for number, line in enumerate(original.splitlines(keepends=True), 1):
        if select is None or offset < prefix or select(line):
            retained.append((number, line))
        offset += len(line)
    body = b"".join(line for _, line in retained)
    target = DEST / source.name.removesuffix("-capture") / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(body)
    entries.append({
        "file": relative, "source": str(source / relative),
        "sourceBytes": len(original), "sourceSHA256": sha(original),
        "sourceLines": [number for number, _ in retained] if select else "all",
        "fixtureBytes": len(body), "fixtureSHA256": sha(body),
        "extraction": "verbatim" if select is None else "concatenate selected complete source lines, preserving bytes and order",
        **({"verbatimPrefixBytes": prefix} if prefix else {}),
    })
    return body


def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: extract.py <head-capture-directory> <control-capture-directory>")
    for source_arg, (arm, run, job, artifact, head) in zip(sys.argv[1:], RUNS):
        source = Path(source_arg).resolve()
        if source.name != arm + "-capture":
            raise SystemExit("source directory must be named " + arm + "-capture")
        entries = []
        run_body = project(source, "run.json", entries)
        run_record = json.loads(run_body)
        if run_record["head"] != head or run_record["runID"] != run:
            raise SystemExit("capture identity does not match approved source: " + arm)
        for image in ("older", "head"):
            project(source, "images/" + image + "/cri-identity.json", entries)
        project(source, "images/older/hooks.json", entries)
        for name in NAMES:
            directory = "launches/" + name + "/"
            capture = json.loads(project(source, directory + "capture.json", entries))
            for file in ("metadata.json", "argv.nul"):
                project(source, directory + file, entries)
                project(source, directory + file + ".command.json", entries)
            project(source, directory + "debug.log", entries, lambda line: any(word in line for word in (
                b"Read hooks.json for plugin legion ", b"Read hooks.json for plugin claude-envoy ",
                b"Hooks: mcp_tool calling ", b'"Hook ', b"Hooks: Stop [",
            )))
            project(source, directory + "debug.log.command.json", entries)
            boundary = capture.get("podLogBeforeBytes", 0)
            if boundary:
                original = (source / (directory + "pod.log")).read_bytes()
                prefix = (source / "A-resumed-older-before-pod.log").read_bytes()
                if len(prefix) != boundary or sha(prefix) != capture["podLogBeforeSHA256"] or original[:boundary] != prefix:
                    raise SystemExit("pre-resume pod log is not the captured prefix")
                project(source, "A-resumed-older-before-pod.log.command.json", entries)
            project(source, directory + "pod.log", entries, lambda line: any(word in line for word in (
                b"implementer: [claude-bridge] started ", b"implementer: agent_start", b"implementer: agent_end",
            )), boundary)
            project(source, directory + "pod.log.command.json", entries)
        provenance = {
            "runID": run, "jobID": job, "artifactID": artifact, "head": head,
            "artifactName": "e2e-claude-plugin-layout-kind-" + run + "-1",
            "olderImage": run_record["olderImage"], "headImage": run_record["headImage"],
            "extractCommand": "prlimit --as=2147483648 python3 packages/daemon/internal/daemon/testdata/claude-plugin-layout/extract.py " + " ".join(str(Path(arg).resolve()) for arg in sys.argv[1:]),
            "projection": "Debug logs retain every load, MCP-hook invocation and hook-result line the reader classifies. Pod logs retain bridge identity and turn events; resumed logs additionally retain the entire original pre-resume prefix unchanged so capture.json's byte boundary and SHA-256 still apply. No timestamp, argv word, identity or capture association is rewritten. Tests alone create deliberate negative mutations.",
            "files": entries,
        }
        (DEST / arm / "provenance.json").write_text(json.dumps(provenance, indent=2) + "\n")
        print(arm + ": extracted " + str(len(entries)) + " files from run " + run)


if __name__ == "__main__":
    main()
