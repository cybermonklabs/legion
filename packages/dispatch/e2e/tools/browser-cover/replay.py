#!/usr/bin/env python3
"""replay.py <coverage dir> <rows.tsv> <changes.json> <out dir> [<defects.json>]

Builds each browser spec file's reach from the coverage results of the browser-cover Job (every
web source its rows executed, every Go package its rows' servers ran, its harness import closure),
then replays each change: which spec files its changed paths reach, and the full-lane rows and
row-seconds those specs hold in the CI report rows.tsv (rows.py's output). BS_REPO (required) is a
clone of cybermonklabs/legion that holds the measured commit, SHA below.

Two web variants, one Go granularity:
  A  a web source is reached when a byte of it executed (V8 block coverage, mapped through the
     build's source maps);
  B  a web source is reached when any script chunk holding it executed (chunk-level, the bound a
     file-level map that ignores executed bytes must use);
  Go is per package (a directory, as one go_library target is): a row reaches every file of each
     package it executed a statement of, and every package the server's start-up ran.
Paths no coverage can see are classified by rule (RULES below), each rule printed with its count."""
import functools
import json
import os
import re
import subprocess
import sys
from collections import Counter, defaultdict
from statistics import median

results_dir, rows_tsv, changes_path, out_dir = sys.argv[1:5]
SHA = "c89f1689fdcb5c82da5b73da42e5a3df68f4e2a0"
REPO = os.environ.get("BS_REPO", "")
if not REPO or subprocess.run(["git", "-C", REPO, "cat-file", "-e", f"{SHA}^{{commit}}"], capture_output=True).returncode:
    sys.exit(f"replay.py: set BS_REPO to a clone of cybermonklabs/legion that holds commit {SHA}")
os.makedirs(out_dir, exist_ok=True)

FULL_LANE = {"chromium", "iphone", "webkit", "webkit-iphone", "firefox", "firefox-download-navigation",
             "chromium-plain-http", "chromium-plain-http-sign-out", "stub", "stub-phone", "stub-layout"}
CHROMIUM = {"chromium", "iphone", "chromium-plain-http", "chromium-plain-http-sign-out", "stub", "stub-phone",
            "stub-layout"}

# ---- CI timings: every full-lane row of the report, by (project, spec, title).
ci_rows = []
for line in open(rows_tsv):
    project, file, title, seconds, status, attempts = line.rstrip("\n").split("\t")
    if project in FULL_LANE:
        ci_rows.append({"project": project, "spec": "packages/dispatch/e2e/" + file, "title": title,
                        "seconds": float(seconds), "status": status})
TOTAL_ROWS = len(ci_rows)
TOTAL_SECONDS = sum(r["seconds"] for r in ci_rows)
rows_by_spec = defaultdict(list)
for r in ci_rows:
    rows_by_spec[r["spec"]].append(r)

# ---- Coverage results.
shards = [json.load(open(os.path.join(results_dir, f))) for f in sorted(os.listdir(results_dir)) if f.endswith(".json")]
# The measurement's own socket (plant/cover_control.go), which every flush runs: not the tree's.
PLANT = {"github.com/sjawhar/envoy/cmd/dispatch/zz_browserselect_cover.go"}
golist = {}
closure = {}
chunks_web: dict[str, set[str]] = {}
listed = []
cov_rows = []
startup_go: set[str] = set()
for shard in shards:
    table = shard["files"]
    names = lambda ids: {table[i] for i in ids}
    golist.update(shard.get("golist") or {})
    for spec, entry in (shard.get("closure") or {}).items():
        closure["packages/dispatch/" + spec] = entry
    for name, ids in shard["chunks"].items():
        chunks_web.setdefault(os.path.basename(name), set()).update(names(ids))
    if shard.get("list"):
        listed.extend(shard["list"]["rows"])
    for files in (shard.get("startup") or {}).values():
        startup_go |= names(files) - PLANT
    for row in shard["rows"]:
        cov_rows.append({
            "project": row["project"], "spec": "packages/dispatch/" + row["file"], "title": row["title"],
            "status": row["status"], "js": names(row["js"]), "chunks": set(row["chunks"]),
            "css": set(row["css"]), "go": (names(row["goPre"]) | names(row["goRow"])) - PLANT,
            "goProcs": row["goProcs"], "flush": row.get("goFlush"), "stack": shard["meta"]["stack"],
        })
