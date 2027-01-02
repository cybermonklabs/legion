import subprocess
import sys

G = "/legion/repos/github.com/cybermonklabs/legion/.git"
D = "/legion/scratch/tmp/fd/jg/"
S = "packages/envoy/internal/dispatch/store/"
commit = sys.argv[1]


def show(path):
    return subprocess.run(["git", "--git-dir=" + G, "show", commit + ":" + path], check=True, capture_output=True).stdout.decode()


def once(text, old, new, name):
    if text.count(old) != 1:
        sys.exit(f"{name}: {text.count(old)} places hold {old[:60]!r}")
    return text.replace(old, new)


tagged, classes, readme = (show(S + n) for n in ("row_security_migrations.go", "row_security_classes.go", "README.md"))
start = tagged.index("var droppedTables = RowSecurityList{\n")
end = tagged.index("\n}\n", start) + len("\n}\n")
block = tagged[start:end]
tagged = tagged[:start].rstrip("\n") + "\n\n" + tagged[end:].lstrip("\n")
mark = "var RowSecurityClasses = RowSecurityList{\n"
at = classes.index("\n}\n", classes.index(mark)) + len("\n}\n")
classes = classes[:at] + "\n" + block + "\n" + classes[at:].lstrip("\n")
classes = classes.rstrip("\n") + "\n"
if "`droppedTables` (`row_security_migrations.go`" not in readme:
    sys.exit("README.md names the list's file in another way")
readme = readme.replace("`droppedTables` (`row_security_migrations.go`", "`droppedTables` (`row_security_classes.go`")
with open(D + "move.tsv", "w") as edits:
    for name, text in (("row_security_migrations.go", tagged), ("row_security_classes.go", classes), ("README.md", readme)):
        open(D + "m." + name, "w").write(text)
        edits.write(f"{S}{name}\t{D}m.{name}\n")
print(block)
