#!/usr/bin/env python3
"""The packages, and for a split package the tests, one leg of a Go job runs.

    go_legs.py <module> <job> <leg> <legs> [<build flag>...]

prints on its standard output, one line each and nothing else, what the leg's `go test` is to be
given: the packages .github/go-legs.yaml lists for leg <leg> of job <job> under <module> (a
directory of the repository, `packages/envoy`), each as `./<directory>/`, in the file's order,
which is the order go test starts them in; or, for a leg that runs a group of one package's tests,
that group's `-run=^(<name>|…)$` and then the package. <legs> is how many legs the job's matrix
runs, `${{ strategy.job-total }}`; the build flags are the leg's own `go test`'s (`-race`), under
which a split package's tests are listed, so the listing is the build the run then reuses. A leg's
go test step pipes what this prints to xargs:

    python3 ../../.github/scripts/go_legs.py packages/envoy envoy-go ${{ matrix.leg }} ${{ strategy.job-total }} | xargs go test …

    go_legs.py --counted <module> <job>

prints on one line the tests the job's legs leave out because a Bazel part runs them from a counted
test binary, joined by |: the COUNTED of each counted.bzl of a package the job runs (COUNTED_FILE).
A plain go test of such a test in a CI job fails (packages/envoy/internal/countedtest), and the
package's BUILD file loads the same list for that part, so the two cannot name different tests.
A step puts it in its go test's skip:

    skip_counted=$(python3 ../../.github/scripts/go_legs.py --counted packages/envoy envoy-go)

The native package-placement rules, errors and warnings are in
.github/ci-notes/ci-job-envoy-go.md#how-the-native-package-assignments-are-validated.
The split-test rules are in
.github/ci-notes/ci-job-envoy-go-race-docs.md#how-the-native-test-groups-are-validated.
In short: every package of the module is in exactly one place of the file.
Every top-level test of a split package is in exactly one group, and a leg that runs a group runs that package alone.
A module's `twice` names, each with why, the packages two
jobs each run once in a mode of its own, a plain leg and a race leg: such a package is in the legs
of exactly two jobs, once in each (in one leg, or split by groups across legs of that job), and is
refused anywhere else. Every module's
entry has an `unlisted`, naming the job whose last leg runs each package `go list ./...` prints and
no place of the file names: a new package then runs in exactly one leg, with a warning, before
anyone lists it, as a test no group names runs in the group `placed` gives it. A problem that would
run a test twice, or nothing at all, is an error and the leg prints nothing; a list that has
merely gone stale against the source — a package no place names, a test no group names, a group
name the package no longer declares — is a warning, and the leg places that package or test
itself, by the same rule in every leg.

`go list ./...` decides what a package is, as it decides what `go test ./...` would run: a
directory whose every .go file a build constraint excludes is none, and one with only _test.go
files is one. The packages are compared by directory under the module, read from go list's
`{{.Dir}}`. `go test -list .` decides what a test is, under the same build flags as the run, so a
test behind a build tag the leg does not pass is in neither the listing nor the run.

Everything but the lines for xargs goes to standard error, the problems as GitHub error and
warning annotations on the file they are about, so nothing else reaches the go test.

It exits 1 on a problem that is an error, naming each, and 2 on a usage error and when the file
has no such module, job or leg.

The repository is the one this script sits in, so a copy of it in a fixture tree reads that
tree's file and module.
"""

import ast
import re
import subprocess
import sys
import zlib
from pathlib import Path

import yaml
from go_build_tags import go_environment, toolchain_go

