# How many tests an edit reruns

A change to a package's Go code reruns every non-manual test that depends on the package's library.
Two commands count those tests and their measured seconds, with `L` the package's label pattern, such as `//packages/envoy/internal/dispatch/api:*`:

```sh
bazel query --keep_going --output=label 'let t = kind(".*_test rule", rdeps(//..., kind(go_library, L))) in $t except attr(tags, "\bmanual\b", $t)' > labels.txt
(cd tools && go run ./bazelci/cmd/test-times reach --labels ../labels.txt --times ../.github/ci/test-times.json)
```

`reach` prints `targets=<n> measured=<m> seconds=<s>`, where `s` sums the `uncached_seconds` of `.github/ci/test-times.json` over the targets it holds a row for, then one `UNMEASURED <label>` line for each target it holds none for.
A labels file with no label prints `UNKNOWN` and exits 2: a query that loaded too little reaches no target, and a count of 0 is no measurement.
The query loads every package of the tree, the browser tests' Playwright repository among them.
Where that repository cannot load, as on a host without Chrome's libraries, Bazel prints the errors, warns that the results may be inaccurate, and exits 3.
So run the query where the repository loads, as in CI's browser image, and count its labels only after it exits 0.
