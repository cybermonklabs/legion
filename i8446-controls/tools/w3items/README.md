# W3 carried-item tools

Run from the controls tree's `tools` directory, with `GOWORK=off`. Every command that invokes Go runs under the shared compile lock.

## Generate the tables

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w3items \
  -repo "$REPO" -main origin/main -head "$HEAD" \
  -seed-body "$SEED_LEDGER" -history "$ROUND2_BODY@eb2934face43" -history "$ROUND3_BODY@3bd920b6ae84f565708dcfc68ed80822b90c9d49" \
  -runs "$RUNS_RECORDED" -runs "$RUNS_NEEDED" \
  -out ../data/carried-items.tsv -rows-out ../data/rows.tsv -findings-out ../data/findings.tsv
```

Without `-seed-body`, every generated item has an empty disposition. With it, `SeedCarried` applies the hunk groups of the ledger to the items, and the importer reads the seed's Rows, Review findings and State cells sections. The hunk-group mapping is specific to the four named PR heads: it records the round-3 ledger's groups with round 4's changes (hunk 57's header sub-row and spent-window row end in W1's `TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext`, with their plants; the route comments are adapted in `f91b96838092`; each test of #5734's `publish_size_before_context_test.go` names the `main` test that holds it). Edit the seed, or the mapping, when an item gets a different end.

A first-end item keeps its own declaration as its head symbol where the head still has it, and otherwise takes the declaration the ledger names for its group. In #5052's carried group, an item the head holds in one of the helpers `main` moved its helper's body into, or whose head declaration calls one where the item called a name it extends, gets the rename's reason, which names all six helpers and the renamed test; `newListRig`'s rewritten comment gets its own reason. An item whose text the head holds in its symbol, as written and in order, is recorded `exact`.

`-history FILE@COMMIT` names an earlier body and the head it was written at; repeat it oldest first. A citation's recorded text is the cited lines at the oldest history version whose same row or finding holds the same citation with the same pin. A line number carried unchanged while the code moved under it then fails at the head, with the commit that moved it.

A row line names its test in the code span right after its pinned key, as the spec's table does, marks evidence a wait holds with `evidence owed (<wait>)`, and lists the assertions it replaces after "Replaced on purpose". A finding line's disposition is what follows its review's own words and " — ". Citations are read only from the parts the generated ledger writes: a row's removed-assertion list and a finding's disposition.

## Runs

Each third end, and each second end whose text is not exact at the named `main` commit, rests on an argument and needs the run that shows it. A runs file names, for one or more hunk groups (`<pr>/<group>`), either a recorded run (`id group items record why`: the Dispatch artifact and the file in it that hold the run) or a run still to make (`id group items commit package test expected why result`, whose `result` the parent fills in). `items` is `all`, or `declaration=NAME[,NAME]` for the argument ends of those declarations alone, which take that run over the group's. `w3items` names each argument end's run and prints how many each run shows.

## Items

`carried-items.tsv` identifies an item by PR, repository-relative file, enclosing declaration, kind, and ordinal. It records the per-file and whole-diff hunk numbers, the enclosing table row's label (`row`) and that table's name (`table`: the range variable, or the variable the literal is assigned to). A symbol is `repository-relative-file#declaration`; methods include their receiver, for example `packages/envoy/internal/bus/async.go#window.request`.

Assertions are calls of `Fatal`, `Fatalf`, `Errorf` or `Error` on a value, and calls of any function or method of the two modules whose body makes one, transitively, read from test files and from files that import `testing`. Names are resolved without types: a call of an imported package's function is resolved within that package (so `fmt.Errorf` is not an assertion and `testwait.Until` is one only if its body asserts), a method of a value declared with a `testing` type is testing's, and a builtin no declaration shadows is not the module's. Any other name counts as an assertion if any declaration with that name asserts.

A statement unit's text and lines leave out the bodies of the function literals it holds, which are units of their own: a `t.Run` case is an item when its own lines change, not when only a statement inside it does. A first-end statement is exact when its declaration at the head holds a statement with the same text, after every neighbour the head still holds that preceded it and before every one that followed it.

