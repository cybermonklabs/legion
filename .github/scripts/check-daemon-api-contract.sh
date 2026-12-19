#!/usr/bin/env bash
# The daemon API contract number is the one number a daemon and the Legion plugin in its pods must
# agree on: the boot gate refuses a pair whose numbers differ, and each new number relaunches every
# registered claim in every deployment at its first boot, onto the plugin of that number. So one
# number must name one set of contract changes in every build of main, and no change may pick it:
# two changes that picked one number by hand collided, and the one that landed second was
# renumbered after its review had run (one was renumbered three times while its round ran, each
# time paying a forward merge, a test round, a review round and a thrown-away approval).
#
# Since dispatch://INFRA-1569 no branch picks a number. The numbered entries of
# packages/daemon/internal/api/version.go (each line that starts `// <n>: `) end at L, the
# greatest number of packages/contracts/fixtures/daemon-api/released-contracts.json. Each contract
# change after them is an entry: the file packages/daemon/internal/api/contract_<id>_<slug>.go,
# which scripts/daemon-contract-entry.sh writes, and its fixture
# packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json, which
# `go test ./internal/api -update` writes. A build's number is L plus its count of entries, each
# entry ranked in main's merge order (scripts/daemon-contract-order.sh), so two changes add two
# files and edit no shared line. This check refuses each change that would undo that, naming the
# file and what to do. A change that:
#
# 1. adds a numbered entry to version.go, or changes, drops or reorders the number of one: the
#    `// <n>:` headers, in order, are the base's.
# 2. deletes or renames an entry file or an entry fixture its base holds: a number is a rank in
#    main's merge order, so an entry that main holds stays, and a revert adds a new entry that
#    undoes the change.
# 3. holds, at its head, an entry with no fixture, or a fixture with no entry: the count of
#    fixtures is the count of entries, which is how every reader outside the daemon counts them.
#    A fixture is what those readers count, a file of the fixtures' directory named
#    <14 digits>_<name>.json; anything else there is TestEveryEntryHasOneFixture's to refuse.
# 4. commits the number: `legion.daemonApiVersion` in a package.json (each pack step writes it),
#    packages/contracts/fixtures/daemon-api/version.json, a `contract` mark in state.json or a
#    `contract.daemon` mark in another state golden of that directory
#    (state-narrowed-repositories.json keeps its `caller`, which no entry moves).
# 5. adds or edits a changelog fragment (a file under a `.changes` directory) that names a contract
#    number above L: a new entry's number is unknown until main takes it, so its fragment names
#    the entry's id.
# 6. edits an entry fixture, or a frozen record (contract-shapes.json, request-shapes.json,
#    answers.json, enumerated-fields.json, released-contracts.json), that its base holds, and adds
#    no paragraph that starts `Correction:` to that entry's text: the comment of the entry file for
#    a fixture, and version.go's numbered entry n for a record of contract n. A change of what a
#    merged contract means is a new entry; an edit of a merged record corrects a record that was
#    wrong, and the reviewer reads that paragraph. A record's contract is its `contract`; an
#    answer's row and a typed setting of answers.json are their `since` (and `until`); a value of
#    enumerated-fields.json is its `since`; a number of released-contracts.json is itself. An edit
#    that changes no record (its bytes alone) is refused too, since it names no entry to correct.
#
# The base is the commit the change is compared with. For a merge group it is main's commit under
# the group, which ci.yaml's targets job finds with .github/scripts/edited-migrations-base.sh and
# .github/scripts/with-legion-base.sh hands this check as DAEMON_API_CONTRACT_BASE:
# the queue builds each group on the head of the group ahead of it (the payload's
# merge_group.base_sha), and against that commit a group would check its own entry alone, while
# from main it checks every entry ahead of it too, so a group that passes has checked every entry
# it lands. A merge_group run without DAEMON_API_CONTRACT_BASE is refused, naming
# where that base comes from. For a pull request it is the commit
# GitHub built the merge ref this run checked out on: the tip of the base branch when the event
# fired, the merge ref's first parent. A re-run reuses that merge ref while main moves on under
# it, so the live tip of the branch holds entries and released fragments the merge ref never saw,
# which would read as this change deleting them. DAEMON_API_CONTRACT_BASE=<rev>, where set, is the
# base instead and no event is read: a merge group's run sets it, and a test, or an author, checks
# a commit of a scratch repository with it. The head is HEAD, read as committed, not off the disk.
#
# With the no-base fact CI_COMPARISON_KIND=none, rules 1, 2, 5 and 6, which
# compare the change with its base, print that they have none and refuse nothing; rules 3 and 4,
# which read HEAD alone, and the read of L run as ever. The check then exits 0 where HEAD passes
# them and 1 where it does not.
#
# Every read is of git objects. Run by hand in a checkout, the checkout holds the history they
# need where it ran .github/scripts/fetch-main-history.sh after its clone, which leaves HEAD's whole
# history in it without the files (a partial clone of origin, `--filter=blob:none`): the base
# commit and its trees are there, and the diff of the two trees needs no blob; a base file's blob
# git fetches from origin as the rule that reads it reads it. A base commit the checkout does not
# hold is refused by name, naming that step, rather than fetched: this check makes no fetch of its
# own. CI's Bazel target runs it in a copy of the tree made a git repository from git facts read
# before the build (bazel/tools/defs.bzl's git_facts_test): the base is a commit of the base's
# tree, which holds the bytes of each file of packages/daemon/internal/api and of
# packages/contracts/fixtures/daemon-api at the base (@daemon_api_contract_base), the files the
# rules read there (version.go, each entry file, each fixture and frozen record), so a read of any
# other base file fails. A read that fails refuses the change and names itself: a check that passes
# when it cannot read proves nothing. So L is read from released-contracts.json at the head, and a
# head without it, or whose file is not a non-empty JSON array of integers, is refused by name.
#
# What it does not check: whether a change owes an entry (the shape gate and the review say so),
# and whether a row of a frozen table names an entry (`TestNoFrozenRowNamesAnEntry` refuses that).
# .github/scripts/check-fragment-contracts.sh holds each fragment's own number to the numbers the
# commit that added it gave its entries.
#
# Run from anywhere: .github/scripts/check-daemon-api-contract.sh, with GITHUB_EVENT_NAME of a
# pull request, with DAEMON_API_CONTRACT_BASE=<rev>, which a merge group's run must set, or with
# CI_COMPARISON_KIND=none, with no base.
# CI runs it as //.github/scripts:check_daemon_api_contract, through with-legion-base.sh, and its
# tests as //.github/scripts:check_daemon_api_contract_test, each in a test leg of ci.yaml.
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import json
import os
import re
import subprocess
import sys
from collections import Counter
from difflib import SequenceMatcher

