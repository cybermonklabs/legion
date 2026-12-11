# Tree-read fixtures

Whole answers from the real Dispatch server, using synthetic data in isolated databases.
These files supply wire forms to the outline reader's decoder and placement tests; they do not prove browser behavior or capability readiness.
Do not write, edit, format or merge an answer by hand: capture it again at its producer's commit.

- **Format:** complete recorded HTTP responses and their matching `.request.http` files, including the captured headers and unchanged body bytes.
- **Compression:** only `answers/ru2-tree/0220-head.http.gz` and `answers/ru2-tree/0221-head.http.gz` are compressed; their requests and every other file are raw.
- **Selection:** 105 representative tree responses: the 73-response base selection (72 from the RU2 capture and one earlier no-route response), eight independent legacy-supplement responses, and 24 Task 29 tree-scopes responses (22 head responses and two RU1 baseline responses).
  There are also 16 provider fixture manifests and source oracles (15 RU2 manifests and one Task 29 scopes oracle), two original client oracles, two supplement oracles and three whole results/coverage oracle responses with their requests.
- **Ownership mode:** every captured owner is legacy (`converted:false`), with no storage-mode flag set.
  No answer is a native-mode capture or case X.
- **Provenance:** `provenance.json` records the public source/build identities, uncompressed file hashes, body hashes, producer runs, sequence numbers, build roles and seeding methods.
  Its metadata inventory includes this catalog and itself; its own entry deliberately has no recursive digest.
  Metadata files have no server head, request sequence or seeding claim.
  Oracle JSON files are seed observations rather than HTTP exchanges, so their sequence is null.

## How they were captured

The provider ran the real `envoy-dispatch` against PostgreSQL, with `EVIDENCE_DIR` set.
Provider commands below run from `packages/envoy`; they describe the captured runs, not checks to rerun for this import.
The binary's health read recorded each response-producing commit.

| Capture | Producer and command | Commit and role | Files |
| --- | --- | --- | --- |
| P | `TestNodeReadTree`; `go test -tags basebuild -timeout 65m ./cmd/dispatch -run "^(TestNodeReadTree\|TestNodeReadTreeDefaultMatchesRU1)$" -count=1 -v` | `fd237c4a806b49afba5ce24b111e9b3f50aaab24`, head | `answers/ru2-tree/`; sequence is the numeric filename prefix. |
| D | `TestNodeReadTreeDefaultMatchesRU1`, in the same command | `47c4815299d1bc7a5828dbde03ce914e2ce0fe32`, baseline; `fd237c4a806b49afba5ce24b111e9b3f50aaab24`, head | `answers/ru2-default/`; the suffix records the build role. |
| S | The separate synthetic HTTP client's completed second attempt; each filename gives the step label and sequence, and each request file gives its exact method, path and headers | `fd237c4a806b49afba5ce24b111e9b3f50aaab24`, head | `answers/ru2-client/` and `oracles/ru2-client/`; page-chain steps ran with cap 5. |
| R | `TestNodeReadRollout`; `go test -tags basebuild -timeout 45m ./cmd/dispatch -run '^TestNodeReadRollout$' -count=1 -v` | Producer `c9a2cc0337d5b0c33b3f7392c2433fed837e33ab`; the selected no-route response is from baseline `f6e969538d9747d457ad3cf40e39593b7e7e07c6`, not the producer head | `answers/ru1-rollout/0036-baseline.http`. |
| L | `capture-supplement.py`; the required-input command is below, and each filename records the request's sequence and step label | `3c97ce0624a3c3fb2cbbc164b173aa3fcb5f4b63`, head | `answers/legacy-supplement/` and `oracles/legacy-supplement/`. |
| T | `TestNodeReadTreeScopes`; `go test -tags basebuild -timeout 45m ./cmd/dispatch -run '^(TestNodeReadTreeScopes\|TestNodeReadTreeDefaultMatchesRU1)$' -count=1 -v` | `742768f7cd3fee43d835681eeba6590ddd0722de`, head (runtime-identical parent of `4c38e89125dc014d4bf3778ab8bc188b1628439e`, whose sole diff is test-only `node_read_tree_scopes_test.go`); `47c4815299d1bc7a5828dbde03ce914e2ce0fe32`, RU1 baseline | `answers/task29-scopes/` and `oracles/task29-scopes/`; each filename records sequence and build role. |

