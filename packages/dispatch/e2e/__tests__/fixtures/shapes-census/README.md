# Answers of production for the census's rows

`e2e/__tests__/shapes-census.test.ts` runs the census of production (`e2e/shapes/census.ts`) against a stand-in that answers each read from these files.
Each file is one answer of production's Dispatch to one GET, captured on 2026-12-06 from 02:05:01Z to 02:05:06Z with an agent's bearer, and then reduced by a jq filter that keeps only the fields the census reads.
The filter's output is the file, byte for byte.

The reductions:

- A person is written `person-<n>`, numbered in the order the answer first names each.
- A project key is written `KEY-<n>`, where `n` is the project's place in `projects.json`.
- A program other than `dispatch` is written `program-<n>`, where `n` is its place in the deploys answer.
- A comment's anchor, which holds the text it quotes, is written `{}`.
- A list read with `limit=1` keeps its `total`, `limit` and `offset` alone, since the census reads its `total`.

Each file was captured and reduced by the line of this script that names it, with `$scratch` a directory of the run's own:

```bash
# capture <file> <path?query> <jq filter>: one GET of production's /api/v2/<path?query>, reduced.
capture() {
  curl -fsS -H @<(printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")") "$DISPATCH_URL/api/v2/$2" -o "$scratch/$1.json"
  jq "$3" "$scratch/$1.json" > "$1.json"
}

total='{total, limit, offset}'
capture deploys 'deploys?repo=cybermonklabs/legion' '{total, limit, offset, items: [.items | to_entries[] | {program: (if .value.program == "dispatch" then "dispatch" else "program-\(.key + 1)" end), commit: .value.commit, deployed_at: .value.deployed_at}]}'
capture projects 'projects?limit=200' '{total, limit, offset, items: [.items | to_entries[] | {key: "KEY-\(.key + 1)"}]}'
# The largest project, KEY-10 of projects.json, and the second largest, KEY-23.
capture project-issues-largest 'projects/INFRA/issues?limit=1' "$total"
capture project-open-issues-largest 'projects/INFRA/issues?limit=1&open=true' "$total"
second_largest=$(jq -r '.items[22].key' "$scratch/projects.json")
capture project-issues-other "projects/$second_largest/issues?limit=1" "$total"
capture project-open-issues-other "projects/$second_largest/issues?limit=1&open=true" "$total"
capture asks-open 'asks?limit=200&state=open' '(reduce (.items[] | .waiting_on_person | select(. != null)) as $p ([]; if index([$p]) then . else . + [$p] end)) as $people | {total, limit, offset, items: [.items[] | .waiting_on_person as $p | {waiting_on, waiting_on_person: (if $p == null then null else "person-\(($people | index([$p])) + 1)" end)}]}'
capture agents 'agents?limit=1' "$total"
capture priorities 'priorities?limit=1' "$total"
capture events-before-midnight 'events?after=2003405&limit=200' '{total, limit, offset, items: [.items[] | {id, created_at}]}'
capture events-after-midnight 'events?after=2003605&limit=200' '{total, limit, offset, items: [.items[] | {id, created_at}]}'
artifacts='{total, limit, offset, items: [.items[] | {kind, primary, role} + (if has("blocks") then {blocks: [.blocks[] | {type}]} else {} end)]}'
capture issue-artifacts-0 'issues/INFRA-7690/artifacts?include=blocks&limit=20' "$artifacts"
capture issue-artifacts-20 'issues/INFRA-7690/artifacts?include=blocks&limit=20&offset=20' "$artifacts"
capture issue-artifacts-40 'issues/INFRA-7690/artifacts?include=blocks&limit=20&offset=40' "$artifacts"
capture issue-checks 'issues/INFRA-1196/checks?limit=1' "$total"
capture issue-children 'issues?limit=1&parent=INFRA-1196' "$total"
capture issue-asks-all 'issues/INFRA-1196/asks?limit=1&state=all' "$total"
capture issue-asks-answered 'issues/INFRA-1196/asks?limit=1&state=answered' "$total"
capture issue-asks-resolved 'issues/INFRA-1196/asks?limit=1&state=resolved' "$total"
comments='{total, limit, offset, items: [.items[] | {reply_to, anchor: (if .anchor == null then null else {} end)}]}'
capture issue-comments-0 'issues/INFRA-1196/comments?limit=200' "$comments"
capture issue-comments-200 'issues/INFRA-1196/comments?limit=200&offset=200' "$comments"
capture issue-comments-400 'issues/INFRA-1196/comments?limit=200&offset=400' "$comments"
capture issue-comments-total 'issues/INFRA-663/comments?limit=1' "$total"
capture issue-messages 'issues/INFRA-1196/messages?limit=1' "$total"
capture issue-decisions 'issues/INFRA-3149/decisions?limit=1' "$total"
```

What the stand-in answers with each:

- The answers of one route hold no key, so the stand-in answers every issue's read of that route with them: the INFRA-1196-shaped issue's and each copy's.
- `GET /api/v2/projects/{key}/issues` answers KEY-10 from the largest project's two files and every other project from the second largest's.
- The census reads INFRA-1196's artifacts and each copy's 20 to a page with their blocks: 35, 9, 4 and 1 pages on 2026-12-06, INFRA-3149's holding more than 45,000 blocks.
  The stand-in answers every issue's artifacts from INFRA-7690's three pages instead: 42 artifacts, its spec, its Verification document, its plan, 27 other documents and 12 files, 766 blocks in all.
- INFRA-1196 holds no decisions.md, so the census reads no decisions of it.
  `issue-decisions.json` is INFRA-3149's, whose decisions.md held 23 sections, and the row that reads it gives the stand-in a copy of the first artifacts page in which one document is a decisions.md.
- The event log of the stand-in is the two pages of `GET /api/v2/events`, events 2003406 to 2003805, which cross the UTC midnight that began 2026-12-04.
  The event of id 2003615 is dated 2026-12-03T23:59:59.533844Z, and the events of ids 2003606 to 2003614 are dated on 2026-12-04, so an event stands above events of a later date.
  The stand-in answers `after={id}&limit=<n>` and `limit=1&sort=-id` from those 400 events, as the route pages its log by id.

Of the last 7 UTC midnights before the capture, 2026-11-30 to 2026-12-06, only the one that began 2026-12-04 showed such an event among the 3,000 events around it.
