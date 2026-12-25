#!/usr/bin/env python3
import errno
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import traceback

R = "384a787b77aa22c32061a83478634507fa23fa8a"
BAZEL_SHA256 = "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa"
OUTPUT = b"cache-mutability-probe\n"
CASES = ("readonly-symlink", "writable-symlink", "writable-copy")
SOURCES = [
    f"https://github.com/cybermonklabs/legion/blob/{R}/tools/moves/internal/sealedbazel/sealedbazel.go#L75-L78",
    f"https://github.com/cybermonklabs/legion/blob/{R}/tools/moves/internal/sealedbazel/sealedbazel.go#L171-L188",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/remote/disk/DiskCacheClient.java#L116-L151",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/remote/disk/DiskCacheClient.java#L262-L270",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/remote/RemoteSpawnCache.java#L206-L217",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/protobuf/spawn.proto#L164-L200",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/skyframe/WorkspaceFileFunction.java#L195-L241",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/bazel/rules/tools.WORKSPACE#L1-L11",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/packages/WorkspaceFactory.java#L307-L319",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/bazel/rules/BazelRulesModule.java#L575-L590",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/skyframe/BzlLoadFunction.java#L1058-L1105",
    "https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/bazel/rules/genrule/BazelGenRuleRule.java#L30-L48",
]


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def inventory(root):
    entries = []
    for path in sorted(root.rglob("*")):
        info = path.lstat()
        kind = "symlink" if path.is_symlink() else "directory" if path.is_dir() else "file"
        require(kind != "file" or stat.S_ISREG(info.st_mode), f"Unsupported cache entry: {path}")
        item = {"path": str(path.relative_to(root)), "kind": kind,
                "mode": stat.S_IMODE(info.st_mode), "mtime_ns": info.st_mtime_ns,
                "uid": info.st_uid, "gid": info.st_gid, "device": info.st_dev,
                "inode": info.st_ino}
        if kind != "directory":
            referent = path.stat()
            item.update(size=referent.st_size, sha256=sha256(path),
                        referent_mode=stat.S_IMODE(referent.st_mode),
                        referent_mtime_ns=referent.st_mtime_ns)
        if kind == "symlink":
            item.update(link=os.readlink(path), resolved=str(path.resolve(strict=True)))
        entries.append(item)
    return entries


def contents(entries):
    return [{"path": e["path"], "kind": "directory" if e["kind"] == "directory" else "file",
             "mode": e["mode"] if e["kind"] == "directory" else e["referent_mode"],
             **({} if e["kind"] == "directory" else {"size": e["size"], "sha256": e["sha256"]})}
            for e in entries]


def invoke(argv, cwd, env, evidence, name, timeout=180):
    save(evidence / f"{name}-argv.json", {"argv": list(map(str, argv)), "cwd": str(cwd), "env": env})
    with (evidence / f"{name}.stdout").open("wb") as stdout, (evidence / f"{name}.stderr").open("wb") as stderr:
        try:
            result = subprocess.run(list(map(str, argv)), cwd=cwd, env=env, stdout=stdout,
                                    stderr=stderr, timeout=timeout, check=False)
            outcome = {"returncode": result.returncode, "timed_out": False}
        except subprocess.TimeoutExpired:
            outcome = {"returncode": None, "timed_out": True}
    save(evidence / f"{name}-exit.json", outcome)
    return outcome["returncode"]


def clean_environment(work):
    return {"PATH": "/usr/bin:/bin", "HOME": str(work / "home"),
            "TMPDIR": str(work / "tmp"), "LANG": "C", "LC_ALL": "C", "TZ": "UTC",
            "USER": "runner", "LOGNAME": "runner", "PYTHONDONTWRITEBYTECODE": "1"}


def bazel_start(root, bazel, name):
    work = root / "work"
    return [str(bazel), "--batch", "--ignore_all_rc_files",
            f"--install_base={work / 'install'}", f"--output_user_root={work / 'bazel-user'}",
            f"--output_base={work / name / 'output-base'}", "--host_jvm_args=-Xmx768m",
            f"--host_jvm_args=-Djava.io.tmpdir={work / 'tmp'}"]


