# Airlock model

[The Lean model](Airlock/Model.lean) describes how [the Go airlock](../airlock.go) validates rules, decides whether a request may carry a secret, and substitutes its real value for a grant's placeholder.
It takes rules, a grant, the real value, and a request as input.
It returns a validation Boolean, an allow Boolean, the first request refusal reason if any, and the rewritten request or no request.

## Records

| Go record | Fields the model reads or preserves |
| --- | --- |
| `Rules` | `Kinds`, `Names` |
| `Kind` | `Name`, `Hosts`, `Headers`, `Allow` |
| `Binding` | `Name`, `Kind`, `Allow`, `Inline` |
| `Allow` | `Method`, `PathPrefix`, `Host` |
| `Grant` | `Secret`, `Placeholder` |
| `Request` | `ConnectHost`, `ConnectPort`, `SNI`, `HostHeader`, `Method`, `Path`, `RawPath`, `Headers`, `Query`, `Body` |

An absent `Headers` list defaults to `Authorization`, and an empty list names no headers.
An absent `Allow` list imposes no restriction, and an empty list allows nothing.
The model accepts valid UTF-8 strings and preserves the body without inspecting it.

## Go functions

| Go functions | What the model covers |
| --- | --- |
| `Validate`, `kindNameOK`, `hostsOK`, `HostShapeOK` | Accepts or rejects rules based on kind names, host lists and shapes, and the uniqueness and kind references of bindings. |
| `Rules.Lookup`, `Rules.Kind`, `Rules.KindOf` | Finds the first matching binding or kind and uses an inline rule when present. |
| `HostBound` | Matches exact hosts and wildcard suffixes with ASCII case folding. |
| `allowOK`, `prefixOK` | Checks a row's method, optional host, and path prefix at a slash boundary. |
| `hasDotSegment`, `hasEmptySegment`, `hasEncodedSlash`, `hasBackslash`, `hasDotSegmentParameter`, `hasDoubleEncoding` | Checks the decoded and original paths for the forms the decision refuses. |
| `hasMethodOverride`, `hasMethodOverrideParameter` | Recognizes method override headers and query parameter names. |
| `Admit`, `check`, `Decide` | Applies the admission rules in order, then checks whether any header already carries the value before returning a decision. |
| `Kind.HeaderNames`, `Rewrite`, `swap` | Removes `Cipher-Repository` and substitutes values only in the headers the kind names, without changing other request fields. |
| `Carries`, `mentions`, `substitute`, `basicPayload` | Checks for values and replaces placeholders in plain header text or in decoded Basic credentials. |

## Theorems

[Proofs.lean](Airlock/Proofs.lean) proves the following statements, and [Axioms.lean](Axioms.lean) lists their axioms for the checker.

- `T1`: A successful rewrite leaves the query and body unchanged, and only headers named by the kind can carry the real value.
- `T1_structure`: A successful rewrite preserves the method, query, body, and header order and names after removing `Cipher-Repository`, and leaves unlisted headers unchanged.
- `T2`: A successful rewrite preserves the destination, paths and query, uses a bound host on port 443 with matching TLS and Host names, and satisfies the path and method override checks.
- `T4`: Valid rules give every kind and inline rule at least one host, and every binding resolves to a kind with a host.
- `no_widen`: An accepted request must satisfy both the kind's allow list and the binding's allow list.
- `rewrite_some_iff_allow`: The rewrite returns a request exactly when the decision allows it.
- `check_ok`: A successful check establishes the binding, kind, and conditions checked before allowing the request.
- `ite_ok_iff`: A condition that causes a refusal must be false for its conditional to return success.
- `swapHeader_fst`: Substitution does not change a header's name.
- `swapHeader_of_not_allowed`: Substitution does not change a header whose name the kind does not list.
- `filter_keepHeader`: The rewrite's header filter equals the filter that removes `Cipher-Repository` in any case spelling.

## Go comparison

