#!/usr/bin/env python3
"""Show that translation-check.py can fail, and for the reason each fault gives.

The unmodified inputs run first and must pass: a fault that is red for some other reason shows
nothing. Each fault then changes one thing, and the check must print that fault's lines and no
other line.

Run it after `translation-check.py generate --install PROJECT`, on a machine whose scratch it may
copy a module cache into. Exit 0: every arm did what it must. Exit 1: an arm did not. Exit 2: the
unmodified inputs do not pass, so no fault was tried.
"""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import shutil
import subprocess
import sys
import tomllib
from pathlib import Path

HERE = Path(__file__).resolve().parent
ZERO = "0" * 64
NO_H1 = "h1:" + "A" * 43 + "="


def substitute(text: str, pattern: str, new: str) -> str:
    text, count = re.subn(pattern, new, text, flags=re.M | re.S)
    assert count == 1, (pattern, count)
    return text


# Constant expressions of an untyped float at each kind of type. The fourth needs more digits than a
# float64 has, and the last ones are not integers.
CONSTANTS = [("int", "807 * 1e6"), ("int", "192 * 1e6"), ("int", "-1.5 * 2"),
             ("int64", "9.007199254740993e15 * 1"), ("uint64", "1.8446744073709551615e19 * 1"),
             ("int32", "2.147483647e9 * 1"), ("uint16", "6.5535e4 * 1"), ("uint8", "2.55e2 * 1"),
             ("bool", "1.5*2 < 3.5"), ("bool", "1.5*2 > 3.5"),
             ("float64", "0.1 * 3"), ("float64", "1.0 / 3"), ("float32", "0.1 * 3")]
# Go refuses these, so they must stop the generator: an integer here would be a value cut short.
NOT_INTEGERS = [("int", "1.5 * 3"), ("int", "807.5 * 1.0"), ("uint8", "2.555e2 * 1")]


