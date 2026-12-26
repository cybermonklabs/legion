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
than two with an unchecked link between them. Under 4.37.0 one upstream proof script fails, and
`upstream.patch` repairs that script and nothing else; `upstream-base.sha256` records the bytes it
was written against and `apply-upstream-patch.sh` refuses to apply to anything else.

`axiom-equality-control.sh` compares the pinned revision unpatched on 4.36.0 with the patched one on
4.37.0: the whole statement and the transitive axioms of each upstream theorem that
`CipherProof/Proof/Slice.lean` applies, the two they rest on, and the patched lemma. They differ in
one line. `Cedar.Thm.asEntityUID_of_uid` rests on `propext` unpatched and on `propext` and
`Classical.choice` patched. The script fails on any difference that `axiom-equality-expected.txt`
does not record, and answers unknown, not pass, when a side does not build or a readout is cut short.
It compares theorems. That no Cedar definition changes rests on the patch, which edits one proof.

`translation-mutation-control.sh` asks whether a one-token change to this package's Go reaches the
translation at all: a proof over a translation that cannot see the change would be worth nothing.
It runs on a build Job, with the module's source as its input. Measured on 2026-12-26, with Goose
at the pinned Perennial revision:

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

## Rebuilding

Builds run on a build Job, not on a developer box. In the project directory of such a Job:

```sh
lake update
bash apply-upstream-patch.sh .lake/packages/Cedar/cedar-lean
lake build CipherProof.Statements.Slice CipherProof.Proof.Slice CipherProof.Check
```

`CipherProof.Check` prints the transitive axioms of each theorem. Only `propext`,
`Classical.choice` and `Quot.sound` are permitted; `sorryAx` in that readout is a failure.

## What this does not prove

- That cedar-go's evaluator implements `Cedar.Spec.evaluate`, or that its `Authorize` implements
  `Cedar.Spec.isAuthorized`. cedar-go's own evidence is a corpus recorded from Rust Cedar, and
  cedar-spec's differential testing compares Rust with Lean, not Go.
- That cedar-go's parser builds, from a policy's text, the AST that the Go-to-Cedar relation maps.
- Anything about the compiled binary. That bridge names the Go toolchain, the module versions, the
  embedded schema and request table, and the image digest, and is checked separately.
