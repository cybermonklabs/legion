#!/usr/bin/env python3
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

PACKAGE = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"
SOURCE = Path(__file__).resolve().parent
PLAN = json.loads((SOURCE / "manifest.json").read_text())
HEAD, BASE, OUT, SCRATCH = map(Path, sys.argv[1:])
ROOTS = {"base": BASE, "head": HEAD}
ENV = os.environ.copy()


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def save(path, value):
    path.write_text(json.dumps(value, indent=2, ensure_ascii=False) + "\n")


def sha(path):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def require(condition, message):
    if not condition:
        raise ValueError(message)


def run(argv, cwd, name, required=True, stdin=None):
    prefix = OUT / name
    prefix.parent.mkdir(parents=True, exist_ok=True)
    started = now()
    with prefix.with_suffix(".stdout").open("wb") as stdout, prefix.with_suffix(".stderr").open("wb") as stderr:
        result = subprocess.run([str(arg) for arg in argv], cwd=cwd, env=ENV,
                                stdin=stdin, stdout=stdout, stderr=stderr)
    record = {"argv": [str(arg) for arg in argv], "cwd": str(cwd), "started": started,
              "finished": now(), "native_returncode": result.returncode,
              "signal": -result.returncode if result.returncode < 0 else None}
    save(prefix.with_suffix(".command.json"), record)
    print(f"{name}: native returncode {result.returncode}", flush=True)
    if required and result.returncode != 0:
        raise subprocess.CalledProcessError(result.returncode, argv)
    return record, prefix.with_suffix(".stdout").read_text(errors="replace")


def text(argv, cwd, name):
    return run(argv, cwd, name)[1].strip()


def identities():
    result = {}
    for label, root in ROOTS.items():
        require(text(["git", "rev-parse", "HEAD"], root, f"sources/{label}-commit") == PLAN[label],
                f"{label} checkout is not the exact pinned commit")
        tree = text(["git", "rev-parse", "HEAD^{tree}"], root, f"sources/{label}-tree")
        if label == "head":
            require(tree == PLAN["current_ci"]["head_and_merge_tree"], "head tree differs from the recorded CI tree")
        files = {}
        for index, (path, expected) in enumerate((PLAN["harness_git_blobs"] | PLAN["pin_git_blobs"]).items()):
            blob = text(["git", "hash-object", path], root, f"sources/{label}-blob-{index}")
            require(blob == expected, f"{label}/{path} differs from its pinned blob")
            files[path] = {"git_blob": blob, "sha256": sha(root / path)}
        result[label] = {"commit": PLAN[label], "tree": tree, "files": files}
    save(OUT / "sources.json", result)
    return result


