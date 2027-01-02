import subprocess
import sys

G = "/legion/repos/github.com/cybermonklabs/legion/.git"
D = "/legion/scratch/tmp/fd/lk/"
S = "packages/envoy/internal/dispatch/store/"
tree = sys.argv[1]
edits = []


def show(path):
    return subprocess.run(["git", "--git-dir=" + G, "show", tree + ":" + path], check=True, capture_output=True).stdout.decode()


def once(text, old, new):
    if text.count(old) != 1:
        sys.exit(f"{text.count(old)} places hold {old[:70]!r}")
    return text.replace(old, new)


def conflict(text, solved):
    a, b = text.index("<<<<<<< "), text.index(">>>>>>> ")
    if text.count("<<<<<<< ") != 1:
        sys.exit("more than one conflict")
    return text[:a] + solved + text[text.index("\n", b) + 1 :]


def save(path, text):
    name = "s." + path.rsplit("/", 1)[1]
    open(D + name, "w").write(text)
    edits.append(f"{path}\t{D}{name}\n")


t = conflict(show(S + "migration_locks_test.go"), "\tlockForms, asksAtOnce := readLockFormMigrations(t)\n")
t = once(t, "slices.Contains(refusedAtOnce, m.Name)", "slices.Contains(asksAtOnce, m.Name)")
t = once(
    t,
    "func readLockFormMigrations(t *testing.T) []string {\n\tt.Helper()\n\tnames, faults, err := ",
    "func readLockFormMigrations(t *testing.T) (names, atOnce []string) {\n\tt.Helper()\n\tnames, atOnce, faults, err := ",
)
t = once(t, "\t\tt.Error(fault)\n\t}\n\treturn names\n}", "\t\tt.Error(fault)\n\t}\n\treturn names, atOnce\n}")
save(S + "migration_locks_test.go", t)

k = once(show(S + "key_columns_reader_test.go"), "named := readLockFormMigrations(t)", "named, _ := readLockFormMigrations(t)")
save(S + "key_columns_reader_test.go", k)

