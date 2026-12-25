"""Compare public case-cap declarations and exception rows with the trusted change base."""

import json
import posixpath
import re
import subprocess
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path

from bazel_patterns import path_of

EXCEPTIONS = Path("bazel/test-case-exceptions.tsv")
HEADER = "public_target\trunner\tcase_id\tcap_seconds\tfrom"
CHECKER = "//bazel/casecap:check"
GO_WRAPPER = "//bazel/go:wrapper.sh"
SEED_COMMIT = "3c056acdc61ef1ea45c2f7f0e0226831079799ef"
SEED_BLOB = "777bc2eba773e237063a27a940afce442338716e"
DEFAULT = 60
FRAGMENTS = "bazel/casecap/fragments/"
FRAGMENT_LABEL = "//bazel/casecap/fragments:"
CHECK_PATH = "bazel/casecap/graph.py"


def changed_paths(base, root):
    words = (
        subprocess.check_output(
            ["git", "diff", "--name-status", "--no-renames", "-z", base, "--"], cwd=root
        )
        .decode()
        .rstrip("\0")
        .split("\0")
    )
    return dict(zip(words[1::2], words[::2], strict=True)) if words != [""] else {}


def scan_scope(changes, adopted):
    """Content edits with stable paths cannot change the declared cap graph."""
    if not adopted:
        return None
    fragments = set()
    for path, status in changes.items():
        if path.startswith(FRAGMENTS) and path.endswith(".tsv"):
            fragments.add(FRAGMENT_LABEL + path.removeprefix(FRAGMENTS))
        elif path == str(EXCEPTIONS):
            continue  # Compare the targets with changed rows.
        elif (
            status != "M"
            or path.endswith((".bzl", ".sh", ".bash", ".bazelrc"))
            or path.rsplit("/", 1)[-1]
            in {
                "BUILD",
                "BUILD.bazel",
                "MODULE.bazel",
                "REPO.bazel",
                "WORKSPACE",
                "WORKSPACE.bazel",
                "package.json",
                "bun.lock",
                "bunfig.toml",
                ".bazelrc",
            }
            or path.startswith(("bazel/", ".github/workflows/"))
        ):
            return None
    return fragments


Key = tuple[str, str, str]


@dataclass(frozen=True)
class Row:
    cap: int
    source: Key | None = None


def compact(value):
    return (
        json.dumps(value, ensure_ascii=False, separators=(",", ":"))
        .replace("\u2028", "\\u2028")
        .replace("\u2029", "\\u2029")
    )


def repo_path(file):
    return (
        file not in ("", ".", "..")
        and not file.startswith(("/", "../"))
        and not any(c in file for c in "\\\0")
        and posixpath.normpath(file) == file
    )


def main_label(label):
    return isinstance(label, str) and re.fullmatch(r"//[^:\s]*:[^:\s]+", label)


def key(label, runner, parts):
    if not main_label(label) or runner not in ("go", "bun"):
        raise ValueError("expected a public main-repository target and go or bun")
    if not isinstance(parts, list) or any(not isinstance(part, str) for part in parts):
        raise ValueError("case identity must be a JSON array of strings")
    if runner == "go":
        if len(parts) != 1 or (parts[0] and not re.fullmatch(r"(?:Test|Fuzz|Example)\w*", parts[0])):
            raise ValueError("Go identity must name one top-level case or the package")
    elif len(parts) < 2 or not (
        repo_path(parts[0]) or (parts[0] == "" and len(parts) == 2 and repo_path(parts[1]))
    ):
        raise ValueError("Bun identity must name a repository-relative file or case")
    return label, runner, compact(parts)