def mount_for(path, mountinfo):
    path = str(path.resolve(strict=True))
    matches = []
    for line in mountinfo.splitlines():
        fields = line.split()
        target = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), fields[4])
        if path == target or path.startswith(target.rstrip("/") + "/"):
            matches.append((len(target), {"mountpoint": target, "options": fields[5].split(","), "raw": line}))
    require(bool(matches), f"No mountinfo entry for {path}")
    found = max(matches, key=lambda m: m[0])[1]
    return {"path": path, "statvfs_readonly": bool(os.statvfs(path).f_flag & os.ST_RDONLY), **found}


def timestamp_probe(path):
    before = path.stat()
    result = {"path": str(path), "resolved": str(path.resolve(strict=True)),
              "before_mtime_ns": before.st_mtime_ns, "before_sha256": sha256(path)}
    try:
        os.utime(path, None)
        result.update(errno=None, errno_name=None, error=None)
    except OSError as error:
        result.update(errno=error.errno, errno_name=errno.errorcode.get(error.errno), error=str(error))
    result.update(after_mtime_ns=path.stat().st_mtime_ns, after_sha256=sha256(path))
    return result


def read_spawn(path):
    text = path.read_text()
    decoder = json.JSONDecoder()
    records = []
    while text.strip():
        text = text.lstrip()
        value, end = decoder.raw_decode(text)
        records.append(value)
        text = text[end:]
    require(len(records) == 1, f"Expected exactly one real spawn record, found {len(records)}")
    spawn = records[0]
    require(spawn["mnemonic"] == "Genrule", "Unexpected spawn mnemonic")
    require(spawn["targetLabel"] == "//:artifact", "Unexpected spawn target")
    require(type(spawn["cacheHit"]) is bool, "Missing explicit cacheHit boolean")
    require(spawn["exitCode"] == 0 and spawn["status"] == "", "Spawn did not succeed")
    digest = spawn["digest"]
    require(re.fullmatch(r"[0-9a-f]{64}", digest["hash"]) and set(digest["hash"]) != {"0"}, "Missing action digest")
    require(int(digest["sizeBytes"]) > 0 and bool(digest["hashFunctionName"]), "Incomplete action digest")
    outputs = spawn["actualOutputs"]
    require(len(outputs) == 1, "Expected one actual output")
    require(outputs[0]["digest"]["hash"] == hashlib.sha256(OUTPUT).hexdigest(), "Wrong logged output digest")
    require(int(outputs[0]["digest"]["sizeBytes"]) == len(OUTPUT), "Wrong logged output size")
    return spawn


