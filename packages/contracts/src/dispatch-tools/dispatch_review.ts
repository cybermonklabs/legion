import { type DispatchToolSpec, ISSUE_REFERENCE, reviewValidation } from "./shared";

export const dispatch_review = {
  name: "dispatch_review",
  order: 3100,
  example: { issue: "DSP-1", version: 2, verdict: "approved" },
  description:
    "Approve one version of an issue's document, or request changes on it, as the person your " +
    "token names: what the document header's Approve and Request changes record. A review " +
    "records an approval or a changes request in the person's name at that version, so it " +
    "works only with a token that names a person who holds approve; Dispatch refuses it to " +
    "any other token, with 403 OAUTH_SCOPE_REQUIRED or 403 SIGN_IN_REQUIRED. A box sign-in " +
    "whose person confirmed approve in Dispatch after agent-secrets login --approve sends " +
    "the review straight to Dispatch. Any other box sign-in sends the review through Cipher's " +
    "proxy with the approve placeholder. A broker that serves no approve capability refuses " +
    "the placeholder trade with 400 invalid_request and explains why. The session sends no " +
    "review to Dispatch in that case. --version is the " +
    "version you read, sent in the review route's path, and it must be the version the review " +
    "would record: the document's latest settled version, or, while an approval request is " +
    "open on it, the version that request names for it. Any other is refused 409 " +
    "REVIEW_VERSION_MOVED, which names the version to read, and nothing is recorded. A " +
    "Dispatch build without the versioned review route answers no route and records nothing; " +
    "the command then says so and names /healthz, which names the commit of the build that " +
    "answers it when that build was stamped with one. With a request open the review answers " +
    "it, and records the same verdict on every document the " +
    "request names, each at the version the request names. A later version makes an approval " +
    "stale. A review is the one browser action this command takes for a person. " +
    ISSUE_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    artifact: z
      .string()
      .describe("Document artifact id, slug, or filename; the issue's spec by default.")
      .optional(),
    version: z
      .number({ int: true, min: 1 })
      .describe(
        "The document version you read and review, sent as a segment of the review route's path: the version the review would record, or Dispatch refuses it 409 REVIEW_VERSION_MOVED naming the version to read."
      ),
    verdict: z
      .enum(["approved", "changes_requested"])
      .describe(
        "approved records an approval; changes_requested records a request for changes and requires reason."
      ),
    reason: z
      .string()
      .describe(
        "What must change before the document can be approved. changes_requested requires it; an approval may carry one."
      )
      .optional(),
  }),
  validation: reviewValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
