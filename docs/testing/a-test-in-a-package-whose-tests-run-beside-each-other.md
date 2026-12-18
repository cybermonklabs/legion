# A test in a package whose tests run beside each other

In `packages/envoy`, the censuses `paralleltests.Packages` and `paralleltests.Tagged` of the code-rule analyzer `paralleltests` (`packages/envoy/internal/lint/paralleltests`) name the packages that follow this rule, and for `Tagged` the one build tag whose tests follow it.
In the daemon module and the envoy-infra module (`packages/envoy/infra`), the package-owned tests that call `testparallel.Require` determine which packages follow it.
Find those tests from the repository root:

```sh
git grep -l 'testparallel.Require' -- '*_test.go'
```

Every top-level test covered by its package's check calls `t.Parallel()` as its first statement,
or says on its first line, in a `// Not parallel:` comment, why it cannot.

The reason names the call or the bound that makes the test serial (`logtest.SetDefault`, `t.Setenv`, `` `took >= time.Second` ``, `podStopBound`'s one second), never a line of a file (`logtest.go:36`, `logtest.go#L36`, `:85`, `line 85`), which the next edit above that line makes false;
an address goes in with its host (`127.0.0.1:8080`), since a bare `:8080` reads as a line.
A test that says it is not parallel and then calls `t.Parallel()` in its own code breaks the rule too, wherever the call is:
a guard around it, `if` or any other, is no exemption.
A subtest of a serial test may still run in parallel.
A test that runs itself again alone (`internal/alonetest`) is serial in both runs: the run that starts the other only waits, so one marker holds for both.
go test starts no parallel test until every serial one has run, so a test with neither the call nor the comment runs alone for no reason, as 46 of `internal/daemon`'s did by 2026-11-25.

In `packages/envoy` the analyzer `paralleltests` holds the rule, and the code-rule vet runs it: the Bazel test `//packages/envoy:code_rules_vet`, which runs `go vet` once for each linux build tag set (`go_code_rules_vet` in `bazel/go/defs.bzl`).
It judges each package `paralleltests.Packages` names, reads every `_test.go` file of the package, both test packages' and those the build leaves out, and reports each test that breaks the rule at its line, and how.
Of a package `paralleltests.Tagged` names with a tag, it reads only the `_test.go` files whose `//go:build` line is that tag alone, which are the files whose tests the tag's Bazel target runs: the tagged-tests wrapper selects them the same way (`TaggedFilter` in `tools/bazelci/cmd/tagged-tests/tagged.go`).
It reports each test file of such a package whose constraint names the tag in another shape at that constraint, since the wrapper refuses such a file.
It runs `testparallel.Breaks`, the check of one test file that `Require` runs, and reads a test file's tag itself (`taggingOf` in `packages/envoy/internal/lint/paralleltests`).
Each package of the daemon and envoy-infra modules checks itself: its `TestEveryTestCallsParallelOrSaysWhyNot` (`parallel_rule_test.go`, or the file that declares `TestMain` in eight daemon packages:
`main_test.go`, and `workspace_test.go` in `internal/workspace`) calls `packages/envoy/testparallel`'s `Require`, which reads every `_test.go` file of the package and fails naming each test that breaks the rule, and how.
This includes every build, regardless of the files' build constraints.
They can import it, since each of those modules requires `packages/envoy`.
A package of `packages/envoy` that comes to run its tests beside each other adds its import path to `paralleltests.Packages`, or, for one build tag's tests alone, its import path and that tag to `paralleltests.Tagged`.
A package of the other two modules adds only its own rule test, which calls `Require`.

`paralleltests.Tagged` holds `cmd/dispatch`'s tests of the tag `memory` to the rule, since the tests of its other builds do not keep it.
They run in the tag's Bazel target, `//packages/envoy/cmd/dispatch:dispatch_memory_test`.
Three top-level tests run alone:
`TestBlockPathsOfTheHeaviestTablesStayWithinTheMemoryBound` and `TestTableRowsOfSpannedTablesShareOneSpanBudget` read the test process's `TotalAlloc`, which other tests would add to, and `TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound` builds the stored copies the parallel tests clone.
A memory row opens every template another test can build before it reserves slots (`dispatchSlots.reserve`), so it waits for no other test to build a template while holding slots.
It reserves the most processes its schedule runs at once before its first start that runs beside another of its own.
