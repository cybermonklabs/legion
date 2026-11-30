# The airlock's Lean copy

This directory holds an exact Lean copy of package `proxyrules` (`../airlock.go`): the airlock's rules, the decision on one request through the broker's proxy port, the rewrite of that request, and the checks the policy load and the approval page read (`CheckKind`, `Covers`, `Outside`, `AllowHosts`).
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
go test -count=1 -tags leanlink -run 'FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry|TestTheLinked|TestAirlockAgreesOnFixedSeeds' ./internal/cipher/proxyrules/
```

The `leanlink` build links the copy and compares in the test's own process; the link needs cgo, so a `leanlink` build with cgo off (Go turns it off when it builds for another platform) compiles no link and compares as the untagged build does.
Without the tag the same tests compare over a pipe with the program `AIRLOCK_MODEL` names (`lean/.lake/build/bin/airlock-model`), and skip where it names none, so `go test ./...` needs no Lean and no cgo.
Run with `-count=1`: Go does not know the Lean archives, so a cached result can outlive a rebuilt copy.

- `FuzzAirlock` generates rules, a grant, a value and a request, and compares `Validate`, `Admit`, `Decide`, `Rewrite`, the lookups, `HeaderNames`, `HostBound`, `HostShapeOK`, `AllowHosts`, `Covers`, `Outside`, `CheckKind`, `SwapForScan` and `Carries` on each.
- `FuzzKindProfiles` generates a kind with ways, variables, a `max_grant` and an `allow`, a profile's rows near the kind's, and a request toward them, and compares `CheckKind`, `Covers`, `Outside`, `AllowHosts`, `time.ParseDuration`, `%q` and the decision on rules that bind the two. Its name holds no `FuzzAirlock`, so `-fuzz FuzzAirlock` still names one target.
- `TestAirlockAgreesOnFixedSeeds` runs both generators on byte strings drawn from fixed seeds (`LEGION_MODEL_SEEDS` and `LEGION_MODEL_CASES` override them).
- The committed corpora (`../testdata/fuzz/FuzzAirlock`, `../testdata/fuzz/FuzzKindProfiles`) reach every statement of `airlock.go` and a seed for each refusal and each answer shape the tests name.
- `../testdata/mutants` holds planted faults: each `go-*.patch` must fail the comparison and each `lean-*.patch` a proof. `scripts/airlock-mutants.sh` runs them, each in its own copy.

## The theorems

`Airlock/Proofs.lean` proves, about the copy and with no hypothesis on the incoming request:

- `T1`, `T1_structure`, `T2`, `rewrite_some_iff_allow`: a rewrite swaps the value only into the headers the kind names, removes every `Cipher-Repository` header, keeps the rest of the request, and happens exactly when the decision allows, only on a host the kind binds, port 443, a matching TLS name and Host header, and a path and query the rules under an `allow` list accept.
- `no_widen`, `check_ok`: a request the decision carries is one both the kind's `allow` and the profile's own `allow` allow, so a profile never widens its kind at the proxy.
- `covers_sound`: a profile whose rows `Covers` accepts allows no request that its kind refuses; `outside_eq_none_iff`: `Outside` answers nil exactly then. This is the promise of the policy load's cover rule.
- `T4` and `validate_iff`: every kind and inline rule of a file `Validate` accepts names a host, and `validate`, the Boolean `T4` reads, is exactly `Validate`'s nil answer.

Each rests only on `propext`, `Classical.choice` and `Quot.sound` (`scripts/airlock-lean-axioms.sh`).

## What the copy covers

Every function of `airlock.go` has a row; `TestTheLeanREADMENamesEveryFunction` (`../lean_readme_test.go`) fails when a function of the package, or a file, has none, or when a row names a Lean definition that does not exist.

| Go | File | Lean copy | Note |
| --- | --- | --- | --- |
| `Kind.HeaderNames` | airlock.go | `headerNames`, `allowedHeaders` | `allowedHeaders` is the list folded as `swap` compares it. |
| `kindNameOK` | airlock.go | `kindNameOK` | |
| `Validate` | airlock.go | `validateError`, `validateKinds`, `validateNames` | Its refusal's text too. `validate` restates its nil answer and `validate_iff` proves the two equal. |
| `hostsOK` | airlock.go | `hostsOKError` | |
| `CheckKind` | airlock.go | `checkKind`, `checkWays`, `maxGrantBad`, `ways` | Its refusal's text too. |
| `shellName` | airlock.go | `shellName` | |
| `Rules.Lookup` | airlock.go | `lookup` | |
| `Rules.Kind` | airlock.go | `rulesKind` | |
| `Rules.KindOf` | airlock.go | `kindOfRef`, `kindOf` | `kindOfRef` takes the binding pointer, nil included. |
| `Rules.HostsOf` | airlock.go | `hostsOf` | A nil host list is told from an empty one. |
| `HostBound` | airlock.go | `hostBound` | |
| `HostShapeOK` | airlock.go | `hostShapeOK`, `splitDots`, `labelOK`, `hostCharOK` | |
| `allowOK` | airlock.go | `allowOK`, `rowOK` | |
| `AllowHosts` | airlock.go | `allowHosts` | |
| `prefixOK` | airlock.go | `prefixOK` | Read on characters where the Go reads bytes; the two agree on valid UTF-8. |
| `Covers` | airlock.go | `covers` | |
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

## Gaps

What the copy leaves out, and why:

- **Strings that are not valid UTF-8.** A Lean `String` holds valid UTF-8 alone, and the JSON the comparison sends carries nothing else, so the comparison skips a generated case that is not. A request's header values and decoded path can hold other bytes in production (HTTP admits bytes above 0x7F in a header value, and a percent-escape in the path decodes to any byte); for them the Go is compared with nothing. The one exception is a Basic credential's payload, which both sides decode from base64 and both refuse when it is not UTF-8.
- **`SwapForScan` with a nil kind.** The Go dereferences the pointer and panics; the copy takes a kind. Its one caller (`internal/cipher/proxy/bound.go`) passes the kind of a name `Rewrite` has just carried, which is never nil.
- **The request the rules read.** `internal/cipher/proxy` builds the `Request` from the HTTP request, the CONNECT target and the TLS name, outside this package; the copy starts from the Go's own `Request`.
- **The JSON wire.** `Airlock/Link.lean`, `../../../../leanwire/LeanWire.lean` and the test's encoding are trusted, not proved; the comparison is their only check.
- **The text of `time.ParseDuration`'s errors.** `CheckKind` reads only whether there is one, so `parseDuration` answers none; the comparison holds its durations and its refusals to the Go's.
- **Package `proxyrulestest`.** It holds the stand-ins of the services the tests reach, no rule of the airlock.

| File | What it holds | Why it is outside the copy |
| --- | --- | --- |
| proxyrulestest/*.go | The stand-ins of the services a call behind the airlock reaches: the minter endpoints, Microsoft's token endpoint, an AWS service, Certificate Authority Service, GitHub, a model endpoint and Dispatch's reads. | Test code of another package: it decides nothing the airlock decides. |
