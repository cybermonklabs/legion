# How many tests an edit reruns

To list the non-manual test targets that depend on a Go package's library, run:

```sh
bazel query --output=label 'let t = kind(".*_test rule", rdeps(//..., kind(go_library, //packages/envoy/internal/dispatch/api:*))) in $t except attr(tags, "\bmanual\b", $t)'
```

Substitute the package's label pattern for `//packages/envoy/internal/dispatch/api:*`.
Count the labels only if the query exits successfully.
A failed load leaves the result unknown.
This lists graph dependencies, not what a workflow ran.
For measured durations, read the [Bazel build events](which-tests-a-ci-job-ran.md) for the targets that executed, not results served from cache.
