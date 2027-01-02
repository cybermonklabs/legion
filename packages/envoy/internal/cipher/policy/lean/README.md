# The grant decision's Lean copy

This directory holds Cipher’s grant decision in Lean: `policy.(*Set).Evaluate` and `ProjectRule` ([`evaluate.go`](../evaluate.go)), with the policy, record and text functions they call.
`Evaluate` decides who gets which secret: at once, after a person's approval, or never.
Production runs the Go.
The tests compare the Go and Lean on the same generated sets and requesters. The proofs apply to the Lean model, not directly to the Go implementation.

## What is here

| File | What it holds |
| --- | --- |
| `Policy/Model.lean` | The decision and its helpers (see the coverage table). |
| `Policy/GoText.lean` | `unicode.IsSpace`, `strings.TrimSpace`, `strings.Fields`, `strings.CutPrefix`, and the broker’s ASCII case fold. |
| `Policy/Proofs.lean` | The theorems. `Axioms.lean` prints the axioms of each. |
| `Policy/Link.lean` | The copy's side of the comparison: one JSON line of calls in, one line of answers out (`../../../../leanwire/LeanWire.lean`). |
| `Main.lean` | `policy-model`, the same function behind a pipe. |
| `../evaluate_lean_test.go` | Test input generation and comparison. |
| `../evaluate_lean_link_test.go` | Test-only native entry point registration for `policy_serve`. |

## Running it

From `packages/envoy`:

```sh
(cd internal/cipher/policy/lean && lake build)
bash scripts/airlock-lean-axioms.sh internal/cipher/policy/lean
go test -count=1 -tags leanlink -run '^(FuzzEvaluate|TestEvaluateAgreesOnFixedSeeds|TestTheCopysSpacesAreUnicodeIsSpace)$' ./internal/cipher/policy/
go test -count=1 -run '^TestTheLeanREADMENamesEvaluatesCallTree$' ./internal/cipher/policy/
```

With cgo and the `leanlink` tag, the test binary calls `policy_serve` in its own process. Without the native link, the same tests use the executable named by `POLICY_MODEL` (`lean/.lake/build/bin/policy-model`), or skip if none is set. The inventory test needs neither Lean nor cgo; it reads Go source and requires the Go toolchain.
Run with `-count=1`: Go does not know the Lean archives, so a cached result can outlive a rebuilt copy.

- `FuzzEvaluate` generates secrets, refusals, profiles, group reads and a requester. It compares the full decision and its error for each generated name, checks `ProjectRule` and `RequesterRestriction` for the projects and names in the case, and exercises the helpers separately. It compares each case a second time with each secret's source minted as a type's or malformed, a requester role and a one-live-token flag on each secret, and a placement role and a google-session service on the requester (`withRequesterRules`). Generated strings keep all their bytes, including invalid UTF-8. Errors compare text and `errors.Is` against the four sentinels this decision can return.
- The group reader crosses as a table of logins and freshness, or `null` for no reader. The Go test reader and Lean each look up membership in that table.
- `TestEvaluateAgreesOnFixedSeeds` runs 4,000 cases for each of `26449`, `10608836` and `24301`, each case in both forms. `LEGION_MODEL_SEEDS` and `LEGION_MODEL_CASES` override the defaults.
- `TestTheCopysSpacesAreUnicodeIsSpace` compares the Unicode whitespace table. Its `ByteStrings` subtest checks splitting, trimming, login normalization, membership, decisions, and error messages with mixed valid and invalid UTF-8.
- [`testdata/fuzz/FuzzEvaluate`](../testdata/fuzz/FuzzEvaluate) contains the replay corpus. `requester-group-unread` asks for a group-listed secret with no reader and exercises `requester-group-unread`; `requester-group-fresh-outsider` asks as the same person with a fresh read listing someone else and exercises `requester-not-listed`.
- [`testdata/mutants`](../testdata/mutants) contains the planted faults. Apply one at a time at the repository root in a separate copy. `evaluate-go-*.patch` targets the comparison, `evaluate-lean-*.patch` targets the proofs, and `evaluate-readme-withholds-row-deleted.patch` targets the inventory check.

## The theorems

