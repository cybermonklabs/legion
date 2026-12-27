#!/usr/bin/env python3
"""Check that the theorems about the Go are about the Go that translation.lock records.

generate  Check the inputs, build the generators with goose-untyped-float.patch from a Perennial
          checkout, run them into a new directory, and compare every file they write. Then do it with
          the generators as they are: only the files that the patch is recorded to change may differ.
          --install copies the files of the first run into a Lake project.
patch     Check each patch of Perennial that the lock names and apply it to a copy of a Perennial
          checkout. It must change the recorded files and no other. Generate the packages it names, with
          Perennial's Go and no patch, which must give Perennial's own files, and with the Go that builds
          the program and the patch, which must give the lock's. Generate the packages of
          perennial_unchanged with the second Go: they must be Perennial's own. PATH has the first Go and
          --new-tools the second. --install copies the patched files.
consumed  Compare the generated and the patched files in a Lake project, and its Lean and Perennial,
          with the lock, and require the lock to cover every package that a theorem's premises name, and to
          name every package whose initialiser Go runs before one of them and the translation does not. Run
          it after the build: it is what ties the files Lean read to the lock.

Exit 0: everything matches. Exit 1: a difference, one line for each. Exit 2: unknown, because an
input is missing, a generator failed, or the lock lacks a table.

cedar-go is resolved by the Go toolchain, in the module, under the one environment every call here
uses: a replacement, a version other than the lock's, a checksum other than the lock's, or a
directory whose bytes hash to something else is a difference. Nothing here searches a cache by
name, so the directory read is the directory the build resolves.

The lock's `commit` is provenance and is not checked: the file digests identify the source.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

KINDS = {"goose": "Code", "proofgen": "GeneratedProof"}

# One environment for `go`, for `go list`, and for the generators, so the module a tool resolves is
# the module another tool reads. GOMODCACHE and GOPATH are the caller's; everything else is fixed.
GO_ENV = {"GOTOOLCHAIN": "local", "GOFLAGS": "", "GOWORK": "off", "GOOS": "linux", "GOARCH": "amd64",
          "CGO_ENABLED": "0"}


class Unknown(Exception):
    pass


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def get(lock: dict, *keys: str):
    node = lock
    for key in keys:
        node = node.get(key) if isinstance(node, dict) else None
        if not node:
            raise Unknown(f"translation.lock has no {'.'.join(keys)}")
    return node


def output(argv: list[str], cwd: Path | None = None, tools: str | None = None) -> str:
    done = subprocess.run(argv, cwd=cwd, capture_output=True, text=True, env=dict(os.environ, PATH=tools) if tools else None)
    if done.returncode != 0:
        raise Unknown(f"{' '.join(argv)} exited {done.returncode}: {done.stderr.strip()[-300:]}")
    return done.stdout


def compare(what: str, recorded: str, found: str) -> list[str]:
    return [] if recorded == found else [f"{what}: recorded {recorded}, found {found}"]


def module_hash(root: Path, prefix: str) -> str:
    """Go's h1 hash of a module directory (golang.org/x/mod/sumdb/dirhash, Hash1)."""
    names = sorted(f"{prefix}/{p.relative_to(root).as_posix()}" for p in root.rglob("*") if p.is_file())
    lines = "".join(f"{sha256(root / n[len(prefix) + 1:])}  {n}\n" for n in names)
    return "h1:" + base64.b64encode(hashlib.sha256(lines.encode()).digest()).decode()