RU2's head tree is `80e6c6f4133502fa1902460c9fb26052db99a347` and its binary SHA-256 is `506eadba8eb679cddf957143f0767f4dd77510e432ed111355c10d9d2f14658b`.
The baseline comparison uses tree `a6bbe464f62b38cca884aadc004764eb4a9605cf` and binary SHA-256 `0360ea20ad6ff7e7f7d4fe15e8de8dff6990a092678c3ddc85382f260ff26af5`.
The no-route baseline uses tree `fb8f62f15ab01772464b660baba731920d19b04d` and binary SHA-256 `db35ad2f299e4975cf38808caa0844dc38d9dd76b69e41803a13fba12ebc8cad`.

The provider log records `--- PASS: TestNodeReadTree (38.35s)` and `--- PASS: TestNodeReadTreeDefaultMatchesRU1 (38.58s)`, without a skipped test.
Those are supplier-run observations, not a pass for the outline or a later commit.
The client's first attempt stopped on a real `409 CHECK_AMBIGUOUS` after a bare check id named two checks.
Only the completed attempt, which used the full check reference, supplies these client files.
Its exact producer and the original deployment records remain outside the repository.

The provider seeds with `SeedTreeFixture`, the kind/query fixtures and `SeedTreeViewFixture`.
The latter writes its constraint, context tuples (including `shaped`) and deterministic ask/comment times directly.
The hidden-parent fixture changes a block's legacy visibility directly; the descendant-scope fixture changes an issue's visibility directly.
C-05, C-27 and C-28 are marked `store-seeded` and prove neither a native writer nor a state transition.
The client instead wrote its standing nodes through supported routes; its seed/store oracles describe the resulting synthetic `WIRE` records.
The test logins are `alice` and `bob`, with synthetic test sessions and projects.

The independent legacy supplement uses tree `7bfd15580677b0548431744abde7aa4fa077a847`.
Its health answer records the full head above, and `provenance.json` records its binary digest.
It supplies no repaired-scope, node-mode or browser proof and changes none of C-01–C-28's source identities.
The client reuses `SeedTreeViewFixture`'s spec, question, answer and agent-decision requests, the supported state and Keep routes, and the decision-node example's `from_ask` reference.
Only the last step writes the store directly: the provider's visibility update makes the existing non-memo block author-only for `bob`, then the client reads as `bob` and `alice`.
No SQL writes state.

Run the supplement only in the external build Job, with an isolated synthetic database and a real binary built from the supplied checkout:

```sh
python3 ../capture-supplement.py --source-root <checkout> --binary <server-binary> \
  --database-url <isolated-database-url> --output <new-capture-directory> \
  --postgres-bin <postgres-bin-directory> --head <full-source-commit> --tree <source-tree>
```

The client records the unknown-key and no-identity statuses without asserting either.
It asserts the state and settle routes' declared 200 statuses and records Keep's actual status.
The restating observation uses returned relationships: `from_ask` reaches an answered ask, and every node the decision shaped is one the ask shaped.
Words and their line breaks do not decide that relationship.

Task 29's tree-scopes capture (T) uses head commit `742768f7cd3fee43d835681eeba6590ddd0722de`, tree `0e991526043857c672171f27d894d43dedbab837` and binary SHA-256 `62bfc55e423c816fb64b682cb2505ff359cbd46aec45e26e907e11dbdb95226f`.
Its RU1 baseline build uses commit `47c4815299d1bc7a5828dbde03ce914e2ce0fe32`, tree `a6bbe464f62b38cca884aadc004764eb4a9605cf` and binary SHA-256 `e9330462091685f96dd83160459c0d22aca6fc7a97618e81512daed6932e4d15` (rebuilt in that run).
Its provider log records `--- PASS: TestNodeReadTreeScopes (70.84s)` and `--- PASS: TestNodeReadTreeDefaultMatchesRU1 (69.34s)` with zero skipped tests.
`NSCOPES-1` responses use `SeedTreeScopeFixture`, direct status updates in `child-issue-rows` and `TreeHideNode` visibility updates in `hidden-intermediate`, so they are marked `store-seeded`.
`NSCOPES-5` (W-11), `NSCOPES-14` and `NSCOPES-16` (W-04 comment windows) seed through supported routes and are marked `routes`.
Importing capture T leaves every earlier RU2, RU1 rollout and legacy-supplement file byte-for-byte unchanged.