def prepare_tools():
    for path in ("tools", "llvm"):
        (SCRATCH / path).mkdir()
    ENV["DOCKER_CONFIG"] = str(SCRATCH / "config" / "docker")
    ENV["GOFLAGS"] = "-mod=readonly"
    ENV["CGO_ENABLED"] = "1"
    ENV["CC"] = str(SCRATCH / "llvm/bin/clang")
    ENV["CXX"] = str(SCRATCH / "llvm/bin/clang++")
    ENV["CGO_CXXFLAGS"] = "-O2 -g -nostdinc++"
    ENV["CGO_LDFLAGS"] = "-O2 -g -fuse-ld=lld -nostdlib++"
    require(text(["go", "version"], HEAD, "tools/go-version").split()[2] == PLAN["pins"]["go"], "Go pin mismatch")
    require(text(["go", "env", "GOHOSTARCH"], HEAD, "tools/go-arch") == "arm64", "Go is not native ARM64")
    require(text(["bun", "--version"], HEAD, "tools/bun-version") == PLAN["pins"]["bun"], "Bun pin mismatch")
    archive = SCRATCH / "crane.tar.gz"
    run(["bash", "-c", 'source "$1/.github/scripts/ci-tools.sh"; ci_tools_fetch crane-aarch64 "$2"',
         "cpu-pair-crane", HEAD, archive], HEAD, "tools/crane-fetch")
    require(sha(archive) == PLAN["pins"]["crane_arm64_archive_sha256"], "crane archive pin mismatch")
    run(["tar", "-xzf", archive, "-C", SCRATCH / "tools", "crane"], HEAD, "tools/crane-extract")
    crane = SCRATCH / "tools/crane"
    image = PLAN["pins"]["llvm_image"]
    manifest = json.loads(text([crane, "manifest", "--platform", "linux/arm64", image], HEAD, "tools/llvm-manifest"))
    layer = manifest["layers"][-1]["digest"]
    require(re.fullmatch(r"sha256:[0-9a-f]{64}", layer), "invalid LLVM layer digest")
    layer_file = SCRATCH / "llvm.tar.gz"
    with layer_file.open("wb") as dest, (OUT / "tools/llvm-blob.stderr").open("wb") as stderr:
        started = now()
        result = subprocess.run([str(crane), "blob", image.split("@")[0] + "@" + layer],
                                env=ENV, stdout=dest, stderr=stderr)
    save(OUT / "tools/llvm-blob.command.json", {"started": started, "finished": now(),
         "image": image, "layer": layer, "native_returncode": result.returncode})
    if result.returncode:
        raise subprocess.CalledProcessError(result.returncode, "crane blob")
    require("sha256:" + sha(layer_file) == layer, "LLVM blob hash mismatch")
    run(["tar", "-xzf", layer_file, "--strip-components=2", "-C", SCRATCH / "llvm", "opt/llvm"], HEAD, "tools/llvm-extract")
    tools = {"llvm_image": image, "llvm_layer": layer, "llvm_platform": "linux/arm64", "binary_sha256": {}}
    for label, ref in (("llvm", image), ("bun", image.split("@")[0] + "@" + PLAN["pins"]["bun_image_index"]),
                       ("go", image.split("@")[0] + "@" + PLAN["pins"]["go_image_index"])):
        tools[label + "_arm64_image_digest"] = text([crane, "digest", "--platform", "linux/arm64", ref], HEAD, f"tools/{label}-arm64-digest")
    test2json = SCRATCH / "tools/test2json"
    run(["go", "build", "-o", test2json, "cmd/test2json"], HEAD, "tools/test2json-build")
    ENV["CPU_PAIR_TEST2JSON"] = str(test2json)
    binaries = [Path(shutil.which("go")), Path(shutil.which("bun")), crane, test2json]
    binaries += [SCRATCH / "llvm/bin" / name for name in ("clang", "clang++", "ld.lld", "llvm-ar")]
    binaries += [Path(text(["go", "tool", "-n", name], HEAD, f"tools/go-tool-{name}")) for name in ("compile", "link")]
    for path in binaries:
        tools["binary_sha256"][str(path)] = sha(path)
    run([ENV["CC"], "--version"], HEAD, "tools/clang-version")
    run([SCRATCH / "llvm/bin/ld.lld", "--version"], HEAD, "tools/lld-version")
    save(OUT / "toolchain.json", tools)
    save(OUT / "build-environment.json", {key: ENV.get(key) for key in (
        "CGO_ENABLED", "CC", "CXX", "CGO_CXXFLAGS", "CGO_LDFLAGS", "GOFLAGS", "GOTOOLCHAIN",
        "GOMAXPROCS", "GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR", "HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME")})


def compile_trees():
    binaries = {}
    modules = {}
    for label, root in ROOTS.items():
        require((root / ".bun-version").read_text().strip() == PLAN["pins"]["bun"], f"{label} Bun source pin mismatch")
        require((root / "go.work").read_text().splitlines()[0] == "go 1.27.3", f"{label} Go source pin mismatch")
        run(["bun", "install", "--frozen-lockfile", "--ignore-scripts", "--filter", "./", "--filter",
             "./packages/proof-editor", "--filter", "./packages/contracts"], root, f"build/{label}-bun-install")
        run(["bun", "packages/proof-editor/scripts/build-engine-bundle.ts"], root, f"build/{label}-engine-bundle")
        bundle = root / "packages/envoy/internal/dispatch/mdengine/engine.js"
        save(OUT / f"build/{label}-bundle.json", {"path": str(bundle), "sha256": sha(bundle)})
        selected = {}
        for index, (module_key, version_key) in enumerate((("v8_go_module", "v8_go_module_version"),
                                                         ("v8_arm64_module", "v8_arm64_module_version"))):
            module = PLAN["pins"][module_key]
            data = json.loads(text(["go", "list", "-m", "-json", module], root, f"build/{label}-v8-selected-{index}"))
            require(data["Version"] == PLAN["pins"][version_key] and "Replace" not in data, f"{label} V8 module pin mismatch")
            downloaded = json.loads(text(["go", "mod", "download", "-json", module + "@" + data["Version"]], root,
                                         f"build/{label}-v8-download-{index}"))
            selected[module] = {"version": data["Version"], "go_sum": downloaded["Sum"],
                                "zip_sha256": sha(Path(downloaded["Zip"]))}
        modules[label] = selected
        binary = SCRATCH / f"pmdoc-{label}.test"
        run(["go", "test", "-c", "-p=2", "-o", binary, "./internal/dispatch/pmdoc"], root / "packages/envoy", f"build/{label}-compile")
        run(["go", "version", "-m", binary], root, f"build/{label}-binary-info")
        run(["ldd", binary], root, f"build/{label}-dynamic-libraries")
        save(OUT / f"build/{label}-binary.json", {"path": str(binary), "sha256": sha(binary)})
        binaries[label] = binary
    require(modules["base"] == modules["head"], "base and head V8 runtime bytes differ")
    save(OUT / "v8-modules.json", modules)
    return binaries