ROOT = Path(__file__).resolve().parents[2]
LEGS = ".github/go-legs.yaml"
ELSEWHERE = "elsewhere"
TWICE = "twice"
UNLISTED = "unlisted"
# The module keys that are no job: each other key of a module's entry is a job whose legs it lists.
NOT_JOBS = (ELSEWHERE, TWICE, UNLISTED)
# Where a split package's groups are: GROUPS/<module>/<package>.yaml.
GROUPS = ".github/go-legs"
# A name `go test -run` matches at the top level: what `go test -list .` prints for each test,
# fuzz test and example, less the benchmarks, which no -run without -bench runs. After the prefix
# any character but whitespace and a regex metacharacter: a Go identifier may hold any Unicode
# letter (`go test` runs a `func TestÄ…` and lists it), and a name this pattern dropped would be in
# no group and in no leg's -run, with nothing to say so; while a metacharacter would make the
# group's -run a pattern rather than a list of names. packages/envoy/scripts/database-skips.sh
# holds a leg's -run names to the same rule (its TEST_NAME), so a name one accepts the other does.
TEST_NAME = re.compile(r"^(?:Test|Fuzz|Example)[^\s.*+?()\[\]{}|^$\\]*$")
# The longest -run pattern a group may print. go test hands the pattern to the test binary as one
# argument, `-test.run=<pattern>`, and Linux refuses one argument over 131,072 bytes
# (MAX_ARG_STRLEN); GNU xargs builds a command line of at most 128 KiB by default and, past it,
# starts a second go test with the arguments that did not fit, which here would be the package with
# no -run. This bound leaves the step's own flags their room under both.
PATTERN_LIMIT = 100_000
# The file of a package's tests that its counted Bazel part runs (counted_names reads it), which
# its BUILD file loads.
COUNTED_FILE = "counted.bzl"


class Place:

    def __init__(self, package: str, job: str, leg=None, group=None, runner=None):
        self.package, self.job, self.leg, self.group, self.runner = package, job, leg, group, runner

    def shown(self) -> str:
        if self.job == ELSEWHERE:
            return f"{ELSEWHERE} ({self.runner})"
        shown = f"{self.job} leg {self.leg}"
        return shown if self.group is None else f"{shown}, group {self.group}"


def module_entry(module: str, path: Path) -> dict:
    """The file's entry for `module`: each job to its legs ({leg number: [entry, ...]}, an entry
    being a package or a `{package: group}` mapping), `elsewhere` to {package: the job that runs
    it}, and `twice` to {package: why two jobs each run it}."""
    document = yaml.safe_load(path.read_text()) or {}
    entry = document.get(module)
    if not isinstance(entry, dict):
        raise LookupError(f"{path} has no entry for {module}")
    return entry


def item(listed) -> tuple:
    if isinstance(listed, str):
        return listed, None
    if isinstance(listed, dict) and len(listed) == 1:
        (package, group), = listed.items()
        if isinstance(package, str) and isinstance(group, int) and not isinstance(group, bool):
            return package, group
    return None, None


def job_packages(legs: dict) -> list:
    found = []
    for packages in (legs or {}).values():
        for listed in packages or []:
            package, _ = item(listed)
            if package is not None and package not in found:
                found.append(package)
    return found


def groups_path(module: str, package: str) -> str:
    return f"{GROUPS}/{module}/{package}.yaml"


def read_groups(module: str, package: str) -> dict:
    path = groups_path(module, package)
    try:
        document = yaml.safe_load((ROOT / path).read_text())
    except FileNotFoundError:
        raise LookupError(f"{path}, which holds the groups of {module}/{package}'s tests that its legs run, is "
                          f"not there: write it, each group number to the names of the tests that group runs")
    if not isinstance(document, dict) or not all(
            isinstance(group, int) and isinstance(names, list) and all(isinstance(name, str) for name in names)
            for group, names in document.items()):
        raise LookupError(f"{path} is not a map of each group number to a list of test names")
    return document


def places(entry: dict) -> tuple:
    named, malformed = [], []
    for job, legs in entry.items():
        if job in (TWICE, UNLISTED):
            continue
        if job == ELSEWHERE:
            named += [Place(package, ELSEWHERE, runner=runner) for package, runner in (legs or {}).items()]
            continue
        for leg, listed in (legs or {}).items():
            for written in listed or []:
                package, group = item(written)
                if package is None:
                    malformed.append((job, leg, written))
                else:
                    named.append(Place(package, job, leg=leg, group=group))
    return named, malformed


def once(expected: list, where: dict) -> tuple:
    held = set(expected)
    missing = [name for name in expected if not where.get(name)]
    twice = [name for name in expected if len(where.get(name, [])) > 1]
    unknown = [name for name in where if name not in held]
    return missing, twice, unknown


