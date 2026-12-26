import { type DispatchToolSpec, ISSUE_REFERENCE, specFormValidation } from "./shared";

export const dispatch_spec_form = {
  name: "dispatch_spec_form",
  order: 2700,
  example: { issue: "DSP-1" },
  description:
    "Read the form of a document's texts of The Spec, as an approval request would judge them. " +
    "It lists each statement, check, component purpose and term that breaks the form, with its rule. " +
    "It writes nothing. " +
    "It says whether the document is under a root of The Spec, and how many texts it read. " +
    "With root, it lists each issue under that root and the form of each document that the root covers. " +
    "With terms, it lists the terms of the document's root in place of the findings, each with its definition and the document that defines it.",
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z
      .string()
      .describe(
        "Optional document artifact id, slug, or filename. Without it, the command reads the latest settled version of the spec and of the Verification document of the issue."
      )
      .optional(),
    version: z
      .number({ int: true, min: 1 })
      .describe(
        "Optional version number of the document that artifact or ref names: a version belongs to one document, so a version with an issue and no artifact is refused. Without it, the command reads the latest settled version, which an approval request would name."
      )
      .optional(),
    root: z
      .string()
      .describe(
        "An issue key. The command lists each issue under that root, with the form of the spec and the Verification document of each issue. Name no other argument with it."
      )
      .optional(),
    ref: z.string().describe("Optional dispatch:// document reference.").optional(),
    terms: z
      .boolean()
      .describe(
        "List the terms of the document's root, each with its definition and the document that defines it, in place of the findings."
      )
      .optional(),
  }),
  validation: specFormValidation,
} as const satisfies DispatchToolSpec;