def run_case(root, name, bazel):
    work = root / "work"
    case = work / name
    evidence = work / "evidence" / name
    evidence.mkdir(parents=True, exist_ok=True)
    cache = work / "fill-cache" if name == "fill" else case / "disk-cache"
    try:
        require(not (case / "output-base").exists(), "Output base already contains action state")
        if name != "fill":
            mountinfo = Path("/proc/self/mountinfo").read_text()
            (evidence / "mountinfo.txt").write_text(mountinfo)
            namespaces = {kind: os.readlink(f"/proc/self/ns/{kind}") for kind in ("mnt", "net", "user")}
            outer = json.loads((work / "outer-namespaces.json").read_text())
            mounts = {"producer_source": mount_for(root / "producer" / "cache", mountinfo),
                      "producer_bind": mount_for(root / "readonly-producer", mountinfo),
                      "consumer_cache": mount_for(cache, mountinfo)}
            save(evidence / "boundary.json", {"mounts": mounts, "namespaces": namespaces, "outer": outer})
            require(all(namespaces[k] != outer[k] for k in namespaces), "Sandbox namespaces were not isolated")
            require(mounts["producer_bind"]["mountpoint"] == str(root / "readonly-producer"), "Producer bind mount missing")
            for key in ("producer_source", "producer_bind"):
                require(mounts[key]["statvfs_readonly"] and "ro" in mounts[key]["options"], f"Producer is writable: {key}")
            require(not mounts["consumer_cache"]["statvfs_readonly"], "Private cache directory is not writable")
            for directory in (case, work / "tmp", work / "home"):
                require(not mount_for(directory, mountinfo)["statvfs_readonly"], f"Private output path is readonly: {directory}")
            original = json.loads((work / "evidence" / "original-inventory.json").read_text())
            before = inventory(cache)
            save(evidence / "cache-before.json", before)
            require(contents(before) == contents(original), "Cache contents or file modes differ before lookup")
            files = [e for e in before if e["kind"] != "directory"]
            require(all(e["kind"] == ("file" if name == "writable-copy" else "symlink") for e in files), "Wrong cache entry mapping")
            entries = [e for e in files if Path(e["path"]).parts[0] in ("ac", "cas")]
            require(any(Path(e["path"]).parts[0] == "ac" for e in entries), "No AC entries")
            require(any(Path(e["path"]).parts[0] == "cas" for e in entries), "No CAS entries")
            probes = []
            for entry in entries:
                path = cache / entry["path"]
                probes.append(timestamp_probe(path))
                if name == "readonly-symlink":
                    probes.append(timestamp_probe(path.resolve(strict=True)))
            save(evidence / "utime.json", probes)
            for result in probes:
                require(result["before_sha256"] == result["after_sha256"], "Timestamp probe changed content")
                if name == "readonly-symlink":
                    require(result["errno"] in (errno.EROFS, errno.EPERM), "Readonly timestamp update was not EROFS/EPERM")
                else:
                    require(result["errno"] is None, "Writable control timestamp update failed")
            referent = cache / entries[0]["path"]
            referent_mount = mount_for(referent, mountinfo)
            save(evidence / "referent-mount.json", referent_mount)
            require(referent_mount["statvfs_readonly"] == (name == "readonly-symlink"), "Wrong referent mount mutability")
        flags = ["build", "--enable_workspace", "--noenable_bzlmod", "--incompatible_autoload_externally=",
                 "--platforms=//:local_platform", "--host_platform=//:local_platform",
                 "--extra_execution_platforms=//:local_platform", "--repository_disable_download",
                 f"--repository_cache={work / 'repository-cache'}", "--remote_cache=", "--remote_executor=",
                 f"--disk_cache={cache}", "--jobs=1", "--local_resources=cpu=1", "--local_resources=memory=768",
                 "--spawn_strategy=local", "--genrule_strategy=local", "--incompatible_strict_action_env",
                 "--action_env=PATH=/usr/bin:/bin", "--action_env=LC_ALL=C", "--action_env=TZ=UTC",
                 "--shell_executable=/bin/bash", "--symlink_prefix=/", "--color=no", "--curses=no",
                 "--noshow_progress", "--verbose_failures", f"--execution_log_json_file={evidence / 'execution.json'}",
                 f"--build_event_json_file={evidence / 'bep.json'}", "//:artifact"]
        code = invoke(bazel_start(root, bazel, name) + flags, work / "workspace", clean_environment(work), evidence, "bazel")
        require(code == 0, f"Nested Bazel failed or timed out: {code}")
        spawn = read_spawn(evidence / "execution.json")
        if name in ("fill", "readonly-symlink"):
            require(spawn["cacheHit"] is False and spawn["runner"] == "local", "Expected observed local execution")
        else:
            require(spawn["cacheHit"] is True and spawn["runner"] == "disk cache hit", "Expected observed disk cache hit")
        stderr = (evidence / "bazel.stderr").read_text()
        if name == "readonly-symlink":
            require("Remote Cache:" in stderr and ("Read-only file system" in stderr or "Operation not permitted" in stderr), "Missing readonly Remote Cache warning")
        else:
            require("Remote Cache:" not in stderr, "Unexpected cache warning in fill/control")
        output_path = Path(spawn["actualOutputs"][0]["path"])
        require(not output_path.is_absolute() and ".." not in output_path.parts, "Unexpected output path")
        output = case / "output-base" / "execroot" / "cache_mutability_probe" / output_path
        require(output.is_file() and output.read_bytes() == OUTPUT, "Missing or incorrect output bytes")
        shutil.copy2(output, evidence / "artifact.txt")
        save(evidence / "cache-after.json", inventory(cache))
        save(evidence / "result.json", {"status": "observed", "digest": spawn["digest"],
             "runner": spawn["runner"], "cacheHit": spawn["cacheHit"], "output_path": str(output),
             "output_sha256": sha256(output), "spawn": spawn})
        return 0
    except Exception as error:
        save(evidence / "result.json", {"status": "inconclusive", "error": str(error)})
        traceback.print_exc()
        return 2


