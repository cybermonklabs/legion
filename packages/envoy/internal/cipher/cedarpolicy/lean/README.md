# The Cedar subset this package builds, and what is proved about it

`compile` does not give Cedar every policy of a revision. For a GitHub App credential or one of its
profiles it builds a subset per `(action, resource)` key, dropping a policy whose action or resource
scope is an equality scope naming another entity (`scopeCanMatch`, `snapshot.go`), and `ask` answers
from that subset (`decide.go`). Dropping a policy that could have matched would lose a `forbid`, and
dropping one that could have raised an error would turn a refusal into a grant, because the decision
refuses on any evaluation error.

This project proves, against Cedar's own semantics, that the subset cannot change the answer.

## The statement

`CipherProof.CipherSliceSound` (`CipherProof/Statements/Slice.lean`):

```lean
∀ (req : Request) (entities : Entities) (ps : Policies),
  isAuthorized req entities (cipherSlice req.action req.resource ps) =
    isAuthorized req entities ps
```

`Cedar.Spec.Response` carries the decision, the determining policy ids and the erroring policy ids,
so one equation covers all three. `cipherSlice` is `scopeCanMatch` read as a filter: `Scope.eqBound`
answers for an equality scope only, unlike upstream's `Scope.bound`, which also answers for `in` and
`is ... in`; `actionEqBound` answers for no `action in [...]` scope; the principal scope is never
read. Membership, type and set scopes are kept.

The proof (`CipherProof/Proof/Slice.lean`) establishes `Cedar.Thm.IsSoundPolicySlice` and applies
upstream's `Cedar.Thm.isAuthorized_eq_for_sound_policy_slice`. Upstream's own scope-based slicing
theorem does not cover this filter: its `PolicyBound` has a principal bound and a resource bound and
no action bound.

## The specification this is checked against

cedar-policy/cedar-spec, revision `031ba9512ee863f709a3497b19133da7186c64ab`, directory
`cedar-lean`, fetched by `lakefile.toml`. Nothing in this project restates a Cedar definition.

cedar-spec pins Lean 4.36.0. This project pins 4.37.0, the toolchain Perennial pins, so that the
Cedar semantics and the Goose translation of this package's Go are checked in one project rather
than two with an unchecked link between them. `upstream.patch` edits seven cedar-spec files for
that. It adds `import Batteries.Tactic.Init` to each, and in
`Cedar/Thm/Authorization/Authorizer.lean`, for `asEntityUID_of_uid`, it keeps
`unfold Value.asEntityUID` and replaces the subsequent case split and simplification with `rfl`.
`upstream-base.sha256` records the bytes it was written against
and `apply-upstream-patch.sh` refuses to apply to anything else.

`axiom-equality-control.sh` runs two comparisons, apart, because they answer different questions.
**`verify.sh` does not run it**, so a passing `verify.sh` is no evidence for either; the results
below were measured on 2026-12-26 by that script, over the constants reachable in the imported
`Cedar.Thm.PolicySlice` environment — 4,529 on the original side and 4,524 on the patched one,
which is the scope of the comparison and not every constant cedar-spec declares — and they stand
only for a run whose own controls fired, which that run's log records beside them.

The patch, with the toolchain held fixed: every constant reachable in the imported
`Cedar.Thm.PolicySlice` environment, by kind, by a hash of its statement, by a hash of its body
where it has one, and by its transitive axioms. The only difference is that five private
declarations of `Cedar/Thm/Authorization/Authorizer.lean` are gone — the match compiler's splitter,
its two sparse-cases helpers and its two equation lemmas, artefacts of the `split` the patch
removes. No statement, no definition body and no axiom set changes, and `asEntityUID_of_uid` rests
on `propext` on both sides.

The move to this project's toolchain and batteries: the statements and axioms of the nine theorems
the proof reaches. Here `asEntityUID_of_uid` gains `Classical.choice`. That belongs to Lean 4.37.0
with Perennial's batteries and not to the patch, which the first comparison is what shows.

It fails on any difference `axiom-equality-expected.txt` does not record, and answers unknown
rather than pass when a side does not build or a readout is short. Three faults planted in a
throwaway copy — a weakened definition, an added hypothesis, a new axiom — must all appear, and a
run with one recorded line removed must fail.