VERSION_GO = "packages/daemon/internal/api/version.go"
WORKFLOW = ".github/workflows/ci.yaml"
SCRIPT = ".github/scripts/check-daemon-api-contract.sh"
DAEMON_API = "packages/contracts/fixtures/daemon-api/"
RELEASED = DAEMON_API + "released-contracts.json"
VERSION_JSON = DAEMON_API + "version.json"
STATE = DAEMON_API + "state.json"
# Every state golden of the fixtures' directory: state.json and each state-<name>.json.
STATE_GOLDEN = re.compile(r"^packages/contracts/fixtures/daemon-api/state(-[^/]+)?\.json$")
# The frozen records, each a file of DAEMON_API, which no -update writes again.
FROZEN = (
    "contract-shapes.json",
    "request-shapes.json",
    "answers.json",
    "enumerated-fields.json",
    "released-contracts.json",
)
SLUG = r"[a-z0-9]+(?:-[a-z0-9]+)*"
ENTRY_DIR = "packages/daemon/internal/api/"
ENTRY = re.compile(rf"^packages/daemon/internal/api/contract_(\d{{14}})_({SLUG})\.go$")
FIXTURE_DIR = DAEMON_API + "contracts/"
# An entry fixture, as every reader counts one: a file of FIXTURE_DIR itself named
# <14 digits>_<name>.json. Its entry is contract_<id>_<name>.go.
FIXTURE = re.compile(r"^packages/contracts/fixtures/daemon-api/contracts/(\d{14})_([^/]+)\.json$")
FRAGMENT = re.compile(r"(^|/)\.changes/")
# version.go's numbered entries: each line that starts `// <number>: `. The blank after the colon
# keeps out an entry's own prose that wraps at a time of day (`// 22:48Z`).
HEADER = re.compile(r"^// (\d+):[ \t]")
# A paragraph that starts `Correction:`: such a comment line, after a blank comment line.
CORRECTION = re.compile(r"^//\s+Correction:")
# A contract number a fragment names: `contract <n>`, or `contracts <n>, <n> and <n>` (a list, a
# range), whatever the case. The one number is also named with the verbs the repository's
# fragments use, `contract is <n>`, `contract stays <n>` and `contract moves to <n>`, and with up to
# three words before the verb that say which number it is (`contract fixture is <n>`, `contract
# this plugin declares is <n>`). Fourteen-digit values are entry ids, not contract numbers.
# check-fragment-contracts.sh reads fragments with the same pattern.
NAMED = re.compile(
    r"\bcontract(?:(?:\s+[a-z]+){0,3}?\s+(?:is|stays|moves\s+to))?\s+(\d+)"
    r"|\bcontracts\s+(\d+(?:(?:\s*,\s*|\s*[-\u2013]\s*|\s+(?:and|or|to|through)\s+)\d+)*)",
    re.I,
)