def read_rows(content, source, *, labels=None):
    rows = {}
    previous = None
    prefixes = {label.encode() for label in labels} if labels is not None else None
    for number, raw in enumerate(content.split(b"\n"), 1):
        if prefixes is not None and raw.partition(b"\t")[0] not in prefixes:
            continue
        line = raw.decode()
        if not line or (number == 1 and line == HEADER):
            continue
        try:
            label, runner, case, cap, origin = line.split("\t")
            current = key(label, runner, json.loads(case))
            if current[-1] != case or not re.fullmatch(r"[1-9][0-9]{0,8}", cap):
                raise ValueError(
                    "expected compact canonical case JSON and positive whole seconds"
                )
            if previous is not None and current <= previous:
                raise ValueError("duplicate or unsorted exception")
            moved = None
            if origin != "-":
                parts = json.loads(origin)
                if (
                    not isinstance(parts, list)
                    or len(parts) != 3
                    or compact(parts) != origin
                    or parts[1] != runner
                ):
                    raise ValueError(
                        "from must name one canonical exception of the same runner"
                    )
                moved = key(*parts)
            rows[current] = Row(int(cap), moved)
            previous = current
        except (TypeError, ValueError) as error:
            raise ValueError(f"{source}:{number}: {error}") from error
    return rows


def fragment_text(rows):
    return "".join(f"{case}\t{cap}\n" for case, cap in sorted(rows.items()))


def outside_case(case):
    return case.startswith('[""')


def compare(head, before, defaults, problems, *, base_tests=None):
    for current, row in sorted(head.items()):
        label, runner, case = current
        where = f"{label} {runner} {case}"
        source = current
        old = before.get(current)
        if old is None:
            if outside_case(case):
                problems.append(f"{where}: new outside-case exception")
                continue
            if row.source is None:
                problems.append(
                    f"{where}: new exception needs from a removed base exception"
                )
                continue
            if row.source in head:
                problems.append(
                    f"{where}: from {row.source} still has a head exception"
                )
                continue
            if outside_case(row.source[2]):
                problems.append(f"{where}: cannot move an outside-case exception")
                continue
            old = before.get(row.source)
            if old is None:
                problems.append(
                    f"{where}: from {row.source} has no exception at the change base"
                )
                continue
            source = row.source
        elif row.source is not None and row.source != old.source:
            problems.append(
                f"{where}: from is only for a newly moved or split exception"
            )
        if row.cap > old.cap:
            problems.append(f"{where}: cap rose from {old.cap} to {row.cap} seconds")
        if (
            base_tests is not None
            and label in defaults
            and source[0] not in base_tests
            and row.cap > DEFAULT
        ):
            problems.append(
                f"{where}: no target at the change base for cap {row.cap}; "
                f"use at most {DEFAULT} seconds"
            )
    for current in sorted(before.keys() - head.keys()):
        label, runner, case = current
        # Without a verified head census, absence from the file is not evidence that a
        # case stopped running. Conservatively assume it can run while its target exists.
        if label in defaults and defaults[label] > before[current].cap:
            problems.append(
                f"{label} {runner} {case}: removing cap {before[current].cap} raises the cap to {defaults[label]} seconds"
            )


def trusted_rows(base, files):
    candidate = files / EXCEPTIONS
    if candidate.is_file():
        return read_rows(
            candidate.read_bytes(), f"{base}:{EXCEPTIONS}"
        ), f"change base {base}"
    if (files / CHECK_PATH).is_file():
        recorded = subprocess.run(
            ["git", "show", f"{base}:{EXCEPTIONS}"], capture_output=True, check=False
        )
        if recorded.returncode:
            raise ValueError(
                f"comparison UNKNOWN: change base {base} has no {EXCEPTIONS}"
            )
        return read_rows(recorded.stdout, f"{base}:{EXCEPTIONS}"), f"change base {base}"
    if not SEED_COMMIT or not SEED_BLOB:
        raise ValueError(f"comparison UNKNOWN: change base {base} has no {EXCEPTIONS}")
    ancestor = subprocess.run(
        ["git", "merge-base", "--is-ancestor", SEED_COMMIT, base],
        capture_output=True,
        check=False,
    )
    if ancestor.returncode:
        raise ValueError(
            f"comparison UNKNOWN: change base {base} is not descended from census commit {SEED_COMMIT}"
        )
    try:
        seed = subprocess.check_output(["git", "cat-file", "blob", SEED_BLOB])
    except subprocess.CalledProcessError as error:
        raise ValueError(
            f"comparison UNKNOWN: cannot read pinned case seed {SEED_BLOB}"
        ) from error
    return read_rows(
        seed, f"audited seed {SEED_BLOB}"
    ), f"pinned seed {SEED_BLOB} from {SEED_COMMIT}"