def check_tools(lock: dict, go: str, tools: str | None = None) -> list[str]:
    tools = tools or os.environ["PATH"]
    perennial = get(lock, "generators", "perennial")
    found = compare("go", f"go{go}", output(["go", "env", "GOVERSION"], tools=tools).strip())
    for tool in KINDS:
        path = shutil.which(tool, path=tools)
        if not path:
            raise Unknown(f"{tool} is not on PATH")
        stamp = output(["go", "version", "-m", path], tools=tools)
        settings = dict(re.findall(r"^\tbuild\t([\w.-]+)=(.*)$", stamp, re.M))
        if "vcs.revision" not in settings:
            raise Unknown(f"{tool} carries no revision")
        found += compare(f"{tool} revision", perennial, settings["vcs.revision"])
        found += compare(f"{tool} modified", "false", settings.get("vcs.modified", "unstamped"))
        found += compare(f"{tool} go", f"go{go}", stamp.splitlines()[0].rsplit(": ", 1)[1])
    return found


def resolve_cedar_go(lock: dict, module: Path) -> tuple[Path, list[str]]:
    """Ask the toolchain, in the module, where cedar-go is and what it is."""
    name = get(lock, "inputs", "cedar_go", "module")
    version, want = get(lock, "inputs", "cedar_go", "version"), get(lock, "inputs", "cedar_go", "h1")
    info = json.loads(output(["go", "list", "-m", "-json", "--", name], cwd=module))
    found = []
    if info.get("Replace"):
        replacement = info["Replace"]
        found.append(f"cedar-go: replaced by {replacement.get('Path')} {replacement.get('Version', 'a directory')}")
    found += compare("cedar-go version", version, info.get("Version", "none"))
    found += compare("cedar-go checksum", want, info.get("Sum", "no checksum"))
    directory = (info.get("Replace") or info).get("Dir")
    if not directory:
        raise Unknown(f"{name} {info.get('Version')} is not unpacked: run `go mod download` first")
    found += compare("cedar-go directory", want, module_hash(Path(directory), f"{name}@{info.get('Version')}"))
    return Path(directory), found


def check_inputs(lock: dict, module: Path) -> tuple[Path, list[str]]:
    source = get(lock, "source")
    recorded = get(lock, "source", "sha256")
    package = module / Path(source["package"]).relative_to(source["module"])
    if not package.is_dir():
        raise Unknown(f"no package at {package}")
    present = {
        p.relative_to(package).as_posix(): sha256(p)
        for p in package.rglob("*")
        if p.suffix in {".go", ".cedarschema"} and not p.name.endswith("_test.go") and "testdata" not in p.parts
    }
    cedargo, found = resolve_cedar_go(lock, module)
    return cedargo, census("source", recorded, present) + found


def census(kind: str, recorded: dict[str, str], present: dict[str, str]) -> list[str]:
    found = [f"{kind} {n}: present and not recorded, {present[n]}" for n in sorted(present.keys() - recorded)]
    found += [f"{kind} {n}: recorded and not present" for n in sorted(recorded.keys() - present)]
    for n in sorted(recorded.keys() & present):
        found += compare(f"{kind} {n}", recorded[n], present[n])
    return found


def describe(sha: str, sorries: int) -> str:
    return f'sha256 = "{sha}", sorry = {sorries}'


def check_generated(kind: str, lock: dict, root: Path, fresh: bool = False, patched: bool = True) -> list[str]:
    """`root` holds Perennial/Code and Perennial/GeneratedProof. In a fresh one every file is read. A
    Lake project also holds Perennial's own generated files, so there only the files of the lock's Go
    modules are, and of the standard library those the lock records. `patched` is false for what Goose
    writes without goose_patch."""
    recorded = {}
    for name, row in get(lock, "generated").items():
        if not isinstance(row, dict) or row.keys() != {"sha256", "sorry"}:
            raise Unknown(f"generated {name}: a row is a sha256 and a sorry count")
        recorded[name] = describe(row["sha256"], row["sorry"])
    if not patched:
        for name, digest in get(lock, "goose_patch", "unpatched").items():
            if name not in recorded or digest == lock["generated"][name]["sha256"]:
                raise Unknown(f"goose_patch {name}: not a generated file that the patch changes")
            recorded[name] = describe(digest, lock["generated"][name]["sorry"])
    files = {root / name for name in recorded}
    if fresh:
        files |= set((root / "Perennial").rglob("*.lean"))
    else:
        packages = get(lock, "generators", "packages").values()
        for module in {spec["module"] for tree in packages for spec in tree.values()} - {""}:
            for directory in KINDS.values():
                at = root / "Perennial" / directory / lean_path(module)
                files |= {at.with_name(at.name + ".lean"), *at.rglob("*.lean")}
    present = {}
    for p in files:
        if p.is_file():
            count = len(re.findall(r"\bsorry\b", p.read_text()))
            present[p.relative_to(root).as_posix()] = describe(sha256(p), count)
    return census(kind, recorded, present)