refusals: list[tuple[str, str]] = []


def one_line(value: object) -> str:
    """A value quoted into a message cannot carry newlines, or it reaches the Actions log as a
    line of its own."""
    return " ".join(str(value).split())


def fatal(path: str, message: str) -> None:
    print(f"::error file={path}::{message}", file=sys.stderr)
    raise SystemExit(1)


def refuse(path: str, message: str) -> None:
    """A refusal of the change, kept until every rule has run, so one run names every fault."""
    refusals.append((path, message))


def git(args: list[str], what: str, where: str, ok: tuple[int, ...] = (0,)) -> bytes:
    """git's output, or a refusal naming what could not be read. GIT_TERMINAL_PROMPT=0, so a read
    whose missing blob git fetches from origin fails by name where the fetch needs credentials,
    rather than waiting on a prompt no one answers."""
    try:
        done = subprocess.run(
            ["git", *args], capture_output=True, env={**os.environ, "GIT_TERMINAL_PROMPT": "0"}
        )
    except OSError as error:
        fatal(where, f"could not read {what}: git could not be run ({one_line(error)})")
    if done.returncode not in ok:
        said = done.stderr.decode("utf-8", "replace") or done.stdout.decode("utf-8", "replace")
        fatal(
            where,
            f"could not read {what}: git {' '.join(args[:3])} exited {done.returncode} "
            f"({one_line(said)[:400] or 'no output'})",
        )
    return done.stdout


def text_at(rev: str, path: str, what: str) -> str:
    data = git(["cat-file", "blob", f"{rev}:{path}"], what, path)
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError as error:
        fatal(path, f"could not read {what}: it is not UTF-8 ({one_line(error)})")


def json_at(rev: str, path: str, what: str) -> object:
    try:
        return json.loads(text_at(rev, path, what))
    except json.JSONDecodeError as error:
        fatal(path, f"could not read {what}: it is not JSON ({one_line(error)})")


def merge_ref_parent() -> str:
    """The commit GitHub built this pull request's merge ref on: HEAD's first parent.

    The parents are read off the commit object, which `git cat-file commit HEAD` prints as it
    stands, header lines first, so they are the merge ref's own however the checkout's refs stand.
    A merge ref is a merge commit, so a HEAD with fewer than two parents is no merge ref, and its
    first parent says nothing of a base."""
    what = "the commit GitHub built this pull request's merge ref on"
    parents = [
        line.removeprefix("parent ").strip()
        for line in git(["cat-file", "commit", "HEAD"], what, WORKFLOW)
        .decode("utf-8", "replace")
        .split("\n\n", 1)[0]
        .split("\n")
        if line.startswith("parent ")
    ]
    if len(parents) < 2:
        fatal(
            WORKFLOW,
            f"could not read {what}: HEAD names {len(parents)} parent(s), so this checkout is not "
            f"the merge ref GitHub builds a pull request's run on",
        )
    return parents[0]


