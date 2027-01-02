#!/usr/bin/env python3
"""floor.py <clone> <commit, 40 hex> <release tag> [--stand-in | --needs-only | --needs <number>,...]: set the rollback floor and the previous release, and each copy of them.

It stops before it writes a file where the commit is not the one of a published release, lacks a change that one of the
four removals needs, or is not in what the clone stands on, and where a sentence is not the one it knows. --stand-in leaves
out the checks of the commit. --needs-only says what the commit shows of each needed change, and writes nothing.
--needs checks the named pull requests alone, for a removal that lands without the others. It writes the commit message to floor-message.txt beside itself.
"""
import fnmatch
import pathlib
import re
import subprocess
import sys

root, commit, tag = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
stand_in = sys.argv[4:] == ["--stand-in"]
needs_only = sys.argv[4:] == ["--needs-only"]
chosen = [int(n) for n in sys.argv[5].split(",")] if sys.argv[4:5] == ["--needs"] and len(sys.argv) == 6 else None
assert stand_in or needs_only or chosen or not sys.argv[4:], sys.argv[4:]
assert re.fullmatch(r"[0-9a-f]{40}", commit), commit
version = re.fullmatch(r"legion-envoy-v(\d+)\.(\d+)\.(\d+)", tag)
assert version, tag
bare = tag.removeprefix("legion-envoy-v")
major = int(version[1])

REPOSITORY = "https://github.com/cybermonklabs/legion"
STORE = "packages/envoy/internal/dispatch/store"
MIGRATIONS = STORE + "/migrations/"


def call(*argv, allow=(0,)):
    done = subprocess.run(argv, capture_output=True, text=True)
    if done.returncode not in allow:
        sys.exit(f"floor: {' '.join(argv)}: {done.stderr.strip()}")
    return done


def git(*argv, allow=(0,)):
    return call("git", "-C", str(root), *argv, allow=allow)


def migration(name):
    def held():
        names = git("ls-tree", "--name-only", commit, MIGRATIONS).stdout.splitlines()
        return any(fnmatch.fnmatch(n, f"{MIGRATIONS}*_{name}.up.sql") for n in names)

    return f"the migration {name}", held


def program_says(what, pattern, path, wanted):
    def held():
        found = git(
            "grep", "-qE", pattern, commit, "--", f":(glob){path}", ":(exclude,glob)**/*_test.go", ":(exclude,glob)**/storetest/**", allow=(0, 1)
        )
        return (found.returncode == 0) == wanted

    return what, held


NEEDS = {
    22246: program_says("each claim locks its attempt", r"func lockIntentAttemptTx\(", "packages/envoy/internal/dispatch/api/conversations/*.go", True),
    23300: migration("attempt_send_columns"),
    22590: migration("person_nodes_from_records"),
    23015: migration("waiting_controller_feed_recipients"),
    21934: program_says(
        "no statement writes comment_thread_follows", r"(insert into|update|delete from) (public\.)?comment_thread_follows", "packages/envoy/**/*.go", False
    ),
    22160: migration("thread_follows_leave_the_key_fill"),
    22250: migration("kept_decisions_leave_the_key_fill"),
}

if needs_only:
    shown = {number: held() for number, (_, held) in NEEDS.items()}
    print(" ".join(f"#{number}:{'yes' if s else 'no'}" for number, s in shown.items()))
    sys.exit(0 if all(shown.values()) else 1)

if chosen:
    NEEDS = {number: NEEDS[number] for number in chosen}

merged = {}
if not stand_in:
    faults = []
    if git("merge-base", "--is-ancestor", commit, "HEAD", allow=(0, 1, 128)).returncode != 0:
        faults.append(f"the clone stands on a commit that does not hold {commit}")
    tags = dict(line.split("\t")[::-1] for line in git("ls-remote", "--tags", REPOSITORY, f"refs/tags/{tag}", f"refs/tags/{tag}^{{}}").stdout.splitlines())
    if tags.get(f"refs/tags/{tag}^{{}}", tags.get(f"refs/tags/{tag}")) != commit:
        faults.append(f"the tag {tag} does not stand on {commit}")
    answer = call(
        "curl", "-sSI", "-m", "30", "-o", "/dev/null", "-w", "%{http_code}", f"{REPOSITORY}/releases/download/{tag}/SHA256SUMS"
    ).stdout
    if answer != "302":
        faults.append(f"the release {tag} is not published: GitHub answers {answer} for its SHA256SUMS")
    for number, (what, held) in NEEDS.items():
        merge = call(
            "legion", "gh", "pr", "view", str(number), "--repo", "cybermonklabs/legion", "--json", "mergeCommit", "-q", '.mergeCommit.oid // ""'
        ).stdout.strip()
        if not merge:
            faults.append(f"#{number} is not merged")
        elif git("merge-base", "--is-ancestor", merge, commit, allow=(0, 1, 128)).returncode != 0:
            faults.append(f"{commit[:12]} does not hold #{number} ({merge[:12]})")
        if not held():
            faults.append(f"{commit[:12]} does not show what #{number} does: {what}")
        merged[number] = merge
    if faults:
        sys.exit("floor: this commit cannot be the floor:\n  " + "\n  ".join(faults))

