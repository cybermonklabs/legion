import {
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export function dispatch_artifact_rename() {
  return {
    name: "dispatch_artifact_rename",
    order: 4100,
    example: { issue: "DSP-1", artifact: "plan.md", name: "Rollout plan.md" },
    description:
      "Rename an issue or project document. Its slug, references, text and role stay the same. " +
      "Choose a nonblank name within the length limit. It must not duplicate a document name or slug under the same owner. " +
      "Use a name that gives the reserved plan or Verification slug only on the document for that role. " +
      "Use decision blocks in the spec instead of a reserved decisions slug. " +
      "The issue's spec, files, pictures and documents of closed issues cannot be renamed here. " +
      `Use dispatch doc-edit to change the text. ${OWNER_REFERENCE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z.string().describe("The document to rename: its artifact id, slug, or filename."),
      name: z
        .string({ min: 1 })
        .describe("The document's new name; its slug and its dispatch:// reference stay."),
    }),
    validation: documentOwnerValidation(true),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