def in_checkout(sha: str, base_is: str) -> str:
    """The base commit, which the checkout holds: the job's step that runs
    .github/scripts/fetch-main-history.sh leaves HEAD's whole history in the checkout, and the
    merge ref's first parent is one of its commits. The look runs with lazy fetching off, so a
    partial clone answers with the commits it holds rather than fetching this one from origin."""
    try:
        done = subprocess.run(
            ["git", "cat-file", "-e", f"{sha}^{{commit}}"],
            capture_output=True,
            env={**os.environ, "GIT_NO_LAZY_FETCH": "1"},
        )
    except OSError as error:
        fatal(WORKFLOW, f"could not read the base: git could not be run ({one_line(error)})")
    if done.returncode != 0:
        fatal(
            WORKFLOW,
            f"could not read the base, {base_is}: this checkout holds no such commit, so the step "
            f"that fetches the history, .github/scripts/fetch-main-history.sh, did not run in it",
        )
    return sha


comparison = os.environ.get("CI_COMPARISON_KIND")
if comparison is not None and comparison != "none":
    fatal(
        SCRIPT,
        f"CI_COMPARISON_KIND is {one_line(comparison)!r}: a run with no base passes none, and a run "
        f"with a base passes no CI_COMPARISON_KIND",
    )
override = os.environ.get("DAEMON_API_CONTRACT_BASE", "")
if comparison == "none":
    if override:
        fatal(
            SCRIPT,
            f"this run names the base DAEMON_API_CONTRACT_BASE ({one_line(override)}) and the no-base "
            f"fact CI_COMPARISON_KIND=none: a run has its base or none",
        )
    base = None
    base_is = "no base (CI_COMPARISON_KIND=none)"
    print(
        f"the daemon API contract check has {base_is}: rules 1, 2, 5 and 6 "
        "compare a change with its base, so they compare nothing; rules 3 and 4 read HEAD"
    )
elif override:
    base_is = f"DAEMON_API_CONTRACT_BASE ({one_line(override)})"
    if override == os.environ.get("LEGION_GIT_BASE"):
        # The Bazel target's base: a commit its git facts made of the base's tree, whose id is
        # theirs and not the checkout's (with-legion-base.sh), so the tree names it.
        base_is = f"the change base LEGION_BASE_SHA (tree {one_line(os.environ.get('LEGION_GIT_BASE_TREE_ID', ''))})"
    base = git(
        ["rev-parse", "--verify", "--end-of-options", f"{override}^{{commit}}"],
        f"the base, {base_is}",
        SCRIPT,
    ).decode().strip()
else:
    event_name = os.environ.get("GITHUB_EVENT_NAME", "")
    if event_name not in ("pull_request", "merge_group"):
        fatal(
            WORKFLOW,
            f"this check runs on a pull request, whose base it reads from the merge ref, or with "
            f"DAEMON_API_CONTRACT_BASE=<rev>, which with-legion-base.sh hands a merge group from the base "
            f"ci.yaml's targets job finds, and GITHUB_EVENT_NAME is {one_line(event_name) or 'unset'}",
        )
    if event_name == "merge_group":
        fatal(
            WORKFLOW,
            "this merge_group run names no DAEMON_API_CONTRACT_BASE: a merge group's base is main's "
            "commit under the group, which ci.yaml's targets job finds and with-legion-base.sh hands "
            "this check, and never the payload's merge_group.base_sha, the head "
            "of the group ahead, against which the group would check its own entry alone",
        )
    sha = merge_ref_parent()
    base_is = f"the commit GitHub built this pull request's merge ref on ({sha})"
    base = in_checkout(sha, base_is)
head = git(["rev-parse", "--verify", "HEAD^{commit}"], "HEAD", SCRIPT).decode().strip()

# What the change does, path by path: the two trees' diff, with no rename read (a rename is a
# deletion and an addition, which needs no blob), and every path the head holds. With no base the
# change is unknown: no path is changed, so every rule that reads the diff refuses nothing.
changed: dict[str, str] = {}
if base is not None:
    raw = git(
        ["diff-tree", "-r", "-z", "--no-renames", "--name-status", base, head],
        f"the diff of HEAD with the base, {base_is}",
        SCRIPT,
    )
    fields = raw.decode("utf-8", "surrogateescape").split("\0")
    changed = {fields[i + 1]: fields[i][:1] for i in range(0, len(fields) - 1, 2)}
held = set(
    git(["ls-tree", "-r", "-z", "--name-only", head], "the paths HEAD holds", SCRIPT)
    .decode("utf-8", "surrogateescape")
    .split("\0")
) - {""}