pins_path = "packages/envoy/scripts/dispatch-build-pins.txt"
pins = dict(line.split("=", 1) for line in (root / pins_path).read_text().splitlines() if line)
old = pins["ROLLBACK_FLOOR_COMMIT"]
script = (root / "packages/envoy/scripts/build-dispatch-build.sh").read_text()
was = re.search(r"^readonly release_floor=(\S+)$", script, re.M)[1]
assert was == "legion-envoy-v102.7.0" and old.startswith("7619cffb7ccf"), (was, old)
short = commit[:12]

edits = {}


def edit(path, *pairs):
    text = (root / path).read_text()
    for before, after in pairs:
        assert text.count(before) == 1, (path, text.count(before), before[:110])
        text = text.replace(before, after)
    edits[path] = text


edit(
    pins_path,
    (f"PREVIOUS_RELEASE_COMMIT={pins['PREVIOUS_RELEASE_COMMIT']}\n", f"PREVIOUS_RELEASE_COMMIT={commit}\n"),
    (f"ROLLBACK_FLOOR_COMMIT={old}\n", f"ROLLBACK_FLOOR_COMMIT={commit}\n"),
)
edit(
    "packages/envoy/cmd/dispatch/twobuild_step_test.go",
    (f'const rollbackFloorRelease = "{old}"', f'const rollbackFloorRelease = "{commit}"'),
)
edit("packages/envoy/scripts/build-dispatch-build.sh", (f"release_floor={was}\n", f"release_floor={tag}\n"))
edit("packages/dispatch/e2e/tools/retention-pair.ts", (f'const floorTag = "{was}";', f'const floorTag = "{tag}";'))
edit("packages/dispatch/e2e/README.md", (f"The previous-release floor is `{was}`.", f"The previous-release floor is `{tag}`."))

fixture = (root / "packages/envoy/scripts/newest-public-release.test.sh").read_text()
assert "sed -i 's/^readonly release_floor=.*/" in fixture, "newest-public-release.test.sh reads the floor of the tree: its made-up releases have to move above the new one"