def lean_path(go_path: str) -> str:
    return go_path.replace(".", "_").replace("-", "_")


def model_embeds(embeds: dict[str, str], package: Path, models: Path, directory: str) -> str:
    """Goose has no model of //go:embed: it gives the variable no initial value and does not say so. For
    the translation alone, declare each variable in Go with the bytes of its file. The program that
    ships is not changed, and what it holds is checked by reading it (embedcheck)."""
    sources = "".join(p.read_text() for p in sorted(package.glob("*.go")) if not p.name.endswith("_test.go"))
    (models / directory).mkdir(parents=True)
    for variable, file in embeds.items():
        directive = f"//go:embed {file}\nvar {variable} []byte\n"
        if sources.count(directive) != 1:
            raise Unknown(f"{package.name} does not embed {file} in {variable} exactly once")
        data = (package / file).read_bytes()
        if not data:
            raise Unknown(f"{file} is empty")
        named = {10: "\\n", 9: "\\t", 34: '\\"', 92: "\\\\"}
        text = "".join(named.get(b) or (chr(b) if 32 <= b < 127 else f"\\x{b:02x}") for b in data)
        (models / directory / f"{variable}.go").write_text(f'package {package.name}\n\nvar {variable} = []byte("{text}")\n')
    return f"\n[model]\ndir = {json.dumps(directory)}\nreplaces = {json.dumps(list(embeds))}\n"


def added_file(lock_path: Path, spec: dict) -> Path:
    file = lock_path.resolve().with_name(spec["adds"])
    if not file.is_file():
        raise Unknown(f"no file at {file.name}")
    return file


def check_added(file: Path, spec: dict, tree: Path, path: str) -> list[str]:
    """The translation reads this file as part of the package, and the program does not have it. So it may
    only import, and only what the package depends on without it: then it adds no declaration and no
    package, and what is translated is the package that ships."""
    found = compare(f"added file {file.name}", spec.get("adds_sha256", "no digest"), sha256(file))
    lines = [line for line in file.read_text().splitlines() if line.strip() and not line.startswith("// ") and line != "//"]
    imports = [m[1] for line in lines[1:] if (m := re.fullmatch(r'import _ "([^"]+)"', line))]
    if not lines or not re.fullmatch(r"package \w+", lines[0]) or not imports or len(imports) != len(lines) - 1:
        return found + [f"added file {file.name}: holds more than a package clause and blank imports"]
    closure = set(output(["go", "list", "-deps", path], cwd=tree).split())
    return found + [f"added file {file.name}: imports {name}, which {path} does not depend on"
                    for name in imports if name not in closure]


