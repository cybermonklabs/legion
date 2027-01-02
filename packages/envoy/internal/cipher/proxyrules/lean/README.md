# The airlock's Lean copy

This directory holds the Lean copy of `proxyrules` (`../airlock.go` and `../scope.go`): policy loading, request admission and rewrite, and canonical scope.
Production runs the Go.
The copy is linked into the Go test binary only, and the tests compare the Go and the Lean on generated inputs, so a change made on one side and not on the other fails a test.
Proofs about the copy state the airlock's promises.

## What is here

| File | What it holds |
| --- | --- |
| `Airlock/Model.lean` | The copy: one definition for each Go function of `airlock.go` (the table below). |
| `Airlock/GoText.lean`, `Airlock/PrintTable.lean` | Copies of `strconv.Quote` (fmt's `%q`) and `strconv.IsPrint`, which `Validate` and `CheckKind` name a refused value with. `PrintTable.lean` is generated; `../lean_print_table_test.go` holds it to `strconv.IsPrint` and writes it again. |
| `Airlock/Duration.lean` | A copy of `time.ParseDuration`, which `CheckKind`'s `max_grant` rule reads. |
| `Airlock/Proofs.lean` | The theorems. `Axioms.lean` prints the axioms of each. |
| `Airlock/Link.lean` | The copy's side of the comparison: one JSON line of calls in, one line of answers out (`../../../../leanwire/LeanWire.lean`). |
| `Main.lean` | `airlock-model`, the same function behind a pipe. |
| `link.go`, `doc.go` | The Go package that links the copy into a test binary through cgo, built only with the `leanlink` tag. |

`lake build` builds the copy, checks the proofs, builds `airlock-model`, and lays out `.lake/build/cgo` (the toolchain's C headers and a linker script naming the copy's archives and Lean's static runtime) for `link.go`.
The copy imports Lean's core library alone, so neither `libLean` nor `libleancpp` is linked.

## Running it

From `packages/envoy`:

```sh
(cd internal/cipher/proxyrules/lean && lake build)
bash scripts/airlock-lean-axioms.sh internal/cipher/proxyrules/lean
go test -count=1 -tags leanlink -run 'FuzzAirlock|FuzzKindProfiles|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry|TestTheLinked|TestAirlockAgreesOnFixedSeeds|TestAirlockPreservesRequestBytes' ./internal/cipher/proxyrules/
```

The `leanlink` build links the copy and compares in the test's own process; the link needs cgo, so a `leanlink` build with cgo off (Go turns it off when it builds for another platform) compiles no link and compares as the untagged build does.
Without the tag the same tests compare over a pipe with the program `AIRLOCK_MODEL` names (`lean/.lake/build/bin/airlock-model`), and skip where it names none, so `go test ./...` needs no Lean and no cgo.
Run with `-count=1`: Go does not know the Lean archives, so a cached result can outlive a rebuilt copy.

- `FuzzAirlock` generates rules, a grant, a value and a request, and compares `Validate`, `Admit`, `Decide`, `Rewrite`, the lookups, `HeaderNames`, `HostBound`, `HostShapeOK`, `AllowHosts`, `Covers`, `Outside`, `CheckKind`, `CanonicalScope`, `CompareExactRoutes`, `SwapForScan` and `Carries` on each. It compares each case a second time with its rows redrawn as exact rows, some with an exact query and some that `Validate` refuses, and its request pointed at one of them (`exactCase`). The seeds `exact:` opens compare fixed exact-route cases on a kind's row and on a profile's.
- `FuzzKindProfiles` generates a kind with ways, variables, a `max_grant` and an `allow`, a profile's rows near the kind's, and a request toward them, and compares `CheckKind`, `Covers`, `Outside`, `AllowHosts`, `time.ParseDuration`, `%q` and the decision on rules that bind the two. It compares each case again with operations on the rows, and a third time with those rows redrawn as exact rows (`withExactRoutes`). Its name holds no `FuzzAirlock`, so `-fuzz FuzzAirlock` still names one target.
- `TestAirlockAgreesOnFixedSeeds` runs both generators, each variant included, on byte strings drawn from fixed seeds (`LEGION_MODEL_SEEDS` and `LEGION_MODEL_CASES` override them): five comparisons a byte string. It counts the completed comparisons of each seed and generator and fails when one of the five falls short.
- `TestAirlockPreservesRequestBytes` checks that invalid UTF-8 does not change in the path, request target, headers, query, body or method during rewrite. It also distinguishes one invalid byte from a literal Unicode replacement character.
- `tests/models/manifest.json` registers the seed corpora, the proof and comparison checks, and the patches each must reject.

## The theorems

`Airlock/Proofs.lean` proves, about the copy and with no hypothesis on the incoming request:

- `T1`, `T1_structure`, `T2`, `rewrite_some_iff_allow`: a rewrite swaps the value only into the headers the kind names, removes every `Cipher-Repository` header, keeps the rest of the request, and happens exactly when the decision allows, only on a host the kind binds, port 443, a matching TLS name and Host header, and a path and query the rules under an `allow` list accept.
- `no_widen`, `check_ok`: a request the decision carries is one both the kind's `allow` and the profile's own `allow` allow, so a profile never widens its kind at the proxy.
- `covers_sound`: when `Covers` accepts every row of a present profile list, that list allows no method, host, path and query combination that the kind's list refuses, for prefix rows and exact rows alike. `outside_eq_none_iff` says `Outside` returns nil exactly when all rows pass `Covers`. The proxy's separate operation check owns the request body.
- `covers_body_sound`: coverage still holds when each row must also accept the request's body operation. A row with no operation imposes no body check; a row that names one requires that operation.
- `selected_operation_preserves_kind`: when the kind selects an operation, a profile cannot change or remove it.
- `T4` and `validate_iff`: every kind and inline rule of a file `Validate` accepts names a host, and `validate`, the Boolean `T4` reads, is exactly `Validate`'s nil answer, the route checks of every `allow` row included.

Each rests only on `propext`, `Classical.choice` and `Quot.sound` (`scripts/airlock-lean-axioms.sh`).

## What the copy covers

Each function in the package has a row. `TestTheLeanREADMENamesEveryFunction` fails when a function has no row or a row names a Lean definition that does not exist.

| Go | File | Lean copy | Note |
| --- | --- | --- | --- |
| `Kind.HeaderNames` | airlock.go | `headerNames`, `allowedHeaders` | `allowedHeaders` is the list folded as `swap` compares it. |
| `kindNameOK` | airlock.go | `kindNameOK` | |
| `Validate` | airlock.go | `validateError`, `validateKinds`, `validateNames` | Its refusal's text too. `validate` restates its nil answer and `validate_iff` proves the two equal. |
| `hostsOK` | airlock.go | `hostsOKError` | |
| `checkRoutes` | airlock.go | `checkRoutes`, `routesValid` | |
| `Allow.path` | airlock.go | `allowPath` | |
| `Allow.routeError` | airlock.go | `routeError`, `routeValid` | |
| `CheckKind` | airlock.go | `checkKind`, `checkWays`, `checkKindRow`, `maxGrantBad`, `ways` | Its refusal's text too. |
| `CheckRow` | airlock.go | `checkRow`, `legionFullSuiteStatusPrefix` | It refuses a row whose route fields name no route before it reads the operation. |
| `ShellName` | airlock.go | `shellName` | |
| `NewExactQuery` | airlock.go | gap | The copy holds Go's `ExactQuery` as `Allow.queryExact`, an `Option String`: `some q` is `NewExactQuery(q)` and `none` is the zero value. |
| `ExactQuery.Value` | airlock.go | gap | Reading `Allow.queryExact` is the copy's `Value`: the option holds the raw query and whether it is set. |
| `ExactQuery.MarshalJSON` | airlock.go | `allowJ` | A set query is written as its string and an unset one is left out, as Go's `omitzero` leaves it out. |
| `ExactQuery.UnmarshalJSON` | airlock.go | `readAllow` | A string is a set query, the empty string included; see the gaps for `null`. |
| `Kind.CanonicalScope` | scope.go | `canonicalScope`, `compareRow`, `compactRows` | Two prefix rows that differ only in their operation compare equal, as in the Go; see the gaps for the sort. |
| `CompareExactRoutes` | scope.go | `compareExactRoutes`, `compareQuery` | |
| `canonicalScopeWords` | scope.go | `canonicalWords` | |
| `Rules.Lookup` | airlock.go | `lookup` | |
| `Rules.Kind` | airlock.go | `rulesKind` | |
| `Rules.KindOf` | airlock.go | `kindOfRef`, `kindOf` | `kindOfRef` takes the binding pointer, nil included. |
| `Rules.HostsOf` | airlock.go | `hostsOf` | A nil host list is told from an empty one. |
| `HostBound` | airlock.go | `hostBound` | |
| `HostShapeOK` | airlock.go | `hostShapeOK`, `splitDots`, `labelOK`, `hostCharOK` | |
| `allowOK` | airlock.go | `allowOK` | |
| `Allow.matches` | airlock.go | `rowOK` | A prefix row holds a path at a `/` boundary; an exact row holds its exact path and, when it sets one, its exact raw query. |
| `AllowHosts` | airlock.go | `allowHosts` | |
| `Operation` | airlock.go | `operationFor`, `listOperation` | The operation the proxy applies; the model does not parse the request body. |
| `PathUnder` | airlock.go | `pathUnder` | |
| `prefixOK` | airlock.go | `prefixOK` | Tests byte prefixes and slash boundaries. |
| `Covers` | airlock.go | `covers` | |
| `Allow.coversRoute` | airlock.go | `coversRoute` | |
| `Outside` | airlock.go | `outside` | |
| `hasMethodOverride` | airlock.go | `hasMethodOverride`, `methodOverrideHeaders` | |
| `hasMethodOverrideParameter` | airlock.go | `hasMethodOverrideParameter`, `queryUnescape`, `hexVal`, `parameterName` | |
| `hasDotSegment` | airlock.go | `hasDotSegment` | |
| `hasEmptySegment` | airlock.go | `hasEmptySegment` | |
| `hasEncodedSlash` | airlock.go | `hasEncodedSlash` | |
| `hasBackslash` | airlock.go | `hasBackslash` | |
| `hasDotSegmentParameter` | airlock.go | `hasDotSegmentParameter` | |
| `hasDoubleEncoding` | airlock.go | `hasDoubleEncoding` | |
| `Admit` | airlock.go | `admit`, `listed` | It answers the binding beside the kind; the binding is the one `lookup` answers. |
| `check` | airlock.go | `check` | |
| `Decide` | airlock.go | `decideReq` | |
| `Rewrite` | airlock.go | `rewriteReq` | |
| `SwapForScan` | airlock.go | `swapForScan` | It takes a kind; see the gaps for the Go's nil pointer. |
| `swap` | airlock.go | `swap`, `keepHeader`, `swapHeader` | |
| `mentions` | airlock.go | `mentions` | |
| `Carries` | airlock.go | `carries` | |
| `substitute` | airlock.go | `substitute`, `replaceAll` | `replaceAll` is `strings.ReplaceAll`, an empty placeholder included. |
| `basicPayload` | airlock.go | `basicPayload`, `b64Decode`, `trimOWS` | |

The standard library functions these call are copied too, each where it is read: `fold.ASCII` (`lowerAscii`), `strings.Contains` (`contains`), `strings.ReplaceAll` (`replaceAll`), `strings.Split` (`String.splitOn`, which answers alike on every input), `base64.StdEncoding` (`b64Decode`, `b64Encode`), `url.QueryUnescape` (`queryUnescape`), `time.ParseDuration` (`parseDuration`), `strconv.Quote` (`goQuote`) and `strconv.IsPrint` (`goIsPrint`).

JSON carries a Go string as one code point U+0000–U+00FF per byte, including bytes that are invalid UTF-8. Lean operations on these strings see the original bytes. Where Go decodes runes (`%q` and empty-pattern substitution), `CipherBytes.utf8Segments` splits the original bytes into each valid UTF-8 sequence or individual malformed byte.

## Gaps

What the copy leaves out, and why:

- **Nil pointers.** The comparison covers the decisions that return before reading an absent request. It compares return values, not Go's nil dereference panics.
- **The request the rules read.** `internal/cipher/proxy` builds the `Request` from the HTTP request, the CONNECT target and the TLS name, outside this package; the copy starts from the Go's own `Request`.
- **The JSON wire.** `Airlock/Link.lean`, `../../../../leanwire/LeanWire.lean` and the test's encoding are trusted, not proved; the comparison is their only check.
- **A `null` exact query.** Go's `ExactQuery.UnmarshalJSON` refuses `"queryExact": null`; `readAllow` reads it as an unset query. Go never writes `null` for the field, which is `omitzero`, so no comparison input holds it.
- **The sort of more than 12 rows.** `Kind.CanonicalScope` sorts with `slices.SortFunc`, which sorts 12 rows or fewer by insertion, a stable sort, and more rows by pattern-defeating quicksort, which is not stable. Its comparison calls two prefix rows that differ only in their operation equal, so on a list of more than 12 rows the Go can order such rows differently from `canonicalScope`'s stable `mergeSort`. The generators draw at most 3 rows a list.
- **Body checker contract.** `selected_operation_preserves_kind` assumes `bodyCheckerContract`: when the proxy's body checker accepts a selected operation, that operation is empty or the request satisfies the selected operation's body rule. The model checks which operation is selected, not the proxy's parsing or classification of a body.
- **The text of `time.ParseDuration`'s errors.** `CheckKind` reads only whether there is one, so `parseDuration` answers none; the comparison holds its durations and its refusals to the Go's.
- **Package `proxyrulestest`.** It holds the stand-ins of the services the tests reach, no rule of the airlock.

| File | What it holds | Why it is outside the copy |
| --- | --- | --- |
| proxyrulestest/*.go | The stand-ins of the services a call behind the airlock reaches: the minter endpoints, Microsoft's token endpoint, an AWS service, Certificate Authority Service, GitHub, a model endpoint and Dispatch's reads. | Test code of another package: it decides nothing the airlock decides. |
