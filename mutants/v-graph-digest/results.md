# v-graph-digest negative controls

Tree: `$M/tree` at `b4c246ab615819600b5c66a0a0b1f39a15b66c95` (`$M/tree-commit`).
Before the provider runs, another agent replaced `packages/envoy/infra/provider/provider_test.go` in `$M/tree` with the live workspace's copy (the `schemaProperty` compile fix, at Main's direction); `cmp` against the workspace printed `provider_test-synced` at the start of the provider baseline and again after mutant 05.
After all runs, `graph_digest.go`, `graph_digest_test.go`, `layout_functions.go` and `layout_functions_test.go` in `$M/tree` are byte-identical to the live workspace (`cmp`).
`M=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants`, `D=$M/v-graph-digest`.
Every run went through `$M/run-mutant.sh`; full outputs are in `$D/logs/`.
No test of this check needs Postgres, pulumi, helm or docker, so the manifest's env column is `-` (none) and every control ran here.

Summary: 5 mutants made, 5 killed, 0 survived, 0 not runnable here.

| Patch | Control | Assertion that failed | Result |
|---|---|---|---|
| `01-users.patch` | user | `graph_digest_test.go:74` | killed |
| `02-whole-graph.patch` | same-release | `graph_digest_test.go:136` | killed |
| `03-prefix-class.patch` | closed-list | `graph_digest_test.go:151` | killed |
| `04-follow-includes.patch` | purity | `graph_digest_test.go:220` | killed |
| `05-provider-own-digest.patch` | function | `layout_functions_test.go:210` | killed |

## Baselines

### natslayout (mutants 01-04)

```
$M/run-mutant.sh - packages/envoy -- ./natslayout -run '^TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph$' -v
```

Exit 0 (`$D/logs/00-baseline-natslayout.log`); all 37 subtests pass, among them the four the mutants target:

```
    --- PASS: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/users_credentials_and_permissions_are_not_graph (0.00s)
    --- PASS: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-first-hold.golden (0.05s)
    --- PASS: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-containment.golden (0.18s)
    --- PASS: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/no_includes_or_environment_lookup (0.00s)
PASS
ok  	github.com/sjawhar/envoy/natslayout	0.261s
run-mutant: patch=- status=0
```

### provider (mutant 05)

```
$M/run-mutant.sh - packages/envoy/infra -- ./provider -run '^TestLayoutInvokesUseTheServedSchema$' -v
```

Exit 0 (`$D/logs/00-baseline-provider.log`):

```
    --- PASS: TestLayoutInvokesUseTheServedSchema/digest_computes_the_declared_graph_not_credentials_or_stack_rows (0.84s)
PASS
ok  	github.com/sjawhar/envoy/infra/provider	2.322s
run-mutant: patch=- status=0
```

## Mutants

### 01-users.patch: the digest covers users

Control: "let the digest cover users too, and two renders that differ only in a user give two digests, which fails the user assertion".
Change: `DeclaredGraphDigestOf` no longer deletes each account's `users` before encoding (`default_permissions` is still dropped).

```
$M/run-mutant.sh $D/01-users.patch packages/envoy -- ./natslayout -run '^TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph$' -v
```

Exit 1 (`$D/logs/01-users.log`):

```
=== RUN   TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/users_credentials_and_permissions_are_not_graph
    graph_digest_test.go:74: 
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/natslayout/graph_digest_test.go:74
        	Error:      	Not equal: 
        	            	expected: "0a6d01756bd2e67d68c7e89c8649af82393e1e501dec8f8682a3796d0096f440"
        	            	actual  : "fb297c057994a9e0acf005903845a6cc7e7151ce3e0e24c1fccf3d92b1d6f687"
    --- FAIL: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/users_credentials_and_permissions_are_not_graph (0.00s)
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-graph-digest/01-users.patch status=1
```