`translation-mutation-control.sh` asks whether a one-token change to this package's Go reaches the
translation at all: a proof over a translation that cannot see the change would be worth nothing.
It takes as its input the Go of a commit that the runner stages. Measured on 2026-12-26 on `3ca160eb83f`,
where `scopeCanMatch` and `compile` have the text they have at the commit `translation.lock` records, with
Goose at the pinned Perennial revision:

| Edit | Translation |
| --- | --- |
| none, the same source translated twice | identical, so a difference below is the edit and not the translator |
| `!exact` becomes `exact` in `scopeCanMatch` | one hunk, the `GoNot` gone from `scopeCanMatch.impl` |
| `==` becomes `!=` in `scopeCanMatch` | one hunk, in the same expression |
| the action test leaves `compile`'s filter | one hunk, the two `scopeCanMatch` calls become one |
| one clause added to a doc comment | one hunk, in the doc comment Goose copies |

The last row is not a null control, which is why the first row exists: Goose carries a Go doc
comment into the generated module, so a translation diff answers "did anything change", not "did
behaviour change". Each edit is applied by exact text match on one occurrence, and the script
records the edit it made, so a mutation that missed its expression is visible rather than silent.

## What the theorems about the Go are about

A theorem over `Perennial.Code...cedarpolicy.scopeCanMatch` is a theorem about whatever Go the
generator read, so the Go, the generators and the Lean they wrote are recorded in
`translation.lock`: a digest for each file of the package, cedar-go's module hash, the packages to
translate with the filter and the import list for each, and a digest and a `sorry` count for each
generated file.

`translation-check.py generate` reads that file, runs Goose and proofgen over exactly those
packages with exactly those filters, and compares every file they write. It measures what it used
to be told: each generator's revision, dirty flag and Go version come from the binary's own build
stamp, and cedar-go is resolved by the Go toolchain, in the module, under the one environment
every call there uses — so a replacement, a version other than the lock's, a checksum other than
the lock's, or a directory whose bytes hash to something else is a difference, and no cache is
searched by name. `translation-check.py consumed`, run after the build, compares the generated
files in the Lake project, and its Lean toolchain and Perennial revision from the Lake manifest,
so the files Lean read are the recorded ones. A difference prints one line for each; a missing
input, a failed generator or a missing table answers unknown, which is not a pass.

Four things in the lock change what a generator would do by itself.

- `embeds` names a variable that `//go:embed` fills. Goose has no model of the directive: it gives
  the variable no value and says nothing. The checker writes the file's bytes into a Go declaration
  that only the translation reads. That the built program holds the same bytes is not checked here.
- `adds` names a Go file that only the translation reads as part of a package. `ProfileRow` has three
  `json.RawMessage` fields, which in Go 1.27.3 is an alias of `jsontext.Value`, and Goose translates a
  struct only when its package's own source imports the package of every type its fields name. So
  `policyrev-imports.go.txt` imports `encoding/json/jsontext`. The checker refuses the file if it
  declares anything, or imports a package that `policyrev` does not depend on without it. The file comes
  first in the package, so that the translation initialises `errors`, `jsontext` and `encoding/json` in
  the order the program does. A `cipherd` built by `go build` with the file in place was, byte for byte,
  the one built without it (measured on 2026-12-27 on the Go of `3ca160eb83f`; `verify.sh` does not build
  the program).
- `perennial-time.patch` gives Perennial's `time` a body for `Date`, which cedar-go calls in an
  initialiser, and proves that `UTC` is not nil.
- `goose-untyped-float.patch` changes one line of Goose, so that it folds `807*1e6` as it folds other
  constants. The checker applies it to a copy, builds that copy, and translates with it. It then
  translates with Goose as it is, and only the file the lock names may differ.

Perennial translates the standard library of Go 1.26.11, and the program is built with 1.27.3. A theorem
about a package has a premise that each function of every package it reaches has the body its module gives
it, so each of those packages has to come from 1.27.3. The lock says how each does, and
`translation-check.py consumed` refuses a package that a theorem's premises name and the lock does not:

- `perennial_unchanged` lists the 13 for which both versions of Go give the same files, byte for byte.
  Perennial's own stay in use, and the checker generates them from 1.27.3 and compares on every run. It
  also names two packages that are not Go's: Perennial's Go models call them.
