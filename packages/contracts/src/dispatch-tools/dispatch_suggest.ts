import {
  BODY_BLOCK_RULE,
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export function dispatch_suggest() {
  return {
    name: "dispatch_suggest",
    order: 1600,
    example: {
      issue: "DSP-1",
      artifact: "spec",
      quote: "old wording",
      replace_with: "new wording",
    },
    description:
      "Suggest an exact replacement for quoted document text. Dispatch posts it for acceptance or rejection. " +
      "Use dispatch comment for review feedback. " +
      OWNER_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe("Document ID, slug, or filename. Omit it if ref identifies the document.")
        .optional(),
      ref: z.string().describe("Optional dispatch:// issue or document reference.").optional(),
      quote: z.string().describe("Exact document text to replace."),
      replace_with: z
        .string()
        .describe(
          "Use inline Markdown to put replacement text in the same block. Use Markdown blocks to insert blocks where the quote stood. " +
            "Include the # marks for any heading you want to keep when replacing its whole text. Use text alone in a table cell. " +
            "Keep each image, footnote reference and piece of inline HTML that lies in the quoted text, or the accept is refused. " +
            "To move blocks, quote the whole destination block. Repeat it in the replacement with the moved blocks beside it. " +
            "At the old location, suggest an empty replacement for each moved block. An emptied heading keeps its # marks. " +
            "Dispatch converts carriage returns and Windows line endings to line feeds."
        ),
      body: z.string().describe(`Optional rationale. ${BODY_BLOCK_RULE}`).optional(),
      occurrence: z
        .number({ int: true, min: 0 })
        .describe("Optional zero-based occurrence of quote.")
        .optional(),
    }),
    validation: documentOwnerValidation(true, true),
  } as const satisfies DispatchToolSpec;
}