[The Go test](../airlock_fuzz_test.go) sends each case as a JSON line to a persistent `airlock-model` process, one process per Go fuzz worker during fuzzing.
It compares the decoded answer with `Validate`'s success Boolean, `Decide`'s allow and reason, and the complete request returned by `Rewrite`.
`FuzzAirlock` first checks the fixed Anthropic cases and then decodes each seed's bytes into a comparison case.
The [committed seeds](../testdata/fuzz/FuzzAirlock/) exercise each decision refusal, both validation outcomes, and the differences introduced by the comparison's [planted faults](../testdata/mutants/).
The patches change Go or Lean to check that the comparison or the designated theorem fails, including changes to host and port checks, path and method rules, allow lists, and header rewriting.
The comparison's target runs the seed corpus, and the fuzz target lets Go generate new inputs for 120 seconds from the committed seeds.
`TestModelAgreesOnHostShapes` compares exact names, wildcard suffixes and invalid hosts, both as kind hosts and as inline-rule hosts.
`TestTheModelRefusesAHostlessEntry` checks that both sides reject hostless kinds and inline rules during validation and refuse requests that use them.

## Checks

| | |
| --- | --- |
| Kind | Lean |
| Protocol | When the Cipher broker's proxy forwards a secret, and how it rewrites the request. |
| Owner issue | INFRA-6551 |
| Code it models | [`airlock.go`](../airlock.go) and [`packages/envoy/internal/fold`](../../../fold/) |
| Checks | the targets of [`../BUILD.bazel`](../BUILD.bazel) below, each in `//packages/envoy/internal/cipher/proxyrules` |
| Deep part | `//packages/envoy/internal/cipher/proxyrules:proxyrules_fuzz_deep_test` |

Each theorem above is a hold property, which `lake build` proves and [`airlock-lean-axioms.sh`](../../../../scripts/airlock-lean-axioms.sh) holds to Lean's three axioms (`propext`, `Classical.choice` and `Quot.sound`), refusing a `sorryAx`.
`goAgrees`, a hold property too, is the Go comparison: `FuzzAirlock`, `TestModelAgreesOnHostShapes` and `TestTheModelRefusesAHostlessEntry`, with `AIRLOCK_MODEL` naming the built `airlock-model`.
The targets build that program once, with the Lean toolchain Bazel fetches (`:airlock_model`), and the comparison's targets name it.

The 30 [mutants](../testdata/mutants/) are each applied alone to a copy of the tree, never to the checkout.
Each patch's first line, `# caught-by:`, names what must catch it, and this lists them:
`grep -H '^# caught-by:' packages/envoy/internal/cipher/proxyrules/testdata/mutants/*.patch`.
The 23 `go-*` mutants must fail the comparison: a test of it fails, not the build.
The 7 `lean-*` mutants must fail `lake build` at the theorem they name, each error of the build inside a theorem of `Airlock/Proofs.lean` and the named one among them, so a mutant that does not build, or one another proof catches, is not caught:

| Mutant | Theorem |
| --- | --- |
| `lean-all-headers` | `Airlock.swapHeader_of_not_allowed` |
| `lean-carries-value` | `Airlock.check_ok` |
| `lean-cipher-repository-forwarded` | `Airlock.T1_structure` |
| `lean-method-carries-value` | `Airlock.T1_structure` |
| `lean-method-override-parameter` | `Airlock.check_ok` |
| `lean-no-widen` | `Airlock.no_widen` |
| `lean-repeat-header-of-name` | `Airlock.T1_structure` |

[`airlock-mutants.sh`](../../../../scripts/airlock-mutants.sh) holds both rules, and its header gives them: it is also the developer's tool over every mutant directory of the broker, and a patch of this directory with no `# caught-by:` line of its kind fails it.

| Depth | Fuzz time of `FuzzAirlock` |
| --- | --- |
| fast (`proxyrules_fuzz_test`) | 120 s, from the committed seeds |
| deep (`proxyrules_fuzz_deep_test`) | 1800 s, from the committed seeds |

