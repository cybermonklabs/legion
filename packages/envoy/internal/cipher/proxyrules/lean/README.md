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
| `Allow` | `Method`, `PathPrefix`, `PathExact`, `QueryExact`, `Host` |
| `Grant` | `Secret`, `Placeholder` |
| `Request` | `ConnectHost`, `ConnectPort`, `SNI`, `HostHeader`, `Method`, `Path`, `RawPath`, `Headers`, `Query`, `Body` |

An absent `Headers` list defaults to `Authorization`, and an empty list names no headers.
An absent `Allow` list imposes no restriction, and an empty list allows nothing.
The model accepts valid UTF-8 strings and preserves the body without inspecting it.

## Go functions

| Go functions | What the model covers |
| --- | --- |
| `Validate`, `kindNameOK`, `hostsOK`, `HostShapeOK`, `checkRoutes` | Checks kind names, host lists and shapes, binding names and kind references, and the path and query fields of allow rows. |
| `Rules.Lookup`, `Rules.Kind`, `Rules.KindOf` | Finds the first matching binding or kind and uses an inline rule when present. |
| `HostBound` | Matches exact hosts and wildcard suffixes with ASCII case folding. |
| `allowOK`, `Allow.matches`, `prefixOK` | Checks a row's method and optional host, then the decoded path by prefix at a slash boundary or by exact equality. An exact path can also require an exact raw query, including the empty string. |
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
`FuzzAirlock` checks the fixed Anthropic cases, then decodes the generated exact-route seeds and the committed fuzz seeds into comparison cases.
The [committed seeds](../testdata/fuzz/FuzzAirlock/) exercise each decision refusal and both validation outcomes.
The formal model check runs the seed corpus. A run with Go's `-fuzz=FuzzAirlock` generates more inputs from the seeds.
`TestModelAgreesOnHostShapes` compares exact names, wildcard suffixes and invalid hosts, both as kind hosts and as inline-rule hosts.
The generated exact-route cases compare kind and profile rules, including denied descendants and adjacent paths, all three query cases, malformed rows and an accepted GET.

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
