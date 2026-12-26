import {
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export const dispatch_artifact_delete = {
  name: "dispatch_artifact_delete",
  order: 3900,
  example: { issue: "DSP-1", artifact: "design.md" },
  description:
    "Remove a document of an open issue that is still untouched: made by typing a title and never written in. " +
    "Only a person's credential removes one; a session's credential is refused 403 OAUTH_SCOPE_REQUIRED. " +
    "The removal is permanent: Dispatch keeps no row of the document and marks nothing deleted, appends artifact.removed to the issue's history, " +
    "and the document's name takes a new upload. No restore brings it back. " +
    "A document that holds writing or a later version, an edit that has not settled, or a comment, ask, review, approval request, check result, read mark or link is refused 409 ARTIFACT_NOT_UNTOUCHED, saying which; " +
    "so are the issue's spec, a document that plays a role, such as the issue's plan.md, and a file or an image. " +
    "A project's document is refused 400 ARTIFACT_PROJECT_DOCUMENT, and a closed issue's document 409 ISSUE_CLOSED. " +
    "A document a database already holds marked deleted stays as it is, and the command prints that it was already deleted and that this Dispatch does not restore documents yet. " +
    "A delete stopped at the 5 s bound of one server transaction before its commit, behind another writer, is refused 503 TRANSACTION_TIMEOUT and deletes nothing; " +
    "one whose bound ends while its commit runs is refused 503 TRANSACTION_OUTCOME_UNKNOWN and may have deleted the document: read the document to see. " +
    "Sending the delete again after either is safe: a second delete changes nothing. " +
    OWNER_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z
      .string()
      .describe(
        "The document's artifact id, slug, or filename; a document already marked deleted is found by each too."
      ),
  }),
  validation: documentOwnerValidation(true),
  strict: true,
} as const satisfies DispatchToolSpec;
