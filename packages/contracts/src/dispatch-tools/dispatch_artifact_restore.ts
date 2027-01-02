import {
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export function dispatch_artifact_restore() {
  return {
    name: "dispatch_artifact_restore",
    order: 4000,
    example: { issue: "DSP-1", artifact: "design.md" },
    description:
      "Ask to restore a deleted document, which Dispatch always refuses. This command returns RESTORE_NOT_AVAILABLE for a document and writes nothing. " +
      "Reading or writing a document marked deleted returns ARTIFACT_DELETED and names who deleted it and when. Its events, comments, asks, reviews, check results and links remain readable. " +
      OWNER_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z.string().describe("The deleted document's artifact id, slug, or filename."),
    }),
    validation: documentOwnerValidation(true),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
