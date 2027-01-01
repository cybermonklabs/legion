import contextlib
import os
import re
import subprocess
import sys

WORKFLOW = ".github/workflows/ci.yaml"
HELPERS = (".github/scripts/ci-package-parts.py", ".github/scripts/ci-required.py", ".github/changelog-packages")
SHA = re.compile("[0-9a-f]{40}")
IDENTITY = ("CI", "ci@invalid")


def fail(message):
    print(f"::error::{message}", file=sys.stderr)
    sys.exit(1)


def git(*args, env=None):
    return subprocess.run(["git", *args], check=True, stdout=subprocess.PIPE, text=True, env=env).stdout.strip()


def fetch(*revisions):
    shallow = git("rev-parse", "--is-shallow-repository") == "true"
    git("-c", "protocol.version=2", "fetch", "--quiet", "--no-tags", *(["--unshallow"] if shallow else []),
        "--filter=blob:none", "origin", *revisions)


def tested_merge(message):
    env = os.environ
    head = git("rev-parse", "HEAD")
    if env["GITHUB_REF"] != f"refs/pull/{env['PR_NUMBER']}/merge" or head != env["GITHUB_SHA"]:
        fail(message)
    return head


def parents(commit, message):
    found = git("rev-list", "--parents", "-1", commit).split()[1:]
    if len(found) != 2 or found[1] != os.environ["PR_HEAD"]:
        fail(message)
    return found[0]


def merged(base, head):
    result = subprocess.run(["git", "merge-tree", "--write-tree", "--no-messages", base, head],
                            stdout=subprocess.PIPE, text=True)
    if result.returncode == 1:
        return None
    if result.returncode != 0:
        sys.exit(result.returncode)
    date = f"@{git('show', '-s', '--format=%ct', base)} +0000"
    name, email = IDENTITY
    identity = {"GIT_AUTHOR_NAME": name, "GIT_AUTHOR_EMAIL": email, "GIT_AUTHOR_DATE": date,
                "GIT_COMMITTER_NAME": name, "GIT_COMMITTER_EMAIL": email, "GIT_COMMITTER_DATE": date}
    return git("-c", "i18n.commitEncoding=UTF-8", "commit-tree", "--no-gpg-sign", result.stdout.split()[0], "-p", base, "-p", head,
               "-m", f"Merge {head} into {base}", env=os.environ | identity)


def workflow(commit):
    return git("rev-parse", f"{commit}:{WORKFLOW}")


def current(merge, base):
    branch = os.environ["GITHUB_BASE_REF"]
    fetch(f"+refs/heads/{branch}:refs/remotes/origin/{branch}")
    tip = git("rev-parse", f"refs/remotes/origin/{branch}")
    if tip == base:
        return merge, base
    fresh = merged(tip, os.environ["PR_HEAD"])
    if fresh is None:
        print(f"::warning::The pull request head does not merge cleanly into {branch} at {tip}, "
              f"so this attempt tests the first attempt's merge {merge} on {base}.")
        return merge, base
    if workflow(fresh) != workflow(merge):
        print(f"::notice::{branch} changed {WORKFLOW} since the first attempt, and a rerun runs that attempt's "
              f"workflow, so this attempt tests the first attempt's merge {merge} on {base}. "
              f"To test the current base, push a new head.")
        return merge, base
    print(f"This attempt tests the pull request head merged into {branch} at {tip}: {fresh}.")
    return fresh, tip


def choose():
    merge = tested_merge("Expected the exact GitHub merge commit and pull request head.")
    base = parents(merge, "Expected the exact GitHub merge commit and pull request head.")
    if os.environ["GITHUB_RUN_ATTEMPT"] != "1":
        merge, base = current(merge, base)
        if merge != os.environ["GITHUB_SHA"]:
            git("checkout", "--quiet", "--detach", merge)
    changed = subprocess.run(["git", "diff-tree", "-r", "--quiet", "--no-renames", base, merge, "--", *HELPERS])
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        output.write(f"merge={merge}\nbase={base}\n")
        if changed.returncode:
            output.write(f"helper_ref={base}\n")


def checkout():
    conflict = "resolve any merge conflict shown on the pull request."
    head = tested_merge(f"Expected the GitHub pull request merge commit; {conflict}")
    merge, base = os.environ.get("CI_MERGE", ""), os.environ.get("CI_MERGE_BASE", "")
    fetch(head, *([base] if merge not in ("", head) else []))
    first = parents(head, f"Expected the pull request head as the second parent of the GitHub merge commit; {conflict}")
    # With no prepare-packages job, ci chooses as it would: a later attempt tests the current base.
    # Its notes go to stderr: the step reads the tested pair from stdout.
    if merge == "" and os.environ.get("LEGION_ONE_JOB") == "true" and os.environ.get("GITHUB_RUN_ATTEMPT", "1") != "1":
        with contextlib.redirect_stdout(sys.stderr):
            merge, base = current(head, first)
    if merge in ("", head):
        print(head, first)
        return
    if not (SHA.fullmatch(merge) and SHA.fullmatch(base)):
        fail(f"prepare-packages chose the merge {merge!r} on {base!r}, which are not commit names.")
    if merged(base, os.environ["PR_HEAD"]) != merge or workflow(merge) != workflow(head):
        fail(f"This job could not rebuild the merge {merge} on {base} that prepare-packages chose. "
             f"Push a new head to test the current base.")
    git("checkout", "--quiet", "--detach", merge)
    print(merge, base)


if __name__ == "__main__":
    {"choose": choose, "checkout": checkout}[sys.argv[1]]()