def package_argument(package: str) -> str:
    return "./" if package == "." else f"./{package}/"


def split_problems(module: str, package: str, held: list, legs_path: str) -> list:
    shown = ", ".join(place.shown() for place in held)
    if any(place.group is None for place in held) or len({place.job for place in held}) > 1:
        return [f"{module}/{package} is in {len(held)} places of {legs_path} ({shown}), so it would run in each: "
                f"keep it in one, or split its tests into groups, each place `- {package}: <group>` in a leg of "
                f"one job, or, where two jobs must each run it in a mode of its own, name it under {TWICE} with why"]
    by_group = {}
    for place in held:
        by_group.setdefault(place.group, []).append(place)
    _, twice, _ = once(sorted(by_group), by_group)
    return [f"group {group} of {module}/{package}'s tests is in {len(by_group[group])} legs of {legs_path} "
            f"({shown}), so it would run in each: keep it in one" for group in twice]


def twice_problems(module: str, package: str, held: list, legs_path: str) -> list:
    by_job = {}
    for place in held:
        by_job.setdefault(place.job, []).append(place)
    if ELSEWHERE in by_job or len(by_job) != 2:
        shown = ", ".join(place.shown() for place in held)
        return [f"{legs_path}'s {TWICE} names {module}/{package}, which is in {len(held)} place(s) "
                f"({shown or 'none'}): a package {TWICE} names runs in the legs of exactly two jobs, once in each, "
                f"so put it in a leg of each, or take it out of {TWICE} and keep it in one place"]
    found = []
    for job_held in by_job.values():
        if len(job_held) > 1 or job_held[0].group is not None:
            found += split_problems(module, package, job_held, legs_path)
    return found


def leg_numbers(legs: dict) -> list:
    """A job's leg keys as the file writes them, in number order: a digit string's length first,
    then its text, so leg 10 follows leg 9 and a key YAML read as a number sorts with the rest."""
    return sorted(legs or {}, key=lambda number: (len(str(number)), str(number)))


def leg_key(legs: dict, leg: str):
    return next((number for number in leg_numbers(legs) if str(number) == leg), None)


def last_leg(legs: dict):
    return leg_numbers(legs)[-1]


def unlisted(entry: dict, packages: list) -> list:
    held = {place.package for place in places(entry)[0]} | set(entry.get(TWICE) or {})
    return [package for package in packages if package not in held]


def unlisted_problems(entry: dict, legs_path: str) -> list:
    """What keeps the entry's `unlisted` from naming one leg that can run a package no place names:
    every entry has it, so a new package runs in one leg and never in none; it names a job of the
    entry, and that job's last leg runs whole packages (a group leg's -run would choose their tests
    too)."""
    if UNLISTED not in entry:
        return [f"{legs_path}'s entry has no {UNLISTED}, so a package `go list ./...` prints and no place names "
                f"would run in no leg: set `{UNLISTED}: <job>` to the module's plain job, whose last leg then runs "
                f"each such package"]
    job = entry[UNLISTED]
    legs = entry.get(job) if isinstance(job, str) and job not in NOT_JOBS else None
    if not isinstance(legs, dict) or not legs:
        return [f"{legs_path}'s {UNLISTED} names {job!r}, which is no job of the entry: name the job whose last "
                f"leg runs each package no place names, the module's plain job"]
    last = last_leg(legs)
    listed = legs[last]
    if any(item(written)[1] is not None for written in listed or []):
        return [f"{legs_path}'s {UNLISTED} names job {job}, whose last leg, {last}, runs a group of a package's "
                f"tests, and the group's -run would choose the tests of the packages it placed there too: give "
                f"the job a last leg of whole packages"]
    return []


