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
The comparison step runs the seed corpus, and the fuzz step lets Go generate new inputs for 120 seconds from the committed seeds and the corpus the deep part keeps, which the job restores before its builds and never saves.
[The CI notes](../../../../../../.github/ci-notes/ci.md#the-lean-model-of-the-airlock-and-why-its-fuzz-run-is-two-minutes) explain why the fast check uses two minutes.
`TestModelAgreesOnHostShapes` compares exact names, wildcard suffixes and invalid hosts, both as kind hosts and as inline-rule hosts.
`TestTheModelRefusesAHostlessEntry` checks that both sides reject hostless kinds and inline rules during validation and refuse requests that use them.

## Checks

| | |
| --- | --- |
| Kind | Lean |
| Protocol | When the Cipher broker's proxy forwards a secret, and how it rewrites the request. |
| Owner issue | INFRA-6551 |
| Code it models | [`airlock.go`](../airlock.go) and [`packages/envoy/internal/fold`](../../../fold/) |
| CI job | `model-airlock` of [`ci.yaml`](../../../../../../.github/workflows/ci.yaml), whose steps are the job `model-airlock` of [`ci-job-models.yaml`](../../../../../../.github/workflows/ci-job-models.yaml); its check run is `model-airlock / model-airlock` |
| Deep part | the leg `airlock-fuzz` of `formal-models-deep` of [`ci.yaml`](../../../../../../.github/workflows/ci.yaml), whose steps are the job `formal-models-deep` of [`ci-job-models.yaml`](../../../../../../.github/workflows/ci-job-models.yaml); its check run is `formal-models-deep / formal-models-deep (airlock-fuzz)` |

Each theorem above is a hold property, which `lake build` proves and [`airlock-lean-axioms.sh`](../../../../scripts/airlock-lean-axioms.sh) holds to Lean's three axioms (`propext`, `Classical.choice` and `Quot.sound`), refusing a `sorryAx`.
`goAgrees`, a hold property too, is the Go comparison: `FuzzAirlock`, `TestModelAgreesOnHostShapes` and `TestTheModelRefusesAHostlessEntry`, with `AIRLOCK_MODEL` naming the built `airlock-model`.

The 30 [mutants](../testdata/mutants/) are each applied alone with `git apply` and reverted.
Each patch's first line, `# caught-by:`, names what must catch it, and this lists them:
`grep -H '^# caught-by:' packages/envoy/internal/cipher/proxyrules/testdata/mutants/*.patch`.
The 23 `go-*` mutants must fail the comparison: a test of it fails, not the build.
The 7 `lean-*` mutants must fail `lake build` at the theorem they name, each error of the build inside a theorem of `Airlock/Proofs.lean` and the named one among them, so a mutant that does not build catches nothing:

| Mutant | Theorem |
| --- | --- |
| `lean-all-headers` | `Airlock.swapHeader_of_not_allowed` |
| `lean-carries-value` | `Airlock.check_ok` |
| `lean-cipher-repository-forwarded` | `Airlock.T1_structure` |
| `lean-method-carries-value` | `Airlock.T1_structure` |
| `lean-method-override-parameter` | `Airlock.check_ok` |
| `lean-no-widen` | `Airlock.no_widen` |
| `lean-repeat-header-of-name` | `Airlock.T1_structure` |

| Depth | Fuzz time of `FuzzAirlock` |
| --- | --- |
| fast (the CI job) | 120 s, from the committed seeds and the kept corpus |
| deep (the deep part) | 1800 s, from the committed seeds and the kept corpus |

## Deep part

The model's deep part, `airlock-fuzz`, is the fuzz run of `FuzzAirlock` for 1800 seconds, with its corpus kept between runs.
It runs on the daily schedule on `main` and on `gh workflow run ci.yaml --ref <branch> -f formal-models-deep=true -f formal-models-models=airlock`, and no merge waits for it.
Before its builds the leg restores the newest corpus under `formal-models-fuzz-<os>-<arch>-airlock:` into Go's fuzz cache, `$(go env GOCACHE)/fuzz`, and on `main` it saves the corpus there after a run that passed ([the CI notes](../../../../../../.github/ci-notes/ci-caches.md#the-fuzz-corpus-family)).
Go writes an input that fails to `testdata/fuzz/FuzzAirlock/<hash>`, and a failed run keeps it as its artifact `airlock-FuzzAirlock-<hash>`.
Its check step, with the id `check-airlock-fuzz`, is the check `airlock-fuzz` of [`.dispatch/spec/models.yaml`](../../../../../../.dispatch/spec/models.yaml) and the block below, line for line; run it as the "Run it" section below says, after `build`, which the leg runs as the fast job runs its step `check-airlock-model-builds-and-proves-its-theorems`:

```bash
test -x "$AIRLOCK_MODEL" || { echo "::error::AIRLOCK_MODEL names no built airlock-model: $AIRLOCK_MODEL"; exit 1; }
echo "model airlock at $(git rev-parse HEAD): FuzzAirlock for 1800 s, from the committed seeds and the restored corpus"
go -C packages/envoy test -run '^$' -fuzz '^FuzzAirlock$' -fuzztime 1800s ./internal/cipher/proxyrules
```

## Run it

Install elan as [`tests/models/README.md`](../../../../../../tests/models/README.md#run-a-model) says, set `RUNNER_TEMP` to a scratch directory (CI sets it), and from the repository root name the program the build writes:

```bash
export AIRLOCK_MODEL=$PWD/packages/envoy/internal/cipher/proxyrules/lean/.lake/build/bin/airlock-model
```

Each block below is the step of the CI job with the id `check-<check id>`, line for line, and the check of that id of [`.dispatch/spec/models.yaml`](../../../../../../.dispatch/spec/models.yaml).
Run a multi-line block as a script (`bash -e`), as CI does.

`check-airlock-model-builds-and-proves-its-theorems`:

```bash
(cd packages/envoy/internal/cipher/proxyrules/lean && lake build)
```

`check-airlock-theorems-rest-on-leans-three-axioms`:

```bash
packages/envoy/scripts/airlock-lean-axioms.sh packages/envoy/internal/cipher/proxyrules/lean
```

`check-airlock-go-agrees-with-the-model-on-the-seeds`, the comparison:

```bash
test -x "$AIRLOCK_MODEL" || { echo "::error::AIRLOCK_MODEL names no built airlock-model: $AIRLOCK_MODEL"; exit 1; }
go -C packages/envoy test -count=1 -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' ./internal/cipher/proxyrules
```

`check-airlock-go-agrees-with-the-model-under-fuzzing`, the fuzz run:

```bash
test -x "$AIRLOCK_MODEL" || { echo "::error::AIRLOCK_MODEL names no built airlock-model: $AIRLOCK_MODEL"; exit 1; }
go -C packages/envoy test -run '^$' -fuzz '^FuzzAirlock$' -fuzztime 120s ./internal/cipher/proxyrules
```

`check-airlock-comparison-catches-each-go-mutant`, the Go mutants:

```bash
test -x "$AIRLOCK_MODEL" || { echo "::error::AIRLOCK_MODEL names no built airlock-model: $AIRLOCK_MODEL"; exit 1; }
failed=0
for patch in packages/envoy/internal/cipher/proxyrules/testdata/mutants/*.patch; do
  name=$(basename "$patch" .patch)
  case $(sed -n 's/^# caught-by: //p' "$patch") in
    comparison) ;;
    "lake build Airlock."*) continue ;;
    *) echo "::error::$name: its patch has no '# caught-by: lake build Airlock.<theorem>' or '# caught-by: comparison' line"; failed=1; continue ;;
  esac
  start=$SECONDS
  git apply "$patch"
  trap 'git apply -R "$patch"' EXIT
  go -C packages/envoy test -count=1 -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' ./internal/cipher/proxyrules > "$RUNNER_TEMP/$name.log" 2>&1 && passed=yes || passed=
  git apply -R "$patch"
  trap - EXIT
  failing=$(sed -n 's/^--- FAIL: \(FuzzAirlock\|TestModelAgreesOnHostShapes\|TestTheModelRefusesAHostlessEntry\) .*/\1/p' "$RUNNER_TEMP/$name.log" | sort -u | paste -sd ' ')
  if [[ -z $passed && -n $failing ]]; then
    echo "$name: caught by the comparison, $failing failed ($((SECONDS - start)) s)"
  else
    echo "::error::$name: not caught by the comparison; go test ${passed:+passed}${passed:-failed with no test of the comparison failing}: $(tail -n 3 "$RUNNER_TEMP/$name.log" | tr '\n' ' ') ($((SECONDS - start)) s)"
    failed=1
  fi
done
exit "$failed"
```

`check-airlock-proofs-catch-each-lean-mutant`, the Lean mutants, last, since it leaves the last mutant's model built:

```bash
failed=0
for patch in packages/envoy/internal/cipher/proxyrules/testdata/mutants/*.patch; do
  name=$(basename "$patch" .patch)
  caught_by=$(sed -n 's/^# caught-by: //p' "$patch")
  case $caught_by in
    comparison) continue ;;
    "lake build Airlock."*) theorem=${caught_by#lake build Airlock.} ;;
    *) echo "::error::$name: its patch has no '# caught-by: lake build Airlock.<theorem>' or '# caught-by: comparison' line"; failed=1; continue ;;
  esac
  start=$SECONDS
  git apply "$patch"
  trap 'git apply -R "$patch"' EXIT
  (cd packages/envoy/internal/cipher/proxyrules/lean && lake build) > "$RUNNER_TEMP/$name.log" 2>&1 && built=yes || built=
  where=$(sed -n 's/^error: \([^:]*\):\([0-9][0-9]*\):.*/\1 \2/p' "$RUNNER_TEMP/$name.log" | while read -r file line; do
    if [[ $file == Airlock/Proofs.lean ]]; then
      awk -v at="$line" -v file="$file" 'NR > at { exit } $1 == "theorem" { name = $2 } $1 == "private" && $2 == "theorem" { name = $3 } END { print (name == "" ? file ":" at : name) }' "packages/envoy/internal/cipher/proxyrules/lean/$file"
    else
      echo "$file:$line"
    fi
  done | sort -u | paste -sd ' ')
  git apply -R "$patch"
  trap - EXIT
  if [[ -z $built && -n $where && " $where " == *" $theorem "* && $where != *:* ]]; then
    echo "$name: caught by lake build at Airlock.$theorem ($((SECONDS - start)) s)"
  else
    echo "::error::$name: not caught by lake build at Airlock.$theorem; the build ${built:+passed}${built:-failed at ${where:-no line it names}} ($((SECONDS - start)) s)"
    failed=1
  fi
done
exit "$failed"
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