- `perennial_patch` has the six that differ. The checker first generates each from 1.26.11 without the
  patch, which must give Perennial's files, and then from 1.27.3 with it, which must give the lock's.
  `internal/bytealg` has three names in lower case, so its filter changes. `time` no longer has the
  variable `asynctimerchan`, so one trusted statement of Perennial's about it is gone.
  `internal/stringslite` has a new body for `Index`, and the proofs of `Index` and of what rests on it are
  left out: nothing here uses them.
- `fmt` and `strconv` are translated in the lock itself, with no Go model.

The proofs of `fmt` and `strconv` are Perennial's, ported by `perennial-fmt.patch`. The printer of 1.27.3
passes its argument along where 1.26.11's kept it in two fields, and `strconv` has other tables of
printable characters. The port adds `%w`. Of the seven functions that Perennial trusts in `fmt` it keeps
two, `pp.printValue` and `pp.fmtComplex`. Both are stuck, so a proof cannot pass through them, and one of
the controls gives `fmtComplex` a result and requires the check to refuse it.

Perennial's `Link.lean` files for `fmt`, `strconv` and three internal packages would name what the port leaves
out. They stay as Perennial has them, and nothing here builds them. The patch adds a `LinkGo127.lean` beside
each, with the results that are used here. Its hunks have one line of context: the lock has the digest of
each whole file before and after, and the checker compares both.

A Lean name can hold a Go package's `internal` directory between two other segments, and there this project
writes the segment `«internal»`. Lean reads both spellings as the same name. In the plain one the
repository's check for private names reads a private host, and that check has to stay as strict as it is.

proofgen leaves a `sorry` where it cannot state a type's instances, in the modules it writes for
`regexp` and for cedar-go's `types` among others. The lock records how many each file has. A theorem that
used one would rest on `sorryAx`, and the gate refuses that; `verify.sh` gives the gate such a theorem
and requires the refusal.

`translation-controls.py` shows that the check can fail, and for each fault's own reason. The
unmodified inputs run first and must pass, because a fault that goes red for a neighbour's reason
shows nothing. Each arm then changes one thing — a digest, a removed row, a removed table, a
generated file edited or added under the project, the package at a later commit, cedar-go's
version, its checksum, a replacement of it, a byte of its resolved directory, the recorded Go
version, the recorded generator revision, the name of the embedded file, any of the three patches
missing, altered, or altered with its new digest recorded — and the check must print that arm's lines and no
other line. The script also compares each constant that the patched Goose folds with the value Go
computes, at each kind of type and at the ends of the integer types, and requires Goose to stop at
one that is not an integer where Go needs an integer.

The `imports` list of a package decides which Lean imports the generated module emits. A reference
whose package that list leaves out has nowhere to resolve, however completely the closure was
translated, so the list is in the lock beside the filter and not in a script.

## Rebuilding

`verify.sh` runs everything this project claims, on one tree, in one run: the toolchain from its
pins, the translation check, the build, the check again over what the build consumed, the
controls, and the two axiom gates. The runner passes `IN` and `OUT`, the prefixes it stages the
inputs under and reads the logs back from. `summary.txt` carries each phase and its exit code, the
number of files in the tree, the tree's git id, and the count of failures. `tree-listing.txt`
carries a digest of every file of the tree. The run exits 0 only when every required phase passed
and every output a phase must leave is there, and it publishes the logs on every path out, a
failure included.

By hand, in such a project directory, the same steps are:

```sh
lake update
bash apply-upstream-patch.sh .lake/packages/Cedar/cedar-lean
# with Go 1.26.11, and goose and proofgen built by it, first in PATH
python3 translation-check.py patch --perennial PERENNIAL_CHECKOUT --work WORK_A --install .
# with Go 1.27.3, and goose and proofgen built by it, first in PATH
python3 translation-check.py generate --module PATH/TO/THE/GO/MODULE --perennial PERENNIAL_CHECKOUT \
  --work WORK_B --install .
# then the two `lake build` lines of verify.sh
python3 translation-check.py consumed --project . --module PATH/TO/THE/GO/MODULE
bash axioms-gate.sh AxiomCheck.lean && bash axioms-gate.sh AxiomCheckBridge.lean
```

The Go module to give is that of the commit in `translation.lock`, and not this tree's: the theorems are about `compile` at that
commit. The functions of this package that the lock translates have the same text in both. `policyrev`'s `ProfileRow`, which `compile`
takes, does not: in this tree it has no `PrivateKind`. `snapshot.go`, `entities.go` and `label.go` differ too, outside those functions.