## Captured forms

Each C row names answer files, not a future capability.
A shared answer is stored once and may supply several rows.
Every response listed here has a same-stem `.request.http` beside it; remove `.gz` before replacing `.http` with `.request.http` for the two compressed responses.
P, D, S and R identify the producer in the capture table above.
Clauses describe decoder inputs, not proved behavior.

| Row | Form or variant | Clauses | Answer files and request producer |
| --- | --- | --- | --- |
| C-01 | Default with `Dispatch-Trees: 1`: no `view`, `converted:false`, documents, document nodes, tuples, 25 nodes and 24 text trees. | R16.1–2, R7.8 | P: `answers/ru2-tree/0037-head.http`. |
| C-02 | Default without that header and without text trees. | R16.1 | P: `answers/ru2-tree/0681-head.http`. |
| C-03 | `node.parent`, not `part_of`; a context parent; replies, ask-thread comments and message replies under their exchanges with `replies_to_block`; case Y; a block id reused across documents. Case-Y `spec#r1`, `spec#d1`, `verification-md#same` and `plan-md#same` remain under the issue. | R16.2–3, R16.6–8, R3.1–2, R3.4–5, R12.5 | P: `answers/ru2-tree/0037-head.http`. |
| C-04 | Deleted parent with `deleted_at`, `deleted_by`, `state:"live"` and empty text. | R16.2, R12.14 | P: `answers/ru2-tree/0039-head.http`. |
| C-05 | Hidden parent; child names the nearest visible ancestor without a marker. Store-seeded visibility. | R16.2, R18.22, R18.25 | P: `answers/ru2-tree/0041-head.http` (`store-seeded`). |
| C-06 | `author:[]` and `made_at:null` on blocks, not child issues. | R19.2 | P: `answers/ru2-tree/0220-head.http.gz`, `answers/ru2-tree/0221-head.http.gz`. |
| C-07 | Byte-bound pages: 1,646 nodes with `remaining:957`, then 957 nodes; more than 50 siblings across the boundary. | R16.21–22, R16.24–25 | P: `answers/ru2-tree/0220-head.http.gz`, `answers/ru2-tree/0221-head.http.gz`. |
| C-08 | Node cap 7: first page has 7 nodes and `remaining:18`; last page has 4 nodes and no cursor. | R16.21, R16.24–25 | P: `answers/ru2-tree/0225-head.http`, `answers/ru2-tree/0228-head.http`. |
| C-09 | First pages of the newest and an older comment window; older window returns the issue as `role:"context"`. | R16.23, R16.25 | P: `answers/ru2-tree/0681-head.http`, `answers/ru2-tree/0710-head.http`. |
| C-10 | `413 TREE_NODE_TOO_LARGE`, its cursor and continuation. | R16.26 | P: `answers/ru2-tree/0750-head.http`, `answers/ru2-tree/0751-head.http`. |
| C-11 | `413 TREE_NODE_CONTEXT_TOO_LARGE`, its cursor and continuation. | R16.26 | P: `answers/ru2-tree/0760-head.http`, `answers/ru2-tree/0761-head.http`. |
| C-12 | `400 INVALID_QUERY`: one whole response for each of 20 distinct error texts. The detail table below maps each response to its request. | R16.26–27, R16.16, R16.18 | S: `answers/ru2-client/0052-criterion-not-served.http`, `answers/ru2-client/0053-plan-not-served.http`. P: `answers/ru2-tree/0181-head.http`, `0185-head.http`, `0187-head.http`, `0192-head.http`, `0195-head.http`, `0198-head.http`, `0199-head.http`, `0200-head.http`, `0201-head.http`, `0202-head.http`, `0203-head.http`, `0204-head.http`, `0206-head.http`, `0210-head.http`, `0212-head.http`, `0213-head.http`, `0214-head.http`, `0216-head.http` (all in `answers/ru2-tree/`). |
| C-13 | No-route `404 NOT_FOUND`, with the route-list hint. | R16.26 | R: `answers/ru1-rollout/0036-baseline.http`. |
| C-14 | RU1 baseline and RU2 head answering the same default request without `view`. The comparison preserves membership, order and retained fields, not byte identity. | R16.1, R16.19 | D: `answers/ru2-default/0045-baseline.http`, `answers/ru2-default/0046-head.http`. |
| C-15 | Spec, Verification and Decisions echo the requested `view`; selected nodes have role `query`, other nodes `context`. | R16.16, R16.19 | S steps `spec-0`, `verification-0`, `decisions-0`: `answers/ru2-client/0027-spec-0.http`, `answers/ru2-client/0028-verification-0.http`, `answers/ru2-client/0029-decisions-0.http`. |
| C-16 | Two requirements, each served by two checks, with `checks`. | R5.5, R16.16 | S: `answers/ru2-client/0027-spec-0.http`, `answers/ru2-client/0028-verification-0.http`. |
| C-17 | The check member: `text_sha256`, `changed_version`, `compared_with`, `compared_nothing`, `pass_stands`. | R5.5, R15.8 | S: `answers/ru2-client/0028-verification-0.http`. |
| C-18 | One descendant check `WIRE-2/verification-md#c1`, under its child issue, with `issue`, `read_only:true` and serves tuples to both parent requirements. Own and child checks reuse block id `c1` but retain distinct store ids. | R16.4–5, R15.7, R15.9, R12.5 | S: `answers/ru2-client/0028-verification-0.http`. |
| C-19 | Results under checks, including verdict, counts, screenshots, check version/hash, standing, currency and moved-word fields: own pass and descendant failure with `issue` and `read_only`. | R5.1, R5.5, R12.4, R15.8 | S: `answers/ru2-client/0028-verification-0.http`, `answers/ru2-client/0045-kind-result-0.http`. |
| C-20 | Child issue as captured: kind `issue`, role `tree`, under `WIRE-1`, with its issue key, read-only flag and creator author. This is the pre-repair shape. | R14.12; input to R16.14 | S: `answers/ru2-client/0037-kind-issue-0.http`. |
| C-21 | Route-written standing nodes: lenses under a requirement and the spec artifact; findings under a lens; pre-mortem risk with early warning/prevention; issue constraint; `has_kind`, `prevented_by`, `constrained_by` and `lens_kind` context. | R14.1, R14.3–4, R14.8–9 | S: `answers/ru2-client/0038-kind-lens-0.http`, `answers/ru2-client/0036-kind-finding-0.http`, `answers/ru2-client/0046-kind-risk-0.http`, `answers/ru2-client/0034-kind-constraint-0.http`. |
| C-22 | All 17 declared kind selectors. `callout` selects the memo alone; `plan_role` and `prose` return no nodes. | R16.16 | S: the 17 `answers/ru2-client/0030-kind-ask-0.http` through `0046-kind-risk-0.http` files, enumerated below. |
| C-23 | The 17-kind and 13-kind conversation unions. Both omit the non-memo callout, so neither is a Graph or Conversation scope response. | Inputs only; no clause proved | S: `answers/ru2-client/0047-graph-kinds-0.http`, `answers/ru2-client/0048-conversation-kinds-0.http`. |
| C-24 | Non-memo callout in the default answer, absent from each selector and union above. | R16.11–12 | S step `default-0`: `answers/ru2-client/0026-default-0.http`. |
| C-25 | Whole cap-5 chains: 17-kind union over six pages (remaining 24, 19, 14, 9, 4, null), Verification over three pages and results over two. Context arrives on first reference; context-inclusive concatenation need not equal uncapped order. | R16.21, R16.24–25, R5.6 | S: `answers/ru2-client/0055-paged-graph-kinds-0.http` through `0060-paged-graph-kinds-5.http`; `0061-paged-verification-0.http` through `0063-paged-verification-2.http`; `0064-paged-results-0.http`, `0065-paged-results-1.http` (all in `answers/ru2-client/`, enumerated below). |
| C-26 | Own check at `state:"proposed"`, set through the supported state route, with its check member (`apitest/tree_kind_rows.go:88` at the captured head). | R18.1, R18.3, R18.6 | P: `answers/ru2-tree/0077-head.http`. |
| C-27 | Agent decisions awaiting review: `waiting_review:true`, `kind:"agent"`, session author with `origin.session_title`, and session context node. Store-seeded times. | R19.1, R19.12, R19.16 | P: `answers/ru2-tree/0069-head.http` (`store-seeded`). |
| C-28 | Store-seeded `shaped` tuple from decision to requirement; tuple form only, no restating-rule proof. | R19.1 | P: `answers/ru2-tree/0065-head.http` (`store-seeded`). |

