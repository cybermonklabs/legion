import { type DispatchToolSpec, ISSUE_REFERENCE, specFormValidation } from "./shared";

export function dispatch_spec_form() {
  return {
    name: "dispatch_spec_form",
    order: 2700,
    example: { issue: "DSP-1" },
    description:
      "Check whether the spec text meets the form required for approval. This check writes nothing. " +
      "Findings name the affected text and the rule. If no text breaks the form, the result counts the texts it checked. " +
      "The approval check covers each configured root's terms document and the spec and Verification document of its descendants. " +
      "A nested root sets its own scope. If the document is outside that scope, the result explains why its findings do not block approval.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "Check this document by ID, slug or filename. Omit on an issue to check its spec and Verification document."
        )
        .optional(),
      version: z
        .number({ int: true, min: 1 })
        .describe(
          "Check this version of one document. Name it with --artifact or a document --ref. Omit the version to check the latest settled text."
        )
        .optional(),
      root: z
        .string()
        .describe(
          "List scope and counts for the spec and Verification document of each descendant, excluding the root. Use --root alone. Check each document separately for finding details."
        )
        .optional(),
      ref: z.string().describe("Optional dispatch:// document reference.").optional(),
      terms: z
        .boolean()
        .describe(
          "List the terms of the document's root, with each definition and its source document, instead of the findings."
        )
        .optional(),
    }),
    validation: specFormValidation,
  } as const satisfies DispatchToolSpec;
}
