# Round 4, worker ToolsA: the W2, W5 and W7 listings and their negative controls at `3bd920b6`

Read `/legion/scratch/tmp/i8446/r4/common.md` first: its limits, paths and rules are part of this brief.

## Requirements (read whole, raw)
- W2: `/legion/scratch/tmp/i8446/r4/l16.txt`. W5: `l22.txt`. W7: `l26.txt`. Their small cases: `l28.txt`. How the tools are built and run: `l30.txt` ("The pass", its first sentences).
- W5 applies `c-architecture`'s own definitions and owner rule: read the `c-architecture` check in Verification v24 (`/legion/scratch/tmp/i8446/r4/ver-v24.md`, search `c-architecture`) and the architect's reading `dispatch read --ref dispatch://INFRA-8446/comment/acb2814b-d4cb-44f0-807c-cd882094b1cc` (the longest `paths` prefix owns a file; a tie gives no owner; the four known edges).

## Writable paths
`tools/w2tests/`, `tools/w5edges/`, `tools/w7joins/` and data files `data/w2-spec-tests.tsv`, `data/w5-edges.tsv`, `data/w7-joins.tsv` in the controls tree. Nothing else; no repository edits.

## What each tool does
- **w2tests** `-repo <dir> -head <sha> -spec <spec.md>`: every test name the spec's text names (`Test[A-Z][A-Za-z0-9_]*`, the spec read as given, every occurrence), found at the head by `func <Name>(` in a `_test.go` file of every module the spec names (`packages/envoy` and `packages/daemon` at least; search all of `packages/`), listed one row each: name, `found` with its file and the line of its `func` at the head, or `absent`. Read files through `gitobj` (one `git ls-tree -r --name-only <head> packages/` for the list, then `File`).
- **w5edges** `-repo <dir> -head <sha> -base <merge base>`: the affected components at the head under the check's definitions, and for each every reference from its files to another package (Go imports with `go/parser` `ImportsOnly`; BUILD `deps` and `load` labels; Dockerfile `COPY` sources; comments and string constants that name a path of another package, as `wake.go` and `delivery.go` name the daemon's decoders), mapped to its owner note by the notes' `paths` front matter (`.dispatch/architecture/*.md` at the head), with each owner missing from the component's `depends_on` printed with the references that need it (file and line at the head). Read only git objects; no checkout.
- **w7joins** `-repo <dir> -head <sha> -base <merge base>`: each cleanup that the diff `<base>..<head>` adds or changes in a `_test.go` file and that waits on the give-up (a `t.Cleanup` function, or a function such a cleanup calls, that calls `testwait.Receive`, `testwait.Until`, `testwait.Returns` or `testwait.Context`-bounded waits), with its file, line range at the head, and whether it already takes W7's form (`testwait.Receive` on the give-up, and at most `testwait.CleanupShare` only once `t.Failed()`, as `packages/envoy/cmd/cipher/secret_tty_linux_test.go:222` and `:245-259` do at the head).

## Negative controls at `3bd920b6` (REQUIRED; each must report its kind's round-3 findings)
- W2: the eight missing tests (`l16.txt` names them) as `absent`, and the two found in `packages/daemon` (`TestHTTPPublisherTellsARefusalOfTheMessageItselfApart`, `TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds`) as `found`.
- W5: the four known edges: `daemon-workflow` and `daemon-api` missing from `.dispatch/architecture/envoy-listener.md`, `design` and `proof-editor` missing from `.dispatch/architecture/envoy.md`. Report every other owner it prints, with its references, for the architect's reading; do not edit any note.
- W7: the six sites `relay_socket_fixture_test.go:472-475`, `relay_socket_test.go:585-587`, `:605-609`, `:657-660`, `:819-821` and `:953-957`, none in W7's form.
Each tool runs in seconds (`go run` under the lock). Also run each against a wrong input (for example a commit where the finding is absent, or a spec file with one name removed) and show its output changes accordingly.

## Report
`/legion/scratch/tmp/i8446/r4/toolsA-report.md`. Skills: `skill://legion-fast-feedback`, `skill://verification-before-completion`.