def route(graph, public):
    chain = [public]
    while (kind := graph.rules[chain[-1]].kind) in (
        "timed_service_test",
        "service_test",
        "service_test_binary",
    ):
        links = graph.values(
            chain[-1], "service" if kind == "timed_service_test" else "test"
        )
        if len(links) != 1 or links[0] not in graph.rules or links[0] in chain:
            raise ValueError(f"{chain[-1]}: no unique execution rule")
        chain.append(links[0])
    return chain


def case_owners(graph):
    capped = {
        label for label in graph.tests() if "go-case-cap" in graph.values(label, "tags")
    }
    return {
        label: match[1]
        for label in capped
        if (match := re.fullmatch(r"(.+)_shard_[0-9]+", label)) and match[1] in capped
    }


def env_of(graph, label):
    attr = graph.rules[label].attrs.get("env", {})
    env = {}
    for entry in attr.get("stringDictValue", ()):
        if (
            entry["key"].startswith(("LEGION_CASE_CAP", "LEGION_GO_RIG_CASE_CAP"))
            and entry["key"] in env
        ):
            raise ValueError(f"{label}: ambiguous {entry['key']} declaration")
        env[entry["key"]] = entry["value"]
    return env


def rig_binaries(graph):
    return {
        binary
        for label, rule in graph.rules.items()
        if rule.kind == "rig_binaries"
        for binary in graph.values(label, "binaries")
        if binary in graph.rules and "manual" in graph.values(binary, "tags")
    }


def runners_of(graph, public, chain):
    if graph.rules[public].kind == "go_test":
        raise ValueError("raw Go test bypasses the case cap wrapper")
    tags = {tag for label in chain for tag in graph.values(label, "tags")}
    junit = any("--junit" in graph.values(label, "args") for label in chain)
    bun = "bun-case-cap" in tags or ("bun-runner" in tags and junit)
    if bun and not junit:
        raise ValueError("capped Bun runner no longer requests JUnit")
    go = "go-case-cap" in tags or any(
        GO_WRAPPER in graph.values(label, "srcs")
        or any(GO_WRAPPER in word for word in graph.values(label, "args"))
        or any(
            GO_WRAPPER in env_of(graph, label).get(key, "")
            for key in ("LEGION_WRAPPED_TEST", "SERVICE_TEST_INNER")
        )
        or (
            GO_WRAPPER in graph.values(label, "data")
            and any(
                key in env_of(graph, label)
                for key in ("LEGION_CASE_CAP_TARGET", "LEGION_GO_RIG_CASE_CAP_TARGET")
            )
        )
        for label in chain
    )
    if not go:
        for label in chain:
            for executable in graph.values(label, "srcs"):
                if (
                    executable in graph.rules
                    and graph.rules[executable].kind == "go_test"
                ):
                    raise ValueError(
                        f"{executable} runs without the Go case cap wrapper"
                    )
    result = []
    if bun:
        result.append(("bun", "LEGION_CASE_CAP"))
    if go:
        result.append(("go", "LEGION_GO_RIG_CASE_CAP" if bun else "LEGION_CASE_CAP"))
    return result


def resolve_label(label, reference):
    match = re.fullmatch(r"\$\(rlocationpath (//[^:\s]*:[^:\s]+|:[^:\s]+)\)", reference)
    if not match:
        raise ValueError(
            "LEGION_CASE_CAPS must be default or $(rlocationpath <fragment label>)"
        )
    return label.split(":", 1)[0] + match[1] if match[1].startswith(":") else match[1]