def generate(lock: dict, lock_path: Path, trees: dict[str, Path], work: Path, tools: dict[str, str]) -> Path:
    out = Path(tempfile.mkdtemp(prefix="generated-", dir=work))
    for tree, packages in get(lock, "generators", "packages").items():
        config, models = out / f"config-{tree}", out / f"models-{tree}"
        models.mkdir()
        added: dict[str, str] = {}
        for path, spec in packages.items():
            name = lean_path((spec["module"] + path.removeprefix(".")).lstrip("/"))
            target = config / (name + ".toml")
            target.parent.mkdir(parents=True, exist_ok=True)
            # TOML and JSON write a list of strings and a boolean the same way.
            text = "".join(f"{k} = {json.dumps(v)}\n" for k, v in spec.items()
                           if k not in {"module", "embeds", "adds", "adds_sha256"})
            if "embeds" in spec:
                text += model_embeds(spec["embeds"], trees[tree] / path, models, f"model-{len(list(models.iterdir()))}")
            if "adds" in spec:
                # As `go build -overlay` adds a file. A [model] would not do: Goose drops a model file that
                # declares nothing, and says nothing.
                # Goose runs a package's imports in the order of its files. The added file has to come first:
                # policyrev then initialises errors, encoding/json/jsontext and encoding/json in the order
                # the program does, and with the file last it would start with jsontext.
                at = trees[tree].resolve() / path / "a_translation_imports.go"
                if any(p.name <= at.name for p in at.parent.glob("*.go")):
                    raise Unknown(f"{path} has a file that does not come after {at.name}")
                added[str(at)] = str(added_file(lock_path, spec))
            target.write_text(text)
        overlay = out / f"overlay-{tree}.json"
        overlay.write_text(json.dumps({"Replace": added}))
        for tool, directory in KINDS.items():
            argv = [tools[tool], "-out", str(out / "Perennial" / directory), "-configdir", str(config),
                    "-model-root", str(models), "-overlay", str(overlay), "-dir", str(trees[tree])]
            done = subprocess.run([*argv, *packages], cwd=trees[tree], capture_output=True, text=True)
            if done.returncode != 0:
                raise Unknown(f"{tool} on {tree} exited {done.returncode}: {(done.stdout + done.stderr).strip()[-600:]}")
    return out


def check_project(lock: dict, project: Path) -> list[str]:
    found = compare("lean", get(lock, "generators", "lean"), (project / "lean-toolchain").read_text().strip())
    manifest = json.loads((project / "lake-manifest.json").read_text())
    revisions = {p["name"]: p.get("rev", "no revision") for p in manifest["packages"]}
    found += compare("perennial", get(lock, "generators", "perennial"), revisions.get("perennial", "not required"))
    return found


def patched_files(lock: dict, name: str) -> dict[str, dict[str, str]]:
    """Every file that patch changes, or changes the generation of: its digest before and after."""
    return get(lock, "perennial_patch", name, "files") | get(lock, "perennial_patch", name).get("generated", {})


def check_patched(kind: str, rows: dict[str, dict[str, str]], root: Path, side: str) -> list[str]:
    found = []
    for name, row in rows.items():
        if row.keys() != {"from", "to"} or row["from"] == row["to"]:
            raise Unknown(f"perennial_patch {name}: a row is two different digests, from and to")
        found += compare(f"{kind} {name}", row[side], sha256(root / name) if (root / name).is_file() else "no file")
    return found


def generate_library(packages: list[str], tags: str, checkout: Path, out: Path, tools: str) -> None:
    """Write each package's modules with Goose's filter for it, and those of the two packages that
    Perennial's Go models import. Its other filters stay out: some of their models do not fit Go 1.27.3."""
    def one(package: str) -> None:
        config = Path(tempfile.mkdtemp(prefix="config-", dir=out.parent))
        for name in ("internal/gomodel", "internal/reflectcore", package):
            source = checkout / "Perennial/Code" / f"{name}.toml"
            if source.is_file():
                (config / name).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(source, config / f"{name}.toml")
        for tool, directory in KINDS.items():
            argv = [tool, "-out", str(out / "Perennial" / directory), "-configdir", str(config), "-model-root", str(checkout),
                    "-dir", str(checkout / "goose"), "-tags", tags, package]
            done = subprocess.run(argv, cwd=checkout, capture_output=True, text=True, env=dict(os.environ, PATH=tools))
            if done.returncode != 0:
                raise Unknown(f"{tool} on {package} exited {done.returncode}: {(done.stdout + done.stderr).strip()[-600:]}")
    with ThreadPoolExecutor(4) as pool:
        list(pool.map(one, packages))


