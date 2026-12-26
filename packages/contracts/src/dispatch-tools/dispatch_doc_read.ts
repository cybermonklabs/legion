import {
  asOfArgument,
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export const dispatch_doc_read = {
  name: "dispatch_doc_read",
  order: 2600,
  example: { issue: "DSP-1" },
  description:
    "Read a live document or a named document version, or the text of an uploaded file at its latest or named version. " +
    "Do not use it for issue status, asks, or events; " +
    "use dispatch read instead. Supply ref, issue, or project plus artifact; issue plus an omitted artifact reads the primary document. " +
    "A live read returns its document token for an optional dispatch doc-edit precondition, and on the line under it `Delete count: <n>`, the document's count of deletes, which a write made from this read names as its delete_count (a Dispatch older than the count prints none). With blocks it lists the live document's blocks instead of its markdown, in document order: each block's id, type, token, anchored comments and asks, and opening words, then its typed-block attributes, where each non-empty attribute prints on one line; a string list prints as one-line JSON, and any other string holding a quote, a backslash, \"##[\", or a control, format or line-separator character prints as one JSON string. It lists each table row by the index delete_row takes and each cell by its row and the column delete_column takes. Block ids, block tokens and those indexes are what dispatch doc-edit takes. " +
    "A live read's markdown holds no ask block's state or answer, so it uploads back unchanged; beside its document token it prints one `Answered <block id> by <answerer> at <time>: <answer>` line per answered ask block (with the options chosen) and one `Resolved <block id>` line per resolved ask block, each block id JSON-quoted, read from the server's asks. The approval line's content sha256 names the approved version's stored bytes, which differ from a live read's text where they still hold ask attributes; a version read prints those stored bytes and no Answered or Resolved line. " +
    "After the markdown it prints every open thread anchored on the document in full: an open ask with its id and question and each reply's author, time and text, and a comment thread with its root's id, author, time, quote and text and each reply's author, time and text, in order; a resolved thread, and an ask that is answered or resolved, is not printed. " +
    "A picture (an uploaded PNG, JPEG, GIF or WebP of at most 3,750,000 bytes, 5 MB once base64-encoded) comes back as an image you see, with its name, type, size and version, every time you ask, including one a read already showed this session; " +
    "any other file that is not UTF-8 text is described, with the route that serves its bytes. " +
    "A read of an uploaded file or picture prints, in its header before the file's text, the latest version's token as a `Document token: sha256:…` line, which dispatch artifact's precondition takes for the next version, or a named version's hash as a `Content: sha256:…` line; the text after the header is the stored file unchanged, except that the dispatch command adds a line feed after a file that ends without one and, under Claude Code or Codex, cuts an output past 25,000 characters and writes the whole of it to a file it names. " +
    OWNER_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z
      .string()
      .describe(
        "Optional project document artifact id, slug, or filename; primary document by default for an issue."
      )
      .optional(),
    version: z.number({ int: true, min: 1 }).describe("Optional version number.").optional(),
    blocks: z
      .boolean()
      .describe(
        'List the live document\'s blocks instead of its markdown, with typed-block attributes and table rows and cells: each non-empty attribute prints on one line; a string list prints as one-line JSON, and any other string holding a quote, a backslash, "##[", or a control, format or line-separator character prints as one JSON string. Refused with a version or for an uploaded file.'
      )
      .optional(),
    ref: z
      .string()
      .describe(
        "Optional dispatch:// document reference; a picture in a conversation on the Agents page is dispatch://agent/<session id>/artifact/<slug>@vN."
      )
      .optional(),
    as_of: asOfArgument(
      z,
      "It reads the document, its version, its threads, an uploaded file and a picture as they stood at that time."
    ),
  }),
  validation: documentOwnerValidation(true),
} as const satisfies DispatchToolSpec;