# L: the greatest number of released-contracts.json at the head, the last numbered entry.
released = json_at(head, RELEASED, f"{RELEASED} at HEAD") if RELEASED in held else None
if (
    not isinstance(released, list)
    or not released
    or any(isinstance(n, bool) or not isinstance(n, int) for n in released)
):
    fatal(
        RELEASED,
        f"could not read L at HEAD: {RELEASED} "
        f"{'is missing' if released is None else 'is not a non-empty JSON array of integers'}, and "
        f"L, the last numbered entry, is its greatest number",
    )
last = max(released)


def numbered_entries(text: str) -> tuple[list[tuple[int, int]], dict[int, list[str]]]:
    """version.go's numbered entries: their headers in order, each as (number, line), and each
    number's text, the comment lines from its header to the next header or the comment's end
    (a number with two headers, as 10, 22 and 23 have, holds both texts)."""
    headers: list[tuple[int, int]] = []
    texts: dict[int, list[str]] = {}
    current: int | None = None
    for number, line in enumerate(text.split("\n"), 1):
        header = HEADER.match(line)
        if header:
            current = int(header.group(1))
            headers.append((current, number))
            texts.setdefault(current, []).append(line)
        elif current is not None and line.startswith("//"):
            texts[current].append(line)
        else:
            current = None
    return headers, texts


def corrections(lines: list[str]) -> int:
    """The paragraphs of an entry's text that start `Correction:`."""
    return sum(1 for i in range(1, len(lines)) if CORRECTION.match(lines[i]) and lines[i - 1].strip() == "//")


def entry_text(text: str, entry_id: str) -> list[str]:
    """An entry file's text: its comment from the line `// <id> <slug>: ` to the comment's end."""
    lines = text.split("\n")
    for start, line in enumerate(lines):
        if line.startswith(f"// {entry_id} "):
            end = start + 1
            while end < len(lines) and lines[end].startswith("//"):
                end += 1
            return lines[start:end]
    return []


# version.go's numbered entries at the head and on the base, each read once and only where a rule
# needs them: the base's blob is fetched only where the change edits the file, since an unchanged
# file holds the head's entries.
Entries = tuple[list[tuple[int, int]], dict[int, list[str]]]
numbered: dict[str, Entries] = {}


def entries_at(rev: str) -> Entries:
    if rev not in numbered:
        status = changed.get(VERSION_GO)
        if rev == base and status is None:
            numbered[rev] = entries_at(head)
        elif (rev == head and VERSION_GO not in held) or (rev == base and status == "A"):
            numbered[rev] = ([], {})
        else:
            at = "at HEAD" if rev == head else f"on the base, {base_is}"
            numbered[rev] = numbered_entries(text_at(rev, VERSION_GO, f"{VERSION_GO} {at}"))
    return numbered[rev]


# 1. The numbered entries' headers, in order, are the base's.
if VERSION_GO in changed:
    head_headers, base_headers = entries_at(head)[0], entries_at(base)[0]
    added = Counter(n for n, _ in head_headers) - Counter(n for n, _ in base_headers)
    dropped = Counter(n for n, _ in base_headers) - Counter(n for n, _ in head_headers)
    steps = SequenceMatcher(
        a=[n for n, _ in base_headers], b=[n for n, _ in head_headers], autojunk=False
    ).get_opcodes()
    for step, base_from, base_to, head_from, head_to in steps:
        if step == "equal":
            continue
        for number, line in head_headers[head_from:head_to]:
            if added[number] > 0:
                added[number] -= 1
                refuse(
                    VERSION_GO,
                    f"{VERSION_GO}:{line}: `// {number}:` is a numbered entry that the base, "
                    f"{base_is}, does not hold. The numbered entries end at L = {last}, and a "
                    f"contract change after them is an entry: `scripts/daemon-contract-entry.sh "
                    f"<slug>` writes its file, which takes this text and its rows, and "
                    f"`go test ./internal/api -update`, run in packages/daemon, writes its "
                    f"fixture. Its number is L plus its rank in main's merge order, so no file "
                    f"holds it.",
                )
            else:
                refuse(
                    VERSION_GO,
                    f"{VERSION_GO}:{line}: the numbered entry `// {number}:` is not where the "
                    f"base, {base_is}, has it: a numbered entry keeps its number and its place. "
                    f"Put the numbered entries back in the base's order.",
                )
        for number, line in base_headers[base_from:base_to]:
            if dropped[number] > 0:
                dropped[number] -= 1
                refuse(
                    VERSION_GO,
                    f"{VERSION_GO}: the numbered entry `// {number}:` (line {line} on the base, "
                    f"{base_is}) is gone from this file: a numbered entry keeps its number and its "
                    f"header, since every build of main already carries it. Put `// {number}:` "
                    f"back as the base has it.",
                )