def library_files(packages: list[str]) -> list[str]:
    return [f"Perennial/{directory}/{package}.lean" for package in packages for directory in KINDS.values()]


def check_unchanged(table: dict, perennial: Path, work: Path, tools: str) -> list[str]:
    """Perennial's own files of these packages stay in use. The Go that builds the program gives the same."""
    out = Path(tempfile.mkdtemp(prefix="unchanged-", dir=work)) / "out"
    generate_library(table["packages"], table["tags"], perennial, out, tools)
    return [line for file in library_files(table["packages"])
            for line in compare(f"unchanged {file}", sha256(perennial / file), sha256(out / file))]


def code_file(package: str) -> str:
    return f"Perennial/Code/{lean_path(package)}.lean"


def premise_modules(lock: dict, perennial: Path) -> dict[str, set[str]]:
    """Each module that a theorem about the package assumes something of, and the modules it imports."""
    todo, modules = [code_file(get(lock, "source", "importpath"))], {}
    while todo:
        file = todo.pop()
        if file in modules:
            continue
        imports = re.search(r"^  pkgImportedPkgs := \[([^\]]*)\]", (perennial / file).read_text(), re.M)
        if not imports:
            raise Unknown(f"{file} does not say what it imports")
        names = filter(None, (n.strip() for n in imports[1].split(",")))
        modules[file] = {"Perennial/Code/" + re.sub("[«»]", "", n.removeprefix("pkg_id.")).replace(".", "/") + ".lean" for n in names}
        todo += modules[file]
    return modules


def check_premises(lock: dict, modules: dict[str, set[str]]) -> list[str]:
    """A theorem about a package assumes what `Assumptions` says of it and of every package it imports: that
    each function has the body its module gives it. So each of those modules must be one that the lock
    ties to the Go that builds the program, or a package of Perennial's own that its models call."""
    table = get(lock, "perennial_unchanged")
    tied = set(get(lock, "generated")) | set(library_files(table["packages"] + table["models"]))
    for name in get(lock, "perennial_patch"):
        tied |= patched_files(lock, name).keys()
    return [f"premise {file}: not tied to the Go that builds the program" for file in sorted(modules.keys() - tied)]


def check_initialisers(lock: dict, module: Path, modules: dict[str, set[str]]) -> list[str]:
    """Before it initialises a package, Go initialises every package that it imports. A translated
    initialiser does that for the packages its module imports and for no other, and says nothing of the
    rest. So the lock has to name the rest, for each package that a theorem's premises reach. `unsafe` has
    no initialiser."""
    found = compare("go", f"go{get(lock, 'generators', 'go')}", output(["go", "env", "GOVERSION"]).strip())
    listed = output(["go", "list", "-deps", "-f", '{{.ImportPath}}{{range .Imports}} {{.}}{{end}}', "--",
                     get(lock, "source", "importpath")], cwd=module)
    imports = {path: names for path, *names in map(str.split, listed.splitlines())}
    models = {code_file(name) for name in get(lock, "perennial_unchanged", "models")}
    unknown = modules.keys() - {code_file(path) for path in imports} - models
    if unknown:
        raise Unknown(f"{sorted(unknown)[0]} is a module of no package that the program has")
    left_out = {}
    for path, names in imports.items():
        if code_file(path) in modules:
            left_out[path] = {n for n in names if n != "unsafe" and code_file(n) not in modules[code_file(path)]}
    recorded = {path: set(names) for path, names in get(lock, "initialisers_left_out").items()}
    for path in sorted(left_out.keys() | recorded):
        has, says = left_out.get(path, set()), recorded.get(path, set())
        found += [f"initialiser {path}: leaves out {name}, and the lock does not say so" for name in sorted(has - says)]
        found += [f"initialiser {path}: does not leave out {name}, and the lock says so" for name in sorted(says - has)]
    return found


