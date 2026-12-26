import {
  BODY_BLOCK_RULE,
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export const dispatch_suggest = {
  name: "dispatch_suggest",
  order: 1600,
  example: {
    issue: "DSP-1",
    artifact: "spec",
    quote: "old wording",
    replace_with: "new wording",
  },
  description:
    "Propose an exact replacement for quoted document text. Do not use it for general feedback; use " +
    `dispatch comment instead. ${BODY_BLOCK_RULE} ${OWNER_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z
      .string()
      .describe(
        "Project document artifact id, slug, or filename containing the quoted text; optional when ref names it."
      )
      .optional(),
    ref: z.string().describe("Optional dispatch:// issue or document reference.").optional(),
    quote: z.string().describe("Exact document text to replace."),
    replace_with: z
      .string()
      .describe(
        "Replacement markdown for the quoted text. Text alone stays in the quoted text's block; whole blocks " +
          "(paragraphs, lists, headings written with their #s) stand where the quoted text stood, and over a " +
          "heading's whole text they take the heading's place, so a heading that stays is written with its #s. " +
          "A table cell takes text alone. To move a section, write its blocks beside the whole text of the block " +
          "where it goes, and suggest each moved block's text replaced with nothing where it stood (an emptied " +
          "heading stays as its #s alone). A CR LF or a lone carriage return in it is written as a line feed."
      ),
    body: z.string().describe(`Optional rationale. ${BODY_BLOCK_RULE}`).optional(),
    occurrence: z
      .number({ int: true, min: 0 })
      .describe("Optional zero-based occurrence of quote.")
      .optional(),
  }),
  validation: documentOwnerValidation(true, true),
} as const satisfies DispatchToolSpec;
