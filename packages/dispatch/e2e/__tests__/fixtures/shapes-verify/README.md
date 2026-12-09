# Answers of a `ci` stack for the verify rows

`e2e/__tests__/shapes-verify.test.ts` runs the reads of `bun run shapes:verify` (`e2e/shapes/verify.ts`) against a stand-in that answers each read only verify makes from these files, and each read the census makes too from `../shapes-census/`, the census's answers of production.

Each file but the two subjects files is one answer of the harness's Dispatch to one GET, captured on 2026-12-06 at 05:46:37Z from one stack of the browser harness on the `ci` shape, at the commit 893d0876e905dcd92f481cf8e5b1b5f8cddb54de, with the harness's agent bearer, and then reduced by a jq filter that keeps only the fields verify reads.
The filter's output is the file, byte for byte.
`subjects.json` is that stack's subjects file, laid out by the repository's formatter (biome) and otherwise unedited, and `subjects-empty.json` the one a stack on the `empty` shape wrote, unedited.
The `ci` shape's text is the seed's own, and the files name no person but the harness's `alice` and `bob`.

The `ci` stack, started from `packages/dispatch` with `$scratch` a directory of the run's own, and stopped with a SIGTERM once the answers were captured:

```bash
(umask 077 && DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SHAPE=ci exec bun e2e/harness-up.ts > "$scratch/exports.sh") &
# wait for its last line, `export DISPATCH_E2E_REUSE_SERVERS=1`, then
. "$scratch/exports.sh"
```

Each file was captured and reduced by the line of this script that names it, run in this directory:

```bash
base="http://127.0.0.1:$DISPATCH_E2E_PORT"
# capture <file> <path?query> <jq filter>: one GET of the stack's /api/v2/<path?query>, reduced.
capture() {
  curl -fsS -H 'Authorization: Bearer e2e-token' "$base/api/v2/$2" -o "$scratch/$1.json"
  jq "$3" "$scratch/$1.json" > "$1.json"
}

cp "$DISPATCH_E2E_SHAPE_SUBJECTS" subjects.json
spec=$(jq -r .spec_artifact_id subjects.json)
capture subject-comments 'issues/SHAPE-1/comments?limit=200' '{total, limit, offset, items: [.items[] | {body}]}'
capture subject-block-asks "asks?limit=1&source=artifact:$spec" '{total, limit, offset}'
capture subject-spec 'issues/SHAPE-1/artifacts?include=text&slug=spec' '{total, limit, offset, items: [.items[] | {kind, slug, primary, markdown}]}'
capture reader-waiting-asks 'asks?limit=200&state=open&waiting_on=alice' '{total, limit, offset, items: [.items[] | {issue_key}]}'
capture copy-comments 'issues/SHAPE-5/comments?limit=200' '{total, limit, offset, items: [.items[] | {id, reply_to}]}'
capture copy-messages 'issues/SHAPE-5/messages?limit=200' '{total, limit, offset, items: [.items[] | {author}]}'
capture day-events 'events?limit=1000&sort=-id' '{total, limit, offset, items: [.items[] | {id, created_at, actor}]}'
```

`subjects-empty.json` was written by the command itself, from `packages/dispatch`, which exited 0 with each of the `empty` shape's 66 kinds equal:

```bash
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SHAPE=empty bun run shapes:verify --shape empty --subjects e2e/__tests__/fixtures/shapes-verify/subjects-empty.json
```

Then `bunx biome format --write packages/dispatch/e2e/__tests__/fixtures/shapes-verify`, from the repository's root, laid out `subjects.json`, its `block_ids` on one line, and left every other file as it was.

What the stand-in answers with each:

- A read that names a key is answered by the key `subjects.json` names: A is `SHAPE-1`, its spec's artifact the id the file names, and the reader `alice`.
  `copy-comments.json` and `copy-messages.json` are `SHAPE-5`'s, the copy of INFRA-663, and they answer each of the three copies.
- `day-events.json` is the newest page of the log: ids 1501 down to 502, 1,000 of the 1,258 events of the day (2026-12-31), each with a session of the roster as its actor.
  The stand-in's log is that page alone, so a count of the day's events from it reads 1,000; the row on where the count stops adds one event below it.
- Every other read is answered from `../shapes-census/`, whatever key it names: the INFRA-1196-shaped issue's artifacts, checks, children, asks, comments and messages; each copy's artifacts, children and asks; A's asks; the projects, P from the largest project's two files and every other project and M from the second largest's; the open asks; the roster; and the priorities.