A table is a test-file literal whose element type resolves, through the file's or package's type declarations, to a struct, or any literal a range statement walks. Each element is a `row` item; statements inside an element are items of their own that carry the row's label.

A sub-row is an append of a row literal inside one or more range loops. It gives one item for each element of each enclosing range whose fields the enclosing guards read, directly or through locals assigned from them, and of the innermost range. Only an element whose every read field is the literal `nil` is left out. A range over something that is not a literal is one append-site item.

## Check the tables

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w3check \
  -repo "$REPO" -head "$HEAD" -main "$MAIN" [-carried-from "$EARLIER_HEAD"] \
  -body "$BODY" -reference-body "$REFERENCE_BODY" -spec "$SPEC" -verification "$VERIFICATION" \
  -data ../data -manifest "$MANIFEST" -mutations ../data/mutations.tsv \
  -runs "$RUNS_RECORDED" -runs "$RUNS_NEEDED" -artifacts "$ARTIFACTS"
```

The checker exits 0 for no findings, 1 for ledger failures and 2 for invalid inputs or execution errors; `go run` reports a nonzero child exit through its own status. Each `FAIL` line names the condition, the item, row, finding, run or body line, and the input behind it; `COUNT` lines total them per condition. The manifest is plain TSV; a recorded text may hold a quote.

`-carried-from` names an earlier head whose results carry to the checked head, and each condition that passes only by such a carry, or by a mapping, prints an `ACCEPTED` line with its reason (`COUNT-ACCEPTED` totals them), so that no failure is dropped unseen. A carried check's control arm carries where the diff between `-carried-from` and the head touches no file of its package, or where the files its overlay replaces (`-files`, each arm's `files/<control>/head/` in the controls tree) hold the same Go tokens at the arm's tree and at the head, comments left out; a plant caught at the earlier head carries where its mutated file and test file hold the same Go tokens at both heads (Verification v41's token comparison); a row control's named base passes when it is the earlier head's merge base with `main` (INFRA-8086's carry rule). A removed-assertion citation pinned to another commit than the merge base is read in that commit's numbering: the assertion's base lines are mapped through the diff between the two, and an assertion whose lines that diff changes is not mapped.

Citations (`citations`, a JSON array) carry `file`, `start`, `end`, `pin`, `commit`, `at_head`, `text` and `carried_from`. A citation not pinned to a named commit fails (`citation-pin`): an at-this-head claim, the merge-base role, a claim about `main`, or none. Where text was recorded, the checker also compares the lines at the named commit, the head or the current merge base with it and reports a `stale-citation` with where the text now stands and the first commit that changed those lines.

An argument end fails (`argument-run`) when it names no run or a run no runs file holds. A recorded run fails (`artifact-file`) when its artifact lacks the file it names; `-artifacts DIR` reads local copies named after the artifact slug, and without it the checker reads the named artifact through Dispatch's read API. Tar, gzip-compressed tar and zip members are supported. A run still to make fails (`run-result`) once, with the number of ends it shows, until its result begins with its expected outcome.

The body is scanned for any commit it calls "this head"; one that is not the checked head fails. Each row of `rows.tsv` needs a line in the body's Rows ledger (`row-line`), as `w3ledger` writes it or as a hand-written ledger does; that line holds the row's evidence link, or marks it owed where a recognised wait holds it. Each row this pull request ends needs, in the body, a line with its State-cell document, key and whole new State cell (`state-cell-body`), as `w3ledger` writes it. For each row whose fix this pull request holds, and each row whose ledger line lists replaced assertions, the checker derives the assertions of the row's test, and of the functions of its file the test calls, that the merge base makes and the head does not: a message (a call's first string literal) the head's file no longer holds, a guard with no message the head's file no longer holds, or a call of an assertion function the head's same code makes fewer times. It fails each one the row's removed-assertion list does not cite by an overlapping line.

Plant rows are read from `mutations.tsv`. Only an outcome beginning with `caught`, at the checked head, with the named test and both original production-file and test-file hashes matching that head, counts. A control must name a head arm in the manifest with the same test and the checked head, or, with `-carried-from SHA`, an arm on that earlier head where `git diff SHA HEAD` changes no file of the arm's package.

## Generate the ledger

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w3ledger \
  -data ../data -manifest "$MANIFEST" -out ../data/ledger.md -evidence "$EVIDENCE_LINK" -evidence-out "$EVIDENCE_FILE" \
  -spec-tests "$W2_LISTING" -runs "$RUNS_RECORDED" -runs "$RUNS_NEEDED" -cleanup "$CLEANUP" -ci-owed "$CI_OWED" \
  -body "$BODY" -body-out "$BODY_OUT"
```

