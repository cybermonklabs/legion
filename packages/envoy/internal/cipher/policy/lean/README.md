# The grant decision's Lean copy

This directory holds an exact Lean copy of Cipher's grant decision: `policy.(*Set).Evaluate` (`../evaluate.go`), `ProjectRule`, and every function they call in packages `policy` and `record`.
`Evaluate` decides who gets which secret: at once, after a person's approval, or never.
Production runs the Go.
The copy is linked into the Go test binary only, and the tests compare the Go and the Lean on generated sets and requesters, so a change made on one side and not on the other fails a test.
Proofs about the copy state the decision's promises.

## What is here

| File | What it holds |
| --- | --- |
| `Policy/Model.lean` | The copy: one definition for each Go function of the call tree (the table below). |
| `Policy/GoText.lean` | Copies of the standard library string functions the tree reads: `unicode.IsSpace`, `strings.TrimSpace`, `strings.Fields`, `strings.CutPrefix`, and `fold.ASCII`. |
| `Policy/Proofs.lean` | The theorems. `Axioms.lean` prints the axioms of each. |
| `Policy/Link.lean` | The copy's side of the comparison: one JSON line of calls in, one line of answers out (`../../../../leanwire/LeanWire.lean`). |
| `Main.lean` | `policy-model`, the same function behind a pipe. |
| `link.go`, `doc.go` | The Go package that links the copy into a test binary through cgo, built only with the `leanlink` tag. |