DURATION = re.compile(r"([0-9]+(?:\.[0-9]+)?)(ns|µs|μs|us|ms|s|m|h)")


def seconds(value):
    units = {"ns": 1e-9, "µs": 1e-6, "μs": 1e-6, "us": 1e-6, "ms": 1e-3, "s": 1, "m": 60, "h": 3600}
    parts = list(DURATION.finditer(value))
    require("".join(match[0] for match in parts) == value, "unrecognized Go duration: " + value)
    return sum(float(match[1]) * units[match[2]] for match in parts)


def observe(label, leaf, binary, sequence):
    stem = f"runs/{sequence:02d}-{label}-{leaf['id']}"
    root = ROOTS[label]
    argv = [binary, "-test.run=" + leaf["filter"], "-test.count=1", "-test.parallel=1", "-test.timeout=20m", "-test.v=test2json"]
    record, stdout = run(argv, root / "packages/envoy/internal/dispatch/pmdoc", stem, required=False)
    with (OUT / stem).with_suffix(".stdout").open("rb") as stream:
        converted, jsonl = run([ENV["CPU_PAIR_TEST2JSON"], "-t", "-p", PACKAGE], root, stem + "-json", required=False, stdin=stream)
    json_path = OUT / (stem + ".jsonl")
    json_path.write_text(jsonl)
    events = [json.loads(line) for line in jsonl.splitlines()]
    starts = [event for event in events if event.get("Action") == "run"]
    allowed = {leaf["test"].split("/")[0], "/".join(leaf["test"].split("/")[:2]), leaf["test"]}
    exact_starts = [event for event in starts if event.get("Test") == leaf["test"]]
    terminals = [event for event in events if event.get("Test") == leaf["test"] and event.get("Action") in ("pass", "fail", "skip")]
    stderr = (OUT / stem).with_suffix(".stderr").read_text(errors="replace")
    combined = stdout + stderr
    incomplete = re.search(r"testwait:|deadline exceeded|test timed out|--- SKIP:|no tests to run", combined, re.I)
    pattern = re.compile(re.escape("engine CPU: " + leaf["measurement_name"] + ": ") +
                         r"(\d+) units, (\d+) bytes: ([^,\s]+), elapsed ([^\s]+)")
    measurements = []
    seen = set()
    for match in pattern.finditer(stdout):
        reading = (int(match[1]), int(match[2]), match[3], match[4])
        if reading in seen:
            continue
        seen.add(reading)
        measurements.append({"units": reading[0], "bytes": reading[1], "cpu": reading[2], "elapsed": reading[3],
                             "cpu_seconds": seconds(reading[2]), "raw": match[0]})
    for previous, current in zip(measurements, measurements[1:]):
        current["ratio_to_previous_logged_cpu"] = current["cpu_seconds"] / previous["cpu_seconds"]
    failure_pattern = re.compile(re.escape(leaf["measurement_name"]) + r": the CPU time grew ([0-9.]+) times, from ([^\s]+) at (\d+) units to ([^\s]+) at (\d+) units, want at most 2\.5 times")
    failures = list(dict.fromkeys(match[0] for match in failure_pattern.finditer(stdout)))
    valid = (converted["native_returncode"] == 0 and len(exact_starts) == 1 and len(terminals) == 1
             and all(event.get("Test") in allowed for event in starts) and not incomplete and len(measurements) >= 2)
    terminal = terminals[0]["Action"] if len(terminals) == 1 else None
    if valid and terminal == "pass" and record["native_returncode"] == 0 and not failures:
        outcome = "pass"
    elif valid and terminal == "fail" and record["native_returncode"] == 1 and len(failures) == 1:
        outcome = "cpu-growth-fail"
    else:
        outcome = "unknown"
    observation = {"sequence": sequence, "tree": label, "commit": PLAN[label], "leaf": leaf,
                   "native_returncode": record["native_returncode"], "signal": record["signal"],
                   "outcome": outcome, "leaf_start_count": len(exact_starts), "leaf_terminal": terminal,
                   "deadline_or_skip": incomplete[0] if incomplete else None,
                   "measurements": measurements, "harness_failure_lines": failures,
                   "attempts": PLAN["attempts"], "raw_prefix": stem,
                   "ratios_note": "Consecutive logged CPU values are retained values. The harness can remeasure the prior size without logging its replacement; its explicit failure ratio is authoritative."}
    save(OUT / (stem + ".observation.json"), observation)
    return observation