meta = [s["meta"] for s in shards]

# Go file -> package dir, and the dispatch server's packages with their files.
GO_MODULE_PREFIX = "github.com/sjawhar/envoy/"


def go_repo_path(path: str) -> str:
    return "packages/envoy/" + path[len(GO_MODULE_PREFIX):] if path.startswith(GO_MODULE_PREFIX) else path


server_pkgs = {p["dir"]: p["files"] for p in golist.get("dispatch", [])}
# Every file a browser-stack program compiles or embeds, to its package: a migration under
# store/migrations is the store package's embed, not a package of its own.
file_pkg = {}
for packages in golist.values():
    for p in packages:
        for f in p["files"]:
            file_pkg[os.path.join(p["dir"], f)] = p["dir"]


def compiled_package(path: str, status: str) -> str | None:
    """The package a changed path is compiled or embedded into, if any. A file the measured tree
    lacks (added since) belongs to the nearest enclosing package of a browser-stack program."""
    if path in file_pkg:
        return file_pkg[path]
    if status.startswith("A") or path.endswith(".go"):
        d = os.path.dirname(path)
        while d.startswith("packages/envoy"):
            if d in server_pkgs or d in other_bin_pkgs:
                return d if path.endswith(".go") or status.startswith("A") else None
            d = os.path.dirname(d)
    return None
other_bin_pkgs = {}
for binary, packages in golist.items():
    if binary != "dispatch":
        for p in packages:
            if p["dir"] not in server_pkgs:
                other_bin_pkgs.setdefault(p["dir"], set()).add(binary)
startup_pkgs = {os.path.dirname(go_repo_path(f)) for f in startup_go}

# ---- Per spec reach.
spec_reach = defaultdict(lambda: {"jsA": set(), "jsB": set(), "css": set(), "goPkgs": set(), "goFiles": set(),
                                  "rows": 0, "chromiumRows": 0, "goRows": 0, "stack": None})
chunk_sources = chunks_web
for row in cov_rows:
    reach = spec_reach[row["spec"]]
    reach["rows"] += 1
    reach["stack"] = row["stack"]
    if row["project"] in CHROMIUM:
        reach["chromiumRows"] += 1
    reach["jsA"] |= row["js"]
    for chunk in row["chunks"]:
        reach["jsB"] |= chunk_sources.get(chunk, set())
    reach["css"] |= row["css"]
    if row["go"]:
        reach["goRows"] += 1
        reach["goPkgs"] |= {os.path.dirname(go_repo_path(f)) for f in row["go"]}
        reach["goFiles"] |= {go_repo_path(f) for f in row["go"]}
for spec, reach in spec_reach.items():
    if reach["stack"] == "real":
        reach["goPkgs"] |= startup_pkgs
        reach["goFiles"] |= {go_repo_path(f) for f in startup_go}

# Web universe: every source a page chunk's map names. A web worker's script runs outside any
# page's coverage (Playwright's coverage reads pages only), so a source only workers hold has no
# measured reach.
web_sources = set()
page_sources = set()
worker_sources = set()
for name, sources in chunk_sources.items():
    if name.endswith(".css"):
        continue
    web_sources |= sources
    if ".worker-" in name:
        worker_sources |= sources
    else:
        page_sources |= sources
worker_only = worker_sources - page_sources
css_sources = set()
for name, sources in chunk_sources.items():
    if name.endswith(".css"):
        css_sources |= sources
entry_sources = set()
for name, sources in chunk_sources.items():
    if os.path.basename(name).startswith("index-") and name.endswith(".js"):
        entry_sources |= sources


# ---- Harness closure reads (e2e/browser-reads.bzl), at the measured commit.
@functools.lru_cache(maxsize=None)
def git_show(path: str) -> str | None:
    r = subprocess.run(["git", "-C", REPO, "show", f"{SHA}:{path}"], capture_output=True, text=True)
    return r.stdout if r.returncode == 0 else None


reads_src = git_show("packages/dispatch/e2e/browser-reads.bzl") or ""
reads = {}
for module, body in re.findall(r'"(e2e/[^"]+)":\s*\[([^\]]*)\]', reads_src):
    reads["packages/dispatch/" + module] = re.findall(r'"([^"]+)"', body)
ls_tree = subprocess.run(["git", "-C", REPO, "ls-tree", "-r", "--name-only", SHA], capture_output=True, text=True).stdout.split("\n")


