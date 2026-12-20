# W3 carried-item tools

Run from the controls tree's `tools` directory, with `GOWORK=off`. Every command that invokes Go runs under the shared compile lock.

## Generate the round-3 tables

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w3items \
  -repo "$REPO" -main origin/main -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 \
  -seed-body "$ROUND3_BODY" -history "$ROUND2_BODY@eb2934face43" \
  -out ../data/carried-items.tsv -rows-out ../data/rows.tsv -findings-out ../data/findings.tsv
```

Without `-seed-body`, every generated item has an empty disposition. With it, `SeedCarried` applies the round-3 ledger's hunk groups to the items, and the importer reads the body's Rows, Review findings, Controls and State cells sections. The hunk-group mapping is specific to the four named PR heads and the round-3 ledger: it records what that ledger states, not the end that should hold. Edit the resulting tables when an item gets a different end.

A first-end item keeps its own declaration as its head symbol where the head still has it, and otherwise takes the declaration the ledger names for its group. The #5052 line's reason ("Main renamed the helpers and test these hunks call to …") goes to each item the head holds in one of the three declarations it names, or whose head declaration calls one where the item called a name it extends; the line's other adapted items get no reason. An item whose text the head holds in its symbol, as written and in order, is recorded `exact`.

`-history FILE@COMMIT` names an earlier body and the head it was written at; repeat it oldest first. A citation's recorded text is the cited lines at the oldest history version whose same row or finding holds the same citation with the same pin. A line number carried unchanged while the code moved under it then fails at the head, with the commit that moved it.

## Items

`carried-items.tsv` identifies an item by PR, repository-relative file, enclosing declaration, kind, and ordinal. It records the per-file and whole-diff hunk numbers, the enclosing table row's label (`row`) and that table's name (`table`: the range variable, or the variable the literal is assigned to). A symbol is `repository-relative-file#declaration`; methods include their receiver, for example `packages/envoy/internal/bus/async.go#window.request`.

Assertions are calls of `Fatal`, `Fatalf`, `Errorf` or `Error` on a value, and calls of any function or method of the two modules whose body makes one, transitively, read from test files and from files that import `testing`. Names are resolved without types: a call of an imported package's function is resolved within that package (so `fmt.Errorf` is not an assertion and `testwait.Until` is one only if its body asserts), a method of a value declared with a `testing` type is testing's, and a builtin no declaration shadows is not the module's. Any other name counts as an assertion if any declaration with that name asserts.

A statement unit's text and lines leave out the bodies of the function literals it holds, which are units of their own: a `t.Run` case is an item when its own lines change, not when only a statement inside it does. A first-end statement is exact when its declaration at the head holds a statement with the same text, after every neighbour the head still holds that preceded it and before every one that followed it.

A table is a test-file literal whose element type resolves, through the file's or package's type declarations, to a struct, or any literal a range statement walks. Each element is a `row` item; statements inside an element are items of their own that carry the row's label.

A sub-row is an append of a row literal inside one or more range loops. It gives one item for each element of each enclosing range whose fields the enclosing guards read, directly or through locals assigned from them, and of the innermost range. Only an element whose every read field is the literal `nil` is left out. A range over something that is not a literal is one append-site item.

## Check the tables

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w3check \
  -repo "$REPO" -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 \
  -body "$ROUND3_BODY" -reference-body "$ROUND3_BODY" -spec "$SPEC" -verification "$VERIFICATION" \
  -data ../data -manifest ../manifest.tsv -mutations ../data/mutations.tsv
```

The checker exits 0 for no findings, 1 for ledger failures and 2 for invalid inputs or execution errors; `go run` reports a nonzero child exit through its own status. Each `FAIL` line names the condition, the item, row, finding or body line, and the input behind it; `COUNT` lines total them per condition.

Citations (`citations`, a JSON array) carry `file`, `start`, `end`, `pin`, `commit`, `at_head`, `text` and `carried_from`. A citation not pinned to a named commit fails (`citation-pin`): an at-this-head claim, the merge-base role, a claim about `main`, or none. Where text was recorded, the checker also compares the lines at the named commit, the head or the current merge base with it and reports a `stale-citation` with where the text now stands and the first commit that changed those lines. An artifact citation sets `artifact` and the member in `file`; `-artifacts DIR` reads local copies named after the artifact slug, and without it the checker reads the named artifact through Dispatch's read API. Tar, gzip-compressed tar and zip members are supported.

The body is scanned for any commit it calls "this head"; one that is not the checked head fails. For each row whose fix this pull request holds, and each row whose ledger line lists replaced assertions, the checker derives the assertions of the row's test, and of the functions of its file the test calls, that the merge base makes and the head does not: a message (a call's first string literal) the head's file no longer holds, a guard with no message the head's file no longer holds, or a call of an assertion function the head's same code makes fewer times. It fails each one the row's removed-assertion list does not cite by an overlapping line.

Plant rows are read from `mutations.tsv`. Only an outcome beginning with `caught`, at the checked head, with the named test and both original production-file and test-file hashes matching that head, counts. A control must name a head arm in `manifest.tsv` with the same test and the checked head.

## Generate the ledger

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w3ledger \
  -data ../data -manifest ../manifest.tsv -out ../data/ledger.md -evidence "$EVIDENCE_LINK"
```

`-body FILE -body-out FILE` also replaces the body's `## Ledger` section. It refuses a ledger or resulting body above 65,536 characters rather than drop lines; run lists stay in the tables and the body points at `-evidence`.

## Scratch control

Copy the data directory to a new `mktemp -d` directory. In that copy only, set row 132's `base_commit` in `rows.tsv` to the result of `git merge-base origin/main 3bd920b6ae84f565708dcfc68ed80822b90c9d49`. Run `w3check -data SCRATCH` with every other input unchanged. Its `merge-base` failure for row 132 must disappear, while those for rows 274 and 584 and all other failures remain.