`Policy/Proofs.lean` proves, about `evaluate` and over every set, name and requester:

- `restricted_denied`: a restricted member is denied every secret: `evaluate` answers an error, which grants nothing, or a `Deny` for the restricted-member reason.
- `private_project_denied`: a secret of a private project goes to no credential that does not name that project (its `Projects`: the projects it names that its person may see).
- `missing_project_denied`: a secret tagged with a project Dispatch holds no project for goes to nobody.
- `service_secret_only_to_service`: a service's own secret is denied, or released at once to a requester whose service is the secret's owner; no person's approval releases it.
- `unserved_denied`: a name the set does not serve is never released.
- `evaluate_served`: for a served secret, a decision is either a denial or the owner-and-tier decision for an unrestricted requester the placement, requesters and project rules let through.

`Axioms.lean` lists all six theorems for the axiom check, which permits only `propext`, `Classical.choice`, and `Quot.sound`.

## What the copy covers

`TestTheLeanREADMENamesEvaluatesCallTree` uses the Go type checker to follow calls from `Evaluate` and `ProjectRule` inside `policy`, `record`, and `fold`. It checks that each reachable function and each production file in those packages has a row, and that named Lean definitions exist. The test also starts the walk at `notServed.Error` and `notServed.Unwrap`, which the standard library calls through interfaces.

| Go | File | Lean copy | Note |
| --- | --- | --- | --- |
| `Set.Evaluate` | evaluate.go | `evaluate`, `ownerAndTier`, `denied` | `ownerAndTier` is the switch on owner and tier, after the project-channels rule. An error is the Go's error value: its text and each sentinel `errors.Is` matches (`GoError`). A requesters refusal for an unread group carries the groups in `Decision.unreadGroups`. |
| `Set.RequesterRestriction` | evaluate.go | `requesterRestriction`, `zeroSecret` | `zeroSecret` is the zero `Secret` Go's map lookup answers for a name the set does not hold. |
| `ProjectRule` | evaluate.go | `projectRule` | |
| `Requester.ListsPrivate` | evaluate.go | `listsPrivate` | |
| `Set.Groups` | groups.go | `setGroups` | |
| `Set.Withholds` | profileset.go | `withholds` | |
| `Set.unservedError` | profileset.go | `unservedError` | |
| `notServed.Error` | profileset.go | `notServedError` | The error text. |
| `notServed.Unwrap` | profileset.go | `notServedError` | The wrapped sentinels, by identity. |
| `Set.ProfilesOf` | policy.go | `profilesOf` | |
| `Profiles.SourceOf` | profiles.go | `sourceOf` | |
| `Profiles.Of` | profiles.go | `profilesOf` | |
| `Secret.lists` | requesters.go | `lists`, `listsLoop` | Each group read unfresh is named in the tag's order. A google-session secret is matched against the requester's google-session service. |
| `Secret.requesterNames` | requesters.go | `requesterNames` | |
| `Secret.approver` | policy.go | `approver` | |
| `Secret.Type` | policy.go | `secretType` | |
| `ParseTypeSource` | policy.go | `parseTypeSource`, `cutColon` | Its error is `ErrTypeSourceMalformed`, which is none of the four sentinels, so the comparison holds its text alone. |
| `record.CanonicalLogin` | record.record.go | `canonicalLogin` | It calls `fold.Login`: `strings.TrimSpace` (`trimSpace`), then `fold.ASCII` (`foldASCII`). |
| `fold.Login` | fold.fold.go | `canonicalLogin` | |
| `fold.ASCII` | fold.fold.go | `foldASCII` | Only ASCII letters A–Z are lowered. |
| `record.GroupOf` | record.groups.go | `groupOf` | |
| `record.GroupStanding` | record.groups.go | `groupStanding` | |
| `record.GroupAdmits` | record.groups.go | `groupAdmits` | |
| `record.Groups.Membership` | record.groups.go | `Groups` | A method of an interface: the copy takes the reader's answer as one function of the group and the login. |

The model uses association lists with unique keys for Go maps. A missing key yields the same zero value as Go at that lookup. `Profiles.SourceOf` preserves both return values. `Profiles.Of` and `Secret.requesterNames` distinguish a nil slice from a non-nil empty slice. Project states and owner kinds are integers, including values with no named constant.