Line 74 is `require.Equal(t, baseline, graphDigest(t, changed))` after renaming the user and its password and permissions: the user assertion.
The two golden subtests also fail at line 136, because each golden's edge-machine user row names `_INBOX_envoy_edge_example-edge`, which that subtest renames.

### 02-whole-graph.patch: the digest covers the whole graph

Control: "let it cover the whole graph, and the two renders that differ only in their edge machines give two digests, which fails the same-release assertion".
Change: the `perStackRowKinds` loop that calls `excludeStackCrossings` is removed; `server_tags` is still parsed and refused when invalid (`_, err = graphStep(...)`).

```
$M/run-mutant.sh $D/02-whole-graph.patch packages/envoy -- ./natslayout -run '^TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph$' -v
```

Exit 1 (`$D/logs/02-whole-graph.log`):

```
=== RUN   TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-first-hold.golden
    graph_digest_test.go:136: 
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/natslayout/graph_digest_test.go:136
        	Error:      	Not equal: 
        	            	expected: "8d04464c4b343be316581e8a4b746b6d6b7c4aec25d9bb2a00ae798817970f1a"
        	            	actual  : "82f656a2a85f058a42b33216837f80a82181d5b7c474a86ea4e7dfe68d805b9b"
=== RUN   TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-containment.golden
    graph_digest_test.go:136: 
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/natslayout/graph_digest_test.go:136
        	Error:      	Not equal: 
        	            	expected: "0560a20f092d44149230eaae2affe9abef5d2992b250b819536854b0bc54dd40"
        	            	actual  : "ca5fe02d3809605cb7a440c2d55e88e5c386a294f74423704be40e490b4dcaf2"
    --- FAIL: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-first-hold.golden (0.01s)
    --- FAIL: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-containment.golden (0.07s)
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-graph-digest/02-whole-graph.patch status=1
```

Line 136 is `require.Equal(t, digest, graphDigest(t, changed))`, where `changed` is the real render with the edge machine `example-edge` renamed: the same-release assertion, on both steps.
Every other subtest passes.

### 03-prefix-class.patch: the digest leaves out every edge-inbox row

Control: "let it leave out every row that differs between two renders, and the render whose unmarked row differs gives the same digest, which fails the closed-list assertion".
Change: `excludeStackCrossings` drops every import and export, in every account, whose stream subject starts with the edge inbox prefix (`kind.prefix`), whatever its exporter, destination, shape or pairing; the declaration's crossing list is no longer consulted.
The rows that differ between two renders of one step differing only in edge machines are exactly these edge-inbox rows (and users, already excluded).

```
$M/run-mutant.sh $D/03-prefix-class.patch packages/envoy -- ./natslayout -run '^TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph$' -v
```

Exit 1 (`$D/logs/03-prefix-class.log`):

```
=== RUN   TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-first-hold.golden
    graph_digest_test.go:151: 
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/natslayout/graph_digest_test.go:151
        	Error:      	Should not be: "29166c699e1af236140fc91351c5a17fa269c645e6aaafea38bb7f85e5785684"
=== RUN   TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-containment.golden
    graph_digest_test.go:151: 
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/natslayout/graph_digest_test.go:151
        	Error:      	Should not be: "7e786911a35780edb9b129428c805f618b5792b9169ba0375a972efcc2176efc"
    --- FAIL: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-first-hold.golden (0.02s)
    --- FAIL: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/authorization-containment.golden (0.05s)
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-graph-digest/03-prefix-class.patch status=1
```

Line 151 is `require.NotEqual(t, digest, graphDigest(t, graphJSON(t, unmarked)))`, where `unmarked` adds a paired, inbox-shaped `SERVING` export and `CLIENTS` import the declaration does not mark: the closed-list assertion, on both steps.
The same-release assertions before it (lines 136 and 143) still pass, so the mutant fails only where the list stops being closed.

### 04-follow-includes.patch: the digest follows includes and variables