f = show(S + "lock_form_list_test.go")
f = once(f, '\t"slices"\n\t"testing"\n', '\t"slices"\n\t"strings"\n\t"testing"\n')
f = once(
    f,
    '\tlockFormDirectory = "lock_form_migrations.d"\n)\n',
    '\tlockFormDirectory = "lock_form_migrations.d"\n\tlockFormAtOnce    = "nowait"\n)\n',
)
f = once(f, "(names, faults []string, err error) {\n\tlist, err", "(names, atOnce, faults []string, err error) {\n\tlist, err")
f = once(
    f,
    "\tlist, err := fs.ReadFile(testdata, lockFormList)\n\tif err != nil {\n\t\treturn nil, nil, err\n",
    "\tlist, err := fs.ReadFile(testdata, lockFormList)\n\tif err != nil {\n\t\treturn nil, nil, nil, err\n",
)
f = once(
    f,
    "!errors.Is(err, fs.ErrNotExist) {\n\t\treturn nil, nil, err\n",
    "!errors.Is(err, fs.ErrNotExist) {\n\t\treturn nil, nil, nil, err\n",
)
f = once(
    f,
    "lockFormList, name))\n\t\t}\n\t}\n\tfor _, entry := range files {\n\t\tname := entry.Name()\n",
    "lockFormList, name))\n\t\t}\n\t}\n"
    "\tfor line := range strings.Lines(string(list)) {\n"
    "\t\tif fields := strings.Fields(line); len(fields) == 2 && fields[1] == lockFormAtOnce {\n"
    "\t\t\tatOnce = append(atOnce, fields[0])\n\t\t}\n\t}\n"
    "\tfor _, entry := range files {\n\t\tname := entry.Name()\n",
)
f = once(
    f,
    "\t\t\tcontinue\n\t\t}\n\t\tnames = append(names, name)\n\t}\n\treturn names, faults, nil\n}",
    "\t\t\tcontinue\n\t\t}\n\t\tnames = append(names, name)\n"
    "\t\ttext, err := fs.ReadFile(testdata, file)\n\t\tif err != nil {\n\t\t\treturn nil, nil, nil, err\n\t\t}\n"
    "\t\tswitch mark := readBusyTables(string(text)); {\n"
    "\t\tcase slices.Equal(mark, []string{lockFormAtOnce}):\n\t\t\tatOnce = append(atOnce, name)\n"
    "\t\tcase len(mark) != 0:\n"
    '\t\t\tfaults = append(faults, fmt.Sprintf("testdata/%s holds %q: leave it empty, or write the mark %s alone", file, mark, lockFormAtOnce))\n'
    "\t\t}\n\t}\n\treturn names, atOnce, faults, nil\n}",
)
f = once(
    f,
    "\tif names, _, err := lockFormMigrations(fstest.MapFS{lockFormList: {}, lockFormDirectory: {}}, migrations); err == nil {\n"
    '\t\tt.Errorf("lockFormMigrations = %q where the directory is a file, want an error", names)\n\t}\n}\n',
    "\tif names, _, _, err := lockFormMigrations(fstest.MapFS{lockFormList: {}, lockFormDirectory: {}}, migrations); err == nil {\n"
    '\t\tt.Errorf("lockFormMigrations = %q where the directory is a file, want an error", names)\n\t}\n}\n'
    "\n"
    "func TestALockFormMigrationAsksAtOnceByItsMarkInTheListOrInItsFile(t *testing.T) {\n"
    "\tt.Parallel()\n"
    '\tmigrations := []pgmigrate.Migration{{Name: "1_first.up.sql"}, {Name: "2_second.up.sql"}, {Name: "3_third.up.sql"}, {Name: "4_fourth.up.sql"}}\n'
    "\ttestdata := fstest.MapFS{\n"
    '\t\tlockFormList:                                    {Data: []byte("# The mark nowait\\n1_first.up.sql nowait\\n2_second.up.sql\\n")},\n'
    '\t\tpath.Join(lockFormDirectory, "3_third.up.sql"):  {Data: []byte("# its table is often free\\nnowait\\n")},\n'
    '\t\tpath.Join(lockFormDirectory, "4_fourth.up.sql"): {},\n'
    "\t}\n"
    "\tnames, atOnce, faults, err := lockFormMigrations(testdata, migrations)\n"
    "\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n"
    '\tif want := []string{"1_first.up.sql", "2_second.up.sql", "3_third.up.sql", "4_fourth.up.sql"}; !slices.Equal(names, want) || len(faults) != 0 {\n'
    '\t\tt.Errorf("lockFormMigrations = %q with the faults %q, want %q with none", names, faults, want)\n\t}\n'
    '\tif want := []string{"1_first.up.sql", "3_third.up.sql"}; !slices.Equal(atOnce, want) {\n'
    '\t\tt.Errorf("%q ask at once, want %q", atOnce, want)\n\t}\n'
    '\ttestdata[path.Join(lockFormDirectory, "4_fourth.up.sql")] = &fstest.MapFile{Data: []byte("no wait\\n")}\n'
    "\tif _, atOnce, faults, err := lockFormMigrations(testdata, migrations); err != nil || len(faults) != 1 || len(atOnce) != 2 {\n"
    '\t\tt.Errorf("with another word in the file: %q ask at once, the faults are %q and the error is %v, want two and one fault", atOnce, faults, err)\n\t}\n}\n',
)
f = once(f, "\t\t\tnames, faults, err := lockFormMigrations(testdata, migrations)\n", "\t\t\tnames, _, faults, err := lockFormMigrations(testdata, migrations)\n")
save(S + "lock_form_list_test.go", f)

r = show(S + "README.md")
a, m, b = r.index("<<<<<<< "), r.index("\n=======\n", r.index("<<<<<<< ")), r.index(">>>>>>> ")
ours, theirs = r[r.index("\n", a) + 1 : m + 1], r[m + 9 : b]
several, savepoint = ours.splitlines(keepends=True)
last = theirs.splitlines(keepends=True)[-1]
if not (several.startswith("One that locks several waits") and last.startswith("One that locks several waits")):
    sys.exit("the sentence on several tables is elsewhere")
theirs = theirs[: -len(last)] + several
if not savepoint.startswith("No such migration gives a lock back through a savepoint"):
    sys.exit("the savepoint sentence is elsewhere")
theirs = once(
    theirs,
    "by the mark `nowait` in that list, because its table is free in about 71% of the samples.\n",
    "by the mark `nowait` in `testdata/lock_form_migrations.txt`, because its table is free in about 71% of the samples.\n"
    "A file in `testdata/lock_form_migrations.d/` can hold the same mark: the word `nowait`, with the reason in lines that begin with `#`.\n",
)
save(S + "README.md", conflict(r, theirs + savepoint))
open(D + "edits.tsv", "w").writelines(edits)