### Query-error requests (C-12)

Each numeric P filename is under `answers/ru2-tree/`; the two named S files are under `answers/ru2-client/`.
The same-stem requests retain the actual query bytes, including invalid and repeated parameters and the captured cursors.

| File | Producer | Error text |
| --- | --- | --- |
| `0181-head.http` | P, sequence 181 | `kind filters the read with no view and no v` |
| `0185-head.http` | P, sequence 185 | `v names a version of a view's query node: give view beside it` |
| `0187-head.http` | P, sequence 187 | `v must be a version number, from 1 to 2147483647` |
| `0192-head.http` | P, sequence 192 | `v selects historical content, which this route does not serve` |
| `0195-head.http` | P, sequence 195 | `version is not a tree query parameter` |
| `0198-head.http` | P, sequence 198 | `view is given once` |
| `0199-head.http` | P, sequence 199 | `v is given once` |
| `0200-head.http` | P, sequence 200 | `version is given once` |
| `0201-head.http` | P, sequence 201 | `cursor is given once` |
| `0202-head.http` | P, sequence 202 | `comments_before is given once` |
| `0203-head.http` | P, sequence 203 | `session is given once` |
| `0204-head.http` | P, sequence 204 | `cursor is no cursor a page of the tree answered: read the first page again` |
| `0206-head.http` | P, sequence 206 | `comments_before must be <made_at>,<id>: the made_at (RFC 3339, in UTC, with microseconds) and the id of a comment, as the read that named it answers it` |
| `0210-head.http` | P, sequence 210 | `cursor was answered for another view or kind filter: read the first page again` |
| `0212-head.http` | P, sequence 212 | `cursor was answered beside comments_before "" and the request gives "2026-01-03T00:00:00.000000Z,ab0a164e-e3f7-495f-8263-e87350eb46e9": send it back beside the comments_before its page was read with` |
| `0213-head.http` | P, sequence 213 | `cursor was answered to another reader: read the first page again` |
| `0214-head.http` | P, sequence 214 | `cursor belongs to another issue: read the first page again` |
| `0216-head.http` | P, sequence 216 | `cursor's legacy sources changed: read the first page again` |
| `0052-criterion-not-served.http` | S, sequence 52 | `kind "criterion" is no kind the read tells apart: give one in each kind= of ask, callout, check, decision, plan_role, plan_task, reading, requirement, comment, message, issue, lens, risk, constraint, result, finding, prose` |
| `0053-plan-not-served.http` | S, sequence 53 | `view must be spec, verification or decisions; plan is not served` |

