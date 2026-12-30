# Skill evidence in the Timeline

The Skills tab reads evidence for the selected session and host at the Timeline generation's observation cutoff.
By default, `GET /api/timeline/skills` counts calls in `[from, to)` and reports earlier reads separately.
`period=window` limits timed calls and reads to `[from, to)`.
The default and window responses include usable offer captures dated before `to`, including captures before `from`, when the retained versions establish the inventory.
`period=before` counts calls and returns reads that started before `from`, with no offer inventory.
The count uses the latest provable committed version of each call and excludes records removed by a committed file reset.
A count of `0` means the retained committed evidence contains no calls that start in the count interval.
A surviving row outside the cutoff can come from an append or a replacement.
If the store could have lost a committed call in a UTC month that affects the requested evidence, the count is unknown unless the retained call and the latest committed session touch establish its version.
The receipt's `transcripts` entry for the selected host reports its import coverage at that cutoff.
The tab uses that entry to report the selected host's import boundary or hold, and keeps verified reads visible.
The tab reports no calls or Not observed only when transcript coverage for the selected host is complete.
When the count is `null`, one skill coverage entry names the selected host and gives the reason for the count in `detail`.

- `skill transcript absent` means the store has no session row for that host and session.

- `skill transcript loading` means a retained session row, or a call row in the requested evidence period, belongs to a batch outside the commit cutoff.
  An earlier pending call makes the default request incomplete because the default includes earlier skill evidence.
  It also covers a load held in the selected generation or active during the read.
  A load that closes after the generation was published still leaves that generation's count and offer inventory unknown.

- `skill transcript changed` means a reset is visible in a batch outside the cutoff or the transcript was invalidated at or after the cutoff.

- `skill transcript replaced` means the store cannot prove all relevant call versions at the cutoff.

- `skill call time unknown` means a retained call has no recorded start time and cannot be placed in any requested period.

- `skill transcript coverage unknown` means the selected generation has no known transcript coverage for that host.

The receipt reports a changed transcript first, then a host hold or dated pending call, then a missing or loading session row, then replacement, then unknown call time, then unknown host coverage.
A loading reason can also report replacement when both affect the same count.
A loading transcript can still show confirmed reads from committed records, with an unknown count and offer inventory.
When call timing is the only gap, the response keeps confirmed dated reads and any verified offer inventory.
Undated calls have no entries in the timed read lists.
An unknown count means the read lists can be incomplete.
The `skill transcript changed` state clears the affected session's skill evidence.
An import can remove file rows before writing a per-file reset marker.
The reader checks for open batches on the selected host before and after reading evidence, and checks whether a load started during the read.
A load marker written after the cutoff closes the batch while its contents stay outside the cutoff.
The check uses the load starts and markers visible to the answering store replica.
The Timeline's selected session supplies its worker role when available.
An absent role stays unknown.

`GET /api/timeline/skill-subagents` lists direct children by role and session ID, up to 20 per page.
Both lists include direct children that began before `to` or have no recorded start.
They include children that finished before `from`.
An issue-backed list reads the latest committed issue link for each child key whose version history has no surviving row outside the cutoff.
An experiment list reads the latest retained committed session row.
When a later row also survives, the retained row needs a matching latest committed session touch to establish the link.
A later session row or a visible reset can leave a parent's child list incomplete even if the surviving row names a different parent.
The `total` counts the matching children before pagination, even on a page with no rows.
The `skill subagents replaced` coverage entry reports that the list could be missing children while retaining its confirmed links and total.
For either source, a missing host import boundary or a boundary before `to` leaves the list incomplete.
A boundary at `to` covers the window.
When host coverage is incomplete or a child batch is pending, verified children stay visible with a `skill subagents loading` entry.
A partial experiment list carries the parent's transcript reason when the store can establish it.
A load held in the selected generation or active during the read makes a missing parent transcript unprovable.
When an incomplete list has no confirmed children, the route returns HTTP 409 without a total.
A parent transcript refusal takes precedence when its reason is established, and the detail can name other causes that affect the list.
The error code is `skill_subagents_replaced` for replacement uncertainty and `skill_subagents_loading` for other incomplete child coverage.
To open a descendant, supply its immediate parent from the list.
The endpoints follow verified links on the selected host to a direct member of the selected issue or experiment.
An issue request follows retained, nondeleted links in that issue's map, and an experiment request follows retained committed transcript links.
An issue chain can also reach a session verified through that issue's workflow visits on the same host and window.
When replacement leaves a verified parent's list incomplete, both detail routes return the same generic `409 skill_subagents_replaced` for any unproved child ID under that parent.
An open host load can similarly produce a generic `409 skill_subagents_loading`.
An intact committed link to a different parent, an intact issue tombstone or a committed child start at or after `to` returns `404 session_not_in_scope`.
A request with the wrong host or an unverified ancestor also returns `404 session_not_in_scope`.
An issue or experiment outside the selected scope gets its own 404 error.

