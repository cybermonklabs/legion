# Benchmarks a gate reads

A gate is a check in a Dispatch issue's Verification document that reads a benchmark's output, as INFRA-7430's checks do.
For example, `pmdoc_bench_test` is a `go_test_part` whose `args` are `BENCH_ONCE` (`bazel/go/defs.bzl`).
The part runs every benchmark of the package once and no test, in the plain build, so a benchmark that fails or does not finish fails that part, and Bazel reuses the part's result until one of the part's inputs changes.
A benchmark that needs an outside input skips without it, so the part does not show that it runs; the part's BUILD comment names each such benchmark.
`.github/scripts/go_name_lists.py` reads a `-test.run` of `^$` as naming no test, and fails such a part that gives no `-test.bench`.
It also fails a target whose `-test.bench`, read up to a sub-benchmark's `/`, names a name that no benchmark of its package matches (`.` matches each), since go test then runs no benchmark and passes.
