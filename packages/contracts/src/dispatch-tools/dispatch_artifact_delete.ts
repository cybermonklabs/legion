import {
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export function dispatch_artifact_delete() {
  return {
    name: "dispatch_artifact_delete",
    order: 3900,
    example: { issue: "DSP-1", artifact: "design.md" },
    description:
      "Delete a document without erasing it when Dispatch's document_delete flag allows it for the project. " +
      "This includes project documents and documents of open or closed issues, with or without writing. " +
      "Dispatch records who deleted it and when. It keeps its text, versions, comments, asks, reviews, check results and links. " +
      "Dispatch withdraws open block asks and approval requests. Answered asks stay answered. " +
      "Delete succeeds without waiting for open editors to close. A text read returns 410 ARTIFACT_DELETED until restore. " +
      "Run dispatch artifact-restore to bring the document back when the flag allows it. No upload can reuse its name or slug while it is deleted. " +
      "Deleting an already-deleted document changes nothing. " +
      "On the marked-delete path, the issue's spec, a role document or a decisions document awaiting conversion is refused with 409 ARTIFACT_NOT_DELETABLE. " +
      "On that path, a file or image is refused with 400 ARTIFACT_KIND_MISMATCH. " +
      "When the flag is off for the project, only a credential with the person scope can permanently remove an untouched document of an open issue. " +
      "Without that scope, Dispatch returns 403 OAUTH_SCOPE_REQUIRED. " +
      "When the flag is off for a live document on a closed issue, Dispatch returns 409 ISSUE_CLOSED before it checks the document. " +
      "Outside the flag, a spec, a document with an assigned role, a file or an image gets 409 ARTIFACT_NOT_UNTOUCHED. " +
      "A project document that passes those checks gets 400 ARTIFACT_PROJECT_DOCUMENT before Dispatch checks its history. " +
      "That refusal names the flag and project. " +
      "For a document of an open issue, writing or history can prevent permanent removal with 409 ARTIFACT_NOT_UNTOUCHED. " +
      "That refusal names the flag and project only if no protection rule blocks marked deletion. Otherwise it gives the reason the document is protected. " +
      "A transaction that stops before commit at the 5 s bound returns 503 TRANSACTION_TIMEOUT and changes nothing. " +
      "If the bound ends during commit, Dispatch returns 503 TRANSACTION_OUTCOME_UNKNOWN. Read the document to check whether the delete took effect. " +
      "Permanent removal also marks the document’s lenses and their findings and risks gone. " +
      OWNER_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "The document's artifact ID, slug or filename, even if it is marked deleted. " +
            "A full ID must match the document's ID, not its slug or filename."
        ),
    }),
    validation: documentOwnerValidation(true),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
