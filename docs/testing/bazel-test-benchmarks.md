# Benchmarks a gate reads

A verification check can compare measurements from named Go benchmarks.
Run the document package's benchmarks on demand from the repository root:

```sh
go test -tags testhooks -run '^$' -bench . -benchtime=1x ./packages/envoy/internal/dispatch/pmdoc
```
