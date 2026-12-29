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

A native URI can name a bare guide such as `skill://outline` or a qualified guide such as `skill://maple-tools/outline`.
Each name segment begins with an ASCII letter, digit, underscore or hyphen and may also contain dots after its first character.
A single optional `/SKILL.md` suffix gives the same canonical guide name.
The guide’s leaf name cannot be `SKILL.md`.
Deeper, malformed or traversing URIs produce no guide attempt.
The response keeps the canonical name and leaves the file field empty for URI reads.

A complete standalone URI result needs a first line such as `[Skill file: /example/skills/outline/SKILL.md]`.
A bare guide needs the final segments `/outline/SKILL.md`.
A qualified guide needs exact final segments `/maple-tools/skills/outline/SKILL.md` or `/maple-tools/dist/skills/outline/SKILL.md` for either request spelling.
A nested path such as `/example/skills/maple-tools/outline/SKILL.md` can belong to a companion and leaves the qualified guide Unknown.
Historical qualified reads from cache layouts such as `/example/market___maple-tools___v1/skills/outline/SKILL.md` stay Unknown even when the result body was captured in full.
A missing, mismatched or later quoted header leaves the canonical URI attempt Unknown.
The `:raw` selector suppresses the native file header, and a resource at the same URI can also return text without a header.
A matching non-guide header such as `/example/skills/maple-tools/references` identifies the `skill://maple-tools/references` request as a companion and emits no guide row.
Line selections such as `:1-20` leave a partial read and are stripped from a reported local file path.

`read` accepts semicolon lists and recorded comma or whitespace lists.
A comma between line ranges stays part of the selector.
An inferred list can report attempts in request order, and its members stay Unknown without a matching path-list notice.
With a matching notice, a local file header must name the entire requested path, including spaces.
Native URI receipts follow operand order, including companion and deeper URI slots that produce no guide rows.
Confirmation needs all ordered native receipts or an exact named error that anchors the preceding receipts.
A mismatched companion or error leaves the affected sequence unproved.
Two qualified requests can load guides with the same leaf name when each ordered header identifies its own namespace.
A single header for `skill://catalog/links/document;skill://outline` leaves `outline` Unknown.
Two ordered headers can establish the guide read when the companion resolves to the same file and each operand has its own receipt.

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

The tab lists the union of observed offers in committed captures before the end of the selected window.
The tab lists earlier reads separately and uses them with the in-window reads to check offers from the start of the session through the end of the window.
Both checks exclude calls started at or after the end of the window and apply transcript resets and the selected generation's commit cutoff. An earlier attempt whose result arrived at or after the window end stays Unknown.
The evidence request reads both periods together. If the store cannot complete that read, the tab requests the in-window reads and leaves unmatched offers unknown.
The captured inventory shows which guides were listed, including when the list was empty.
An offer ending in `/SKILL.md` can match the canonical read name or its bare name.
Offer strings contribute to display and comparison only.
When a guide has no matching read, missing offer evidence or a missing successful comparison read leaves its read status unknown.
A failed or unknown read remains visible under its own state.
If a multi-file shell command fails, the result for each guide stays unknown.
A bare file name match keeps a qualified offer out of the Not observed list, because the file read may refer to that offer.

Run `bun test server/skill-loads.test.ts server/skill-offers.test.ts web/src/surfaces/timeline/inspector.test.tsx` from `packages/activity` to check both corpora, the negative-evidence rule and the inventory display.