def problems(module: str, entry: dict, packages: list, legs_path: str = LEGS) -> list:
    named, malformed = places(entry)
    found = [f"{legs_path} gives job {job} leg {leg} the entry {written!r}, which is neither "
             f"`- <package>` nor `- <package>: <group>`: write it as one of the two"
             for job, leg, written in malformed]
    found += unlisted_problems(entry, legs_path)
    where = {}
    for place in named:
        where.setdefault(place.package, []).append(place)
    twice = entry.get(TWICE) or {}
    _, _, unknown = once(packages, where)
    for package in packages:
        held = where.get(package, [])
        if package in twice:
            found += twice_problems(module, package, held, legs_path)
        elif len(held) > 1 or (held and held[0].group is not None):
            found += split_problems(module, package, held, legs_path)
    found += [f"{legs_path} names {module}/{package} ({', '.join(place.shown() for place in where[package])}), "
              f"which `go list ./...` does not print as a package: take it out, or follow the package where it "
              f"went" for package in unknown]
    listed = set(packages)
    found += [f"{legs_path}'s {TWICE} names {module}/{package}, which `go list ./...` does not print as a package: "
              f"take it out, or follow the package where it went" for package in twice
              if package not in listed and package not in where]
    return found


def go_packages(module: str) -> list:
    """The packages `go list ./...` prints in the module, as directories under it. It lists them as
    `go list -e -find -f {{.Dir}} ./...` with GOPROXY=off and GOFLAGS empty, as
    go_build_tags.compiled does, under go_build_tags.go_environment(): the caller's toolchain,
    platform and flag settings and `go env -w` file change no listing.
    Resolve the module's toolchain before setting GOPROXY=off, so a bootstrap go can fetch it
    through the machine's proxy if needed. The listing runs that binary under GOTOOLCHAIN=local,
    so it neither switches toolchain nor fetches one (go_build_tags.toolchain_go).
    `-find` names each package without loading its imports, so an
    import no module cache holds fails nothing. Module mode still resolves imports, and in a
    workspace it downloads a module the cache lacks and writes its checksum into go.work.sum when a
    proxy answers, so GOPROXY=off is what keeps the listing offline: a cold machine, the changes
    job's, lists the module with no network and writes nothing. -e keeps a package with an error of
    its own, a parse error say, in the listing rather than failing it. The
    directories are the same as plain `go list ./...` prints: a directory whose every file a
    constraint excludes is no package either way."""
    directory = ROOT / module
    listing = subprocess.run([toolchain_go(directory), "list", "-e", "-find", "-f", "{{.Dir}}", "./..."],
                             cwd=directory, capture_output=True, text=True,
                             env={**go_environment(), "GOPROXY": "off", "GOFLAGS": "", "GOTOOLCHAIN": "local"})
    if listing.returncode != 0:
        sys.stderr.write(listing.stderr)
        raise RuntimeError(f"`go list ./...` in {module} failed (its errors are above), so which packages the "
                           f"legs must run is unknown")
    found = []
    for line in listing.stdout.splitlines():
        relative = Path(line).resolve().relative_to(directory.resolve()).as_posix()
        found.append(relative)
    if not found:
        raise RuntimeError(f"`go list ./...` in {module} printed no package, so there is nothing to compare "
                           f"the legs with")
    return found


def go_tests(module: str, package: str, flags: list) -> list:
    """The top-level tests `go test -list .` prints for the package under the leg's build flags:
    each name -run matches, a benchmark's apart. It runs under go_build_tags.go_environment() too,
    so a caller's GOTOOLCHAIN or GOFLAGS changes no listing, and on the binary of the module's own
    toolchain under GOTOOLCHAIN=local (go_packages says why)."""
    directory = ROOT / module
    target = package_argument(package)
    listing = subprocess.run([toolchain_go(directory), "test", "-list", ".", *flags, target], cwd=directory,
                             capture_output=True, text=True, env={**go_environment(), "GOTOOLCHAIN": "local"})
    if listing.returncode != 0:
        sys.stderr.write(listing.stdout + listing.stderr)
        raise RuntimeError(f"`go test -list . {' '.join(flags + [target])}` in {module} failed (its output is "
                           f"above), so which tests the groups must run is unknown")
    found = [line for line in listing.stdout.splitlines() if TEST_NAME.match(line)]
    if not found:
        raise RuntimeError(f"`go test -list . {' '.join(flags + [target])}` in {module} printed no test, so "
                           f"there is nothing to compare the groups with")
    return found