### Kind-selector requests (C-22)

Every file below is under `answers/ru2-client/` and was sent by the client step with the same label as its filename after the sequence.

| File | Query | Client step |
| --- | --- | --- |
| `0030-kind-ask-0.http` | `kind=ask` | `kind-ask-0` |
| `0031-kind-callout-0.http` | `kind=callout` | `kind-callout-0` |
| `0032-kind-check-0.http` | `kind=check` | `kind-check-0` |
| `0033-kind-comment-0.http` | `kind=comment` | `kind-comment-0` |
| `0034-kind-constraint-0.http` | `kind=constraint` | `kind-constraint-0` |
| `0035-kind-decision-0.http` | `kind=decision` | `kind-decision-0` |
| `0036-kind-finding-0.http` | `kind=finding` | `kind-finding-0` |
| `0037-kind-issue-0.http` | `kind=issue` | `kind-issue-0` |
| `0038-kind-lens-0.http` | `kind=lens` | `kind-lens-0` |
| `0039-kind-message-0.http` | `kind=message` | `kind-message-0` |
| `0040-kind-plan_role-0.http` | `kind=plan_role` | `kind-plan_role-0` |
| `0041-kind-plan_task-0.http` | `kind=plan_task` | `kind-plan_task-0` |
| `0042-kind-prose-0.http` | `kind=prose` | `kind-prose-0` |
| `0043-kind-reading-0.http` | `kind=reading` | `kind-reading-0` |
| `0044-kind-requirement-0.http` | `kind=requirement` | `kind-requirement-0` |
| `0045-kind-result-0.http` | `kind=result` | `kind-result-0` |
| `0046-kind-risk-0.http` | `kind=risk` | `kind-risk-0` |

