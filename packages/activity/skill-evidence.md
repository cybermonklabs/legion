# Skill evidence in the Timeline

The Skills tab reads the selected session and its descendants on the same host.
A read remains attached to the session that made it.
The tree uses the `parent_session` field exposed by `transcripts.sessions_latest`.
For the selected generation, it reads the latest retained committed revision of that field, with an issue link as a secondary source.
The selected session stays visible. Descendants that overlap the selected window can appear below it.
An append preserves confirmed reads at the selected generation and leaves unmatched offers unknown. A later reset or invalidation leaves the affected transcript unknown.
The Timeline's selected session supplies its worker role when available, even if the transcript tree is missing.
Issue depth zero identifies a worker's own session and greater depth identifies a subagent.
The timeline describes these sessions in the selected time window.
An absent role stays unknown.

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
A line selection, such as `:1-20`, is stripped from the reported file path. A successful selection is marked Unknown with a partial-read reason because it does not establish a full guide read.
The skill URI is available when the reader used a URI.
The filesystem path is unknown in that case.

`read` accepts semicolon lists and recorded comma or whitespace lists of local paths. The path-list notice must match the requested operands before a member can be Loaded or Failed. A comma between line ranges stays part of the selector.
The detector uses the full local file header or an explicit error for the requested operand. Skill URLs use the captured order. Reference files take their own result slots, and a partial sequence of headers needs a named result to anchor it.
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

The tab lists the union of observed offers in committed captures before the end of the selected window.
The tab lists earlier reads separately and uses them with the in-window reads to check offers from the start of the session through the end of the window.
Both checks exclude calls started at or after the end of the window and apply transcript resets and the selected generation's commit cutoff. An earlier attempt whose result arrived at or after the window end stays Unknown.
If the earlier lookup fails, the tab keeps the in-window reads and leaves unmatched offers unknown.
The captured inventory shows which guides were listed, including when the list was empty.
A guide absent from a captured inventory has no recorded offer.
When a guide has no matching read, missing offer evidence or a missing successful comparison read leaves its read status unknown.
A failed or unknown read remains visible under its own state.
If a multi-file shell command fails, the result for each guide stays unknown.
A bare file name match keeps a qualified offer out of the Not observed list, because the file read may refer to that offer.

Run `bun test server/skill-loads.test.ts server/skill-offers.test.ts web/src/surfaces/timeline/inspector.test.tsx` from `packages/activity` to check both corpora, the negative-evidence rule and the inventory display.
