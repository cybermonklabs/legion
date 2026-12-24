# W5's rule-4 listing: scope and group rulings

`tools/w5edges` lists the rule-4 candidates of the notes this change edits, `envoy`, `envoy-listener` and `envoy-infra` (since `main`'s #9329 gave `packages/envoy/infra` its own note), in their production Go files and their other production text files: by ruling 75eb7d47 (dispatch://INFRA-8446/comment/75eb7d47-b98d-461d-a4e2-47141a012972) their shell, jq and Python scripts, and since the reviewer's request at `af430ebe2545` (below) every production file that holds no NUL byte, YAML, JSON, SQL, TypeScript, templates, env examples, BUILD files and Dockerfiles among them; a file whose name marks a test (`.test.`, `_test`, a `test-` or `test_` prefix, or a `test` or `tests` directory) is left out.
A non-Go text file's whole text is read by the four kinds of 111fec30 (identifier, path, env, route).

The constant kind (ruling 6c581611, dispatch://INFRA-8446/comment/6c581611-083d-4698-b49d-bf4efa6c3f97) matches a Go string constant of another component's production code (`Name [Type] = "value"` or `Name = Type("value")`, one name, a nonempty value) by each upper-case token of a comment, string or script, and by the whole value of a string or quoted script string when that value is a name: an upper-case token, or a value with no space that holds a letter and one of `_ . : / -`.
Decision e550c951 (dispatch://INFRA-8446/comment/e550c951-9576-4c83-95cb-c22abc5084e7) keeps that filter: rule 4 concerns names and formats, and a common word defines no component's format.

Counts at `8815c5153c68` against the merge base `46ca9037265a`:

| constant kind | listed | parent | descendant | missing | unjudged missing or descendant rows | their values |
| --- | --- | --- | --- | --- | --- | --- |
| every whole value | 15,148 | 966 | 2,731 | 4,992 | 7,595 (182 of them hold a tab or a newline) | 409 |
| names only | 3,097 | 197 | 232 | 303 | 535 | 65 |

Group ruling of e550c951: an environment variable that the operating system, the shell or a standard tool defines (`PATH`, `TMPDIR`, `HOME`, `USER`, `SHELL`, `PWD`, `LANG`, `TERM`, `GOPATH`, `GOFLAGS`, `CGO_ENABLED` and the like) is no component's format, so each of its rows is judged no edge, basis `outside`, citing that decision.

`w5-ruled-edges.tsv` holds the edges a ruling adds that no listed row carries: `envoy` -> `daemon-workflow` is a regular expression in a jq script (75eb7d47 point 2, e550c951 point 3), which no kind matches.

## The merge of `main` at `7c0c3c940c8b`

`main`'s #9329 gives `packages/envoy/infra` a note of its own, `envoy-infra` (parent `envoy`).
On the architect's decision (dispatch://INFRA-8446/comment/83a0bee7-c69b-4303-92ca-5e28b59fb57e), the head `af430ebe2545` edits that note too, so W5's consumers there are `envoy`, `envoy-listener` and `envoy-infra`.

Six judges with one brief judged the 1,285 rows that the draft listing (`9920c76530c9`, the merge plus a draft of the note edit) held and that no earlier judgment covered: 239 edges, and 1,046 no edge (441 `outside`, 331 `own`, 95 `(d)`, 93 `no rule`, 75 `(c)`, 7 `(e)`, 4 `(b)`).
The edge pairs are `envoy-infra` to `dispatch-app` (213 rows), `dispatch-auth` (12), `dispatch-identity` (4), `dispatch-store` (2), `dispatch-platform` (1) and `dispatch-telemetry` (1); `envoy` to `envoy-infra` (5); and `envoy-listener` to `envoy-infra` (1).
No row of `envoy`'s own code relies on `dispatch-auth`, so `envoy.md` drops it and `envoy-infra.md` holds it.

`w5-rule4-judged.tsv` held 3,146 rows before and holds 4,377 after: 2,890 carried with their judgments, each taking the merge head's line, 202 carried from consumer `envoy` to `envoy-infra` (the same code, which `envoy-infra` now owns), and the 1,285 judged here.
A carried reason cites the lines of the commit its judge read.
`w5-rule4-moved-7c0c3c940c8b.tsv` holds the 54 rows that left the table, each with why: 25 not listed at the merge head, 16 judged again (the `dispatch-auth` and `dispatch-identity` edge rows, all confirmed), 10 listed a different number of times and judged again, and 3 in `packages/envoy/infra` with no row under `envoy-infra`.
At `af430ebe2545` W5 lists 14,484 rule-4 candidates, and the consistency check finds 0 mismatches.

## The rulings on the tester's findings at `af430ebe2545`

The architect's rulings at dispatch://INFRA-8446/comment/d3ee6b54-c462-408d-9c67-eca2b017cd0b settle the tester's `c-architecture` findings, and the note fix follows them.
`envoy` lists `dispatch-auth` again, since `deploy/compose/dispatch.compose.yml:53` writes `DISPATCH_APP_CLIENT_ID`, which `internal/dispatch/auth/app.go:105-106` decodes; `envoy` drops `dispatch-legion`, whose one production basis, the `statetoken` import at `infra/gcp/dispatch.go:25`, is `envoy-infra`'s, and `dispatch-identity`, since `scripts/dev-stack.sh` is a rig.
`envoy-infra` drops `envoy`, its parent, `envoy-ci-evidence`, which no infra code uses, and `dispatch-store`, whose pool size it copies for a sizing that only a test reads.
`envoy-listener` drops `envoy-infra`: its relay-socket budget only follows the memory `envoy-infra` gives its container, class (d).
Six judged rows change verdict to the ruling's, each citing it: `cmd/listener/relay_socket.go:132`, `infra/gcp/dispatch.go:132` (two rows), `scripts/dev-stack.sh:1172` and `scripts/card_questions.py:485` and `:611`.

For the reviewer's request in the same findings, `tools/w5edges` reads every production text file of the notes it lists, not only Go and shell, jq and Python scripts: YAML (compose files included), JSON, SQL, TypeScript, templates, env examples, text files, `BUILD.bazel`, `.bzl` files and Dockerfiles, and it skips a file that holds a NUL byte.
At the note fix W5 lists 19,330 rule-4 candidates.
Four judges with one brief judged the 786 new missing or descendant rows: the 319 of `envoy` to `dispatch-legion` that dropping the edge brings, and 467 in the newly read files or the new statuses.
None is an edge (480 `(c)`, 145 `(b)`, 96 `outside`, 34 `no rule`, 17 `(d)`, 14 `own`).
W5 lists `deploy/compose/dispatch.compose.yml:53` (`envoy` to `dispatch-auth`, `DISPATCH_APP_CLIENT_ID`) as `listed`, since the note lists the pair again, and a listed row goes to no judge; one judged row for it, written from the ruling (edge, rule 4), records the pair's basis.

`w5-rule4-judged.tsv` held 4,377 rows and holds 5,164: 4,377 carried, each taking the status the listing at the note fix gives it (515 statuses change with the edges), the 786 judged here and the one row written from the ruling.
Its 246 edge rows lie in eight pairs: `envoy` to `daemon-identity` (9), `dispatch-auth` (1) and `envoy-infra` (5); `envoy-infra` to `dispatch-app` (213), `dispatch-auth` (12), `dispatch-identity` (4), `dispatch-platform` (1) and `dispatch-telemetry` (1).
The consistency check finds 0 mismatches.

## The merge of `main` at `a6e764225988`

At `3ac7378159ad`, which merges `main` at `a6e764225988` into the note fix `5c179fe498d2`, two `go.mod` files declare `github.com/sjawhar/envoy`: `packages/envoy/go.mod` and a served module's recorded `go.mod` under `bazel/tools/served-modules/`, whose directory holds no Go file.
`tools/w5edges` keeps only a module whose directory holds a Go file and refuses two such modules that declare one path; before that, an unstable sort let the served module's directory win at this head, and every import of the envoy module resolved under it.
With that fixed, W5 lists 19,392 rule-4 candidates at this head.
`w5-rule4-judged.tsv` held 5,164 rows and holds 5,183: 5,162 carried, each taking the merged head's line and status (where `main` added a line with the same text, the judgments stay on the lines it did not add), and 21 judged here by one judge with the same brief, none an edge, in 13 files (`main`'s role holder epochs in `cmd/listener/role_lane.go`, `raise_holder_epochs.go` and `internal/store/role_epoch.go`, `listenerwire/listenerwire.go`, and nine other files with one row each).
`w5-rule4-moved-a6e764225988.tsv` holds the 2 rows that left the table, lines `main` deleted.
The table's 246 edge rows are unchanged, and the consistency check finds 0 mismatches.

## The merge of `main` at `e6d6f70756c3`

At `b20d63f0047f`, which holds the merge `50e599c310bb` of `main` at `e6d6f70756c3`, W5 lists 16,089 rule-4 candidates: `main`'s #12707 and the other test and script deletions it merged took many listed lines with them.
`w5-rule4-judged.tsv` held 5,183 rows and holds 4,542: 4,492 carried, each taking the head's line and status (where a key keeps fewer lines than it had rows, each row follows its own line through `git diff 3ac7378159ad b20d63f0047f`), and 50 judged here by two judges with the same brief, none an edge, in lines `main` added (`cmd/cipherd`, the lint packages under `internal/lint/`, `githubrate`, `githubrateevents` and scripts).
`w5-rule4-moved-e6d6f70756c3.tsv` holds the 691 rows that left the table: 360 whose line the diff deletes, and 331 whose key the head no longer lists, lines `main` deleted or reworded.
Three of them were edge rows of `envoy` -> `envoy-infra`, in `scripts/legacy-subjects-gate.sh` and `scripts/lib/legacy-subjects-gate-publishers.jq`, whose lines naming `infra/core` `main` removed; that pair keeps 2 edge rows.
The table holds 243 edge rows in the same eight pairs, and the consistency check finds 0 mismatches.