def read_patch(lock: dict, lock_path: Path, table: tuple[str, ...], perennial: Path) -> tuple[Path, list[str]]:
    """The patch beside the lock, and what is wrong with it or with the checkout it is for."""
    patch = lock_path.resolve().with_name(get(lock, *table, "file"))
    if not patch.is_file():
        raise Unknown(f"no patch at {patch.name}")
    found = compare("patch", get(lock, *table, "sha256"), sha256(patch))
    found += compare("perennial checkout", get(lock, "generators", "perennial"),
                     output(["git", "rev-parse", "HEAD"], cwd=perennial).strip())
    found += compare("perennial checkout changes", "", output(["git", "status", "--porcelain"], cwd=perennial).strip())
    return patch, found


def patched_copy(patch: Path, perennial: Path, work: Path) -> Path:
    copy = Path(tempfile.mkdtemp(prefix="patched-", dir=work)) / "perennial"
    shutil.copytree(perennial, copy, ignore=shutil.ignore_patterns(".git", ".lake"))
    # Outside any repository: inside one, `git apply` skips a path it takes to be elsewhere, and exits 0.
    done = subprocess.run(["git", "apply", str(patch)], cwd=copy, capture_output=True, text=True,
                          env=dict(os.environ, GIT_CEILING_DIRECTORIES=str(copy.parent)))
    if done.returncode != 0:
        raise Unknown(f"the patch does not apply: {done.stderr.strip()[-300:]}")
    return copy


def patched_generators(lock: dict, lock_path: Path, perennial: Path, work: Path) -> tuple[dict[str, str], list[str]]:
    """Build the generators from the lock's Perennial with goose_patch applied. They carry no revision,
    so what identifies them is that they are built here, from a checkout and a patch that were checked."""
    patch, found = read_patch(lock, lock_path, ("goose_patch",), perennial)
    if found:
        return {}, found
    source = patched_copy(patch, perennial, work) / "goose"
    tools = {tool: str(source.parent.with_name(tool)) for tool in KINDS}
    for tool, program in tools.items():
        output(["go", "build", "-buildvcs=false", "-o", program, f"./cmd/{tool}"], cwd=source)
    return tools, []


def apply_patch(lock: dict, lock_path: Path, name: str, perennial: Path, work: Path,
                old: str, new: str) -> tuple[Path, list[str]]:
    """Apply one patch of Perennial to a copy of the checkout, and generate its packages again with the Go
    that builds the program. First generate them without the patch and with Perennial's Go. That must
    give Perennial's own files, or a difference could not be told from one made by the generation."""
    patch, found = read_patch(lock, lock_path, ("perennial_patch", name), perennial)
    files = patched_files(lock, name)
    found += check_patched("pinned", files, perennial, "from")
    if found:
        return perennial, found
    table = get(lock, "perennial_patch", name)
    plain = Path(tempfile.mkdtemp(prefix="plain-", dir=work))
    generate_library(table["packages"], table["tags"], perennial, plain, old)
    found = check_patched("generated without the patch", table["generated"], plain, "from")
    if found:
        return perennial, found
    patched = patched_copy(patch, perennial, work)
    generate_library(table["packages"], table["tags"], patched, patched, new)
    changed = {p.relative_to(patched).as_posix() for p in patched.rglob("*") if p.is_file()
               and not ((perennial / p.relative_to(patched)).is_file() and sha256(perennial / p.relative_to(patched)) == sha256(p))}
    found = [f"patched {file}: changed and not recorded" for file in sorted(changed - files.keys())]
    return patched, found + check_patched("patched", files, patched, "to")


