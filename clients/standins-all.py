#!/usr/bin/env python3
"""Group every published pi-envoy and claude-envoy build by the bundled code that reads asks.

Usage: standins-all.py <out-dir> [<package>...]   (default packages: pi-envoy claude-envoy)

For each version of @sjawhar/<package> on the npm registry, it downloads the tarball and reads
the modules Bun bundled into dist/dispatch.js (the `dispatch` command) and dist/envoy.js
(pi-envoy's extension, which holds AskGate): the text between one `// <path>` header line and the
next. It hashes each module of packages/contracts/src, packages/envoy-client/src and
packages/pi-envoy/extensions (named `extensions/...` in pi-envoy's bundle); a path that Bun writes
more than once is hashed over its parts in order. It writes:

  <out-dir>/builds.tsv   one line per build: build, publish time, tag commit (from the
                         repository's `<package>-v<version>` tag, "-" where there is none), SHA-256
                         of dist/dispatch.js and of dist/envoy.js, and three group keys
  <out-dir>/groups.tsv   one line per key: key kind, key, the builds that share it
  <out-dir>/modules/<build>.tsv   each hashed module and its SHA-256

The group keys, each the SHA-256 of the sorted "path<TAB>hash" lines of its module set, with
"absent" for a module the build does not hold:
  asks     the modules that read ask blocks from text (ASK_MODULES);
  askgate  AskGate's own modules (extensions/askgate/*) and envoy-client's askgate-new-asks.ts,
           "-" for a build with no AskGate;
  sources  every module of contracts/src and envoy-client/src in dispatch.js.
Builds that share a key bundle that code byte for byte, so one can stand in a test for the rest.
"""
import concurrent.futures
import hashlib
import io
import json
import re
import subprocess
import sys
import tarfile
import urllib.request
from pathlib import Path

REPO = "https://github.com/cybermonklabs/legion"
ASK_MODULES = [
    "contracts/src/dispatch-block-reader.ts",
    "contracts/src/dispatch-block-ref.ts",
    "envoy-client/src/askgate-new-asks.ts",
    "envoy-client/src/typed-block-opener.ts",
    "envoy-client/src/dispatch-commands/text-asks.ts",
    "envoy-client/src/dispatch-commands/decision-blocks.ts",
]
HEADER = re.compile(r"^// (\S+\.(?:ts|tsx|js|json|md))$")
KEPT = ("../contracts/src/", "../envoy-client/src/", "extensions/")


def modules(text):
    parts, current = {}, None
    for line in text.splitlines(keepends=True):
        header = HEADER.match(line.rstrip("\n"))
        if header:
            path = header.group(1)
            current = path.removeprefix("../") if path.startswith(KEPT) else None
            if current is not None:
                parts.setdefault(current, [])
        elif current is not None:
            parts[current].append(line)
    return {path: hashlib.sha256("".join(lines).encode()).hexdigest() for path, lines in parts.items()}


def key(table, paths):
    lines = "".join(f"{path}\t{table.get(path, 'absent')}\n" for path in sorted(paths))
    return hashlib.sha256(lines.encode()).hexdigest()


def read_build(package, version):
    url = f"https://registry.npmjs.org/@sjawhar/{package}/-/{package}-{version}.tgz"
    with urllib.request.urlopen(url, timeout=120) as response:
        data = response.read()
    files = {}
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tar:
        for name in ("package/dist/dispatch.js", "package/dist/envoy.js"):
            try:
                files[name] = tar.extractfile(name).read()
            except (KeyError, AttributeError):
                files[name] = None
    dispatch, envoy = files["package/dist/dispatch.js"], files["package/dist/envoy.js"]
    table = modules(dispatch.decode()) if dispatch else {}
    sources = {path: digest for path, digest in table.items() if not path.startswith("extensions/")}
    if envoy:
        for path, digest in modules(envoy.decode()).items():
            table.setdefault(path, digest)
    askgate_paths = [path for path in table if path.startswith("extensions/askgate/")]
    return {
        "tarball": hashlib.sha256(data).hexdigest(),
        "dispatch": hashlib.sha256(dispatch).hexdigest() if dispatch else "-",
        "envoy": hashlib.sha256(envoy).hexdigest() if envoy else "-",
        "table": table,
        "asks": key(table, ASK_MODULES),
        "askgate": key(table, askgate_paths + ["envoy-client/src/askgate-new-asks.ts"]) if askgate_paths else "-",
        "sources": key(sources, sources),
    }


def tags(packages):
    out = subprocess.run(
        ["git", "ls-remote", "--tags", REPO] + [f"refs/tags/{package}-v*" for package in packages],
        check=True, capture_output=True, text=True,
    ).stdout
    commits = {}
    for line in out.splitlines():
        commit, ref = line.split("\t")
        name = ref.removeprefix("refs/tags/")
        if name.endswith("^{}"):
            commits[name[:-3]] = commit
        else:
            commits.setdefault(name, commit)
    return commits


def main(out, packages):
    out.mkdir(parents=True, exist_ok=True)
    (out / "modules").mkdir(exist_ok=True)
    commits = tags(packages)
    work = []
    for package in packages:
        with urllib.request.urlopen(f"https://registry.npmjs.org/@sjawhar/{package}", timeout=120) as response:
            meta = json.load(response)
        for version in meta["versions"]:
            work.append((package, version, meta["time"].get(version, "-")))
    results = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        futures = {pool.submit(read_build, package, version): (package, version) for package, version, _ in work}
        for future in concurrent.futures.as_completed(futures):
            package, version = futures[future]
            try:
                results[(package, version)] = future.result()
            except Exception as error:  # noqa: BLE001 - a failed build is reported, never dropped
                results[(package, version)] = {"error": f"{type(error).__name__}: {error}"}
    groups = {}
    with open(out / "builds.tsv", "w") as builds:
        builds.write("build\tpublished\tcommit\ttarball\tdispatch.js\tenvoy.js\tasks\taskgate\tsources\n")
        for package, version, published in sorted(work, key=lambda row: (row[0], row[2], row[1])):
            build = f"{package}@{version}"
            commit = commits.get(f"{package}-v{version}", "-")
            result = results[(package, version)]
            if "error" in result:
                builds.write(f"{build}\t{published}\t{commit}\terror\t{result['error']}\t-\t-\t-\t-\n")
                continue
            builds.write("\t".join([build, published, commit, result["tarball"], result["dispatch"],
                                    result["envoy"], result["asks"], result["askgate"], result["sources"]]) + "\n")
            with open(out / "modules" / f"{build}.tsv", "w") as table:
                table.writelines(f"{path}\t{digest}\n" for path, digest in sorted(result["table"].items()))
            for kind in ("asks", "askgate", "sources"):
                groups.setdefault((kind, result[kind]), []).append(build)
    with open(out / "groups.tsv", "w") as table:
        table.write("kind\tkey\tcount\tbuilds\n")
        for (kind, digest), members in sorted(groups.items(), key=lambda item: (item[0][0], item[1][0])):
            table.write(f"{kind}\t{digest}\t{len(members)}\t{' '.join(members)}\n")
    failed = sum("error" in result for result in results.values())
    print(f"{len(work)} builds, {failed} failed, "
          + ", ".join(f"{kind} {sum(1 for (k, _) in groups if k == kind)} groups" for kind in ("asks", "askgate", "sources")))
    return 1 if failed else 0


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    sys.exit(main(Path(sys.argv[1]), sys.argv[2:] or ["pi-envoy", "claude-envoy"]))
