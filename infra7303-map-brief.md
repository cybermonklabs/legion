# INFRA-7303 notes-to-homes map: shared brief

## Background
Pull request cybermonklabs/legion#6846 (INFRA-7303, the Dispatch advisory-lock registry) added prose to architecture notes (`.dispatch/architecture/*.md`) at its saved head `aa162278c07577c34383eba229afcb1c6334f20e`. Its Verification check `c-architecture-notes` requires that each such statement have an accurate home at the head the merge carries, `fc5bd3b0de0c30b31103526a41c25e36550df155` (called "the head" below):
- the lock order (the published list, and how the order is learned and checked) and the access-read reasoning (writes that read an access fact before their locks and again under them) belong in the registry README `packages/envoy/internal/dispatch/store/advisorystore/README.md`;
- every other statement belongs in a Go doc comment beside the code it describes (the registry's keys, static checks, timers, labels and buckets, the load-test scrape, and so on).
An existing comment counts only where it states the whole claim.

After the merge, main's `tools/uncomment` runs over #6846's changed files and only its deletions of comment lines #6846 added are kept. The tool (origin/main `tools/uncomment/rewrite.go`, `policy.go`) KEEPS:
- a Go file's package doc (the comment group directly above `package`);
- the doc of a top-level func or method whose name is exported (so `TestXxx` docs stay), and the doc of `markInboxReadThreads` in `api/inbox_read.go`;
- in a `type`/`var`/`const` declaration, the doc of a spec with an exported name, and that GenDecl's doc;
- directives (`//go:`, `//nolint`, ...), license text, `Output:` example groups;
- in `packages/envoy/internal/dispatch/api/`, each single `//` line that contains a word `refuse<Upper>...` or `within<Upper>...` (only that line, not its group);
- every file under a `testdata`/`fixtures` directory, `_fixture.go`, generated files;
- shell files: the shebang, `shellcheck` directives, and for the listed loadtest scripts (stack.sh, run-step.sh, run-series.sh, restart-step.sh, polls-limits.sh, cluster/cluster.sh, vm/vm.sh, cluster/render-nats.sh) the leading comment header.
It STRIPS every other comment: docs of unexported funcs/types/values, struct field comments, comments inside bodies, trailing comments, floating comments, every other shell/Bazel `#` comment. Markdown files (the README, notes) are not touched.

## Inputs
- `/legion/scratch/tmp/infra7303-saved-statements.txt`: body lines #6846 added to the notes at the saved head (relative to its stacked base `ff38835b92`, so #6859's text is already excluded). Format: `#### <note>` headers, then `<line>: <text>`. Read a long line whole with the read tool selector `:raw:<N>` (e.g. `/legion/scratch/tmp/infra7303-saved-statements.txt:raw:11`).
- `/legion/scratch/tmp/infra7303-saved-worddiff.txt`: word diff for the four notes where #6846 changed existing lines (dispatch-delivery, dispatch-embedqueue, dispatch-events, envoy.md). For those notes only the words inside `{+...+}` are #6846's statements; text outside is #6859's or main's: skip it, and say so where a row would otherwise be expected.
- The registry README at the head: `git -C /legion/workspaces/cybermonklabs/legion/infra-7303 show fc5bd3b0de0c30b31103526a41c25e36550df155:packages/envoy/internal/dispatch/store/advisorystore/README.md` (read with line numbers, e.g. `| cat -n`).
- `/legion/scratch/tmp/infra7303-added-comments.tsv`: every comment line #6846 added (the `+` lines of `git diff 42858410d73d1b49add759e70c10ae75d3f9ecc4 fc5bd3b0de0c30b31103526a41c25e36550df155`), with its line number at the head, `kept`/`stripped` per the policy above, the kind (func-doc, type-doc, package-doc, inner, line-comment, floating, ...) and the declaration name it documents. Use the `grep` tool on it by path. A comment line at the head that is NOT in this file is held by main (or #6859): survives = `main-held`. The classification was computed by a script; if a line looks misclassified, check the source and say so.

## Rules
- Read-only: change no file in the repository, run no build, test, vet or `go` command. Read every revision with `git -C /legion/workspaces/cybermonklabs/legion/infra-7303 show <rev>:<path>` or `git -C ... grep -n <pattern> <rev> -- <paths>`; never read the working copy.
- 1. Split each statement into claims (one fact each).
- 2. Home kind: `README` for the lock order (the list; how the order is learned, recorded and checked) and the access-read reasoning; `Go doc` for every other claim.
- 3. Find the home at the head: README line(s), or `file:line` plus the declaration the comment documents. Say whether that home states the WHOLE claim (yes/no). Read the code to say whether the claim is TRUE at the head (yes/no, with evidence `file:line`). Names, functions, files, test names and numbers in the claim must exist and match; a claim naming a symbol that no longer exists at the head is false.
- 4. For a Go doc home, survives = `kept` (tool keeps it), `main-held` (not a `+` line), or `stripped` (a #6846-added comment the tool deletes, so it must be put back). For README homes, survives = `n/a`.
- 5. Where no comment states the whole claim, or the claim is false at the head, propose ONE short doc comment: its exact words and the declaration it goes on. Prefer an exported declaration or package doc (so it survives) when the code it describes lives there; otherwise the unexported declaration beside the code (then it is a put-back). Write as short as the claim allows, say what the code cannot show, never restate code, narrate a change, cite an issue, or leave a TODO. Where the claim is false, the proposal states the true fact (or `drop: <why>` when the fact has no true form at the head). Where the home states the whole claim but is `stripped`, the proposal is `put back <file:line-range>` (as is).
- Do not propose restoring comments in testdata (kept anyway).

## Output
Write your rows to your assigned `local://infra7303-notes-map-part-<X>.md` as one markdown table, header exactly:

| note:line | claim | kind | home at fc5bd3b0 | whole | true at fc5bd3b0 | survives | proposed doc comment |
|---|---|---|---|---|---|---|---|

- `note:line` like `dispatch-store:13` (line = the line number in the statements file's `<line>:` prefix of that note).
- `home at fc5bd3b0`: `path:line[-line] (DeclName)` with paths relative to `packages/envoy/` where under it, else from the repo root; README as `README:<lines>`; `none` if no comment or README line states any of it.
- `true at fc5bd3b0`: `yes`/`no` + evidence `path:line`.
- Keep cells short; escape `|` inside cells as `\|`.
After the table, add a `Skipped` list for any text you skipped as #6859's/main's, and three counts: claims, claims needing a put-back or new comment (stripped, whole=no, or false), claims false at the head. Your final answer: the path, the counts, and every claim that is false or has no home.