def expand_read(entry: str) -> list[str]:
    if entry.startswith("//"):
        return ["label:" + entry]
    path = "packages/dispatch/" + entry
    if "*" in path:
        regex = re.compile("^" + re.escape(path).replace(r"\*\*", ".*").replace(r"\*", "[^/]*") + "$")
        return [p for p in ls_tree if regex.match(p)]
    return [path]


WORKSPACE_PACKAGES = ["contracts", "envoy-client", "cipher-client", "proof-editor", "test-fixtures"]
harness = {}
pkg_imports = {}
for spec, entry in closure.items():
    if isinstance(entry, dict):
        continue
    files = set(entry)
    imported = set()
    for module in entry:
        for read in reads.get(module, []):
            files |= set(expand_read(read))
        text = git_show(module) or ""
        for pkg in WORKSPACE_PACKAGES:
            if f'"@legion/{pkg}' in text or f"'@legion/{pkg}" in text:
                imported.add(pkg)
    harness[spec] = files
    pkg_imports[spec] = imported

ALL_SPECS = sorted(set(rows_by_spec) | set(spec_reach))
REAL_SPECS = [s for s in ALL_SPECS if not s.endswith(".stub.e2e.ts")]
STUB_SPECS = [s for s in ALL_SPECS if s.endswith(".stub.e2e.ts")]
# A spec with no coverage of its own (it failed to load the hook, or none of its rows ran in
# Chromium) is selected by any web or server change.
NO_WEB_COVERAGE = {s for s in ALL_SPECS if not spec_reach[s]["jsA"]}
NO_GO_COVERAGE = {s for s in REAL_SPECS if not spec_reach[s]["goRows"]}

GLOBAL = [r"^bun\.lock$", r"^package\.json$", r"^bunfig\.toml$", r"^tsconfig\.base\.json$", r"^patches/",
          r"^\.github/ci-images\.yaml$", r"^\.github/ci-tools\.yaml$", r"^\.github/scripts/dispatch-browser-",
          r"^scripts/e2e/lib/", r"^packages/dispatch/(package\.json|bunfig\.toml|tsconfig[^/]*\.json)$",
          r"^packages/dispatch/e2e/(package\.json|tsconfig\.json|playwright\.config\.ts)$",
          r"^packages/dispatch/(BUILD\.bazel|[^/]+\.bzl)$", r"^packages/dispatch/e2e/[^/]+\.bzl$",
          r"^MODULE\.bazel", r"^\.bazelrc$", r"^\.bazelversion$"]
WEB_BUILD = [r"^packages/dispatch/web/(vite\.config\.ts|index\.html|package\.json|tsconfig[^/]*\.json|public/)",
             r"^packages/dispatch/web/[^/]+\.(?:js|ts|cjs|mjs)$"]
GO_GLOBAL = [r"^go\.work(\.sum)?$", r"^packages/envoy/go\.(mod|sum)$"]


def matches(patterns, path):
    return any(re.search(p, path) for p in patterns)