# 2. No entry file or entry fixture the base holds is deleted or renamed.
for path, status in sorted(changed.items()):
    if status != "D":
        continue
    if ENTRY.match(path):
        refuse(
            path,
            f"{path}: this change deletes or renames an entry that the base, {base_is}, holds. An "
            f"entry's number is its rank in main's merge order, so an entry main holds stays, file "
            f"and fixture: put it back under this name. To undo its change, add a new entry that "
            f"undoes it (`scripts/daemon-contract-entry.sh <slug>`).",
        )
    elif FIXTURE.match(path):
        refuse(
            path,
            f"{path}: this change deletes or renames an entry fixture that the base, {base_is}, "
            f"holds. An entry and its fixture stay once main holds them: put it back under this "
            f"name. To undo the entry's change, add a new entry that undoes it "
            f"(`scripts/daemon-contract-entry.sh <slug>`).",
        )

# 3. At the head, each entry has its fixture, and each fixture its entry. A fixture is what every
# reader counts: a file of FIXTURE_DIR named <14 digits>_<name>.json. Anything else in that
# directory is TestEveryEntryHasOneFixture's to refuse, and counts nowhere.
entries = {(m.group(1), m.group(2)): path for path in held if (m := ENTRY.match(path))}
fixtures = {(m.group(1), m.group(2)): path for path in held if (m := FIXTURE.match(path))}
for key, path in sorted(entries.items()):
    if key not in fixtures:
        refuse(
            path,
            f"{path}: this entry has no fixture, {FIXTURE_DIR}{key[0]}_{key[1]}.json. "
            f"`go test ./internal/api -update`, run in packages/daemon, writes it.",
        )
for key, path in sorted(fixtures.items()):
    if key not in entries:
        refuse(
            path,
            f"{path}: this fixture names no entry: HEAD holds no {ENTRY_DIR}contract_{key[0]}_"
            f"{key[1]}.go. An entry and its fixture come together, and a build counts its "
            f"fixtures: add the entry (`scripts/daemon-contract-entry.sh <slug>` writes one, with "
            f"a new id), or take out a fixture this change added for no entry.",
        )

# 4. No committed file holds the number.
listing = git(
    ["grep", "-l", "-z", "-F", "daemonApiVersion", head, "--", ":(glob)**/package.json"],
    "the package.json files HEAD holds",
    SCRIPT,
    ok=(0, 1),
)
for found in listing.decode("utf-8", "surrogateescape").split("\0"):
    if not found:
        continue
    path = found.removeprefix(f"{head}:")
    manifest = json_at(head, path, f"{path} at HEAD")
    legion = manifest.get("legion") if isinstance(manifest, dict) else None
    if isinstance(legion, dict) and "daemonApiVersion" in legion:
        refuse(
            path,
            f"{path} commits legion.daemonApiVersion "
            f"({one_line(json.dumps(legion['daemonApiVersion']))[:40]}). "
            f"No committed manifest holds the contract number: it is the greatest number of "
            f"{RELEASED} plus the count of entry fixtures, which `daemonContract()` reads in a "
            f"checkout, and each pack step writes the field into the manifest it packs. Take the "
            f"field out.",
        )
if VERSION_JSON in held:
    refuse(
        VERSION_JSON,
        f"{VERSION_JSON}: this file holds the contract number, and it goes: the number is the "
        f"greatest number of {RELEASED} plus the count of entry fixtures, which "
        f"`scripts/daemon-contract.sh` prints. Delete it.",
    )
for path in sorted(p for p in held if STATE_GOLDEN.match(p)):
    golden = json_at(head, path, f"{path} at HEAD")
    mark = golden.get("contract") if isinstance(golden, dict) else None
    if path == STATE and isinstance(golden, dict) and "contract" in golden:
        what = "a `contract` mark"
    elif isinstance(mark, dict) and "daemon" in mark:
        what = "a `contract.daemon` mark"
    else:
        continue
    refuse(
        path,
        f"{path} holds {what}, which is the daemon's own number: the state fixtures' tests take out "
        f"each mark that equals DaemonAPIVersion() before they compare or write, and hold the marks "
        f"to DaemonAPIVersion() apart. In packages/daemon, `go test ./internal/daemon -run "
        f"'^TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds$' -update` writes state.json "
        f"and the other fixtures of a seed, and then `go test ./internal/api -run Golden -update` "
        f"writes the goldens made from state.json, each without it.",
    )