### Whole page chains (C-25)

Every file below is under `answers/ru2-client/`.
The client sends the first request for each chain, then follows the preceding response's cursor without changing it.
The corresponding request files retain each exact cursor.

| File | Client step | Nodes | Remaining |
| --- | --- | --- | --- |
| `0055-paged-graph-kinds-0.http` | `paged-graph-kinds-0` | 5 | `24` |
| `0056-paged-graph-kinds-1.http` | `paged-graph-kinds-1` | 5 | `19` |
| `0057-paged-graph-kinds-2.http` | `paged-graph-kinds-2` | 5 | `14` |
| `0058-paged-graph-kinds-3.http` | `paged-graph-kinds-3` | 5 | `9` |
| `0059-paged-graph-kinds-4.http` | `paged-graph-kinds-4` | 5 | `4` |
| `0060-paged-graph-kinds-5.http` | `paged-graph-kinds-5` | 4 | `null` |
| `0061-paged-verification-0.http` | `paged-verification-0` | 5 | `6` |
| `0062-paged-verification-1.http` | `paged-verification-1` | 5 | `1` |
| `0063-paged-verification-2.http` | `paged-verification-2` | 1 | `null` |
| `0064-paged-results-0.http` | `paged-results-0` | 5 | `1` |
| `0065-paged-results-1.http` | `paged-results-1` | 1 | `null` |

## Supplement, Task 29 scopes and pending capabilities

Each W row keeps its fixed identifier when a capture replaces a wait.
Staged rows (W-04, W-06 and W-21) list their captured Task 29 answer files and note the remaining RU3 Plan stage; uncaptured rows (W-07, W-08, W-09, W-16, W-19 and W-20) name only the capture they wait for.
A recorded refusal does not supply the requested successful form.
Supplier status alone cannot resolve a row; the carrying commit's capture must show it.
A gap-evidence file resolves no row.

