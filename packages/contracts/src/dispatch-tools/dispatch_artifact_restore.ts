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
      "Restore a deleted document of an issue or project when Dispatch's document_delete flag allows it for that project. " +
      "Dispatch restores the stored text and keeps the versions, comments, asks, reviews, check results, links and delete count. " +
      "Block asks that the delete withdrew reopen if their issue is open. On a closed issue they stay withdrawn until the issue reopens. " +
      "Restoring a live document changes nothing. The command gives you a dispatch doc-read command to read the document. " +
      "When the flag is off for the project, Dispatch refuses restore with 409 RESTORE_NOT_AVAILABLE and names the flag and project. " +
      "A transaction that stops before commit at the 5 s bound returns 503 TRANSACTION_TIMEOUT and changes nothing. " +
      "If the bound ends during commit, Dispatch returns 503 TRANSACTION_OUTCOME_UNKNOWN. Read the document to check whether the restore took effect. " +
      OWNER_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "The document's artifact ID, slug or filename. " +
            "A full ID must match the document's ID, not its slug or filename."
        ),
    }),
    validation: documentOwnerValidation(true),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