def run(args: argparse.Namespace) -> list[str]:
    lock = tomllib.loads(args.lock.read_text())
    get(lock, "generated")
    if args.mode == "consumed":
        perennial = args.project / ".lake/packages/perennial"
        modules = premise_modules(lock, perennial)
        return (check_project(lock, args.project) + check_generated("consumed", lock, perennial)
                + [line for name in get(lock, "perennial_patch")
                   for line in check_patched("consumed", patched_files(lock, name), perennial, "to")]
                + check_premises(lock, modules) + check_initialisers(lock, args.module, modules))
    if args.mode == "patch":
        old, new = os.environ["PATH"], args.new_tools
        perennial, work = args.perennial.resolve(), args.work.resolve()
        tables = get(lock, "perennial_patch")
        unchanged = get(lock, "perennial_unchanged")
        found = []
        for go in sorted({get(lock, "perennial_patch", name, "generator_go") for name in tables}):
            found += check_tools(lock, go, old)
        for go in sorted({get(lock, "perennial_patch", name, "patched_go") for name in tables} | {unchanged["go"]}):
            found += check_tools(lock, go, new)
        for name in tables:
            found += read_patch(lock, args.lock, ("perennial_patch", name), perennial)[1]
        if found:
            return found
        work.mkdir(parents=True, exist_ok=True)
        copies = {}
        for name in tables:
            copies[name], differs = apply_patch(lock, args.lock, name, perennial, work, old, new)
            found += differs
        if not found:
            found = check_unchanged(unchanged, perennial, work, new)
        if not found and args.install:
            for name, copy in copies.items():
                for file in patched_files(lock, name):
                    target = args.install / ".lake/packages/perennial" / file
                    shutil.copyfile(copy / file, target)
        return found
    found = check_tools(lock, get(lock, "generators", "go"))
    cedargo, inputs = check_inputs(lock, args.module)
    found += inputs
    if found:
        return found
    args.work.mkdir(parents=True, exist_ok=True)
    library = Path(output(["go", "env", "GOROOT"]).strip()) / "src"
    trees = {"cedargo": cedargo, "envoy": args.module, "library": library}
    tools, found = patched_generators(lock, args.lock, args.perennial.resolve(), args.work.resolve())
    for tree, packages in get(lock, "generators", "packages").items():
        for path, spec in packages.items():
            if "adds" in spec:
                found += check_added(added_file(args.lock, spec), spec, trees[tree], path)
    if found:
        return found
    out = generate(lock, args.lock, trees, args.work, tools)
    found = check_generated("generated", lock, out, fresh=True)
    if not found:
        # Goose as it is, from PATH: it must differ in the recorded files and in no other.
        plain = generate(lock, args.lock, trees, args.work, {tool: tool for tool in KINDS})
        found = check_generated("unpatched", lock, plain, fresh=True, patched=False)
    if not found and args.install:
        shutil.copytree(out / "Perennial", args.install / ".lake/packages/perennial/Perennial", dirs_exist_ok=True)
    return found


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--lock", type=Path, default=Path(__file__).resolve().with_name("translation.lock"))
    modes = parser.add_subparsers(dest="mode", required=True)
    g = modes.add_parser("generate")
    g.add_argument("--module", type=Path, required=True, help="the Go module that holds the package")
    g.add_argument("--perennial", type=Path, required=True, help="a checkout of the lock's Perennial, unmodified")
    g.add_argument("--work", type=Path, required=True)
    g.add_argument("--install", type=Path, help="a Lake project to copy the checked files into")
    p = modes.add_parser("patch")
    p.add_argument("--perennial", type=Path, required=True, help="a checkout of the lock's Perennial, unmodified")
    p.add_argument("--work", type=Path, required=True)
    p.add_argument("--install", type=Path, help="a Lake project to copy the checked files into")
    p.add_argument("--new-tools", required=True,
                   help="directories, as in PATH, with the Go that builds the program and generators built by it")
    c = modes.add_parser("consumed")
    c.add_argument("--project", type=Path, required=True)
    c.add_argument("--module", type=Path, required=True, help="the Go module that holds the package")
    args = parser.parse_args()
    os.environ.update(GO_ENV)
    try:
        found = run(args)
    except (Unknown, OSError, KeyError, ValueError) as why:
        print(f"UNKNOWN {type(why).__name__}: {why}")
        return 2
    for line in found:
        print(f"DIFFERS {line}")
    if not found:
        print(f"MATCHES {args.mode}")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