def select(path: str, status: str, variant: str) -> tuple[set[str], str]:
    """The specs a changed path reaches, and the rule that decided it."""
    if matches(GLOBAL, path):
        return set(ALL_SPECS), "global input"
    if path.startswith("packages/dispatch/e2e/"):
        if path in ALL_SPECS:
            return {path}, "the spec itself"
        rec = re.match(r"packages/dispatch/e2e/__recordings__/[^/]+/([^/]+)/", path)
        if rec:
            spec = f"packages/dispatch/e2e/{rec.group(1)}.stub.e2e.ts"
            return ({spec} if spec in ALL_SPECS else set()), "a stub recording"
        if "/__tests__/" in path or "/__screenshots__/" in path or path.endswith(".md"):
            return set(), "harness tests, screenshots, guides"
        hit = {s for s, files in harness.items() if path in files}
        missing = {s for s in ALL_SPECS if s not in harness}
        if hit or status.startswith("A"):
            return hit | (missing if hit else set()), "harness import closure"
        return missing, "harness file in no closure"
    if path.startswith("packages/dispatch/web/"):
        if matches(WEB_BUILD, path):
            return set(ALL_SPECS), "web build configuration"
        if path in css_sources or path.endswith(".css"):
            return {s for s in ALL_SPECS if spec_reach[s]["css"]} | NO_WEB_COVERAGE, "style sheet"
        if path in worker_only:
            return set(ALL_SPECS), "web worker source (no coverage)"
        if path in web_sources:
            key = "jsA" if variant in ("A", "F") else "jsB"
            return {s for s in ALL_SPECS if path in spec_reach[s][key]} | NO_WEB_COVERAGE, "web source (coverage)"
        if re.search(r"\.(test|spec)\.tsx?$|/__tests__/|/test/|\.stories\.tsx?$|\.md$", path):
            return set(), "web test or guide"
        if status.startswith("A"):
            return set(), "new web file (its importer's change selects)"
        if re.search(r"\.(svg|png|woff2?|ttf|json|ico)$", path):
            return set(ALL_SPECS), "web asset"
        return set(), "web file in no chunk"
    if path.startswith("packages/envoy/"):
        if matches(GO_GLOBAL, path):
            return set(REAL_SPECS), "Go module or workspace"
        if path.endswith("_test.go") or "/testdata/" in path:
            return set(), "Go test"
        pkg = compiled_package(path, status) or ""
        if pkg in server_pkgs:
            if variant == "C":
                return set(REAL_SPECS), "server package (one binary)"
            if variant == "F" and path.endswith(".go") and path in file_pkg:
                return {s for s in REAL_SPECS if path in spec_reach[s]["goFiles"]} | NO_GO_COVERAGE, "server file (coverage)"
            return {s for s in REAL_SPECS if pkg in spec_reach[s]["goPkgs"]} | NO_GO_COVERAGE, "server package (coverage)"
        if pkg in other_bin_pkgs:
            return set(REAL_SPECS), "another browser-stack program: " + ",".join(sorted(other_bin_pkgs[pkg]))
        return set(), "Go outside the browser stack"
    if matches(GO_GLOBAL, path):
        return set(REAL_SPECS), "Go module or workspace"
    for pkg in WORKSPACE_PACKAGES:
        if path.startswith(f"packages/{pkg}/"):
            if re.search(r"\.(test|spec)\.tsx?$|/__tests__/|/test/|\.md$|/\.changes/", path):
                return set(), "workspace package test or guide"
            hit = {s for s, imported in pkg_imports.items() if pkg in imported}
            if path in worker_only:
                return set(ALL_SPECS), "web worker source (no coverage)"
            if path in web_sources:
                key = "jsA" if variant in ("A", "F") else "jsB"
                hit |= {s for s in ALL_SPECS if path in spec_reach[s][key]} | NO_WEB_COVERAGE
            if pkg == "contracts" and ("/schemas/" in path or "/scripts/" in path or path.endswith("BUILD.bazel")):
                return set(ALL_SPECS), "contracts generator input"
            return hit, f"workspace package {pkg}"
    return set(), "outside the browser lane"


def replay(change, variant):
    selected = set()
    rules = Counter()
    for f in change["files"]:
        paths = [f["path"]] + ([f["old"]] if f.get("old") else [])
        for path in paths:
            specs, rule = select(path, f["status"], variant)
            rules[rule] += 1
            selected |= specs
    rows = [r for s in selected for r in rows_by_spec.get(s, [])]
    return selected, len(rows), sum(r["seconds"] for r in rows), rules


def pct(values, q):
    v = sorted(values)
    return v[min(len(v) - 1, int(round(q * (len(v) - 1))))] if v else 0


changes = json.load(open(changes_path))
summary = {"totalRows": TOTAL_ROWS, "totalSeconds": round(TOTAL_SECONDS, 1), "meta": meta,
           "specs": len(ALL_SPECS), "noWebCoverage": sorted(NO_WEB_COVERAGE), "noGoCoverage": sorted(NO_GO_COVERAGE),
           "covRows": len(cov_rows), "sets": {}}
for set_name in ("today", "last100"):
    for variant in ("F", "A", "B", "C"):
        per = []
        for change in changes[set_name]:
            selected, rows, seconds, rules = replay(change, variant)
            per.append({"sha": change["sha"][:12], "number": change.get("number"), "subject": change["subject"][:80],
                        "specs": len(selected), "realSpecs": sum(1 for s in selected if s in REAL_SPECS),
                        "rows": rows, "seconds": round(seconds, 1), "rules": dict(rules),
                        "selected": sorted(selected) if len(selected) < 60 else None})
        rows_list = [p["rows"] for p in per]
        secs = [p["seconds"] for p in per]
        summary["sets"][f"{set_name}-{variant}"] = {
            "changes": len(per),
            "zero": sum(1 for r in rows_list if r == 0),
            "all": sum(1 for r in rows_list if r >= TOTAL_ROWS * 0.99),
            "rowsMedian": median(rows_list), "rowsP90": pct(rows_list, 0.9),
            "secondsMedian": round(median(secs), 1), "secondsP90": round(pct(secs, 0.9), 1),
            "secondsTotal": round(sum(secs), 1), "secondsFull": round(TOTAL_SECONDS * len(per), 1),
            "per": per,
        }
