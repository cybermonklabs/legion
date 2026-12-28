# Skill evidence in the Timeline

The Skills tab reads evidence for the selected session and host at the Timeline generation's observation cutoff.
By default, `GET /api/timeline/skills` counts calls in `[from, to)` and reports earlier reads separately.
`period=window` limits timed calls and reads to `[from, to)`.
The default and window responses derive the offer inventory from session captures before `to`, including captures before `from`.
`period=before` counts calls and returns reads that started before `from`, with no offer inventory.
The count uses the latest retained, committed version of each call and excludes records removed by a committed file reset.
A count of `0` means the retained committed transcript at the cutoff has no calls that start in the count interval.
The receipt's `transcripts` entry for the selected host reports its import coverage at that cutoff.
When the count is `null`, one skill coverage entry names the selected host and gives the reason for the count in `detail`.

- `skill transcript absent` means the store has no session row for that host and session.

- `skill transcript loading` means a retained session row, or a call row in the requested evidence period, belongs to a batch outside the commit cutoff.
  An earlier pending call makes the default request incomplete because the default includes earlier skill evidence.

- `skill transcript changed` means a reset batch has yet to commit at the cutoff or the transcript was invalidated at or after the cutoff.

- `skill call time unknown` means a retained call has no recorded start time and cannot be placed in any requested period.
  This applies to the latest committed version of a call and to a pending version, after file resets are applied.

The receipt reports a changed transcript first, then a dated pending call in the period, then a missing or loading session row, then unknown call time.
Issue links and host coverage can remain available while the requested transcript is unavailable.
A loading transcript can still show confirmed reads from committed records, with an unknown count and offer inventory.
When call timing is the only gap, the response keeps confirmed dated reads and any verified offer inventory.
Undated calls have no entries in the timed read lists.
An unknown count means the read lists can be incomplete.
The `skill transcript changed` state clears the affected session's skill evidence.
The Timeline's selected session supplies its worker role when available.
An absent role stays unknown.

`GET /api/timeline/skill-subagents` lists direct children by role and session ID, up to 20 per page.
Both lists include direct children that began before `to` or have no recorded start.
They include children that finished before `from`.
An issue-backed list reads the retained issue map at the cutoff.
The store can remove older link versions when it merges the rows.
The reader can only use versions still retained.
The `total` counts the matching children before pagination, even on a page with no rows.
An experiment list uses retained transcript metadata.
For either source, a missing host import boundary or a boundary before `to` leaves the list incomplete.
A boundary at `to` covers the window.
When host coverage is incomplete or a child batch is pending, verified children stay visible with a `skill subagents loading` entry.
A partial experiment list also carries the parent's transcript reason when its own transcript is unavailable.
A hold can hide new links on the host while committed records still establish a count for a specific transcript.
A retained committed child row can establish the link and role while a replacement waits.
When the list has no visible children and coverage is incomplete, the route returns HTTP 409 without a total.
A parent transcript problem uses `skill_transcript_absent`, `skill_transcript_loading`, or `skill_transcript_changed`.
Incomplete child coverage uses `skill_subagents_loading`.
A finite host boundary below `to` also appears in the refusal when the parent's transcript problem determines the error code.
Both Skills endpoints return `skill_subagents_loading` when a pending transcript row names a verified experiment parent and no committed row verifies that child's link.
To open a descendant, supply its immediate parent from the list.
The endpoints follow verified links on the selected host to a direct member of the selected issue or experiment.
An issue request follows retained, nondeleted links in that issue's map, and an experiment request follows retained committed transcript links.
An issue chain can also reach a session verified through that issue's workflow visits on the same host and window.
If the chain cannot verify membership, the endpoints return `404 session_not_in_scope`.

The issue inspector's **Workflow skills** tab finds sessions named in the issue's workflow visits.
It resolves hosts from committed transcripts and shows sessions missing from the issue session map.

## Read grammar

`server/skill-loads.fixtures.json` contains synthetic `transcripts.tool_calls` inputs and expected records.
An omitted completion field in a fixture takes the value shown in `server/skill-loads.test.ts`.

