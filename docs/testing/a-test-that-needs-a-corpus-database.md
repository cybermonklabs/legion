# A test that needs a corpus database

A measurement on a database CI never starts builds only under the `benchdb` tag (`//go:build benchdb`), so no CI target runs a test that would skip for a missing service;
the `<package>_benchdb_build` targets of the pattern set `envoy-go-build/compile-only` (configuration `x86-64-build` of `.github/ci/configurations.json`) build each such package's tests with the tag and run none, so every tagged file still compiles in CI.
The variables are `DISPATCH_BENCH_DATABASE_URL` (the seeded measurement database:
each package's `statement_timing_test.go`, `api/search_bench_test.go`, `api/thread_pages_bound_test.go`, `embedqueue/coverage_reads_test.go`, `refs/excerpt_statement_plans_test.go`), `DISPATCH_ASOF_CORPUS_URL` (`api/as_of_cost_corpus_test.go`), `DISPATCH_ASOF_SYNTHETIC_URL` (`api/as_of_meaning_cost_corpus_test.go`), `DISPATCH_COVERAGE_SCALE_URL` (`embedqueue/coverage_scale_test.go`), `DISPATCH_COVERAGE_FILL_URL` (`cmd/dispatch/coverage_fill_scale_test.go`) and `DISPATCH_SESSION_TITLES_SCALE_URL` (`store/session_titles_scale_test.go`).
A person runs one with the tag and its variable, from `packages/envoy`:
`DISPATCH_BENCH_DATABASE_URL=<seeded database> go test -tags benchdb -run '^TestStatementTimings$' -v -count=1 ./internal/dispatch/refs/`;
the scripts that run them (`scripts/coverage-scale.sh`, `excerpt-writes.sh`, `search-latency-compare.sh`, `session-titles-scale.sh`) pass the tag themselves.
A helper such a test shares with an untagged test stays in an untagged file, and one only tagged tests use goes in a tagged file, so neither build holds a helper nothing calls.
