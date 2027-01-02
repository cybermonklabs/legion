import subprocess
import sys

G = "/legion/repos/github.com/cybermonklabs/legion/.git"
D = "/legion/scratch/tmp/fd/jg/"
T = "packages/envoy/internal/dispatch/store/testdata/"
FRAGMENT = "packages/envoy/.changes/unreleased/INFRA-10507-unused-tables-Changed-20270101-053100.yaml"
DOC = "docs/site/src/content/docs/dispatch/running-dispatch.md"
commit = sys.argv[1]


def show(path):
    return subprocess.run(["git", "--git-dir=" + G, "show", commit + ":" + path], check=True, capture_output=True).stdout.decode()


def once(text, old, new, name):
    if text.count(old) != 1:
        sys.exit(f"{name}: {text.count(old)} places hold {old[:60]!r}")
    return text.replace(old, new)


edits = []
moved = ["20270101142003_drop_project_role_holder_marks.up.sql", "20270101142004_drop_repo_projects.up.sql", "20270101142006_drop_unused_event_tables.up.sql"]
listed = show(T + "lock_form_migrations.txt")
for name in moved:
    listed = once(listed, name + "\n", "", "the list")
    edits.append((T + "lock_form_migrations.d/" + name, "empty"))
open(D + "empty", "w").close()
open(D + "f.list.txt", "w").write(listed)
edits.append((T + "lock_form_migrations.txt", "f.list.txt"))

fragment = once(
    show(FRAGMENT),
    "A build before legion-envoy-v79.0.0 uses some of them, so deploy that release or a later one to every serving Dispatch process before you deploy this version.",
    "Only a build before legion-envoy-v79.0.0 uses one of them. Before you deploy this version, deploy legion-envoy-v102.3.0, the rollback floor, or a later release to every serving Dispatch process.",
    "the fragment",
)
open(D + "f.fragment.yaml", "w").write(fragment)
edits.append((FRAGMENT, "f.fragment.yaml"))

walks = "  The started server then walks every table again, unless `paused` is true or `watched_until` has passed in `key_fill_control`.\n"
doc = once(
    show(DOC),
    walks,
    walks
    + "  If this version's migrations have run on the database, start this version or a later one first after the reset: it ends the row of each dropped table before its first step.\n"
    + "  An earlier release that starts first tries the dropped `project_role_holder_marks`, and its fill stops.\n",
    "running-dispatch.md",
)
open(D + "f.running.md", "w").write(doc)
edits.append((DOC, "f.running.md"))
with open(D + "fix3.tsv", "w") as out:
    for path, name in edits:
        out.write(f"{path}\t{D}{name}\n")