def check_constants(work: Path) -> bool:
    """Compare each constant that the patched Goose writes with the one Go computes."""
    module = work / "constants"
    (module / "cmd").mkdir(parents=True)
    (module / "config").mkdir()
    (module / "go.mod").write_text("module example.com/constants\n\ngo 1.26\n")

    def translate(tool: str, cases: list[tuple[str, str]], out: str) -> tuple[int, list[list[str]]]:
        functions = "".join(f"func F{i}() {t} {{ return {e} }}\n" for i, (t, e) in enumerate(cases))
        (module / "constants.go").write_text(f"package constants\n\n{functions}")
        done = subprocess.run([tool, "-out", str(module / out), "-configdir", str(module / "config"), "-dir", str(module), "."],
                              cwd=module, capture_output=True, text=True)
        file = module / out / "example_com/constants.lean"
        if done.returncode != 0 or not file.is_file():
            return done.returncode or 1, []
        found = []
        for i in range(len(cases)):
            body = re.search(rf"def F{i}\.impl\b.*?(?=\n\n|\Z)", file.read_text(), re.S)
            found.append(re.findall(r"W\d+ \(?-?\d+\)?|#true|#false|untypedFloat", body[0]) if body else [])
        return 0, found

    built = sorted((work / "unmodified-generate").glob("patched-*/goose"))
    if len(built) != 1:
        print(f"BAD  constants: {len(built)} patched generators, 1 wanted")
        return False
    code, patched = translate(str(built[0]), CONSTANTS, "patched")
    # Go's own values, as the bits of a float and the number itself otherwise.
    show = {"float64": "math.Float64bits(c.F{0}())", "float32": "math.Float32bits(c.F{0}())"}
    lines = "".join(f"\tfmt.Println({show.get(t, 'c.F{0}()').format(i)})\n" for i, (t, _) in enumerate(CONSTANTS))
    (module / "cmd/main.go").write_text('package main\n\nimport (\n\t"fmt"\n\t"math"\n\n\tc "example.com/constants"\n)\n\n'
                                        f"func main() {{\n{lines}}}\n")
    ran = subprocess.run(["go", "run", "./cmd"], cwd=module, capture_output=True, text=True)
    computed = ran.stdout.split()
    good = code == 0 and ran.returncode == 0 and len(patched) == len(computed) == len(CONSTANTS)
    for (t, e), wrote, value in zip(CONSTANTS, patched, computed):
        width = {"int32": 32, "float32": 32, "uint16": 16, "uint8": 8}.get(t, 64)
        want = f"#{value}" if t == "bool" else (width, int(value))
        one = wrote[0] if len(wrote) == 1 else ""
        number = re.fullmatch(r"W(\d+) \(?(-?\d+)\)?", one)
        same = (int(number[1]), int(number[2])) == want if number else one == want
        good &= same
        print(f"{'ok  ' if same else 'BAD '} constant {t} {e}: Goose {wrote}, Go {value}")
    if not good and ran.returncode != 0:
        print(ran.stderr[-300:])
    for i, case in enumerate(NOT_INTEGERS):
        code, wrote = translate(str(built[0]), [case], f"refused-{i}")
        refused = code != 0
        good &= refused
        print(f"{'ok  ' if refused else 'BAD '} constant {case[0]} {case[1]}: refused with {code}" + ("" if refused else f", wrote {wrote}"))
    # Goose as it is writes the operation, so this comparison can fail.
    code, plain = translate("goose", CONSTANTS[:2], "plain")
    fires = code == 0 and all("untypedFloat" in wrote for wrote in plain)
    print(f"{'ok  ' if fires else 'BAD '} constants without the patch: {plain}")
    return good and fires


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("module", "project", "work"):
        parser.add_argument(f"--{name}", type=Path, required=True)
    parser.add_argument("--later", type=Path, required=True, help="the package at a commit that adds a file")
    parser.add_argument("--gomodcache", type=Path, required=True, help="the module cache the build resolved")
    parser.add_argument("--perennial", type=Path, required=True, help="a checkout of the lock's Perennial, unmodified")
    parser.add_argument("--perennial-tools", required=True,
                        help="directories, as in PATH, with the Go that Perennial uses and generators built by it")
    args = parser.parse_args()
    args.work.mkdir(parents=True, exist_ok=True)
    text = (HERE / "translation.lock").read_text()
    lock = tomllib.loads(text)
    package = Path(lock["source"]["package"]).relative_to(lock["source"]["module"])
    cedar_go = lock["inputs"]["cedar_go"]
    generated = max(lock["generated"], key=lambda n: lock["generated"][n]["sorry"])
    header = re.escape(f'[generated."{generated}"]')
    source = next(iter(lock["source"]["sha256"]))
    failed = 0

    # The checker reads each patch, and the file that the translation adds, beside the lock it is given.
    added = lock["generators"]["packages"]["envoy"]["./internal/cipher/policyrev"]
    for file in (*(table["file"] for table in (*lock["perennial_patch"].values(), lock["goose_patch"])), added["adds"]):
        shutil.copy(HERE / file, args.work)

    def arm(name: str, code: int, lines: list[str], lock_text: str = text, module: Path | None = None,
            project: Path | None = None, gomodcache: Path | None = None, patch: bool = False) -> None:
        """`lines` are the starts of the lines the check must print, all of them, in order."""
        nonlocal failed
        path = args.work / f"{name}.lock"
        path.write_text(lock_text)
        argv = [sys.executable, str(HERE / "translation-check.py"), "--lock", str(path)]
        if project is not None:
            argv += ["consumed", "--project", str(project), "--module", str(module or args.module)]
        else:
            argv += ["patch" if patch else "generate", "--work", str(args.work / name), "--perennial", str(args.perennial)]
            argv += [] if patch else ["--module", str(module or args.module)]
        env = dict(os.environ, GOMODCACHE=str(gomodcache or args.gomodcache))
        if patch:
            argv += ["--new-tools", env["PATH"]]
            env["PATH"] = f"{args.perennial_tools}{os.pathsep}{env['PATH']}"
        done = subprocess.run(argv, capture_output=True, text=True, env=env)
        printed = done.stdout.splitlines()
        good = done.returncode == code and len(printed) == len(lines) and all(map(str.startswith, printed, lines))
        failed += not good
        print(f"{'ok  ' if good else 'BAD '} {name}: exit {done.returncode}, wanted {code}")
        for line in printed + ([] if good else done.stderr.splitlines()[-5:]):
            print(f"       {line[:230]}")

    arm("unmodified-generate", 0, ["MATCHES generate"])
    arm("unmodified-consumed", 0, ["MATCHES consumed"], project=args.project)
    if failed:
        print("UNKNOWN: the unmodified inputs do not pass, so no fault was tried")
        return 2

    arm("source-table-removed", 2, ["UNKNOWN Unknown: translation.lock has no source.sha256"],
        substitute(text, r"^\[source\.sha256\]\n.*?(?=^\[)", ""))
    arm("source-row-removed", 1, [f"DIFFERS source {source}: present and not recorded"],
        substitute(text, rf'^"{re.escape(source)}" = .*?\n', ""))
    arm("source-digest-changed", 1, [f"DIFFERS source {source}: recorded {ZERO}"],
        substitute(text, rf'^"{re.escape(source)}" = "[0-9a-f]+"', f'"{source}" = "{ZERO}"'))
    arm("generated-table-removed", 2, ["UNKNOWN Unknown: translation.lock has no generated"],
        text[:text.index('[generated."')])
    arm("generated-row-removed", 1, [f"DIFFERS generated {generated}: present and not recorded"],
        substitute(text, rf"^{header}\nsha256 = [^\n]*\nsorry = \d+\n", ""))
    arm("generated-digest-changed", 1, [f'DIFFERS generated {generated}: recorded sha256 = "{ZERO}"'],
        substitute(text, rf'^{header}\nsha256 = "[0-9a-f]+"', f'[generated."{generated}"]\nsha256 = "{ZERO}"'))
    arm("sorry-count-removed", 2, [f"UNKNOWN Unknown: generated {generated}: a row is"],
        substitute(text, rf"(^{header}\nsha256 = [^\n]*\n)sorry = \d+\n", r"\1"))
    arm("go-version-changed", 1, ["DIFFERS go: recorded go1.26.11", "DIFFERS goose go:", "DIFFERS proofgen go:"],
        substitute(text, r'^\[generators\]\ngo = "[^"]+"', '[generators]\ngo = "1.26.11"'))
    arm("generator-revision-changed", 1, ["DIFFERS goose revision:", "DIFFERS proofgen revision:"],
        substitute(text, r'^perennial = "[^"]+"', f'perennial = "{ZERO[:40]}"'))
    # Without it Goose gives schemaText no initial value and says nothing.
    arm("embed-not-named", 1, ["DIFFERS generated Perennial/Code/github_com/sjawhar/envoy/internal/cipher/cedarpolicy.lean: recorded"],
        substitute(text, r"^embeds = [^\n]*\n", ""))

    # The file that the translation adds to policyrev. Without it, or without its import, Goose gives
    # ProfileRow no fields. It may import only what the package depends on, and declare nothing.
    ours = (HERE / added["adds"]).read_text()
    named = r"^adds = [^\n]*\nadds_sha256 = [^\n]*\n"
    opaque = [f"DIFFERS generated Perennial/{kind}/github_com/sjawhar/envoy/internal/cipher/policyrev.lean: recorded"
              for kind in ("Code", "GeneratedProof")]

    def added_arm(name: str, code: int, lines: list[str], body: str | None, record: bool = True) -> None:
        file = f"{name}.go.txt"
        if body is not None:
            (args.work / file).write_text(body)
        digest = hashlib.sha256((body or "").encode()).hexdigest() if record else added["adds_sha256"]
        arm(name, code, lines, substitute(text, named, f'adds = "{file}"\nadds_sha256 = "{digest}"\n'))

    arm("added-file-not-named", 1, opaque, substitute(text, named, ""))
    added_arm("added-file-missing", 2, ["UNKNOWN Unknown: no file at added-file-missing.go.txt"], None)
    added_arm("added-file-altered", 1, ["DIFFERS added file added-file-altered.go.txt: recorded"], ours + "//\n", record=False)
    added_arm("added-file-altered-and-recorded", 1, opaque, ours.replace('"encoding/json/jsontext"', '"errors"'))
    added_arm("added-file-new-dependency", 1, ["DIFFERS added file added-file-new-dependency.go.txt: imports net/http, which"],
              ours + 'import _ "net/http"\n')
    added_arm("added-file-declares", 1, ["DIFFERS added file added-file-declares.go.txt: holds more than"], ours + "\nvar added = 1\n")

    # cedar-go: the version, the checksum, a replacement, and the bytes on disk, one arm each.
    arm("cedar-go-version-changed", 1, ["DIFFERS cedar-go version: recorded v0.0.1"],
        substitute(text, r'^version = "[^"]+"', 'version = "v0.0.1"'))
    arm("cedar-go-h1-changed", 1, [f"DIFFERS cedar-go checksum: recorded {NO_H1}",
                                   f"DIFFERS cedar-go directory: recorded {NO_H1}"],
        substitute(text, r'^h1 = "[^"]+"', f'h1 = "{NO_H1}"'))

    other = args.work / "module-without-the-package"
    other.mkdir()
    arm("module-without-the-package", 2, ["UNKNOWN Unknown: no package at"], module=other)

    later = args.work / "later-module"
    shutil.copytree(args.module, later, ignore=lambda d, _: [package.name] if Path(d) == args.module / package.parent else [])
    shutil.copytree(args.later, later / package)
    arm("later-commit", 1, ["DIFFERS source rows.go: present and not recorded", "DIFFERS source entities.go: recorded",
                            "DIFFERS source label.go: recorded", "DIFFERS source schema.cedarschema: recorded",
                            "DIFFERS source schema.go: recorded", "DIFFERS source snapshot.go: recorded"], module=later)

    # A copy of the resolved module. The cache it sits in is the one the check reads, so these two
    # arms move the directory the build would compile, not a lookalike beside it.
    where = args.gomodcache / cedar_go["module"].replace("/", os.sep)
    copied = args.work / "cedargo-changed"
    shutil.copytree(args.gomodcache / "cache/download", copied / "cache/download", dirs_exist_ok=True)
    unpacked = copied / f"{cedar_go['module']}@{cedar_go['version']}"
    shutil.copytree(Path(f"{where}@{cedar_go['version']}"), unpacked)

    # A replacement first, while that copy still holds the recorded bytes: a directory replacement
    # carries no checksum, and the directory it names is this one, so those are its two lines.
    replaced = args.work / "replaced-module"
    shutil.copytree(args.module, replaced)
    mod = replaced / "go.mod"
    mod.write_text(mod.read_text() + f"\nreplace {cedar_go['module']} => {unpacked}\n")
    arm("cedar-go-replaced", 1, [f"DIFFERS cedar-go: replaced by {unpacked}",
                                 "DIFFERS cedar-go checksum: recorded"], module=replaced)

    # The same copy, one byte longer, resolved with no replacement: the directory alone differs.
    (unpacked / "types/entity_uid.go").chmod(0o644)
    with (unpacked / "types/entity_uid.go").open("a") as f:
        f.write("// changed\n")
    arm("cedar-go-changed", 1, ["DIFFERS cedar-go directory: recorded"], gomodcache=copied)

    root = args.project / ".lake/packages/perennial"
    target, original = root / generated, (root / generated).read_text()
    extra = target.with_name("unrecorded.lean")
    try:
        target.write_text(original + "-- changed\n")
        arm("consumed-file-changed", 1, [f"DIFFERS consumed {generated}: recorded"], project=args.project)
        target.write_text(original)
        extra = root / Path(generated).with_suffix("") / "unrecorded.lean"
        extra.parent.mkdir(parents=True, exist_ok=True)
        extra.write_text("")
        arm("consumed-file-added", 1, [f"DIFFERS consumed {extra.relative_to(root)}: present and not recorded"], project=args.project)
    finally:
        target.write_text(original)
        extra.unlink(missing_ok=True)

    # The patch of Perennial's time. A patch is read beside the lock, so each arm has its own copy.
    config = "Perennial/Code/time.toml"
    time_patch = lock["perennial_patch"]["time"]
    original_patch = (HERE / time_patch["file"]).read_text()

    def patch_arm(name: str, code: int, lines: list[str], patch: str | None = original_patch,
                  record: bool = False, lock_text: str = text, table: dict = time_patch) -> None:
        file = f"{name}.patch"
        if patch is not None:
            (args.work / file).write_text(patch)
        lock_text = substitute(lock_text, rf'^file = "{re.escape(table["file"])}"', f'file = "{file}"')
        if record:
            digest = hashlib.sha256(patch.encode()).hexdigest()
            lock_text = substitute(lock_text, rf'^sha256 = "{table["sha256"]}"', f'sha256 = "{digest}"')
        arm(name, code, lines, lock_text, patch=table is not lock["goose_patch"])

    patch_arm("patch-unmodified", 0, ["MATCHES patch"])
    patch_arm("patch-missing", 2, ["UNKNOWN Unknown: no patch at patch-missing.patch"], patch=None)
    patch_arm("patch-altered", 1, ["DIFFERS patch: recorded"], original_patch.replace('"norm", ', "", 1))
    # The digest of the altered patch is recorded too, so only what it produces can give it away.
    patch_arm("patch-altered-and-recorded", 1,
              [f"DIFFERS patched {config}: recorded", "DIFFERS patched Perennial/Code/time.lean: recorded"],
              original_patch.replace('"norm", ', "", 1), record=True)
    for key, was, now in (("generator_go", "1.26.11", "1.27.3"), ("patched_go", "1.27.3", "1.26.11")):
        assert text.count(f'{key} = "{was}"') == len(lock["perennial_patch"])
        arm(f"patch-other-{key}", 1, [f"DIFFERS go: recorded go{now}", "DIFFERS goose go:", "DIFFERS proofgen go:"],
            text.replace(f'{key} = "{was}"', f'{key} = "{now}"'), patch=True)
    # A project that has everything but the patch: Lean read Perennial's own time.
    config_file, patched_config = root / config, (root / config).read_text()
    try:
        config_file.write_text((args.perennial / config).read_text())
        arm("patch-not-in-the-project", 1, [f"DIFFERS consumed {config}: recorded"], project=args.project)
    finally:
        config_file.write_text(patched_config)

    # The patch of Perennial's fmt and strconv. The altered line is one of the two trusted stubs: it makes
    # a function that must have no behaviour return, so a proof could pass through it.
    fmt_patch = lock["perennial_patch"]["fmt"]
    original_fmt = (HERE / fmt_patch["file"]).read_text()
    stub = '+  λ: "p" "arg" "value" "v" "size" "verb", '
    altered = original_fmt.replace(stub + 'Panic "fmt: fmtComplex is not modelled"', stub + "#()", 1)
    trusted = "Perennial/TrustedCode/fmt.lean"
    patch_arm("fmt-patch-missing", 2, ["UNKNOWN Unknown: no patch at fmt-patch-missing.patch"], patch=None, table=fmt_patch)
    patch_arm("fmt-patch-altered", 1, ["DIFFERS patch: recorded"], altered, table=fmt_patch)
    patch_arm("fmt-patch-altered-and-recorded", 1, [f"DIFFERS patched {trusted}: recorded"], altered, record=True, table=fmt_patch)
    # A patch that changes one file more than the lock says, with everything else recorded.
    row = re.escape(f'"{trusted}" = ') + r"\{[^\n]*\}\n"
    arm("fmt-patch-file-not-recorded", 1, [f"DIFFERS patched {trusted}: changed and not recorded"],
        substitute(text, "^" + row, ""), patch=True)
    trusted_file, patched_stubs = root / trusted, (root / trusted).read_text()
    try:
        trusted_file.write_text((args.perennial / trusted).read_text())
        arm("fmt-patch-not-in-the-project", 1, [f"DIFFERS consumed {trusted}: recorded"], project=args.project)
    finally:
        trusted_file.write_text(patched_stubs)

    # The packages that need no patch: one that does differ, and one that a theorem's premises name and the
    # lock leaves out.
    listed = r'^packages = \["cmp", '
    arm("unchanged-package-differs", 1, ["DIFFERS unchanged Perennial/Code/math.lean: recorded"],
        substitute(text, listed, 'packages = ["math", "cmp", '), patch=True)
    arm("premise-not-covered", 1, ["DIFFERS premise Perennial/Code/cmp.lean: not tied"],
        substitute(text, listed, "packages = ["), project=args.project)
    # The packages whose initialisers the translation leaves out: one that the lock does not name, and one that
    # it names and the translation runs.
    left_out = r'^"fmt" = \["internal/fmtsort", '
    arm("initialiser-left-out-unsaid", 1, ["DIFFERS initialiser fmt: leaves out internal/fmtsort, and the lock does not say so"],
        substitute(text, left_out, '"fmt" = ['), project=args.project)
    arm("initialiser-said-left-out", 1, ["DIFFERS initialiser fmt: does not leave out errors, and the lock says so"],
        substitute(text, left_out, '"fmt" = ["errors", "internal/fmtsort", '), project=args.project)

    # The patch of Goose, with the same faults.
    goose_patch = lock["goose_patch"]
    original_goose = (HERE / goose_patch["file"]).read_text()
    altered = original_goose.replace("types.UntypedString, types.UntypedFloat:", "types.UntypedString, types.UntypedNil:", 1)
    constants_file = "Perennial/Code/github_com/cedar_policy/cedar_go/types.lean"
    patch_arm("goose-patch-missing", 2, ["UNKNOWN Unknown: no patch at goose-patch-missing.patch"], patch=None, table=goose_patch)
    patch_arm("goose-patch-altered", 1, ["DIFFERS patch: recorded"], altered, table=goose_patch)
    patch_arm("goose-patch-altered-and-recorded", 1, [f"DIFFERS generated {constants_file}: recorded"], altered,
              record=True, table=goose_patch)
    # What Goose writes without the patch is recorded too, so the patch cannot be the reason for more.
    unpatched = lock["goose_patch"]["unpatched"][constants_file]
    arm("goose-unpatched-digest-changed", 1, [f"DIFFERS unpatched {constants_file}: recorded"],
        substitute(text, rf'= "{unpatched}"', f'= "{ZERO}"'))

    failed += not check_constants(args.work)

    print(f"{'every arm did what it must' if not failed else f'{failed} arms did not do what they must'}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