def pattern(names: list) -> str:
    """A group's -run pattern: its names as one anchored alternation, which matches each name
    whole at the top level and runs that test's subtests with it."""
    return f"^({'|'.join(names)})$"


def placed(name: str, groups: list) -> int:
    """The group a test no group names runs in: the same group in every leg, from the name alone,
    so the legs agree without the file being edited. A rebalance moves it where its time belongs
    and the warning stops."""
    return sorted(groups)[zlib.crc32(name.encode()) % len(groups)]


def group_problems(module: str, package: str, groups: dict, tests: list) -> tuple:
    """The groups each of `tests` (the package's top-level tests) runs in, with what is wrong:
    (running, errors, warnings).

    `running` is each group number to the names its leg runs, the tests no group names placed by
    `placed`. An error is a reading under which a test would run twice or a leg would run nothing:
    a test in two groups, an empty group, a pattern too long to hand go test. A warning is a list
    that has gone stale against the source, which changes nothing about what runs: a test no group
    names, placed here, and a group name the package no longer declares, which matches nothing."""
    path = groups_path(module, package)
    errors, warnings = [], []
    where = {}
    for group, names in groups.items():
        for name in names:
            where.setdefault(name, []).append(group)
    missing, twice, unknown = once(tests, where)
    listed = set(tests)
    running = {group: [name for name in names if name in listed] for group, names in groups.items()}
    for name in missing:
        running[placed(name, list(groups))].append(name)
    errors += [f"{name} is in groups {', '.join(map(str, where[name]))} of {path}, so it would run in each: "
               f"keep it in one" for name in twice]
    # A group runs nothing when the file gives it no test, and equally when every name it gives has
    # gone from the package and no placement fell to it: its leg would run `-run=^()$`, which
    # matches nothing, and pass. The test is therefore on what the leg would really run.
    errors += [f"{path} gives group {group} no test the package has, so its leg would run none: give it "
               f"tests, or take the group out of the file and out of {LEGS}"
               for group, names in sorted(running.items()) if not names]
    warnings += [f"{name} is a test of {module}/{package} (`go test -list .`) that no group of {path} names, so "
                 f"group {placed(name, list(groups))} runs it, in this leg and in every other: add it to a group "
                 f"to choose where, or rebalance the file with go_legs_groups.py, beside this script"
                 for name in missing]
    warnings += [f"group {', '.join(map(str, where[name]))} of {path} names {name}, which `go test -list .` does "
                 f"not print as a test of {module}/{package}, so it runs nothing: take it out, or follow the test "
                 f"where it went" for name in unknown]
    for group, names in sorted(running.items()):
        if names and len(pattern(names)) > PATTERN_LIMIT:
            errors.append(f"group {group} of {path} makes a -run pattern of {len(pattern(names)):,} bytes, over "
                          f"the {PATTERN_LIMIT:,} go test and xargs can take as one argument: split the package "
                          f"into more groups")
    return running, errors, warnings


def leg_problems(job: str, legs: dict, launched: int, legs_path: str = LEGS) -> list:
    found = []
    numbers = [str(number) for number in leg_numbers(legs)]
    if numbers != [str(number) for number in range(1, launched + 1)]:
        found.append(f"{legs_path} gives job {job} legs {', '.join(numbers)}, and its matrix runs legs 1 to "
                     f"{launched}: a leg the file has and the matrix does not runs in no job, so make the two "
                     f"the same")
    for number, listed in legs.items():
        if not listed:
            found.append(f"{legs_path} gives leg {number} of job {job} no package, and xargs would hand go test "
                         f"none, which tests the module's root: give the leg a package, or take it out of the file "
                         f"and the matrix")
        elif len(listed) > 1 and any(item(written)[1] is not None for written in listed):
            found.append(f"{legs_path} gives leg {number} of job {job} a group of a package's tests beside other "
                         f"packages, and the group's -run would choose the tests of all of them: give the group "
                         f"a leg of its own")
    return found