`lake build` builds the copy, checks the proofs, builds `policy-model`, and lays out `.lake/build/cgo` (the toolchain's C headers and a linker script naming the copy's archives and Lean's static runtime) for `link.go`.
The copy imports Lean's core library alone, so neither `libLean` nor `libleancpp` is linked.

## Running it

From `packages/envoy`:

```sh
(cd internal/cipher/policy/lean && lake build)
bash scripts/airlock-lean-axioms.sh internal/cipher/policy/lean
go test -count=1 -tags leanlink -run 'FuzzEvaluate|TestEvaluateAgreesOnFixedSeeds|TestTheCopysSpacesAreUnicodeIsSpace' ./internal/cipher/policy/
```

The `leanlink` build links the copy and compares in the test's own process; the link needs cgo, so a `leanlink` build with cgo off (Go turns it off when it builds for another platform) compiles no link and compares as the untagged build does.
Without the tag the same tests compare over a pipe with the program `POLICY_MODEL` names (`lean/.lake/build/bin/policy-model`), and skip where it names none, so `go test ./...` needs no Lean and no cgo.
Run with `-count=1`: Go does not know the Lean archives, so a cached result can outlive a rebuilt copy.

- `FuzzEvaluate` (`../evaluate_lean_test.go`) generates a set (secrets of every owner kind, tier, requesters list, project and project-channels tag; refusals and profiles of the profiles file; a group reader or none) and a requester (an operator in canonical and non-canonical spellings, a service, withheld names, the restricted flag, projects, and a state for each project, an unknown one included). On each it compares `Evaluate` for every name, `ProjectRule` for every project, and each helper of the tree on its own.
- The group reader crosses as a table, each group's last read fresh or not and the logins it listed: the test's reader answers `Membership` from it, and the copy builds the same function from it.
- `TestEvaluateAgreesOnFixedSeeds` runs the generator on byte strings drawn from fixed seeds (`LEGION_MODEL_SEEDS` and `LEGION_MODEL_CASES` override them).
- `TestTheCopysSpacesAreUnicodeIsSpace` holds the copy's `unicode.IsSpace` to the Go's over every code point.
- The committed corpus (`../testdata/fuzz/FuzzEvaluate`) reaches every statement of the call tree and a seed for each outcome and reason `Evaluate` answers.
- `../testdata/mutants/evaluate-*.patch` are planted faults: each `evaluate-go-*` must fail the comparison and each `evaluate-lean-*` a proof. The model pipeline runs them from its manifest (`tests/models`); by hand, apply one to a copy of the tree with `patch -p1` and run the command above (a Go fault) or `lake build` (a Lean fault).

## The theorems

`Policy/Proofs.lean` proves, about `evaluate` and over every set, name and requester:

- `restricted_denied`: a restricted member is denied every secret: `evaluate` answers an error, which grants nothing, or a `Deny` for the restricted-member reason.
- `private_project_denied`: a secret of a private project goes to no credential that does not name that project (its `Projects`: the projects it names that its person may see).
- `missing_project_denied`: a secret tagged with a project Dispatch holds no project for goes to nobody.
- `service_secret_only_to_service`: a service's own secret is denied, or released at once to a requester whose service is the secret's owner; no person's approval releases it.
- `unserved_denied`: a name the set does not serve is never released.
- `evaluate_served` is the lemma they are read through: everything `evaluate` answers for a served secret before owner and tier is a `Deny`.

Each rests only on `propext`, `Classical.choice` and `Quot.sound` (`scripts/airlock-lean-axioms.sh`).
No input against any of them was found, in the Go or in the copy.

## What the copy covers

Every function of `Evaluate`'s and `ProjectRule`'s call tree in `policy` and `record` has a row; `TestTheLeanREADMENamesEvaluatesCallTree` (`../evaluate_lean_readme_test.go`) computes the tree with the type checker and fails when a function of it, or a file of either package, has none, or when a row names a Lean definition that does not exist.

| Go | File | Lean copy | Note |
| --- | --- | --- | --- |
| `Set.Evaluate` | evaluate.go | `evaluate`, `ownerAndTier`, `denied` | `ownerAndTier` is the switch on owner and tier, after the project-channels rule. An error is the Go's error value: its text and each sentinel `errors.Is` matches (`GoError`). |
| `ProjectRule` | evaluate.go | `projectRule` | |
| `Requester.ListsPrivate` | evaluate.go | `listsPrivate` | |
| `Set.Groups` | groups.go | `setGroups` | |
| `Set.Withholds` | profileset.go | `withholds` | |
| `Set.unservedError` | profileset.go | `unservedError` | With the text and the sentinels of `notServed` (`Error`, `Unwrap`), which `errors.Is` reads. |
| `Set.ProfilesOf` | policy.go | `profilesOf` | |
| `Profiles.SourceOf` | profiles.go | `sourceOf` | |
| `Profiles.Of` | profiles.go | `profilesOf` | |
| `Secret.lists` | requesters.go | `lists`, `listsLoop` | |
| `Secret.requesterNames` | requesters.go | `requesterNames` | |
| `Secret.approver` | policy.go | `approver` | |
| `record.CanonicalLogin` | record.record.go | `canonicalLogin` | It calls `fold.Login`: `strings.TrimSpace` (`trimSpace`), then `fold.ASCII` (`foldASCII`). |
| `record.GroupOf` | record.groups.go | `groupOf` | |
| `record.GroupStanding` | record.groups.go | `groupStanding` | |
| `record.GroupAdmits` | record.groups.go | `groupAdmits` | |
| `record.Groups.Membership` | record.groups.go | `Groups` | A method of an interface: the copy takes the reader's answer as one function of the group and the login. |

The copy holds the set's maps as association lists, each key once, and answers a key a map does not hold with the Go's zero value; a `ProjectState` and the unexported `ownerKind` are integers, so a value of no named constant is compared as the Go compares it.

## Gaps

What the copy leaves out, and why:

- **Strings that are not valid UTF-8.** A Lean `String` holds valid UTF-8 alone, and the JSON the comparison sends carries nothing else, so the comparison skips a generated case that is not. On such a string the Go is compared with nothing.
- **A group reader that answers two calls differently.** The copy reads the reader as one function. The broker's reader can take a new read between two of `Evaluate`'s calls of `Membership`; the copy says nothing of `Evaluate` across such a read.
- **What the set holds.** The copy decides on the set it is given. That a profile's `Secret` carries its source's project tag, and that a secret's owner kind matches its owner tag, are the load's to keep (`load.go`, `profileset.go`), outside the copy.
- **The JSON wire.** `Policy/Link.lean`, `../../../../leanwire/LeanWire.lean` and the test's encoding are trusted, not proved; the comparison is their only check.
- **Every other part of the two packages.** Each file below holds no function of the call tree, or holds such functions beside others that are outside it.

| File | What it holds | Why it is outside the copy |
| --- | --- | --- |
| current.go | `Current`: the live set, its reloads from the secret store and its state-change lines. | It reads the store and the clock; the copy starts from the set it publishes. |
| load.go | The loader: a secret's tags read into a `Secret` or a refusal. | It reads the secret store; the copy starts from the `Secret` it writes. |
| metrics.go | The broker's metrics of store reads and unservable secrets. | No decision. |
| names.go | The mapping between a store's slugs and the names a session asks for. | The copy starts from names. |
| policy.go | `Secret`, `Set` and their methods, the tag parsers, `NewSet` and its digest. | Only `Set.ProfilesOf` and `Secret.approver` are in the call tree; the parsers and the digest serve the load and live grants. |
| profiles.go | The profiles file read into `Profiles`, and each profile's digest. | Only `Profiles.SourceOf` and `Profiles.Of` are in the call tree. |
| profileset.go | The profiles file applied to a set, each profile's refusals, `Withholds` and `unservedError`. | Only `Withholds` and `unservedError` are in the call tree; the rest is the load. |
| profilesfile.go | The profiles file's JSON form and its decoder. | The load. |
| requesters.go | The requesters tag's parsers and rules, `lists` and `requesterNames`. | Only `lists` and `requesterNames` are in the call tree; the parsers and `RequesterRule` serve the load and `agent-secrets`. |
| type.go | A secret's type read from its tags. | The load. |
| groups.go | `Set.Groups`, `Set.GroupOwned` and `Set.GroupNames`. | Only `Set.Groups` is in the call tree. |
| evaluate.go | `Evaluate`, `ProjectRule`, `ListsPrivate`, and `CallerReason`. | `CallerReason`, what a session is told for a reason, is no part of the decision. |
| record.record.go | The credential-request record, its canonical form and `CanonicalLogin`. | Only `CanonicalLogin` is in the call tree. |
| record.groups.go | Group approvers: `GroupOf`, `GroupStanding`, `GroupAdmits`, `CheckDecider`. | `CheckDecider` decides who may approve a record, not `Evaluate`. |
| record.chain.go | The verifier of a record's chain of events. | No part of `Evaluate`. |
| record.sign.go | The signer of a request object. | No part of `Evaluate`. |
| record.verify.go | The verifiers of a stored request object and its origin. | No part of `Evaluate`. |
