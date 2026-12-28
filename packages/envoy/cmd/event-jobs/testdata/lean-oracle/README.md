The Go fixtures use the Lean frontend from `theorem-labs/lean4` release `v4.36-machcsl-r24`, commit `2a14131aee4428ebb5fa4265d3249ddd21b29f72`.
The `lean-v4.36-machcsl-r24-linux.tar.zst` archive has SHA-256 `10eae74a681e6349d2ac039cbee698002a3c8582449f9b6c405b7770f6e038b3`.
[Release](https://github.com/theorem-labs/lean4/releases/tag/v4.36-machcsl-r24)

Set `LEAN_SYSROOT` to the unpacked toolchain directory and run from `packages/envoy/cmd/event-jobs`.

```sh
python3 testdata/lean-oracle/generate.py testdata/lean-oracle/run-oracle.sh gitfacts_oracle_generated_test.go
```

The oracle prints one JSON object per file, with command byte ranges, source declaration names, placeholder syntax counts, and the constants Lean adds to the environment.
The generator reports rejected files and records only the accepted fixtures in Go.
The checked-in literals let the Go tests run without Lean.

Regenerate the hash-token table with the same toolchain.

```sh
sh testdata/lean-oracle/run-oracle.sh --hash-tokens > testdata/lean-oracle/hash-tokens.tsv
```

The table lists every token with the prefix `#` after `import Lean`. `HashTokens.lean` marks a token as `command` when it appears among the leading tokens of the `command` parser category. This leaves `#`, `#[`, and `#v[` in the table with the label `other`.
The Go test compares the command rows with the reader's command set. With `LEAN_SYSROOT` set, it also compares the checked-in table with the live table.