json.dump(summary, open(os.path.join(out_dir, "replay.json"), "w"), indent=1)
for key, s in summary["sets"].items():
    print(f"{key:12s} n={s['changes']:3d} zero={s['zero']:3d} all={s['all']:3d} rows median {s['rowsMedian']:6.0f} p90 {s['rowsP90']:5d} "
          f"| row-s median {s['secondsMedian']:8.1f} p90 {s['secondsP90']:8.1f} | total {s['secondsTotal']:9.0f} of {s['secondsFull']:9.0f} "
          f"({100 * s['secondsTotal'] / s['secondsFull']:.1f}%)")
print("full lane:", TOTAL_ROWS, "rows", round(TOTAL_SECONDS), "row-seconds; specs", len(ALL_SPECS),
      "; without web coverage", len(NO_WEB_COVERAGE), "; real without Go coverage", len(NO_GO_COVERAGE))

# ---- What makes a selection wide: for each change that selects 90% of the row-seconds or more,
# the rules among its paths that alone select 90% or more.
def wide_rules(set_name, variant):
    counts = Counter()
    for change in changes[set_name]:
        _, _, seconds, _ = replay(change, variant)
        if seconds < 0.9 * TOTAL_SECONDS:
            continue
        found = set()
        for f in change["files"]:
            specs, rule = select(f["path"], f["status"], variant)
            if sum(r["seconds"] for s in specs for r in rows_by_spec.get(s, [])) >= 0.9 * TOTAL_SECONDS:
                found.add(rule)
        for rule in found:
            counts[rule] += 1
    return counts


structure = {
    "entryChunkWebSrc": len({s for s in entry_sources if s.startswith("packages/dispatch/web/src/")}),
    "allWebSrc": len({s for s in web_sources if s.startswith("packages/dispatch/web/src/")}),
    "workerOnlyWebSrc": len({s for s in worker_only if s.startswith("packages/dispatch/web/src/")}),
    "serverPackages": len(server_pkgs), "startupPackages": len(startup_pkgs & set(server_pkgs)),
    "serverFiles": sum(len(v) for v in server_pkgs.values()), "startupFiles": len(startup_go),
    "chunkSignatures": len({(spec_reach[s]["stack"], frozenset(spec_reach[s]["jsB"])) for s in ALL_SPECS}),
    "wide": {f"{n}-{v}": dict(wide_rules(n, v)) for n in ("today", "last100") for v in ("F", "C")},
}
summary["structure"] = structure
json.dump(summary, open(os.path.join(out_dir, "replay.json"), "w"), indent=1)
print("structure:", json.dumps(structure))

# ---- The defects: does the selection of each defect's own merge-group change hold the rows that
# failed, and through which changed paths?
if len(sys.argv) > 5:
    summary["defects"] = []
    for defect in json.load(open(sys.argv[5])):
        for variant in ("F", "A", "B", "C"):
            selected, rows, seconds, rules = replay(defect, variant)
            caught = []
            for failing in defect["failing"]:
                via = sorted({f["path"] for f in defect["files"] if failing["spec"] in select(f["path"], f["status"], variant)[0]})
                caught.append({**failing, "selected": failing["spec"] in selected,
                               "via": via[:8], "viaCount": len(via)})
            entry = {"number": defect["number"], "variant": variant, "rows": rows, "seconds": round(seconds, 1),
                     "specs": len(selected), "caught": caught, "rules": dict(rules)}
            summary["defects"].append(entry)
            print(f"defect #{defect['number']} {variant}: {len(selected)} specs, {rows} rows, {seconds:.0f} row-s; "
                  + "; ".join(f"{c['project']} {os.path.basename(c['spec'])} selected={c['selected']} via {c['viaCount']} paths {c['via'][:3]}" for c in caught))
    json.dump(summary, open(os.path.join(out_dir, "replay.json"), "w"), indent=1)