The issue inspector's **Workflow skills** tab finds sessions named in the issue's workflow visits.
It finds sessions with verified committed transcripts that are outside the issue session map.
It keeps confirmed entries and gives a coverage notice when the store cannot prove a visit's transcript or issue-map status at the cutoff.
Only transcript batches committed before the cutoff can establish an entry.
A transcript without a start time leaves a notice when its end time does not rule out overlap with the window.
The list also reports a host load that overlaps the evidence read, or a host in the result whose load could only be checked after the read.
An unproved visit cannot establish an ancestry anchor.

## Read grammar

`server/skill-loads.fixtures.json` contains synthetic `transcripts.tool_calls` inputs and expected records.
An omitted completion field in a fixture takes the value shown in `server/skill-loads.test.ts`.

| Tool | Accepted arguments |
| --- | --- |
| `read`, `Read` | One JSON object with a string `path` or `file_path` |
| `Skill` | One JSON object with a string `skill` name |
| `bash`, `Bash`, `shell`, `exec_command` | The command string or a JSON object carrying it in `command`. `exec_command` also accepts `cmd`. |

A native URI can name a bare guide such as `skill://outline` or a qualified guide such as `skill://maple-tools/outline`.
Each name segment begins with an ASCII letter, digit, underscore or hyphen and may also contain dots after its first character.
A single optional `/SKILL.md` suffix gives the same canonical guide name.
The guide’s leaf name cannot be `SKILL.md`.
Deeper, malformed or traversing URIs produce no guide attempt.
The response keeps the canonical name and leaves the file field empty for URI reads.

A `skill://` request can open a guide file or return a resource.
The transcript keeps the rendered text and the tool’s completion status.
A resource can return the same `[Skill file: ...]` line and body as a guide.
With that capture, a complete URI result stays Unknown with `reader-not-supported`.
Activity keeps a plausible two-segment attempt even when the result text looks like a companion.
A recorded tool error can establish Failed for a standalone URI.

A native `read` result that contains only an empty-file notice or a file banner with no body gives Unknown with `result-missing` for URI reads and local paths.
A matched whole result for an explicit local `SKILL.md` path can establish Loaded.
The `:raw` selector changes the output format and still allows a whole file read.
A native directory listing at such a path stays Unknown with `reader-not-supported`.
Line selections such as `:1-20` leave a partial read and are stripped from a reported local file path.

`read` accepts semicolon lists and recorded comma or whitespace lists.
A comma between line ranges stays part of the selector.
The path-list notice can establish the requested operands and their order, including local paths with spaces.
The stored text joins the members' output with blank lines and has no record of which member produced each line.
An earlier file or resource can contain a quoted guide header, companion header or exact file error.
Activity reports plausible guide attempts in order.
Whole results without member attribution give `bundle-result-unattributed`, while missing and incomplete results keep their own reasons.
An unrelated offer stays Unknown unless a separate read establishes that a guide loaded.

The shell grammar accepts a single invocation such as `cat -- a/{x,y}/SKILL.md a/README.md`.
It also accepts a single `cd /absolute/path &&` prefix, as recorded by the shell command tool.
Relative operands in that form are reported under the named directory.
Spaces or tabs separate words.
The optional `--` ends options.
Each operand is a literal path of ASCII letters, digits, underscores, dots, slashes and hyphens, with a leading hyphen excluded.
One entire directory component in an operand may be a brace list of two or more comma-separated alternatives, each beginning with a letter, digit or underscore.
Expansion produces `a/x/SKILL.md` and `a/y/SKILL.md` in the example.
Literal non-skill files count as operands when deciding whether a failed bundle can be attributed.