`-spec-tests` takes `w2tests`' listing and writes one line for each test the spec names: where the head has it, or, for one the head lacks, the end, link, control and run of the carried pull request's declaration of it. `-body FILE -body-out FILE` replaces the body's `## Ledger` section and keeps each of its subsections the generator does not write, such as the labels the CI clause reads. It refuses a ledger or resulting body above 65,536 characters rather than drop lines; each item's symbol and run, and each run, go to `-evidence-out`, which the body points at through `-evidence`.

A hunk that holds a comment item ended by R3's fifth end with `refusedCommentsEnd` (`internal/w3/import.go`) is ended line by line in that comment, which `comments/range_comment.py` builds from the diff. The line of each group with items in such a hunk names the hunk once with the ends of all its items, links the comment there, and names `-cleanup`, the comment cleanup commit, as what adapts the hunk's end-1 ranges; the generator refuses such a ledger without `-cleanup`. `-ci-owed` is a TSV with columns `id` and `why`: each row this pull request ends whose CI clause is owed, because the final head's own run leaves its label out, served it from cache or has not started it, is marked owed and not ended, with `why`.

## Comment cleanup and the line-range comment

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go build -p=1 -o "$BIN/commentstrip" ./commentstrip
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go build -p=1 -o "$BIN/nodespans" ./nodespans
python3 comments/cleanup.py "$WORKSPACE" "$LANDED_MAIN" "$MERGE" "$UNCOMMENT" "$BIN/commentstrip" [--dry-run]
python3 comments/range_comment.py "$REPO" ../data/carried-items.tsv "$HEAD" "$CLEANUP" "$RANGE_LINK" "$BIN/nodespans" "$OUT_DIR"
```

`cleanup.py` runs in the workspace whose working copy holds the merge's tree. It first puts back each block of `main`'s comment lines that the merge replaced with its own. It then runs `main`'s `tools/uncomment` (`$UNCOMMENT`, built from `$LANDED_MAIN`) on the Go and Bazel files the merge changes. Last, it strips each other comment that starts on a line the file adds against `$LANDED_MAIN`, keeping `//go:` and `//nolint:` directives. It refuses the result, and restores every file, if it removed a comment `main` has, changed a token, kept an added comment other than a directive, kept an added `//nolint:` line with no explanation, or left a file that `gofmt -l` lists. It prints each `main` comment the result lacks, for the reviewer.

`range_comment.py` ends each split hunk line by line, by the rules in its docstring and the architect's rulings in `RULED`. It writes `comment.md`, `hunk-ends.tsv` (each split hunk's range ends beside its items' ends) and `unresolved.txt`, and exits 1 when a line has no end, a ruling names a line the rules already decide, or a hunk's range ends differ from its items' ends. Run `w3items` with `refusedCommentsEnd` set to a placeholder, build the comment with that placeholder as `$RANGE_LINK`, post it and read it back, set `refusedCommentsEnd` to its link, and run `w3items`, `w3ledger -cleanup` and `w3check` again.

## Scratch control

Copy the data directory to a new `mktemp -d` directory. In that copy only, set row 132's `base_commit` in `rows.tsv` to a commit that is not `git merge-base origin/main $HEAD`, such as round 2's `b53a7a8dc628`. Run `w3check -data SCRATCH` with every other input unchanged. Exactly one failure is added: `merge-base` for row 132.