Control: "let it follow an include or a variable, and the text that names one is digested, which fails the purity assertion".
Change: the `graphText` guard before `conf.Parse` is removed, so the parser resolves `include` and `$VARIABLE` itself.

```
$M/run-mutant.sh $D/04-follow-includes.patch packages/envoy -- ./natslayout -run '^TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph$' -v
```

Exit 1 (`$D/logs/04-follow-includes.log`):

```
=== RUN   TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/no_includes_or_environment_lookup
    graph_digest_test.go:220: 
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/natslayout/graph_digest_test.go:220
        	Error:      	An error is expected but got nil.
    --- FAIL: TestDeclaredGraphDigestTracksOnlyTheDeclaredGraph/no_includes_or_environment_lookup (0.00s)
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-graph-digest/04-follow-includes.patch status=1
```

Line 220 is `require.Error(t, err)` inside the loop over the include and variable texts: under the mutant one of them was digested with no error, which is the purity assertion.
The output does not name the loop's iteration; the first text is `include <temp file>`, whose file holds `accounts { FROM_FILE {} }`, and with the guard gone nothing stops `conf.Parse` from reading it (inference from the code, not shown by the output).
Every other subtest passes.

### 05-provider-own-digest.patch: the provider computes its own digest

Control: "let the provider function compute its own digest, and its answer differs from the helper's on the fixture whose graph the second computation reads differently, which fails the function assertion".
Change: `DeclaredGraphDigest.Invoke` calls a provider-side `ownGraphDigest` in place of `natslayout.DeclaredGraphDigestOf`.
That second computation parses with `conf.Parse`, drops each account's `users` and `default_permissions` and the same root options, and hashes `{"version":1,"accounts":…,"options":…}` with the helper's JSON encoding, so it answers the two hex fixtures exactly as the helper does.
It does not apply the declaration's per-stack crossing list, sort rows or check rows, so it reads a real render with edge machines differently.

```
$M/run-mutant.sh $D/05-provider-own-digest.patch packages/envoy/infra -- ./provider -run '^TestLayoutInvokesUseTheServedSchema$' -v
```

Exit 1 (`$D/logs/05-provider-own-digest.log`):

```
=== RUN   TestLayoutInvokesUseTheServedSchema/digest_computes_the_declared_graph_not_credentials_or_stack_rows
    layout_functions_test.go:210:
        	Error Trace:	/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/tree/packages/envoy/infra/provider/layout_functions_test.go:210
        	Error:      	Not equal:
        	            	expected: "29166c699e1af236140fc91351c5a17fa269c645e6aaafea38bb7f85e5785684"
        	            	actual  : "c36f4d65e8886606d7d763e1525f7ee4be547b9ae2deaeebc1ea57f5350df802"
    --- FAIL: TestLayoutInvokesUseTheServedSchema/digest_computes_the_declared_graph_not_credentials_or_stack_rows (0.04s)
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-graph-digest/05-provider-own-digest.patch status=1
```

Line 210 is `require.Equal(t, want, got)`: `want` is `natslayout.DeclaredGraphDigestOf` of the real first-hold render `renderedDigestFixture(t, natslayout.StepFirstHold, []string{"one", "host.example"})`, `got` is the served function's answer for the same text: the function assertion.
The hex fixture assertions at line 197 come first in the subtest and passed, since execution reached line 210; so the mutant fails only on the fixture whose graph the second computation reads differently.
The other subtests of `TestLayoutInvokesUseTheServedSchema` pass.

## Not run

The Verification's run is `bazel test --config=ci` on `//packages/envoy/natslayout:natslayout_test` and `//packages/envoy/infra/provider:provider_test`; Bazel was not run (BRIEF.md allows only `go test` through `$M/run-mutant.sh`).
The four natslayout mutants were run only against `natslayout`, and mutant 05 only against `provider`.
From the code, mutants 01 and 02 should also fail provider assertions (`layout_functions_test.go:247` for users, `:212` for edge machines); those runs were not made, so this is inference.