def link_tree(source, destination, referents):
    destination.mkdir()
    for path in sorted(source.rglob("*")):
        relative = path.relative_to(source)
        target = destination / relative
        if path.is_dir():
            target.mkdir(mode=0o755)
        else:
            target.symlink_to(referents / relative)


def run(root, bazel, artifact_dir):
    require(os.environ.get("GITHUB_ACTIONS") == "true", "Run only in the authorized GitHub job")
    require(not root.exists(), "Probe root already exists; refuse reused action/cache state")
    work = root / "work"
    evidence = work / "evidence"
    evidence.mkdir(parents=True)
    verdict = {"status": "inconclusive", "mechanism_only": True,
               "actual_timeout_attributed": False, "source_revision": R, "sources": SOURCES}
    original = None
    try:
        for name in ("home", "tmp", "bazel-user", "repository-cache", "workspace"):
            (work / name).mkdir()
        (root / "readonly-producer").mkdir()
        fixture = work / "workspace"
        (fixture / "MODULE.bazel").write_text('module(name = "cache_mutability_probe")\n')
        (fixture / "WORKSPACE.bazel").write_text(
            '# __SKIP_WORKSPACE_PREFIX__\n'
            '# __SKIP_WORKSPACE_SUFFIX__\n'
            'workspace(name = "cache_mutability_probe")\n\n'
            'local_repository(\n'
            '    name = "bazel_tools",\n'
            '    path = __embedded_dir__ + "/embedded_tools",\n'
            ')\n')
        (fixture / "BUILD.bazel").write_text('platform(name = "local_platform")\n\ngenrule(\n    name = "artifact",\n    outs = ["artifact.txt"],\n    cmd = \'echo cache-mutability-probe > "$@"\',\n)\n')
        shutil.copytree(fixture, evidence / "fixture")
        save(evidence / "fixture-hashes.json", {p.name: sha256(p) for p in fixture.iterdir()})
        require(sha256(bazel) == BAZEL_SHA256, "Bazel differs from the repository 8.9.0 pin")
        env = clean_environment(work)
        code = invoke(bazel_start(root, bazel, "bootstrap") + ["version"], fixture, env, evidence, "bootstrap")
        require(code == 0, "Pinned Bazel installation failed")
        require("Build label: 8.9.0" in (evidence / "bootstrap.stdout").read_text(), "Wrong Bazel version")
        sandbox = work / "install" / "linux-sandbox"
        require(sandbox.is_file() and os.access(sandbox, os.X_OK), "Installed linux-sandbox missing")
        save(evidence / "tools.json", {"bazel": {"path": str(bazel), "sha256": sha256(bazel)},
             "linux-sandbox": {"path": str(sandbox), "sha256": sha256(sandbox)},
             "python": {"path": sys.executable, "sha256": sha256(Path(sys.executable).resolve())},
             "bash": {"path": "/bin/bash", "sha256": sha256(Path("/bin/bash").resolve())},
             "harness": {"path": str(Path(__file__).resolve()), "sha256": sha256(Path(__file__))}})
        save(work / "outer-namespaces.json", {kind: os.readlink(f"/proc/self/ns/{kind}") for kind in ("mnt", "net", "user")})
        script = Path(__file__).resolve()
        for name in ("fill",) + CASES:
            (work / name).mkdir()
            case_evidence = evidence / name
            case_evidence.mkdir()
            if name != "fill":
                cache = work / name / "disk-cache"
                if name == "writable-copy":
                    shutil.copytree(root / "producer" / "cache", cache, copy_function=shutil.copy2, symlinks=True)
                else:
                    referents = root / "readonly-producer" if name == "readonly-symlink" else work / "writable-producer"
                    if name == "writable-symlink":
                        shutil.copytree(root / "producer" / "cache", referents, copy_function=shutil.copy2, symlinks=True)
                    link_tree(root / "producer" / "cache", cache, referents)
            sandbox_argv = [str(sandbox), "-W", str(work), "-w", str(work), "-n", "-T", "200", "-t", "5",
                            "-D", str(case_evidence / "linux-sandbox.debug")]
            if name != "fill":
                sandbox_argv += ["-M", str(root / "producer" / "cache"), "-m", str(root / "readonly-producer")]
            sandbox_argv += ["--", sys.executable, str(script), "case", str(root), name, str(bazel)]
            code = invoke(sandbox_argv, work, env, case_evidence, "sandbox", timeout=215)
            if name == "fill":
                require(code == 0, "Cache fill did not produce observable local execution")
                fill = inventory(work / "fill-cache")
                require(all(e["kind"] != "symlink" for e in fill), "Original cache contains unexpected symlinks")
                counts = {kind: sum(e["kind"] == "file" and Path(e["path"]).parts[0] == kind for e in fill) for kind in ("ac", "cas")}
                require(all(counts.values()), "Cache fill has no populated AC/CAS entries")
                save(evidence / "original-counts.json", counts)
                shutil.copytree(work / "fill-cache", root / "producer" / "cache", copy_function=shutil.copy2, symlinks=True)
                original = inventory(root / "producer" / "cache")
                save(evidence / "original-inventory.json", original)
                shutil.copytree(root / "producer" / "cache", evidence / "cache-original", copy_function=shutil.copy2, symlinks=True)
            save(case_evidence / "outer-observation.json", {"sandbox_exit": code})
        results = {name: json.loads((evidence / name / "result.json").read_text()) for name in ("fill",) + CASES}
        for name, result in results.items():
            require(result["status"] == "observed", f"Case was not conclusive: {name}")
            require(json.loads((evidence / name / "sandbox-exit.json").read_text())["returncode"] == 0, f"Sandbox failed: {name}")
        reference = results["fill"]["spawn"]
        for name, result in results.items():
            spawn = result["spawn"]
            require(spawn["digest"] == reference["digest"], f"Different action digest: {name}")
            for field in ("commandArgs", "environmentVariables", "inputs", "listedOutputs"):
                require(spawn[field] == reference[field], f"Different action {field}: {name}")
            require(spawn.get("platform") == reference.get("platform"), f"Different action platform: {name}")
        action_hash = reference["digest"]["hash"]
        require(any(e["kind"] == "file" and Path(e["path"]).parts[0] == "ac" and Path(e["path"]).name == action_hash for e in original), "Original AC does not contain the observed action key")
        require(inventory(root / "producer" / "cache") == original, "Producer entries changed")
        verdict.update(status="pass", action_digest=reference["digest"],
                       cases={name: {key: result[key] for key in ("runner", "cacheHit", "output_sha256")} for name, result in results.items()})
    except Exception as error:
        verdict["error"] = str(error)
        traceback.print_exc()
    finally:
        if original is not None:
            save(evidence / "producer-after.json", inventory(root / "producer" / "cache"))
        save(evidence / "verdict.json", verdict)
        shutil.copytree(evidence, artifact_dir / "probe", copy_function=shutil.copy2, symlinks=True)
        print(json.dumps(verdict, indent=2, sort_keys=True))
    return 0 if verdict["status"] == "pass" else 2


def main():
    require(len(sys.argv) >= 2, "Usage: probe.py run ROOT BAZEL ARTIFACTS | case ROOT NAME BAZEL")
    if sys.argv[1] == "run":
        require(len(sys.argv) == 5, "Usage: probe.py run ROOT BAZEL ARTIFACTS")
        return run(Path(sys.argv[2]).resolve(), Path(sys.argv[3]).resolve(strict=True), Path(sys.argv[4]).resolve(strict=True))
    require(sys.argv[1] == "case" and len(sys.argv) == 5, "Usage: probe.py case ROOT NAME BAZEL")
    require(sys.argv[3] in ("fill",) + CASES, "Unknown probe case")
    return run_case(Path(sys.argv[2]).resolve(), sys.argv[3], Path(sys.argv[4]).resolve(strict=True))


if __name__ == "__main__":
    sys.exit(main())