`--install` copies the generated files into the project only when they match the lock, and the
second call runs over what the build consumed. The gates check that each listed claim is a theorem
resting on `propext`, `Classical.choice` and `Quot.sound` alone; `sorryAx` is a failure, and a name
that is missing, listed twice or not a theorem answers unknown rather than passing.

A premise is no axiom, so the gates pass a theorem that takes its own conclusion as given. `CipherProof/Controls/Assumed.lean`
writes out again the statements of `addBoundsAnswers_of_splits`, `names_answers`, `wp_compile_retains`, `compile_retains_fewer` and
`premises_together`, and proves each by that theorem alone. So it does not build if one of them gets one more parameter that Lean cannot fill
from what is written there, and three theorems that have one are refused in it. What the other claims take as given, and what a named
definition such as `SplitsScopes` says, is read in review.

## What this does not prove

- That cedar-go's evaluator implements `Cedar.Spec.evaluate`, or that its `Authorize` implements
  `Cedar.Spec.isAuthorized`. cedar-go's own evidence is a corpus recorded from Rust Cedar, and
  cedar-spec's differential testing compares Rust with Lean, not Go.
- That cedar-go's parser builds, from a policy's text, the AST that the Go-to-Cedar relation maps.
- Anything about the compiled binary. That bridge names the Go toolchain, the module versions, the
  embedded schema and request table, and the image digest, and is checked separately.
- **`CompileRetainsExactly` (`CipherProof/Statements/Compile.lean`) is proved of the translated `compile` under
  premises, and not without them.** `wp_compile_retains` (`CipherProof/Proof/CompileRetains.lean`) is for every
  revision that meets the two conditions below: `compile` returns nil, nil and an error, or a nil error and a value whose stored policies and views
  meet the statement, the views' contents and the policies' scopes being what the memory holds. The premises are
  about seven functions that `compile` calls: `ParsePolicy`, `annotations`, `addBounds`, `principalIdentityNames`,
  `groupAddress`, and cedar-go's `NewNode` and `Inspect`. One more is about a policy's memory.
- `compile_retains_fewer` (`CipherProof/Proof/Discharge.lean`) is that theorem with three of the eight gone, each with a proof
  of the Go's own function in its place. **Five are left: about `ParsePolicy`, `annotations`, `groupAddress` and `Inspect`, and
  about a policy's conditions. One is added, `SplitsScopes`, about the memory of its two scopes.** What `Inspect` lends is no
  longer free: it is `ownVisited`. `placement_is_exact` is the control: a stand-in, or a proof about another memory, is
  refused in each place.
- The three proofs. `NewNode` meets its premise with none (`CipherProof/Proof/NewNode.lean`). `addBounds` meets its premise for
  every memory of a policy that gives out the entities of its two scopes (`CipherProof/Proof/AddBounds.lean`).
  `wp_addBounds` says which limits it leaves, and for an `==` resource scope it leaves open which of two results it is.
  `principalIdentityNames` meets its premise under those about `NewNode`, `Inspect` and a policy's conditions
  (`CipherProof/Proof/Names.lean`), and which names it finds is not said. That the parser returns such a memory is not proved.
- `wp_compile_retains` is for the revisions that meet two conditions: each policy's text is one that the parser's
  premise is about (`short`), and the policies together can name at most 2^62 groups. Go's heap sort computes `2*root + 1` in an
  `int`, so no proof of it can be for every length. The sort itself, `cmp.Compare` and `cmp.Or` are Go's own
  (`CipherProof/Proof/SortGroups.lean`), and not a premise.
- That the premises do not contradict one another is shown for seven of the eight, with one concrete memory and one
  policy that has something in each part (`CipherProof/Controls/PremisesTogether.lean`). The functions there are
  stand-ins, so it is no evidence about the Go. In it `Inspect` lends what `Names.lean` reads of a node. That memory is not
  enough for the Go's `annotations` and `Inspect`, which read more of a condition's nodes. The premise about `addBounds` is
  not in it, because it names the Go's own function.
- `CipherProof/Proof/AstMemory.lean`, `Inspect.lean` and `DischargeInspect.lean` are a draft that Lean has not accepted. `verify.sh` does not build
  them and no claim names them.
