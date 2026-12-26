import { DEFAULT_ISSUE_READ_EVENTS } from "../dispatch-api-constants";
import {
  asOfArgument,
  BLOCK_INDEX_OWED_RULE,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
  READ_VIEWS,
  readValidation,
} from "./shared";

export const dispatch_read = {
  name: "dispatch_read",
  order: 4200,
  example: { issue: "DSP-1" },
  description:
    "Read an issue or document summary, targeted ask, or targeted comment reply chain, or the conversation " +
    "a message belongs to. Do not use it for document contents; use dispatch doc-read instead. Supply ref, issue, " +
    "issue plus artifact (one of its documents), project plus artifact, or project alone, which lists the project's documents on no issue and nothing more; or message alone, which reads a human's direct message to this session and every " +
    "reply to it (they belong to no issue). A document summary names its issue, reference, versions and, once its approval has been asked for, its approval. " +
    "An issue read lists every document, picture and file the issue holds under `Documents:`, each by slug, filename and kind. " +
    "An anchored comment or ask also says where its quote sits, as `Position:`: the block's path from the top, " +
    "and in a table the row (0 is the header), the cells before the anchored one, and the column's header; " +
    "`Position: unavailable (<code>)` when Dispatch could not read the document: `DOC_SERVICE_UNAVAILABLE` " +
    "(try again shortly), `DOC_SCHEMA` (the document needs repair), `DOC_NEWER_CONTENT` (this Dispatch " +
    "build cannot read an element of the document; try again in one minute), `DOCUMENT_UNLOADABLE` (the " +
    "document's stored history cannot load; a person decides whether to rebuild it) or `INTERNAL`. " +
    "An issue read carries a `Progress:` line, `tasks 3/7, children 2/5`: its spec's task-list items " +
    "(`- [ ]` / `- [x]`, nested lists included) and its direct children, each done of total and each only " +
    "when it has any (`Progress: none` otherwise). " +
    "An issue read carries a `Priority:` line with the priority the issue works at: `Priority: P2` where it is the " +
    "issue's own, and `Priority: P0 (from KEY)` where the issue has none of its own and takes it from KEY, the " +
    "nearest issue above it that has one; an issue that resolves no priority has no such line. " +
    "An issue whose spec marks requirements carries one `Coverage:` line per gap, `Coverage: R3 has no check` or " +
    "`Coverage: R3 has no plan task` (the second only once the issue has a plan document), counting the `check` and " +
    "`plan_task` blocks of every document of the issue and of its descendants; a spec that marks none reads " +
    "`Coverage: the spec marks no requirements`. Nothing is refused for a gap. " +
    `An issue read, and its dispatch://KEY/log, lists the issue's last ${DEFAULT_ISSUE_READ_EVENTS} events, oldest first; ` +
    "--events N lists the last N, and --all-events every one. " +
    "An issue's dispatch://KEY/comments lists every comment on the issue. " +
    "A comment reply chain names the comment each nested reply answers as `Answers: <comment id>`. " +
    "An edited post reads with the time of its edit, and a deleted one with who deleted it and when, in place of its body; " +
    "--history, with a ref naming that comment or message, lists the post's history newest first: each body an edit or the delete replaced, with the actor and the time, and of a deleted post each entry's actor and time with no body. " +
    "Every read ends with `Referenced by:` (what cites or hangs off this node, each with its dispatch:// address, " +
    "an excerpt, and when) and `Links:` (what it cites), so tracing provenance is one call. " +
    "A block read prints `Block:`, `Type:` for a block of a document, `Document:`, every attribute a typed block carries " +
    "(a `check`'s serves, surface, run, when, negative_control, ci_check, subject, program, ci_repo and branches; " +
    'a `plan_task`\'s serves, needs, attests, steps, parent, owner, merges, size, skills, docs, issue, pull_request and workspace; an empty one prints `(empty)`; each non-empty attribute prints on one line; a string list prints as one-line JSON, and any other string holding a quote, a backslash, "##[", or a control, format or line-separator character prints as one JSON string), `Changed in version:` ' +
    "and `Text:`, then those two sections; a pinned one adds " +
    "the block's text at that version and whether it is unchanged, changed or removed since; on the 404 path, an absent block, unpinned, " +
    "reads `No block <id> in <document>.` Unpinned document-block references follow this rule: " +
    `${BLOCK_INDEX_OWED_RULE}. For this read, the owed version must also hold a decision or reading whose node resolves. ` +
    "Otherwise the read returns 409 BLOCK_INDEX_OWED even if the node still stands. " +
    "The pictures the shown messages, asks and comments embed come back as images you see, newest first, at most 8 " +
    "and 10 MiB of them per read, each a PNG, JPEG, GIF or WebP of at most 3,750,000 bytes (5 MB of base64); a `Pictures:` section names each " +
    "one shown, in order, and the rest by reference, for dispatch doc-read. A picture this session was already shown is named, not sent again " +
    "(every request carries the session's history, and the provider refuses one over 32 MB); dispatch doc-read shows it again. " +
    "--view plan, with issue alone, reads every page of the issue's Plan in place of the issue: one line for each plan task, its issue, block and words, " +
    "after the tasks it needs, and one line for each issue's start and done positions. " +
    OWNER_REFERENCE,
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
        "Optional dispatch:// reference: dispatch://KEY, dispatch://KEY/spec, dispatch://KEY/comments, " +
          "dispatch://KEY/artifact/<slug>[@vN], dispatch://KEY/ask/<id>, dispatch://KEY/comment/<id>, " +
          "dispatch://KEY/message/<id>, dispatch://PROJECT/artifact/<slug>[@vN], and its " +
          "/ask/<id> and /comment/<id>; or the dashboard URL of one. A block: " +
          "dispatch://KEY/spec#b-<block id>[@vN], dispatch://KEY/artifact/<slug>#b-<block id>[@vN] or " +
          "dispatch://PROJECT/artifact/<slug>#b-<block id>[@vN], the id percent-encoded except ASCII " +
          "letters, digits and -."
      )
      .optional(),
    message: z
      .string()
      .describe(
        "A message id (uuid): reads the conversation it belongs to, the root message and every " +
          "reply. Name no issue, project, artifact or ref with it."
      )
      .optional(),
    events: z
      .number({ int: true, min: 1 })
      .describe(
        `How many of the issue's newest events an issue read or its dispatch://KEY/log lists, oldest first; default ${DEFAULT_ISSUE_READ_EVENTS}. Name no --all-events with it.`
      )
      .optional(),
    all_events: z
      .boolean()
      .describe(
        `List every one of the issue's events, oldest first, on an issue read or its dispatch://KEY/log, in place of the last ${DEFAULT_ISSUE_READ_EVENTS}. Name no --events with it.`
      )
      .optional(),
    history: z
      .boolean()
      .describe(
        "With ref naming one comment or issue message, list that post's history in place " +
          "of the post itself, newest first: each body an edit or the delete replaced, with " +
          "the actor that replaced it and the time. A post nobody edited or deleted lists " +
          "nothing; a deleted post is marked deleted, and each of its entries gives its " +
          "actor and time and no body. Name it with ref alone."
      )
      .optional(),
    view: z
      .enum(READ_VIEWS)
      .describe(
        "plan: read the Plan of the issue and of every issue under it in place of the issue: each plan task once, with its issue, in an order where a task follows the tasks it needs; each issue's start and done positions; the tasks of a cycle together and named as a cycle; and unscheduled tasks without a position. Name it with issue alone."
      )
      .optional(),
    as_of: asOfArgument(
      z,
      "It leaves out the parts that keep no history: the reference graph (the node line, Referenced by and Links), an issue's References and Coverage, and whether a session runs. It reads a block from its document, ask, comment or message at that time."
    ),
  }),
  validation: readValidation,
} as const satisfies DispatchToolSpec;