def declared_fragment(graph, label, chain, runner, prefix):
    identity, caps = prefix + "_TARGET", prefix + "S"
    for rule in chain:
        inherited = {identity, caps} & set(graph.values(rule, "env_inherit"))
        if inherited:
            raise ValueError(f"{runner}: cannot inherit {', '.join(sorted(inherited))}")
    declared = [
        (rule, env)
        for rule in chain
        if identity in (env := env_of(graph, rule)) or caps in env
    ]
    if len(declared) != 1 or declared[0][1].get(identity) != label:
        raise ValueError(
            f"{runner}: missing or conflicting {identity} on execution route"
        )
    owner, env = declared[0]
    reference = env.get(caps)
    if reference is None:
        raise ValueError(f"{runner}: missing {caps} declaration")
    data = graph.values(owner, "data")
    if CHECKER not in data:
        raise ValueError(f"{runner}: missing {CHECKER} in data")
    if reference == "default":
        return None
    fragment = resolve_label(owner, reference)
    if fragment not in data:
        raise ValueError(f"{runner}: exception fragment {fragment} not in data")
    return fragment


def declarations(graph, ceilings, head, root, problems, warnings=None, *, changed_fragments=None):
    remaining = defaultdict(dict)
    for (label, runner, case), row in head.items():
        remaining[label, runner][case] = row.cap
    owners = case_owners(graph)
    shards = defaultdict(list)
    for label, owner in owners.items():
        shards[owner].append(label)
    matched, exceeded = set(), set()
    fragments = {}
    defaults = {}
    all_tests = set(graph.tests())
    fixtures = rig_binaries(graph)
    for label, ceiling in ceilings.items():
        # The wrapper inventory checks that every ci-inner has an owner, including
        # source-only fixtures held through a filegroup rather than direct public data.
        if label in fixtures or "ci-inner" in graph.values(label, "tags"):
            continue
        owner = owners.get(label, label)
        try:
            chain = route(graph, label)
            expected = {}
            used = set()
            for runner, prefix in runners_of(graph, label, chain):
                rows = remaining.get((owner, runner), {})
                matched.add((owner, runner))
                defaults[owner] = min(defaults.get(owner, DEFAULT), ceiling)
                for case, seconds in rows.items():
                    if seconds > ceiling and (owner, runner, case) not in exceeded:
                        exceeded.add((owner, runner, case))
                        problems.append(
                            f"{owner} {runner} {case}: cap {seconds} exceeds target ceiling {ceiling}"
                        )
                ref = declared_fragment(graph, label, chain, runner, prefix)
                if ref:
                    used.add(ref)
                elif rows:
                    raise ValueError(
                        f"{runner}: missing exception fragment (action declares default)"
                    )
                expected.update(rows)
            if len(used) > 1:
                raise ValueError(
                    "multiple cap fragments; use the same fragment for both runners"
                )
            if not used:
                continue
            fragment = used.pop()
            package, _, name = owner[2:].partition(":")
            relative = f"{package}/{name}" if package else name
            canonical = f"{FRAGMENT_LABEL}{relative}.tsv"
            if fragment != canonical:
                raise ValueError(f"cap fragment must be {canonical}, got {fragment}")
            if not expected:
                raise ValueError(
                    f"unexpected fragment {fragment} on a default-only action"
                )
            if fragment in fragments:
                continue
            fragments[fragment] = (
                owner,
                frozenset(
                    rule
                    for shard in (owner, *shards[owner])
                    for rule in route(graph, shard)
                ),
            )
            file = path_of(fragment)
            if (
                not file
                or not repo_path(file)
                or not file.endswith(".tsv")
                or (root / file).is_symlink()
            ):
                raise ValueError(f"{fragment} is not a repository cap fragment")
            if (root / file).read_bytes() != fragment_text(expected).encode():
                raise ValueError(
                    f"exception fragment differs from {EXCEPTIONS}: {fragment}"
                )
        except (OSError, ValueError) as error:
            problems.append(f"{label}: {error}")
    for label, runner in sorted(remaining.keys() - matched):
        if label in owners:
            problems.append(
                f"{label}: {runner} exceptions of a shard; key them by {owners[label]}"
            )
            continue
        findings = warnings if warnings is not None and label not in all_tests else problems
        findings.append(
            f"{label}: stale {runner} exceptions without a matching public action"
        )
    for file in sorted(graph.dependents.keys() - fragments.keys()):
        if changed_fragments is not None and file not in changed_fragments:
            continue
        if file.startswith("//bazel/casecap/fragments:") and file.endswith(".tsv"):
            for reader in sorted(transitive_readers(graph, file) & all_tests):
                problems.append(f"{reader}: reaches unassigned cap fragment {file}")
    for file, (owner, allowed) in {
        **fragments,
        "//bazel:test-case-exceptions.tsv": ("the graph check only", frozenset()),
    }.items():
        for reader in sorted((transitive_readers(graph, file) & all_tests) - allowed):
            problems.append(f"{reader}: reaches {file}, reserved for {owner}")
    return defaults