def main():
    require(os.uname().machine in ("aarch64", "arm64"), "native ARM64 is required")
    OUT.mkdir(parents=True, exist_ok=True)
    require(not any(OUT.iterdir()), "refusing to overwrite an earlier allocation's evidence")
    save(OUT / "requested-manifest.json", PLAN)
    save(OUT / "status.json", {"status": "SETUP", "started": now(), "label": PLAN["label"]})
    identities()
    run(["lscpu"], HEAD, "hardware/lscpu")
    run(["lscpu", "--json"], HEAD, "hardware/lscpu-json")
    run(["uname", "-a"], HEAD, "hardware/uname")
    for source in ("/proc/cpuinfo", "/proc/self/status", "/sys/fs/cgroup/cpu.max", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/cpuset.cpus.effective"):
        path = Path(source)
        (OUT / ("hardware/" + source.strip("/").replace("/", "-"))).write_text(path.read_text() if path.exists() else "unavailable\n")
    prepare_tools()
    binaries = compile_trees()
    leaves = {leaf["id"]: leaf for leaf in PLAN["leaves"]}
    observations = []
    for sequence, (label, leaf_id) in enumerate(PLAN["order"], 1):
        observations.append(observe(label, leaves[leaf_id], binaries[label], sequence))
    interpretations = []
    for leaf in PLAN["leaves"]:
        pair = {item["tree"]: item["outcome"] for item in observations if item["leaf"]["id"] == leaf["id"]}
        base, head = pair["base"], pair["head"]
        if base == head == "cpu-growth-fail":
            meaning = "Predecessor also fails this predicate on this hardware. This does not rule out additional head cost."
        elif base == "pass" and head == "cpu-growth-fail":
            meaning = "Candidate-only failure: regression signal requiring source/cost investigation, not causal proof."
        elif base == head == "pass":
            meaning = "Both pass off CI. Neoverse-N2 CI failure remains unresolved; this proves neither runner flakiness nor a CI pass."
        elif "unknown" in pair.values():
            meaning = "Incomplete or invalid measurement: unresolved. No deadline, skip, missing leaf or non-CPU failure counts as a pass."
        else:
            meaning = "Predecessor-only CPU failure on this hardware. No exact-head CI conclusion follows."
        interpretations.append({"leaf": leaf["id"], "base": base, "head": head, "interpretation": meaning})
    identities()
    code = next((128 - item["native_returncode"] if item["native_returncode"] < 0 else item["native_returncode"]
                 for item in observations if item["native_returncode"] != 0), 0)
    if code == 0 and any(item["outcome"] == "unknown" for item in observations):
        code = 2
    save(OUT / "summary.json", {"status": "MEASURED", "label": PLAN["label"], "observations": observations,
                                "interpretations": interpretations, "diagnostic_exit": code,
                                "required_check": "Exact-head CI remains required; no off-CI result replaces it."})
    save(OUT / "status.json", {"status": "MEASURED", "finished": now(), "diagnostic_exit": code})
    print(json.dumps(interpretations, ensure_ascii=False, indent=2), flush=True)
    return code


if __name__ == "__main__":
    try:
        exit_code = main()
    except (ValueError, OSError, KeyError, subprocess.CalledProcessError) as error:
        exit_code = error.returncode if isinstance(error, subprocess.CalledProcessError) and error.returncode > 0 else 2
        if OUT.is_dir():
            save(OUT / "setup-failure.json", {"status": "UNKNOWN", "finished": now(), "error": str(error), "exit": exit_code})
        print(f"cpu-pair-arm64: {error}", file=sys.stderr)
    sys.exit(exit_code)
