# Skill evidence in the Timeline

The Skills tab reads evidence for the selected session and host.
The subagent list shows direct children by role and session ID, with up to 20 per page.
Opening a child reads that session's evidence.
Child links come from the issue session map or, for experiments, the retained transcript metadata.
An append preserves confirmed reads at the selected generation and leaves unmatched offers unknown. A later reset or invalidation leaves the affected transcript unknown.
The Timeline's selected session supplies its worker role when available. An absent role stays unknown.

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

A native reader can establish a guide read through `skill://name`, `skill://pi-envoy/name`, or a direct path ending in `/name/SKILL.md`.
Both URI forms accept a `/SKILL.md` suffix and use the name before it to identify the guide.
For a URI such as `skill://example-guides/outline/SKILL.md`, the captured inventory can offer `example-guides/outline`, `example-guides/outline/SKILL.md`, or both.
The name without the suffix keeps the evidence the native reader supports.
An exact offered spelling records an Unknown attempt when Timeline cannot establish which guide the reader opened.
The literal spelling records its own Unknown attempt when the URI ends in `/SKILL.md` and the inventory offers that spelling, even when a result confirms the name without the suffix.
These Unknown attempts keep an existing completion or result reason such as `completion-missing`.
An unresolved guide and its literal spelling otherwise use `guide-path-unresolved`.
A recognized qualified guide that the path split misses uses `bundle-result-unattributed`.

For a historical read from an unresolved namespace, the Timeline reports Unknown for each exact spelling that was offered and omits the read when neither was offered.
The captured offer identifies the requested spelling, and a guide-shaped header can match more than one request.

A name begins with a letter, digit, underscore or hyphen and can also contain a dot after its first character.
A line selection such as `:1-20` is stripped from the reported file path. An otherwise confirmed read with a line selection is marked Unknown with a partial-read reason because it covers only part of the guide.
The skill URI is available when the reader used a URI.
The filesystem path is unknown in that case.

`read` accepts semicolon lists and recorded comma or whitespace lists of local paths. The path-list notice must match the requested operands before a member can be Loaded or Failed. A comma between line ranges stays part of the selector.
Without a matching path-list notice, a qualified skill URI can supply an Unknown attempt when its exact name appears in the captured offers.
A bare skill URI that the chosen split misses has no fallback attempt.
Its offer can show Not observed if another guide loaded and the transcript is complete.
For a repeated Unknown qualified read with an exact offer in such a list, the Timeline keeps the first row for that name in the call.
Other repetitions remain visible, including bare skill URIs and local file paths that share a display name.
The detector can recognize that operand between semicolon, comma or whitespace separators, even when the separators differ on either side.
When looking for a qualified operand in an unverified list, the detector can treat the comma after a line range as a separator before a digit-leading path such as `2nd/SKILL.md`.
An unresolved qualified URI can also identify a path list even if the captured inventory lacks that name.
When the detector uses such a list without a matching notice, it classifies the local guide operands it recognizes as Unknown.
The detector uses the full local file header or an explicit error for the requested operand. Skill URLs use the captured order. Reference files take their own result slots, and a partial sequence of headers needs a named result to anchor it.
An unresolved URI can compete for a guide header when its name without the optional `/SKILL.md` suffix has two components or the captured offers contain either exact spelling.
The literal spelling is available only when the request includes the suffix.
Both spellings describe one result slot under the name without that suffix.
A matching named failure or a matching companion file header releases only its own slot.
A header ending in `/SKILL.md` keeps the slot unresolved even when the operand's name also ends in `/SKILL.md`.
When two possible guide operands share a basename, a guide header with that basename alone leaves the read Unknown.
A result header that does not match the request in its position can leave other guide reads in the list Unknown, even when their basenames differ.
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
| A single-file read of an identified guide with a recorded error, including a file error in its matched tool result | Failed |
| An unresolved exact offered guide path, missing completion, result, exit status or usable shell output, a partial reader, or an unattributed failure in a bundle or a command with a `cd` prefix | Unknown with the associated reason |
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
The evidence request reads both periods together. If the store cannot complete that read, the tab requests the in-window reads and leaves unmatched offers unknown.
The captured inventory shows which guides were listed, including when the list was empty.
A guide absent from a captured inventory has no recorded offer.
When a guide has no matching read, missing offer evidence or a missing successful comparison read leaves its read status unknown.
A failed or unknown read remains visible under its own state.
If a multi-file shell command fails, the result for each guide stays unknown.
A bare file name match keeps a qualified offer out of the Not observed list, because the file read may refer to that offer.

Run `bun test server/skill-loads.test.ts server/skill-offers.test.ts web/src/surfaces/timeline/inspector.test.tsx` from `packages/activity` to check both corpora, the negative-evidence rule and the inventory display.