| Tool | Accepted arguments |
| --- | --- |
| `read`, `Read` | One JSON object with a string `path` or `file_path` |
| `Skill` | One JSON object with a string `skill` name |
| `bash`, `Bash`, `shell`, `exec_command` | The command string or a JSON object carrying it in `command`. `exec_command` also accepts `cmd`. |

A native reader's path can be `skill://name`, `skill://pi-envoy/name`, `skill://agent-infra/name`, or a direct path ending in `/name/SKILL.md`.
A name begins with a letter, digit, underscore or hyphen and can also contain a dot after its first character.
A line selection, such as `:1-20`, is stripped from the reported file path.
A successful selection is marked Unknown with a partial-read reason because it does not establish a full guide read.
The skill URI is available when the reader used a URI.
The filesystem path is unknown in that case.

`read` accepts semicolon lists and recorded comma or whitespace lists of local paths.
The path-list notice must match the requested operands before a member can be Loaded or Failed.
A comma between line ranges stays part of the selector.
The detector uses the full local file header or an explicit error for the requested operand.
Skill URLs use the captured order.
Reference files take their own result slots, and a partial sequence of headers needs a named result to anchor it.
Missing or conflicting member evidence stays Unknown, even when the overall call succeeded.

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
A literal `head` or `tail` command is recorded with unknown coverage.
Other command combinations are outside the grammar, as are options other than `--`, quotes, nested or unclosed braces, substitutions, globs, redirects and pipelines.
No tool text is executed.
An `exec` code cell is excluded because its success can mask failure in its `exec_command` child.

| Completion evidence | State |
| --- | --- |
| Completion and explicit success, plus zero exit status and usable output for a supported shell reader | Loaded, even when no offer inventory was captured |
| A single-file read with a recorded error, including a file error in its matched tool result | Failed |
| Missing completion, result, exit status or usable shell output, a partial reader, or an unattributed failure in a bundle or a command with a `cd` prefix | Unknown with the associated reason |
| An explicit inventory entry with no matching read and a different successful guide read on the same host and in the same session, using retained evidence up to the end of the selected window | Not observed |

Activity matches a tool result by host, session, call ID, transcript file and result line.
If no line was recorded, it uses the result only when that call and transcript file have one matching result.
The response carries the result classification and leaves the stored text in ClickHouse.
For background calls, the end must be later than the original result receipt.
A completed single-file command can be confirmed by its later completion and zero exit status.
For bundles, a launch receipt alone leaves each file unknown.

## Offer grammar

`server/skill-offers.fixtures.json` contains synthetic `transcripts.system_prompts` payloads and expected lists.
The payload must decode to a JSON string.
It must contain one `<skills>` line followed by one `</skills>` line.
Inside the block, blank lines are permitted and every other line has the form `- name: description`.
Names contain ASCII letters, digits, underscores, dots, hyphens and slashes.
The detector returns unique names and discards the descriptions.
An empty block is a known empty list.
A digest, a prose tag mention, malformed JSON or a missing, nested or malformed block gives unknown offer coverage.

The tab lists the union of offers in retained committed captures dated before the end of the selected window.
A usable retained committed capture with unknown time makes the inventory unknown because it cannot be placed before the cutoff.
The tab lists earlier reads separately and uses them with the in-window reads to check offers from the start of the session through the end of the window.
Both checks exclude calls started at or after the end of the window and apply transcript resets and the selected generation's commit cutoff.
An earlier attempt whose result arrived at or after the window end stays Unknown.
The evidence request reads both periods together.
If the store cannot complete that read, the tab requests the in-window reads and leaves unmatched offers unknown.
The captured inventory shows which guides were listed, including when the list was empty.
A guide absent from a captured inventory has no recorded offer.
When a guide has no matching read, missing offer evidence or a missing successful comparison read leaves its read status unknown.
An undated call keeps unmatched offers unknown even when the same session has a different confirmed read.
A failed or unknown read remains visible under its own state.
If a multi-file shell command fails, the result for each guide stays unknown.
A bare file name match keeps a qualified offer out of the Not observed list, because the file read may refer to that offer.

From `packages/activity`, run `bun test server/surfaces/timeline/skills.test.ts web/src/surfaces/timeline/inspector.test.tsx` to check the routes and tab, and `bun test server/skill-loads.test.ts server/skill-offers.test.ts` to check the grammar.
