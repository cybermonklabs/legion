import {
  type DispatchToolSpec,
  documentOwnerValidation,
  HUMAN_AGREED_TO_DOCUMENT,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export function dispatch_request_approval() {
  return {
    name: "dispatch_request_approval",
    order: 2800,
    example: {
      issue: "DSP-1",
      summary: "A live sync replaces the nightly export.",
      asked_of: "reviewer@example.com",
    },
    description:
      "Ask a person to approve the current document version. Call once per complete revision. " +
      "Use --asked-of to choose the recipient of a new card. A card without an explicit recipient follows the current issue assignee or, when there is no issue assignee, the current project default. " +
      "A repeat request cannot set or change the card's explicit recipient. A person with access can transfer it using the ask's hand-on action. " +
      "The result names the current recipient. " +
      "Approve and Request changes each record a review at the requested version and close the ask. A later request opens a new card. " +
      "Watch for artifact.approved or artifact.changes_requested.\n\n" +
      "A new edit or upload version moves the open request to that version and returns it to you. " +
      "A browser save can keep the person's turn if it preserves the requested text or only updates ask details. " +
      "A person's reply in the thread also returns the request to you. " +
      "After the card goes to the person, the first version move that requires a hand-back notifies followers other than the session that wrote it. " +
      "Use dispatch doc-read to see whose turn it is. Call again to send the same card back when the revision is ready. " +
      "While the person has the turn, the same summary leaves the card unchanged but can add this session as a follower. " +
      "Dispatch refuses a different summary or another document during that turn.\n\n" +
      "Dispatch opens no request if all requested versions are already approved. An edit can make approval stale. " +
      "Some changes, including an answer, resolve or decline that only changes the ask's state or answer details, can preserve approval. " +
      "An exact undo can restore approval. A changed version saved on a closed issue skips carry-forward. Reopening the issue rechecks it. " +
      "Check `Approval:` with dispatch doc-read for each current version before asking again. A carried approval can reopen the Legion design gate.\n\n" +
      "The command checks the selected document for open ask blocks before requesting approval, unless it already reads approved. " +
      "Ask the person to answer or waive any open blocks the refusal names. This check does not cover the companion Verification document. " +
      "Use dispatch plan-approve for a plan. On SPEC_FORM, run dispatch spec-form for the findings. " +
      "`Coverage of <name>:` reports missing checks, not missing plan tasks. It skips proposed requirements and does not count proposed checks. " +
      "Checks can come from the issue or a descendant. If the spec marks no requirements, the line says so. A gap does not block approval. " +
      "If coverage says `unread`, run dispatch read --issue. " +
      OWNER_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "Project document artifact id, slug, or filename; primary document by default for an issue."
        )
        .optional(),
      summary: z
        .string({ min: 1 })
        .describe(
          `Say what the person is approving in one to three sentences. Request approval after ${HUMAN_AGREED_TO_DOCUMENT}. After an earlier approval, give one sentence on what changed. The card shows the earlier approval and its diff.`
        ),
      asked_of: z
        .string({ min: 1 })
        .describe("Email of a person who has signed in to Dispatch and can read the project.")
        .optional(),
      include_verification: z
        .boolean()
        .describe(
          "Include the issue's Verification document when requesting approval of its spec. One card names both current versions. The answer reviews both. On NO_VERIFICATION_DOCUMENT, attach the Verification document first."
        )
        .optional(),
      json: z.boolean().describe("Print the approval request response as JSON.").optional(),
    }),
    validation: documentOwnerValidation(true),
  } as const satisfies DispatchToolSpec;
}