def named(text: str) -> list[tuple[int, int, int]]:
    """Each contract number text names, as (number, its offset, its line)."""
    found = []
    for match in NAMED.finditer(text):
        group = 1 if match.group(1) is not None else 2
        for number in re.finditer(r"\d+", match.group(group)):
            if len(number.group()) == 14:
                continue
            at = match.start(group) + number.start()
            found.append((int(number.group()), at, text.count("\n", 0, at) + 1))
    return found


# 5. No fragment this change adds or edits names a number above L.
for path, status in sorted(changed.items()):
    if status not in ("A", "M", "T") or not FRAGMENT.search(path) or path not in held:
        continue
    for number, _, line in named(text_at(head, path, f"{path} at HEAD")):
        if number > last:
            refuse(
                path,
                f"{path}:{line}: names daemon API contract {number}, above L = {last}, the last "
                f"numbered entry ({RELEASED}). A new entry's number is unknown until main takes "
                f"it: name the entry by its id, the 14 digits of its file's name.",
            )

# 6. An entry fixture or a frozen record the base holds changes only as a correction.
for path, status in sorted(changed.items()):
    fixture = FIXTURE.match(path)
    if fixture is None or status not in ("M", "T"):
        continue
    entry_id, slug = fixture.group(1), fixture.group(2)
    entry = f"{ENTRY_DIR}contract_{entry_id}_{slug}.go"
    if entry not in held:
        continue  # rule 3 refuses a fixture with no entry, by name
    now = corrections(entry_text(text_at(head, entry, f"{entry} at HEAD"), entry_id))
    on_base = now  # an entry file this change leaves alone gains no paragraph
    if changed.get(entry) == "A":
        on_base = 0
    elif entry in changed:
        on_base = corrections(entry_text(text_at(base, entry, f"{entry} on the base, {base_is}"), entry_id))
    if now <= on_base:
        refuse(
            path,
            f"{path}: this change edits the fixture of entry {entry_id}, which the base, {base_is}, "
            f"holds, and adds no paragraph that starts `Correction:` to that entry's text in "
            f"{entry}. A change of what a merged contract means is a new entry "
            f"(`scripts/daemon-contract-entry.sh <slug>`); an edit of a merged fixture corrects a "
            f"record that was wrong, and says so in that paragraph, for the reviewer.",
        )


class Unreadable(Exception):
    pass


def number(value: object, where: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int):
        raise Unreadable(f"{where} is {one_line(json.dumps(value))[:80]}, not an integer")
    return value


def records(name: str, document: object) -> dict[str, tuple[list[str], set[int]]]:
    """A frozen file's records, each keyed by what names it, as (its JSON, every copy, sorted; the
    contracts it is a record of)."""
    found: dict[str, tuple[list[str], set[int]]] = {}

    def add(key: list, value: object, contracts: set[int]) -> None:
        copies, numbers = found.setdefault(json.dumps(key), ([], set()))
        copies.append(json.dumps(value, sort_keys=True))
        numbers.update(contracts)

    if not isinstance(document, list):
        raise Unreadable("it is not a JSON array")
    for index, item in enumerate(document):
        where = f"its element {index}"
        if name == "released-contracts.json":
            released_number = number(item, where)
            add(["number", released_number], item, {released_number})
            continue
        if not isinstance(item, dict):
            raise Unreadable(f"{where} is not an object")
        if name in ("contract-shapes.json", "request-shapes.json"):
            contract = number(item.get("contract"), f"{where}'s contract")
            names = item.get("answer") if name == "contract-shapes.json" else item.get("route")
            add([contract, names], item, {contract})
        elif name == "answers.json":
            row = {k: v for k, v in item.items() if k != "typedSettings"}
            add(["answer", item.get("id")], row, {number(item.get("since"), f"{where}'s since")})
            settings = item.get("typedSettings", [])
            if not isinstance(settings, list):
                raise Unreadable(f"{where}'s typedSettings is not an array")
            for setting in settings:
                if not isinstance(setting, dict):
                    raise Unreadable(f"a typed setting of {where} is not an object")
                contracts = {number(setting.get("since"), f"a typed setting's since in {where}")}
                if "until" in setting:
                    contracts.add(number(setting["until"], f"a typed setting's until in {where}"))
                add(["setting", item.get("id"), setting.get("key")], setting, contracts)
        else:  # enumerated-fields.json
            values = item.get("values")
            if not isinstance(values, list):
                raise Unreadable(f"{where}'s values is not an array")
            sinces: set[int] = set()
            for value in values:
                if not isinstance(value, dict):
                    raise Unreadable(f"a value of {where} is not an object")
                since = number(value.get("since"), f"a value's since in {where}")
                sinces.add(since)
                add(["value", item.get("answer"), item.get("keyPath"), value.get("value")], value, {since})
            field = {k: v for k, v in item.items() if k != "values"}
            add(["field", item.get("answer"), item.get("keyPath")], field, sinces)
    for copies, _ in found.values():
        copies.sort()
    return found