The proven file readers are `cat`, `/bin/cat` and `/usr/bin/cat`.
A successful literal `cat` with several operands establishes that each path opened.
Its combined output does not give the body length of each file.
A literal `head` or `tail` command is recorded with unknown coverage.
Other command combinations are outside the grammar, as are options other than `--`, quotes, nested or unclosed braces, substitutions, globs, redirects and pipelines.
No tool text is executed.
An `exec` code cell is excluded because its success can mask failure in its `exec_command` child.

| Completion evidence | State |
| --- | --- |
| Completed call with a matched, dated, nonempty, whole result and proof of the guide's identity. A shell `cat` also needs a zero exit status. | Loaded |
| An attributable explicit tool error, file error or nonzero shell exit | Failed |
| Missing completion, result or exit status, partial output, uncertain file identity, a `Skill` launch acknowledgement, a background shell launch or an unattributed bundle or setup error | Unknown with the associated reason |
| An explicit inventory entry with no matching read and a different successful guide read on the same host and in the same session, using retained evidence up to the end of the selected window | Not observed |

Activity matches a tool result by host, session, call ID, transcript file and result line.
If no line was recorded, it uses the result only when that call and transcript file have one matching result.
The response carries the result classification and leaves the stored text in ClickHouse.
The classification detects tool truncation notices, shaken or elided results, ingest masks, ellipsis omissions, and saved previews.
A background shell call needs an end after its original result receipt.
The launch receipt confirms that the tool started the operation.
A later successful exit still needs a captured whole result.

## Offer grammar

`server/skill-offers.fixtures.json` contains synthetic `transcripts.system_prompts` payloads and expected lists.
The payload must decode to a JSON string.
It must contain one `<skills>` line followed by one `</skills>` line.
Inside the block, blank lines are permitted and every other line has the form `- name: description`.
Names contain ASCII letters, digits, underscores, dots, hyphens and slashes.
The detector returns unique names and discards the descriptions.
An empty block is a known empty list.
A digest, a prose tag mention, malformed JSON or a missing, nested or malformed block gives unknown offer coverage.

The tab lists the union of offers in proven committed captures dated before the window end.
A later capture at the same key can leave the inventory unknown when the store cannot prove the latest committed version.
An unplaced usable capture or absence of a usable capture also gives `offered: null` with a selected-host `skill offer inventory unknown` reason when the transcript is available.
An unknown inventory does not erase independently verified counts and reads.
The tab lists earlier reads separately and uses them with the in-window reads to check offers from the start of the session through the end of the window.
Both checks exclude calls started at or after the end of the window and apply transcript resets and the selected generation's commit cutoff.
An earlier attempt whose result arrived at or after the window end stays Unknown.
The evidence request reads both periods together.
If the store cannot complete that read, the tab requests the in-window reads and leaves unmatched offers unknown.
The captured inventory shows which guides were listed, including when the list was empty.
An offer ending in `/SKILL.md` can match the canonical read name or its bare name.
Offer strings contribute to display and comparison only.
When a guide has no matching read, missing offer evidence or a missing successful comparison read leaves its read status unknown.
An undated call keeps unmatched offers unknown even when the same session has a different confirmed read.
A failed or unknown read remains visible under its own state.
If a multi-file shell command fails, the result for each guide stays unknown.
A bare file name match keeps a qualified offer out of the Not observed list, because the file read may refer to that offer.

From `packages/activity`, run `env -u ACTIVITY_SKILLS_CLICKHOUSE ACTIVITY_RECORD_SKILLS_REPLACEMENT=0 bun test server/surfaces/timeline/skills.test.ts server/surfaces/timeline/skills-replacement.test.ts web/src/surfaces/timeline/inspector-tabs.test.tsx` to check the routes and tab with recorded evidence.
The default Bun timeout selects replay even if `ACTIVITY_SKILLS_CLICKHOUSE` is set.
For native verification, run `ACTIVITY_RECORD_SKILLS_REPLACEMENT=0 ACTIVITY_SKILLS_CLICKHOUSE=/path/to/clickhouse bun test --timeout=60000 server/surfaces/timeline/skills-replacement.test.ts` with the path to your ClickHouse executable.
Run `bun test server/skill-loads.test.ts server/skill-offers.test.ts` to check the grammar.