| Row | Form | Clauses | Answer files or waits for |
| --- | --- | --- | --- |
| W-01 | Explicit Conversation and Graph scope answers and matching view echoes. | R16.1, R16.11, R16.19 | T: `answers/task29-scopes/0082-head.http`, `0083-head.http` (`/api/v1` and `/api/v2` `view=conversation`); `0084-head.http`, `0085-head.http` (`/api/v1` and `/api/v2` `view=graph`) (`store-seeded`). |
| W-02 | Explicit `memo:true` mark. | R16.12 | T: `answers/task29-scopes/0082-head.http`, `0083-head.http`, `0084-head.http`, `0085-head.http`, `0651-head.http`, `0655-head.http`, `0661-head.http`, `0666-head.http`, `0670-head.http`, `0676-head.http` (`NSCOPES-1/spec#memo` carries `memo:true`; `store-seeded`). |
| W-03 | Child status and empty child author list. | R16.14 | T: `answers/task29-scopes/0082-head.http`, `0083-head.http`, `0084-head.http`, `0085-head.http` (`triage`), `0046-head.http` (`in_progress`), `0050-head.http` (`done`); child issue rows carry `status` and `author:[]` (`store-seeded`). |
| W-04 | Filter counts on both scopes' first comment page and every `frame=1` filter page. | R16.16 | Non-Plan stage captured — T: `answers/task29-scopes/0082-head.http`, `0083-head.http`, `0084-head.http`, `0085-head.http`, `0101-head.http`, `0102-head.http` (`store-seeded`), `0410-head.http`, `0411-head.http`, `0619-head.http`, `0620-head.http` (`routes`; first comment window carries `counts`, older window omits `counts`), and `frame=1` filter pages `0651-head.http`, `0655-head.http`, `0661-head.http`, `0666-head.http`, `0667-head.http`, `0670-head.http`, `0676-head.http` (`store-seeded`). Plan stage (`counts.plan` and `view=plan&frame=1`) still waits for RU3's carrying head. |
| W-05 | `/api/v2` tree responses, `400 QUERY_KEY_UNKNOWN`, RU1's Graph request answer and RU1's no-route `/api/v2` response. | R16.26 | T: `answers/task29-scopes/0083-head.http`, `0085-head.http` (`/api/v2` scopes), `0666-head.http`, `0667-head.http`, `0670-head.http`, `0676-head.http` (`/api/v2` framed filters), `0086-head.http` (`400 QUERY_KEY_UNKNOWN`), `0087-baseline.http` (RU1 `200` to `?view=graph` omitting `view` echo), `0088-baseline.http` (RU1 `404 NO_ROUTE` to `/api/v2/issues/NSCOPES-1/tree?view=graph`) (`store-seeded`). |
| W-06 | Descendant plan tasks and two issues' tasks with one block id. | R15.10, R16.17 | Task 29 stage captured — T: `answers/task29-scopes/0084-head.http`, `0085-head.http` (own `NSCOPES-1/plan-md#same` and descendant `NSCOPES-2/plan-md#same` sharing block id `same`, with `serves` tuple to `NSCOPES-1/spec#r1`; `store-seeded`). Full `view=plan` stage still waits for RU3's carrying head. |
| W-07 | Plan view with position, needs and each issue's half. | R16.17, R18.17 | RU3, capability-ledger row 1. |
| W-08 | Historical `view` with `v=<n>` and `404 QUERY_VERSION_NOT_FOUND`. | R16.18 | Capability-ledger row 1 and its historical capture. |
| W-09 | Criterion kind selector and criterion nodes. | R15.1–4 | Task 24, capability-ledger row 5, then its capture. |
| W-10 | Complete Graph scope including a non-memo callout. | R16.11, R12.2, R12.4 | T: `answers/task29-scopes/0084-head.http`, `0085-head.http` (complete Graph scope including non-memo callout `NSCOPES-1/spec#not-memo` beside marked memo `NSCOPES-1/spec#memo` and `NSCOPES-1/spec#outer`; `store-seeded`). |
| W-11 | Retracted results, results against older words and a grandchild-recorded result. | R5.5, R15.8 | T: `answers/task29-scopes/0077-head.http` (`routes`; `NSCOPES-6/verification-md#cx` carries a retracted pass, a failure against older check words with `check_words_moved:true` and `currency:"older"`, and a grandchild `NSCOPES-7` recorded pass). |
| W-12 | Visible issue below a hidden issue. | R18.25 | T: `answers/task29-scopes/0696-head.http` (`store-seeded` visibility; hidden child `NSCOPES-2` is omitted and visible grandchild `NSCOPES-4` stands under `NSCOPES-1`). |
| W-13 | Unknown issue key (`404 NOT_FOUND`) and no-identity refusal (`401 NO_IDENTITY`), as actually recorded. | R16.26 | L steps `unknown-key`, `no-identity`: `answers/legacy-supplement/0004-unknown-key.http`, `answers/legacy-supplement/0005-no-identity.http`. |
| W-14 | Settled and overtaken states, read after the supported settle/state writes. | R18.7, R18.10–12, R18.14–16 | L steps `settled-0`, `overtaken-0`: `answers/legacy-supplement/0008-settled-0.http`, `answers/legacy-supplement/0010-overtaken-0.http`. |
| W-15 | Keep with non-null `kept`, `kept_by:"alice"` and `waiting_review:false`, after Keep received the read's text digest. | R19.17–19 | L step `kept-0`: `answers/legacy-supplement/0014-kept-0.http`. |
| W-16 | Case X: produced item returned under exchange A while its words name B. | R16.6–7, R3.1, R3.5 | Task 27's node-mode preview copy after capability-ledger rows 1, 3 and 5, then the same-shape synthetic real-server capture. |
| W-17 | Decision with `from_ask` to an answered ask; the decision and ask both have no shaped nodes. This supplies the restating input, not proof of its exclusion from a view. | R19.3–5 | L step `restating-0`: `answers/legacy-supplement/0018-restating-0.http`. |
| W-18 | Legacy author-only block, returned with `visibility:"author"` for `bob` and absent for `alice`. Store-seeded visibility; no native-writer proof. | R18.21–24 | L steps `author-visible-0`, `author-hidden-0`: `answers/legacy-supplement/0019-author-visible-0.http`, `answers/legacy-supplement/0020-author-hidden-0.http`. |
| W-19 | Converted owner and node-mode `placement_seq`. | R7.5, R7.8, R12.10 | Capability-ledger row 3 (row 2 for `If-Match`) and its capture. |
| W-20 | Author-only node made through the native writer, read by its author. | R18.21–24 | Capability-ledger rows 2 and 3 and their native capture. |
| W-21 | First `frame=1` filter page with the marked memo (member in Spec, context in the other three filters) and four totals. | R16.12, R16.16, R17.16 | Non-Plan stage captured — T: `answers/task29-scopes/0651-head.http`, `0666-head.http` (`frame=1` Spec: memo `role:"query"`), `0655-head.http`, `0670-head.http` (`frame=1` Verification: memo `role:"context"`), `0661-head.http`, `0676-head.http` (`frame=1` Decisions: memo `role:"context"`), each carrying `memo:true` beside `counts` (`store-seeded`). Plan stage (`view=plan&frame=1`) still waits for RU3's carrying head. |

