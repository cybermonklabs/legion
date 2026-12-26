import {
  type DispatchToolSpec,
  documentOwnerValidation,
  HUMAN_AGREED_TO_DOCUMENT,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
} from "./shared";

export const dispatch_request_approval = {
  name: "dispatch_request_approval",
  order: 2800,
  example: { issue: "DSP-1", summary: "A live sync replaces the nightly export." },
  description:
    "Ask a human to approve a document at its current version. Where the spec is large, or changed in a way you cannot check alone, a fresh read-only reader can find its gaps and check its factual claims; a Legion architect uses the readers that its role text names. Opens an approval ask (Approve / " +
    "Request changes) in the human's Inbox whose question names the document and version, " +
    "followed by the summary; the answer pins a review to that version and arrives as " +
    "artifact.approved or artifact.changes_requested. " +
    "The request reaches its explicit recipient, else the issue's assignee, else the " +
    "project's default assignee, so it always reaches a person, and this tool's answer names " +
    "that person. " +
    "An open request follows the document: a " +
    "later version moves it to that version and leaves it waiting on you, as a human's reply in " +
    "its thread does. Only the first move since the request was opened or handed back sends an " +
    "event, and never to the session whose version made it; dispatch doc-read shows whom it " +
    "waits on. Once the revision is complete and " +
    HUMAN_AGREED_TO_DOCUMENT +
    ", call this again to hand that same Inbox row back. The request carries nothing new. A " +
    "call while it already waits on the human hands nothing back: the same summary changes " +
    "nothing, and a different one is refused, since it would rewrite the card the human is " +
    "reading. Approve and Request changes each close the request, so the next call opens a new " +
    "one. Call it once per revision, when the revision is complete, never after each edit. An " +
    "approval goes stale when the document changes outside its ask blocks after it, until " +
    "a later version's text is exactly the approved version's again, as when an accidental " +
    "edit is undone exactly, and no ask block in it was decided since: that version " +
    "carries the approval and the document reads approved at it, so nothing is requested for " +
    "it. When the document does not read approved, request approval again once that revision " +
    "is complete and " +
    HUMAN_AGREED_TO_DOCUMENT +
    ", with a one-sentence summary naming what changed since the earlier approval: the card " +
    "names that approval (version, date, reviewer) and its Show diff control carries the detail. " +
    "A human's answer, resolve, decline, close or reopen of an ask writes one version. When " +
    "the answer, resolve, decline, close or reopen is that version's whole change, the version " +
    "changes only the server-owned attributes of the ask's block: its state, and who answered " +
    "and when. An approval carries across the version an answer, a resolve or a decline writes, " +
    "and the request keeps whoever held its turn. The version carries an approval only when the " +
    "person's answer, resolve or decline is its whole change. If text that a person was editing " +
    "in the browser is settled into the same version, the approval does not carry, and the " +
    "request goes back to its agent. A close's version carries none, so the " +
    "approval reads stale until the reopen's version carries it. A new " +
    "version of a Legion root spec closes its armed design gate until a human approves it; a " +
    "carried approval reopens it too. " +
    "Refused, with nothing sent, while the document holds an open ask block, even when a " +
    "human asked for approval: the refusal names each block; ask the human to answer or waive " +
    "it first. " +
    "Refused 409 PLAN_APPROVED_BY_REVIEW on an issue's plan, which its plan review approves " +
    "(dispatch plan-approve), never a person. " +
    "On an issue's spec the answer ends with a `Coverage of <name>:` line naming each requirement " +
    "the spec marks that no check serves, in any document of the issue or of its descendants, or saying " +
    "the spec marks no requirements; a spec every requirement of which has a check gets no such line. It never " +
    "names a missing plan task, and a gap refuses nothing. " +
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
        `What the human is approving, in one to three sentences, and nothing else: no commentary on itself or the conversation, and no question; after an earlier approval, one sentence naming what changed since it, since the card shows that approval and a diff. Request approval only once ${HUMAN_AGREED_TO_DOCUMENT}.`
      ),
    include_verification: z
      .boolean()
      .describe(
        "Ask for the issue's Verification document in the same request, beside this one: one Inbox card names both at their current versions, and the answer records the human's review on each. 409 NO_VERIFICATION_DOCUMENT when the issue has no verification.md. Without it the request names this document alone and records nothing on the Verification document."
      )
      .optional(),
  }),
  validation: documentOwnerValidation(true),
} as const satisfies DispatchToolSpec;
