import {
  asOfArgument,
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
} from "./shared";

export function dispatch_doc_read() {
  return {
    name: "dispatch_doc_read",
    order: 2600,
    example: { issue: "DSP-1" },
    description:
      "Read a live document, an uploaded file, or a version of either. Use dispatch read for issue status, events or an individual ask. " +
      "For a live document, use its `Document token:` and, if shown, `Delete count:` to guard a dispatch doc-edit, or a save with dispatch artifact of a file that holds this text. " +
      "Use --blocks for IDs, block tokens and table indexes.\n\n" +
      "Live Markdown omits ask states and answers. `Answered` names the block, answerer, time, selected options and answer. `Resolved` names the block. " +
      "After the Markdown, Dispatch prints every open comment or ask thread anchored to the document. It omits answered and resolved asks. " +
      "Read a version for the stored Markdown that the approval hash describes. A version read has no separate `Answered` or `Resolved` lines.\n\n" +
      "For uploaded files and pictures, use the latest `Document token:` to guard a replacement that you made from this version with dispatch artifact. " +
      "A version read prints `Content: sha256:…` instead. Text keeps its stored bytes except for a final line feed Dispatch adds if missing. " +
      "Claude Code and Codex name a file containing the full output when they cut it at 25,000 characters. " +
      "Dispatch shows each requested PNG, JPEG, GIF or WebP up to 3,750,000 bytes with its name, type, size and version. Repeat reads show it again. " +
      "For other files that do not contain UTF-8 text, Dispatch gives the route that serves the bytes. " +
      "Pass --ref, --issue with optional --artifact, or --project with --artifact. Select a version with --version or @vN in the reference.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe("Document ID, slug or filename. Omit for the issue's primary document.")
        .optional(),
      version: z.number({ int: true, min: 1 }).describe("Optional version number.").optional(),
      blocks: z
        .boolean()
        .describe(
          'List blocks in order instead of Markdown. Read IDs, types, tokens, anchored comments and asks, opening words and typed attributes. Use a live read to get zero-based table indexes for delete_row and delete_column. Nonempty attributes use one line each. String lists and strings with quotes, backslashes, "##[" or control, format or line-separator characters use JSON. Use --as-of for past blocks without tokens or anchor counts. Dispatch refuses --blocks with a version or for uploaded bytes.'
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
}