def say(problems: list, kind: str, path: str) -> None:
    for problem in problems:
        print(f"::{kind} file={path}::{problem}", file=sys.stderr)


def run_group(module: str, job: str, leg: str, package: str, group: int, by_legs: list, flags: list) -> int:
    path = groups_path(module, package)
    try:
        groups = read_groups(module, package)
        tests = go_tests(module, package, flags)
    except (LookupError, RuntimeError) as failed:
        print(f"go_legs.py: {failed}", file=sys.stderr)
        return 1
    if sorted(by_legs) != sorted(groups):
        print(f"::error file={LEGS}::the legs of {LEGS} run groups {', '.join(map(str, sorted(by_legs)))} of "
              f"{module}/{package}'s tests, and {path} has groups {', '.join(map(str, sorted(groups)))}: a group "
              f"no leg runs runs in no job, and a leg whose group the file does not have runs nothing, so make "
              f"the two the same", file=sys.stderr)
        print(f"go_legs.py: 1 problem(s) above; leg {leg} of {job} runs nothing until the legs and {path} name "
              f"the same groups", file=sys.stderr)
        return 1
    running, errors, warnings = group_problems(module, package, groups, tests)
    say(warnings, "warning", path)
    if errors:
        say(errors, "error", path)
        print(f"go_legs.py: {len(errors)} problem(s) above; leg {leg} of {job} runs nothing until each test of "
              f"{module}/{package} is in one group of {path}", file=sys.stderr)
        return 1
    print(f"go_legs.py: leg {leg} of {job} runs group {group} of {module}/{package}'s tests, "
          f"{len(running[group])} of its {len(tests)} ({path})", file=sys.stderr)
    print(f"-run={pattern(running[group])}")
    print(package_argument(package))
    return 0


def main(argv: list) -> int:
    if len(argv) < 4 or not argv[3].isdigit() or int(argv[3]) < 1 or not all(f.startswith("-") for f in argv[4:]):
        print("go_legs.py: usage: go_legs.py <module> <job> <leg> <legs> [<build flag>...], <legs> a number "
              "above 0, each build flag one of the leg's go test's own (-race)", file=sys.stderr)
        return 2
    module, job, leg, launched, flags = argv[0], argv[1], argv[2], int(argv[3]), argv[4:]
    try:
        entry = module_entry(module, ROOT / LEGS)
    except LookupError as missing:
        print(f"go_legs.py: {missing}", file=sys.stderr)
        return 2
    legs = entry.get(job) if job not in NOT_JOBS else None
    key = leg_key(legs, leg)
    mine = None if key is None else legs[key]
    if mine is None:
        print(f"go_legs.py: {LEGS} has no leg {leg} of job {job} under {module}", file=sys.stderr)
        return 2
    try:
        packages = go_packages(module)
    except RuntimeError as failed:
        print(f"go_legs.py: {failed}", file=sys.stderr)
        return 1
    found = leg_problems(job, legs, launched) + problems(module, entry, packages)
    if found:
        say(found, "error", LEGS)
        print(f"go_legs.py: {len(found)} problem(s) above; leg {leg} of {job} runs nothing until the file runs "
              f"every package of {module} once, in the legs the job's matrix runs", file=sys.stderr)
        return 1
    # A package no place names runs in the last leg of the job `unlisted` names, and every leg says
    # so, as a test no group names runs in the group `placed` gives it: the run stays whole while
    # the file is stale, and the warning says where to list the package.
    extra = unlisted(entry, packages)
    home = (entry[UNLISTED], str(last_leg(entry[entry[UNLISTED]])))
    say([f"{module}/{package} is a package `go list ./...` prints that no place of {LEGS} names, so leg "
         f"{home[1]} of {home[0]} ({UNLISTED}) runs it: list it in {LEGS}, in the leg of the job that should run "
         f"it, as its time fits" for package in extra],
        "warning", LEGS)
    mine = [item(written) for written in mine]
    split = [(package, group) for package, group in mine if group is not None]
    if split:
        package, group = split[0]
        by_legs = [place.group for place in places(entry)[0]
                   if place.job == job and place.package == package and place.group is not None]
        return run_group(module, job, leg, package, group, by_legs, flags)
    running = [package for package, _ in mine] + (extra if home == (job, leg) else [])
    print(f"go_legs.py: leg {leg} of {job} runs {len(running)} of the {len(packages)} packages of {module}",
          file=sys.stderr)
    for package in running:
        print(package_argument(package))
    return 0


