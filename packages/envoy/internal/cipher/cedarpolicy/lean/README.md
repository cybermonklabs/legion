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

## Rebuilding

Builds run on a build Job, not on a developer box; `skill://running-heavy-jobs` says why and how.
In the project directory of such a Job:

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