## The oracle files

Provider manifests and source oracles are under `oracles/ru2-tree/`, `oracles/ru2-default/` and `oracles/task29-scopes/`.
They record the real seed identities rather than a second response built for the decoder.
The client seed and store oracles are under `oracles/ru2-client/`, along with the three independent results/coverage reads and their requests.

| File | Producer |
| --- | --- |
| `oracles/ru2-client/0049-own-result-oracle.http` | S step `own-result-oracle`, sequence 49; `/api/v1/issues/WIRE-1/results` |
| `oracles/ru2-client/0050-child-result-oracle.http` | S step `child-result-oracle`, sequence 50; `/api/v1/issues/WIRE-2/results` |
| `oracles/ru2-client/0051-coverage-oracle.http` | S step `coverage-oracle`, sequence 51; `/api/v1/issues/WIRE-1/coverage` |
| `oracles/ru2-client/seed-oracle.json` | Client `seed-oracle`; supported-route seed and recorded store observation |
| `oracles/ru2-client/store-oracle.json` | Client `store-oracle`; supported-route seed and recorded store observation |
| `oracles/ru2-default/default-ru1-selection-candidates-fixture.json` | `TestNodeReadTreeDefaultMatchesRU1` seed observation |
| `oracles/ru2-tree/legacy-comments-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-hidden-parent-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-kind-ask-thread-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-kind-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-large-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-node-bound-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-query-errors-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-removed-parent-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-skeleton-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-small-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-views-descendant-scope-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-views-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-views-human-text-thread-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/ru2-tree/legacy-wide-fixture.json` | `TestNodeReadTree` seed observation |
| `oracles/legacy-supplement/seed-oracle.json` | L: source requests and their synthetic write-receipt identities, before the store-seeded visibility step. |
| `oracles/legacy-supplement/visibility-write.json` | L: the final store-seeded visibility update's returned node, visibility and author. |
| `oracles/task29-scopes/scopes-source-oracle.json` | T: `TestNodeReadTreeScopes` seed observation recording synthetic `NSCOPES` identities. |

## Import-time check

Run `../check-tree-read-import.py` manually for an import, with required paths to the private source inputs supplied as arguments:

```sh
python3 ../check-tree-read-import.py --fixtures . \
  --ru2-evidence <ru2-evidence-archive> --ru2-index <ru2-compact-index> \
  --ru1-evidence <ru1-evidence-archive> --supplement-evidence <legacy-supplement-archive> \
  --task29-evidence <task29-scopes-evidence-archive>
```

The script compares whole uncompressed files with the captured originals, body hashes with the response index or run record, and each captured head with the run's recorded health answer.
It checks complete inventory coverage and rejects private values or request credentials.
Use `--control` once to check a temporary copy with one body byte changed.
Neither the script nor the provenance inventory is registered as a permanent test, and no test pins these files or their hashes.
The import's output belongs in the change's review record, not in this directory.