for name in FROZEN:
    path = DAEMON_API + name
    status = changed.get(path)
    if status not in ("M", "T", "D"):
        continue
    if status == "D":
        refuse(
            path,
            f"{path}: this change deletes a frozen record file the base, {base_is}, holds: it holds "
            f"the records of the numbered entries, which every build of main already serves. Put it "
            f"back as the base has it.",
        )
        continue
    try:
        before = records(name, json_at(base, path, f"{path} on the base, {base_is}"))
    except Unreadable as error:
        fatal(path, f"could not read {path} on the base, {base_is}: {error}")
    try:
        after = records(name, json_at(head, path, f"{path} at HEAD"))
    except Unreadable as error:
        refuse(
            path,
            f"{path} at HEAD is not the frozen records' form: {error}. Put it back as the base, "
            f"{base_is}, has it.",
        )
        continue
    contracts: set[int] = set()
    for key in before.keys() | after.keys():
        was, was_of = before.get(key, ([], set()))
        now_, now_of = after.get(key, ([], set()))
        if was != now_:
            contracts |= was_of | now_of
    if not contracts:
        refuse(
            path,
            f"{path}: this change edits a frozen record file and changes no record in it, so it "
            f"names no entry to correct: a frozen file keeps the base's bytes. Put it back as the "
            f"base, {base_is}, has it.",
        )
        continue
    head_texts, base_texts = entries_at(head)[1], entries_at(base)[1]
    for contract in sorted(contracts):
        if contract not in head_texts:
            refuse(
                path,
                f"{path}: this change edits the records of contract {contract}, which no numbered "
                f"entry of {VERSION_GO} holds: a frozen file holds the records of the numbered "
                f"entries, and a new entry's records are its fixture "
                f"({FIXTURE_DIR}<id>_<slug>.json), which `go test ./internal/api -update` writes.",
            )
        elif corrections(head_texts[contract]) <= corrections(base_texts.get(contract, [])):
            refuse(
                path,
                f"{path}: this change edits the records of contract {contract}, which the base, "
                f"{base_is}, holds, and adds no paragraph that starts `Correction:` to the text of "
                f"the numbered entry `// {contract}:` in {VERSION_GO}. A change of what a merged "
                f"contract means is a new entry (`scripts/daemon-contract-entry.sh <slug>`); an edit "
                f"of a frozen record corrects a record that was wrong, and says so in that "
                f"paragraph, for the reviewer.",
            )

if refusals:
    for path, message in refusals:
        print(f"::error file={path}::{one_line(message)}", file=sys.stderr)
    compared = f"with {base_is}" if base is None else f"compared with the base, {base_is}"
    print(
        f"the daemon API contract check refuses this change ({len(refusals)} refusal(s)), {compared}",
        file=sys.stderr,
    )
    raise SystemExit(1)
if base is None:
    print(
        f"the daemon API contract check passes at HEAD with {base_is}: "
        f"L = {last}, {len(entries)} entries with their fixtures and no committed number; it "
        f"compared no change with a base"
    )
    raise SystemExit(0)
print(
    f"the daemon API contract check passes, compared with the base, {base_is}: L = {last}, "
    f"{len(entries)} entries with their fixtures, no numbered entry added or renumbered, and no "
    f"committed number"
)
PY