Run every check with `bazel test //packages/envoy/internal/cipher/proxyrules:all` from the repository root; the deep part runs there too.
By hand, install elan as [`tests/models/README.md`](../../../../../../tests/models/README.md#run-a-model) says, and from the repository root name the program the build writes:

```bash
export AIRLOCK_MODEL=$PWD/packages/envoy/internal/cipher/proxyrules/lean/.lake/build/bin/airlock-model
```

Each block below is the command of the target named above it, run from the repository root, as a script (`bash -e`) where it has more than one line.
`airlock_model_builds_and_proves_its_theorems` runs `lake build` from the model's directory, which its block's `cd` gives.
The comparison's two targets are parts of the package's `go_test`, whose test binary Bazel builds and runs with the same `-test.` flags; their blocks are the `go test` command that runs the same tests.

`airlock_model_builds_and_proves_its_theorems`:

```bash
(cd packages/envoy/internal/cipher/proxyrules/lean && lake build)
```

`airlock_theorems_rest_on_leans_three_axioms`, after the build:

```bash
(cd packages/envoy/internal/cipher/proxyrules/lean && lake build)
packages/envoy/scripts/airlock-lean-axioms.sh packages/envoy/internal/cipher/proxyrules/lean
```

`proxyrules_airlock_test`, the comparison:

```bash
go -C packages/envoy test -count=1 -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' -v ./internal/cipher/proxyrules
```

`proxyrules_fuzz_test`, the fuzz run:

```bash
go -C packages/envoy test -run '^FuzzAirlock$' -fuzz '^FuzzAirlock$' -fuzztime 120s ./internal/cipher/proxyrules
```

`airlock_comparison_catches_each_go_mutant`, the Go mutants, against the model the target builds once (`:airlock_model`) or, by hand, the one `lake build` wrote:

```bash
export AIRLOCK_MODEL=$PWD/packages/envoy/internal/cipher/proxyrules/airlock-model
packages/envoy/scripts/airlock-mutants.sh $(cd packages/envoy/internal/cipher/proxyrules/testdata/mutants && ls go-*.patch)
```

By hand, leave out the `export` line and keep the `AIRLOCK_MODEL` exported above.

`airlock_proofs_catch_each_lean_mutant`, the Lean mutants, after one build that each mutant's copy starts from:

```bash
(cd packages/envoy/internal/cipher/proxyrules/lean && lake build)
packages/envoy/scripts/airlock-mutants.sh $(cd packages/envoy/internal/cipher/proxyrules/testdata/mutants && ls lean-*.patch)
```

## Deep part

The model's deep part, `proxyrules_fuzz_deep_test`, is the fuzz run of `FuzzAirlock` for 1800 seconds from the committed seeds.
The daily schedule of `ci.yaml` runs it, and so does `gh workflow run ci.yaml --ref <branch> -f job=test-arm64`; no merge waits for it.
A failing input fails the run, and the test's log, which the leg's `bazel-bep-test-arm64-<leg>` artifact holds, gives the case, the Go answer and the model's.

```bash
go -C packages/envoy test -run '^FuzzAirlock$' -fuzz '^FuzzAirlock$' -fuzztime 1800s ./internal/cipher/proxyrules
```

## Gaps

- `Validate` and `hostsOK` model validity, not Go's diagnostic text, indexes, or which validation error it returns first.
- `CheckKind` and `shellName` are not modeled, including checks of credential ways, host fields on kind allow rows, grant durations, and shell variable names.
- `Kind.Variables`, `Kind.Ways`, `Kind.PlaceholderPrefix` and `Kind.MaxGrant` are not read, and `Binding.Way` has no effect on the model's decision.
- `Rules.HostsOf` has no separate model for returning the hosts of a named binding.
- `AllowHosts` has no model for projecting and deduplicating the hosts of an allow list.
- `Covers` and `Outside` have no model for comparing policy rows at load time or comparing an old policy with a new one.
- The model includes the rules of `Admit` inside `check`, but it does not exercise the proxy's separate call to `Admit` before minting.
- The model covers `swap` through `Rewrite`, not `SwapForScan` or the proxy's subsequent placeholder scan.
- The model does not recognize method overrides in form bodies or array-valued `_method` keys, which the Go query check also does not recognize.
- The model does not cover HTTP parsing, connection setup, normalization by the proxy, credential minting or signing, or the removal of forwarding headers after the rewrite.
- The JSON comparison does not cover invalid UTF-8 in input strings, but both implementations reject a Basic payload that decodes to invalid UTF-8.
