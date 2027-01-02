import { DEFAULT_ISSUE_READ_EVENTS, POST_HISTORY_PAGE_LIMIT } from "../dispatch-api-constants";
import {
  asOfArgument,
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  READ_MENTIONS_PAGE_LIMIT,
  READ_REFERENCE_DIRECTIONS,
  READ_VIEWS,
  readValidation,
} from "./shared";

export function dispatch_read() {
  return {
    name: "dispatch_read",
    order: 4200,
    example: { issue: "DSP-1" },
    description:
      "Read an issue, a document summary, an ask, a comment thread, a message conversation or a block. Use dispatch doc-read for document text and versions. " +
      "Use issue alone for its summary, or add artifact to summarize one document. Project alone lists documents not attached to an issue. " +
      "Add artifact to project for one document. Use ref to name a specific item. " +
      "Use comment alone to read a comment thread or a direct conversation by its root ID. " +
      "A message is stored as a comment with the same ID, so comment reads it too. " +
      "Documents lists artifacts. Progress shows completed and total spec checkboxes, including nested ones, and direct children. " +
      "Priority shows the resolved level, with (from KEY) only if inherited. No resolved priority means no line. " +
      "Coverage reports missing checks for marked requirements other than proposals. Once there is a plan, it also reports missing plan tasks. " +
      "It counts checks and tasks from readable descendant documents as well as this issue. Proposed checks and tasks do not fill gaps. " +
      "Coverage gaps do not fail the read. A document summary gives its five newest versions, the count of all and any approval. With --as-of it gives only the count. " +
      "Nested comment replies name their parent with Answers. Edits show when they occurred. Deletions show who deleted the post and when. " +
      "Use Referenced by and Links, when present, to trace references in and out. " +
      "Live document block reads give the text and last changed version when available. Type and attributes come from the current block, not the pinned version. " +
      "A live comment or message block gives its text and last changed revision when available. " +
      "A pinned read adds the earlier text and says whether the block is unchanged, changed or removed. A removed block has no current details. " +
      "With --as-of, a document block gives its text at that time without a pin comparison. A comment or message block gives its whole post at that time. " +
      `${BLOCK_INDEX_OWED_RULE}. In this read, the decision or reading must also exist in the newest version. Otherwise the read returns BLOCK_INDEX_OWED. ` +
      "Position gives the quote's block path when available. A removed block may have no position. " +
      "In a table, it shows the row and preceding cell text, omitting blanks and plain numbers. Row 0 is the header. Without a heading, the column number starts at 0. " +
      "If Position is unavailable, retry shortly on DOC_SERVICE_UNAVAILABLE. Wait one minute on DOC_NEWER_CONTENT and retry. " +
      "On DOC_SCHEMA, the document needs repair. On DOCUMENT_UNLOADABLE, ask a person whether to rebuild it. " +
      "Pictures lists embedded images newest first. Up to 8 PNG, JPEG, GIF or WebP images are shown. " +
      "Each can be at most 3,750,000 bytes, and the read shows at most 10 MiB total. " +
      "Open pictures listed by reference with dispatch doc-read. For a picture over 3,750,000 bytes, use the printed download path with dispatch api --path. " +
      "Use --view plan with issue alone to read every page of its Plan in place of the issue summary. " +
      "Each task line gives the task's issue, block and text. Tasks follow the tasks they need. Each issue has a line for its start and done positions. " +
      "Use --view conversation with issue alone to read every page of the issue's conversation tree as an outline before you write a requirement or check. " +
      "Each node gives its kind, state, address, writer, revision where it has one, and words, indented under the node it stands under. " +
      "An ask is open or answered, with the answer. A rejected requirement or check keeps its place, with what stands under it. " +
      "In an issue summary, References and Referenced by list every link set on purpose, and at most the newest 50 mentions each way. " +
      "Referenced by also lists each risk and each lens that ends at a part of the issue, such as a check, and gives that part after at. " +
      "Where there are more mentions, a line gives their count and the command for the rest, which uses --references.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "Document artifact id, slug, or filename: one of the issue's, or a project document."
        )
        .optional(),
      ref: z
        .string()
        .describe(
          "Use a Dispatch reference or its dashboard URL. An issue supports dispatch://KEY and its /spec, /log, and /comments. " +
            "Use /artifact/<slug> without a version under dispatch://KEY or dispatch://PROJECT. For a document version, use dispatch doc-read. " +
            "Use /ask/<id> and /comment/<id> under an issue or a project document. Use /message/<id> under an issue. " +
            "For a block, append #b-<id> to its document or post reference. To pin a document block, add @vN after the block ID. " +
            "Percent-encode everything in the block ID except ASCII letters, digits and hyphens."
        )
        .optional(),
      message: z
        .string()
        .describe(
          "Read the first message and all replies. Give a message UUID or dispatch://KEY/message/<id> without another target selector."
        )
        .optional(),
      comment: z
        .string()
        .describe(
          "Read a comment and all replies, including a direct conversation by its root. Give a comment UUID without issue, project, artifact, ref or message."
        )
        .optional(),
      events: z
        .number({ int: true, min: 1 })
        .describe(
          `List the newest N issue events, oldest first. The default is ${DEFAULT_ISSUE_READ_EVENTS}. Use with an issue or its /log reference.`
        )
        .optional(),
      all_events: z
        .boolean()
        .describe(
          "List all issue events, oldest first. The command refuses --events with this flag."
        )
        .optional(),
      history: z
        .boolean()
        .describe(
          `Use ref alone to name a comment or issue message. Read up to ${POST_HISTORY_PAGE_LIMIT} history entries, newest first. ` +
            "Each gives the replaced body, actor and time. A deleted post's entries omit the bodies. For older entries, use the continuation path with dispatch api --path when printed."
        )
        .optional(),
      view: z
        .enum(READ_VIEWS)
        .describe(
          "Use plan with issue alone to read its Plan and the Plans of its descendants. " +
            "Each task appears once with its issue, after the tasks it needs. Each issue shows its start and done positions. " +
            "The read groups and labels tasks in a cycle. Unscheduled tasks have no position. " +
            "Use conversation with issue alone to read the issue's conversation tree as an outline: its asks, comments and messages, and the requirements and checks under them."
        )
        .optional(),
      references: z
        .enum(READ_REFERENCE_DIRECTIONS)
        .describe(
          `Use with issue alone to list up to ${READ_MENTIONS_PAGE_LIMIT} mentions, newest first: in for mentions of the issue, out for what it mentions. ` +
            "A last line gives the command for the next page while more remain."
        )
        .optional(),
      offset: z
        .number({ int: true, min: 0 })
        .describe("Mentions to skip before the page. The default is 0. Use with references.")
        .optional(),
      as_of: asOfArgument(
        z,
        "Read the item or block at that time. A historical read omits References, Coverage, the reference graph and session liveness."
      ),
    }),
    validation: readValidation,
  } as const satisfies DispatchToolSpec;
}