def counted_names(path: Path) -> list:
    """The names the COUNTED of the counted.bzl at path lists. The file must be data alone: an
    optional docstring and one `COUNTED = [...]` of string literals, each a test name, each once
    (comments are free); anything else is refused (ValueError), since a reader that skipped it
    could read a list other than the one Bazel loads."""
    try:
        body = ast.parse(path.read_text(), filename=str(path)).body
    except SyntaxError as error:
        raise ValueError(f"{path} is not data alone: {error}") from None
    if body and isinstance(body[0], ast.Expr) and isinstance(body[0].value, ast.Constant) \
            and isinstance(body[0].value.value, str):
        body = body[1:]
    if len(body) != 1 or not isinstance(body[0], ast.Assign) or len(body[0].targets) != 1 \
            or not isinstance(body[0].targets[0], ast.Name) or body[0].targets[0].id != "COUNTED":
        raise ValueError(f"{path} holds something other than a docstring and one `COUNTED = [...]`")
    value = body[0].value
    if not isinstance(value, ast.List) or not all(
            isinstance(item, ast.Constant) and isinstance(item.value, str) for item in value.elts):
        raise ValueError(f"{path}'s COUNTED holds something other than quoted test names")
    names = [item.value for item in value.elts]
    bad = [name for name in names if not TEST_NAME.fullmatch(name)]
    if not names or bad:
        raise ValueError(f"{path}'s COUNTED names {bad or 'nothing'}, not test names")
    if len(set(names)) != len(names):
        raise ValueError(f"{path}'s COUNTED names a test twice")
    return names


def counted_files(module: str) -> list:
    """Each counted.bzl of a package of the module, as `go list ./...` finds packages: none under a
    directory whose name starts with . or _ or is testdata, nor in a nested module."""
    found = []
    for path in sorted((ROOT / module).glob(f"**/{COUNTED_FILE}")):
        parts = path.parent.relative_to(ROOT / module).parts
        if any(part.startswith((".", "_")) or part == "testdata" for part in parts):
            continue
        if any((ROOT / module).joinpath(*parts[:depth], "go.mod").exists() for depth in range(1, len(parts) + 1)):
            continue
        found.append(path)
    return found


def counted_of_job(module: str, job: str, entry: dict) -> list:
    """The names of each counted.bzl (counted_files) of a package the job's legs run: one a place of
    the job names, or one no place names when the job is the module's unlisted job."""
    jobs = {}
    for place in places(entry)[0]:
        jobs.setdefault(place.package, set()).add(place.job)
    names = []
    for path in counted_files(module):
        package = path.parent.relative_to(ROOT / module).as_posix()
        if job in jobs.get(package, set()) or (package not in jobs and entry.get(UNLISTED) == job):
            names += counted_names(path)
    return sorted(names)


def counted_main(argv: list) -> int:
    if len(argv) != 2:
        print("go_legs.py: usage: go_legs.py --counted <module> <job>", file=sys.stderr)
        return 2
    module, job = argv
    try:
        entry = module_entry(module, ROOT / LEGS)
    except LookupError as missing:
        print(f"go_legs.py: {missing}", file=sys.stderr)
        return 2
    if job in NOT_JOBS or job not in entry:
        print(f"go_legs.py: {LEGS} has no job {job} under {module}", file=sys.stderr)
        return 2
    try:
        names = counted_of_job(module, job, entry)
    except ValueError as refused:
        print(f"go_legs.py: {refused}", file=sys.stderr)
        return 1
    print("|".join(names))
    return 0


if __name__ == "__main__":
    sys.exit(counted_main(sys.argv[2:]) if sys.argv[1:2] == ["--counted"] else main(sys.argv[1:]))