- What `wp_compile_retains` leaves out: when `compile` returns an error, which only `wp_compile_refuses_setup`
  says and for the credentials and profiles alone, with no premise; what the limits, the groups and the
  principal names are; that the stored credentials and profiles are the revision's; and which keys have a view. A key
  without one is read with every policy (`effectiveView`). Of a stored policy it says the id and the action and resource scopes. It does
  not say that the effect, the principal, the conditions or the annotations are those of the row's text.
- That `compile`, or any other Go function here, ends. Each theorem about a Go function says what holds if the function returns, and that it does not get stuck before.
- A theorem's premises are part of what it says. Those about a scope ask that it holds a value of the Go type that it
  says, which Go's type system gives and nothing here proves.
- **What `ParsePolicy` returns is a premise, and it cannot be proved of the Go's own `ParsePolicy` yet.** `ParsesAs`
  (`CipherProof/Proof/PolicyPremises.lean`) states it for the loop over the policies, the honest types of all three scopes
  (`TreeTyped`) with it. The gate checks that some function meets it. That function is not a parser, and the theorems about `compile`
  name the Go's own `ParsePolicy`. That one first calls the function that `loadValidator` holds, and `isPkgInit_inst`
  (`CipherProof/Proof/Bridge.lean`) says only that it holds one. So a proof has to begin there: with what `loadValidator` returns and what
  `policyID` holds. Until that is done, the theorems that say which policies `compile` keeps cannot be used for a revision that has a
  policy. `wp_compile_refuses_setup` asks nothing of `ParsePolicy`. Goose does not translate seven functions that `ParsePolicy` can reach, in
  cedar-go and in Go's `regexp`.
- `annotations` and `groupAddress` have no body in this translation, so their premises cannot be proved on it. Nor have `MatchString`,
  `UnmarshalCedar` and the validator's `Policy`, which `parsePolicy` calls.
- **How the decision reads what `compile` makes.** `CipherProof/Statements/Decide.lean` states four obligations
  and none is proved: the second evaluation after a denial reaches the reason and nothing else, and does not
  write the snapshot; a profile's own tier is on the profile's entity alone; and a group that could not be read,
  with no reader at all as well, is stale and never empty. `Decide`, `entities` and `memberships` are not in the
  translation yet. The gate checks only that each obligation can hold and refuses the fault it is there for.
- That every package `compile` reaches is initialised. The initialisers of `fmt` and of cedar-go's
  `internal`, `types` and `x/exp/ast` are proved with no premise about another package
  (`CipherProof/Proof/Initialised.lean`). The facts that `CipherProof/Proof/Bridge.lean` gives for
  `record`, `policy`, `encoding/json` and `jsontext` say nothing of those packages' variables, and only
  the types of the last two are translated, so their initialisers have no body. The one for `regexp` leaves out
  its pools. Perennial's proofs of `errors`, `reflect` and `time` assume its models of reflection and of
  the clock, which these theorems name as instances.
- That a package's initialiser runs every initialiser Go runs before it. The translated one runs those of the
  packages in its `imports` list and no others. `initialisers_left_out` in the lock names the others, for each
  package that a theorem's premises reach, and the checker compares it with what Go says each package imports.
  No theorem says what those initialisers do, the ones named `_initialised` included.
- **That the theorems about `fmt` and `compile` hold of the released binary.** Their premises say that each
  function of every package they reach has the body this translation gives it, used or not. The checker
  requires each of those packages to be tied to the Go that builds the program, as above. Two things
  still stand between those premises and the binary. In eight library packages some functions have a Go
  model of Perennial's in place of their own body, mostly because that is assembly or part of the runtime:
  `errors`, `reflect`, `sync`, `time`, `internal/bytealg`, `internal/reflectlite`, `internal/stringslite`
  and `internal/sync`. And Perennial trusts a definition it wrote for some functions of `reflect`, `sync`,
  `sync/atomic`, `time` and `internal/synctest`, and for the reflection primitives under its models. That
  each of those does what the binary's function does is Perennial's claim and is not checked here. No
  released binary has been checked.
- That `types` initialises one variable without a name, which is `var _ EntityGetter = EntityMap{}`,
  beyond making a map: `Entity`'s memory instances are holes, because `internal/mapset` is not
  translated. `CipherProof/Proof/CedarTypes.lean` keeps them out of its proof, and the gate's axiom
  readout shows they are not used.
