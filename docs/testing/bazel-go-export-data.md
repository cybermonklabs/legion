# Compiled types for a test that type-checks Go source

A Go test that type-checks a package's source (a census of calls, a guard over every package of a module) reads the types of what that source imports from the compiler's export data.
Under `go test` it asks `go list -deps -export`, which compiles each package the test binary's build did not; under Bazel that is a declared go with an empty cache, a compile of every dependency on each run.
`go_export_data(name, deps)` in `//bazel/go:export_data.bzl` names the export data rules_go's own compile already wrote for `deps` (go_library, go_binary or go_test targets) and everything they import, and the standard library's archives, as runfiles, with a manifest of them by import path, the target's one output.
The test names the target in its `data` and the manifest in `LEGION_TEST_GO_EXPORT_DATA = "$(rlocationpath :<name>)"` (`env`), and runs no go command:

```starlark
go_test(
    name = "census_test",
    data = [":census_export_data"],
    env = {"LEGION_TEST_GO_EXPORT_DATA": "$(rlocationpath :census_export_data)"},
    ...
)

go_export_data(
    name = "census_export_data",
    testonly = True,
    deps = [":census", "//packages/daemon/internal/workflow"],
)
```

`packages/daemon/internal/testtypes` reads it: `CompiledDependencies(importPath)` and `CompiledDependenciesOf(importPaths...)` give a `go/importer` lookup over it, `Dependencies(importPath)` the import paths it holds, and under `go test`, where the variable is unset, the same functions ask the go command.
`CheckPackage` and `CheckPackages` type-check source against that lookup (`CheckPackages` a set of packages, each the others' own, with an overlay, as `go/packages` loads them), and `ModulePackages` lists a module's packages as `go list ./...` does.
The deps name the packages the test type-checks against; a package its source imports that no dep reaches fails the test, naming it.
The source itself is read from the checkout (`packages/envoy/testcheckout`), so the target's `data` also names it (the package's `all_files`, a `go_srcs`, a tree).