why = "an older build reads or writes what this version has removed" + (", and takes no lock on the delivery attempts that it sends" if 22246 in NEEDS else "")
waits = 23300 in NEEDS
guide = "docs/site/src/content/docs/dispatch/running-dispatch.md"
edit(
    guide,
    (f"and step 6 runs `{was}`.\n", f"step 6 runs `{was}`, and step 7 runs `{tag}`.\n"),
    (
        f"A database that `{was}` or a later release serves with no such work takes steps 1, 6 and 7 while the query of step 6 still names an event, or while a server of it has `DISPATCH_RECIPIENTS_AT_COMMIT` set to `off`.\n",
        f"A database that `{was}` or a later release before `{tag}` serves with no such work takes steps 1, 6, 7 and 8 while the query of step 6 still names an event, or while a server of it has `DISPATCH_RECIPIENTS_AT_COMMIT` set to `off`, and else steps 1, 7 and 8.\n"
        f"A database that `{tag}` or a later release serves takes steps 1, 7 and 8, also while it still owes an index build.\n",
    ),
    (
        "   Where a later release before this version already runs on every server, keep it, with that setting not `off` either.\n",
        f"   Where a later release before `{tag}` already runs on every server, keep it, with that setting not `off` either.\n",
    ),
    (
        "   This version then sends it to its own topic and to those whom an earlier try recorded, and to nobody else.\n",
        "   The release of step 7 then sends it to its own topic and to those whom an earlier try recorded, and to nobody else.\n",
    ),
    (
        "7. Upgrade to this version, or start the auto-deployer's service again, which does it for you.\n   This version removes the columns of `events`",
        f"7. Upgrade every Dispatch process to `{tag}`.\n"
        "   Where a later release before this version already runs on every server, keep it.\n"
        "   That release removes the columns of `events`",
    ),
    (
        "take steps 5 and 6 again, whatever release its hint names.\n",
        "take steps 5 and 6 again, whatever release its hint names.\n"
        + "   Go on once the last query of step 5 answers no row again: that release adds indexes of `comment_deliveries`, and without them this version's sender reads the whole table each time.\n" * waits
        + "\n8. Upgrade to this version, or start the auto-deployer's service again, which does it for you.\n",
    ),
    (
        f"This version goes back to `{was}` with no step, and to nothing older: an older release writes events that reach nobody here, and one before `legion-envoy-v102.0.0` needs the backup from before the upgrade.\n",
        f"This version goes back to `{tag}` or a later release with no step, and to nothing older: that needs the backup from before the upgrade.\n",
    ),
    (
        f"Do not roll Dispatch back past `{was}` (`{old[:12]}`), the rollback floor, for three reasons ([Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)):\n\n"
        "- An older build writes events without their recipients, and nothing looks those up any more.\n",
        f"Do not roll Dispatch back past `{tag}` (`{short}`), the rollback floor, for four reasons ([Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)):\n\n"
        f"- A{why[1:]}.\n\n"
        f"- A build before `{was}` writes events without their recipients, and nothing looks those up any more.\n",
    ),
)
edit(
    "docs/site/src/content/docs/dispatch/server/processes.md",
    (
        f"Before deploying this version, deploy `{was}` or a later release to every serving Dispatch process, with `DISPATCH_RECIPIENTS_AT_COMMIT` not set to `off`, and check each process's commit through `/healthz`.\n"
        "Then wait until step 6 of [the upgrade steps](/legion/dispatch/running-dispatch/#migrations) says to go on: what an older release wrote and has not sent yet would otherwise reach nobody.\n",
        f"Before deploying this version, deploy `{tag}` or a later release to every serving Dispatch process, and check each process's commit through `/healthz`.\n"
        f"Before that release, deploy `{was}` or a later one in the same way, with `DISPATCH_RECIPIENTS_AT_COMMIT` not set to `off`, and wait until step 6 of [the upgrade steps](/legion/dispatch/running-dispatch/#migrations) says to go on: what an older release wrote and has not sent yet would otherwise reach nobody.\n",
    ),
    (
        "and the events of the other older ones reach nobody ([An event's static recipients](#two-builds-at-once)).\n",
        f"and the events of one between that and `{was}` reach nobody ([An event's static recipients](#two-builds-at-once)).\n",
    ),
    (
        f"Do not roll Dispatch back past `{was}` (`{old[:12]}`), the deployment's rollback floor; fix forward instead.\nAn older build writes events without their recipients, and nothing looks those up any more.\n",
        f"Do not roll Dispatch back past `{tag}` (`{short}`), the deployment's rollback floor; fix forward instead.\nA{why[1:]}.\n"
        f"A build before `{was}` also writes events without their recipients, and nothing looks those up any more.\n",
    ),
    (
        "  Nothing in a running server enforces the rollback floor: a process of a build before it can serve beside this one, and so can one of `legion-envoy-v102.7.0` with `DISPATCH_RECIPIENTS_AT_COMMIT=off`.\n",
        f"  Nothing in a running server enforces the rollback floor: a process of a build before `{was}` can serve beside this one, and so can one of that release with `DISPATCH_RECIPIENTS_AT_COMMIT=off`.\n",
    ),
)
was_bare = was.removeprefix("legion-envoy-v")
edit(
    "packages/envoy/deploy/README.md",
    (f"`legion-envoy-v91.0.0` or `{was}`, for a late upgrade", f"`legion-envoy-v91.0.0`, `{was}` or `{tag}`, for a late upgrade"),
    (f"`91.0.0` or `{was_bare}`, and unset it", f"`91.0.0`, `{was_bare}` or `{bare}`, and unset it"),
    (
        "8. Once step 6 of the guide's upgrade steps is done, start",
        f"8. If you started `{was}`, wait until step 6 of the guide's upgrade steps says to go on.\n"
        f"   Then stop it with the command of step 5, set `ENVOY_IMAGE_TAG={bare}` in `compose/.env`, and take step 4 again.\n\n"
        "9. Once step 7 of the guide's upgrade steps is done, start",
    ),
)
edit(
    "packages/envoy/loadtest/README.md",
    (
        f"then `{was}` until step 6 there says to go on, and then a current build",
        f"then `{was}` until step 6 there says to go on, then `{tag}`{' until step 7 there says so' * waits}, and then a current build",
    ),
)
edit(
    "packages/envoy/internal/dispatch/store/store.go",
    (
        f"is true, and step 6 runs {was} on every server until that step says to go on",
        f"is true, step 6 runs {was} on every server until that step says to go on, and step 7 runs {tag} on every server{' until that step says to go on' * waits}",
    ),
)

for path, text in edits.items():
    (root / path).write_text(text)
print(f"{len(edits)} files changed:", *edits, sep="\n  ")

holds = "\n".join(f"- #{n} ({m[:12]}): {NEEDS[n][0]}" for n, m in merged.items()) or "- nothing was checked: this is a stand-in"
who = (
    """Two removals land together: #22534 and #22929. Each needs the release before
it to stop using what it removes, so both take this one commit."""
    if chosen
    else """Four removals land in one release: #22534, #22929, #22995 and #23211. Each
needs the release before it to stop using what it removes, so all four take
this one commit."""
)
pathlib.Path(__file__).with_name("floor-message.txt").write_text(
    f"""ci(dispatch): the rollback floor is {tag} (INFRA-10517)

{who}
{tag} ({short}) is a published release that holds the
changes they need:

{holds}

PREVIOUS_RELEASE_COMMIT is the same commit, so the tests start that release
and not one a day older, which still uses the old tables.

The upgrade guide runs that release as a step of its own. An older database
still has to run {was} and wait before it.

Dispatch: INFRA-10517
Omp-Session: 01a2d457-04e7-79d0-be2b-d585a1271e49
Legion-Role: implementer
"""
)
