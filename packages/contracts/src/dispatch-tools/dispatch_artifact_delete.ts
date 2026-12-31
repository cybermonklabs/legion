import { type DispatchToolSpec, documentOwnerValidation, ISSUE_REFERENCE } from "./shared";

export function dispatch_artifact_delete() {
  return {
    name: "dispatch_artifact_delete",
    order: 3900,
    example: { issue: "DSP-1", artifact: "design.md" },
    description:
      "Permanently remove a title-only document on an open issue before anyone writes in it. Use a person's credential. " +
      "Removal cannot be undone. It frees the name for a new upload and adds artifact.removed to issue history. " +
      "Dispatch keeps a document with text, a later version, a pending edit, a comment, ask, review, approval request, check result, read mark or link. " +
      "It also keeps the spec, plan and other documents with a role, files, pictures, project documents and documents on closed issues. " +
      "If Dispatch already marked the document deleted, this call reports that state and changes nothing. " +
      "TRANSACTION_TIMEOUT means the delete did not reach commit and changed nothing. " +
      "TRANSACTION_OUTCOME_UNKNOWN means the commit may have succeeded; read the document to check. Repeating the delete after either refusal is safe.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z
        .string()
        .describe("Project key. This command refuses project documents.")
        .optional(),
      artifact: z
        .string()
        .describe(
          "The document's artifact id, slug, or filename; a document already marked deleted is found by each too."
        ),
    }),
    validation: documentOwnerValidation(true),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