def transitive_readers(graph, file):
    pending = [file]
    reached = set()
    while pending:
        for reader in graph.dependents.get(pending.pop(), ()):
            rule = graph.rules.get(reader)
            # These providers read source sets, export archives or the Go executable
            # itself, not the supplying rule's default runfiles.
            if rule and rule.kind in ("go_srcs", "go_export_data", "rig_binaries"):
                continue
            if reader not in reached:
                reached.add(reader)
                pending.append(reader)
    return reached


def check(graph, root, ceilings, base, files, problems, warnings, *, changes=None, base_tests=None):
    try:
        adopted = bool(base and (files / CHECK_PATH).is_file())
        if adopted and not (root / EXCEPTIONS).is_file():
            raise ValueError(f"missing {EXCEPTIONS}")
        changes = (
            changed_paths(base, root) if adopted and changes is None else changes or {}
        )
        scope = scan_scope(changes, adopted)
        central_changed = str(EXCEPTIONS) in changes
        go_actions = set()
        if adopted and (
            central_changed
            or any(
                path.endswith("_test.go")
                or posixpath.basename(path) in ("BUILD", "BUILD.bazel")
                for path in changes
            )
        ):
            from casecap.stale import changed_go_actions, check_go

            go_actions = changed_go_actions(graph, ceilings, changes)
        if scope == set() and not central_changed and not go_actions:
            print(f"test case ratchet: no cap inputs changed from {base}")
            return
        owners = case_owners(graph)
        if scope is None:
            head = read_rows((root / EXCEPTIONS).read_bytes(), EXCEPTIONS)
            defaults = declarations(graph, ceilings, head, root, problems, warnings)
            if base:
                before, source = trusted_rows(base, files)
                compare(head, before, defaults, problems, base_tests=base_tests)
                if adopted and (go_actions or central_changed):
                    touched = {key[0] for key in head if head[key] != before.get(key)}
                    check_go(
                        graph,
                        root,
                        head,
                        changes,
                        touched | go_actions,
                        owners,
                        problems,
                        warnings,
                        base=base,
                        before=before,
                    )
                print(
                    f"test case ratchet: compared {len(head)} exceptions with {source}"
                )
            else:
                print(
                    "test case ratchet: comparison UNKNOWN (no change base). Checked head declarations and exceptions only."
                )
            return

        affected = set(go_actions)
        for fragment in scope:
            package, _, name = (
                fragment.removeprefix(FRAGMENT_LABEL)
                .removesuffix(".tsv")
                .rpartition("/")
            )
            affected.add(f"//{package}:{name}")
            affected.update(transitive_readers(graph, fragment) & ceilings.keys())
        if central_changed:
            head = read_rows((root / EXCEPTIONS).read_bytes(), EXCEPTIONS)
            before, _ = trusted_rows(base, files)
            affected.update(
                key[0]
                for key in head.keys() | before.keys()
                if head.get(key) != before.get(key)
            )
        affected |= {owners.get(label, label) for label in affected}
        affected |= {label for label, owner in owners.items() if owner in affected}
        if not central_changed:
            head = read_rows(
                (root / EXCEPTIONS).read_bytes(), EXCEPTIONS, labels=affected
            )
            before = head
        defaults = declarations(
            graph,
            {label: ceilings[label] for label in affected & ceilings.keys()},
            {key: row for key, row in head.items() if key[0] in affected},
            root,
            problems,
            warnings,
            changed_fragments=scope,
        )
        if central_changed:
            compare(head, before, defaults, problems, base_tests=base_tests)
        if go_actions or central_changed:
            check_go(
                graph, root, head, changes, affected, owners, problems, warnings,
                base=base, before=before,
            )
        print(
            f"test case ratchet: checked {len(affected)} changed actions against {base}"
        )
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        problems.append(str(error))