The comparison encodes each Go string byte as its Latin-1 code point in JSON. The model compares those bytes directly except for whitespace: `CipherBytes.utf8Segments` reads valid UTF-8 runes for whitespace tests and preserves the original bytes, treating each invalid byte as non-whitespace.

## Gaps

What the copy leaves out, and why:

- **Group reads that change during one decision.** The model takes membership and freshness as one fixed function of a group and login. It does not model directory I/O, clocks, or publication of new reads.
- **Construction of inputs.** The model starts with a non-nil set, consistent profile indexes, and caller-supplied requester and project facts. It does not model how those inputs are loaded, whether a profile inherited its source’s project tag, or how callers verify requester identity.
- **Test transport.** `Policy/Link.lean`, `../../../../leanwire/LeanWire.lean`, and the Go byte encoding are exercised by comparisons, not proved. Errors are modeled by their text and sentinel matches, not Go pointer identity.
- **Code outside the decision.** The rows below also name the excluded parts of files shared with the decision.

| File | What it holds | Why it is outside the copy |
| --- | --- | --- |
| canonical.go | Canonical JSON and policy digests. | They identify inputs and revisions; `Evaluate` does not use them. |
| configuration.go | Deployment configuration and versioned descriptors. | Configuration is resolved before the set is built. |
| containers.go | Container kind validation and tag generation. | They produce inputs to the loader. |
| githubaccess.go | GitHub access word names and permission mappings. | The model starts after profiles have been applied. |
| headidentity.go | The committed head identity and its representation. | `Evaluate` reads the resulting set, not revision metadata. |
| current.go | `Current`: the live set, its reloads from the secret store and its state-change lines. | It reads the store and the clock; the copy starts from the set it publishes. |
| load.go | The loader: a secret's tags read into a `Secret` or a refusal. | It reads the secret store; the copy starts from the `Secret` it writes. |
| metrics.go | The broker's metrics of store reads and unservable secrets. | No decision. |
| names.go | The mapping between a store's slugs and the names a session asks for. | The copy starts from names. |
| policy.go | `Secret`, `Set` and their methods, the tag parsers, `NewSet` and its digest. | Only `Set.ProfilesOf`, `Secret.approver`, `Secret.Type` and `ParseTypeSource` are in the call tree; the other parsers and the digest serve the load and live grants. |
| profiles.go | The profiles file read into `Profiles`, and each profile's digest. | Only `Profiles.SourceOf` and `Profiles.Of` are in the call tree. |
| profileset.go | Applies profiles to a set and records profile refusals. | The decision only reads this result through `Withholds`, `unservedError`, and the latter’s error methods. |
| profilesfile.go | The profiles file's JSON form and its decoder. | The load. |
| requesters.go | The requesters tag's parsers and rules, `lists` and `requesterNames`. | Only `lists` and `requesterNames` are in the call tree; the parsers and `RequesterRule` serve the load and `agent-secrets`. |
| revision.go | Commits and restores policy revisions. | The model starts from a set that has already been loaded. |
| type.go | A secret's type read from its tags. | The load. |
| groups.go | `Set.Groups`, `Set.GroupOwned` and `Set.GroupNames`. | Only `Set.Groups` is in the call tree. |
| evaluate.go | `Evaluate`, `RequesterRestriction`, `ProjectRule`, `ListsPrivate`, and `CallerReason`. | `CallerReason`, what a session is told for a reason, is no part of the decision. |
| record.record.go | The credential-request record, its canonical form and `CanonicalLogin`. | Only `CanonicalLogin` is in the call tree. |
| record.groups.go | Group approvers: `GroupOf`, `GroupStanding`, `GroupAdmits`, `CheckDecider`. | `CheckDecider` decides who may approve a record, not `Evaluate`. |
| record.chain.go | The verifier of a record's chain of events. | No part of `Evaluate`. |
| record.sign.go | The signer of a request object. | No part of `Evaluate`. |
| record.verify.go | The verifiers of a stored request object and its origin. | No part of `Evaluate`. |
| fold.fold.go | Shared ASCII comparison and normalization. | `EqualASCII` is not called by this decision. |
