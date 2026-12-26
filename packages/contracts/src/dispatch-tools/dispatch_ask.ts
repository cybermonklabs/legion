import { ASK_URGENCIES } from "../dispatch-tools-constants";
import {
  ASK_BOUND_RULE,
  ASK_IS_FOR_A_PERSON,
  ASK_OPTIONS_CONTRACT,
  ASK_QUESTION_CONTRACT,
  ASK_WAITS_ON_THE_ASSIGNEE,
  CLI_ASK_QUESTION_BOUND,
  type DispatchToolSpec,
  documentOwnerValidation,
  ISSUE_REFERENCE,
  imagesArgument,
  OWNER_REFERENCE,
  RELATED_CHECK_RESULT,
  RELEASE_ASK_OPTIONS,
  WRITE_RECIPIENTS_RULE,
  WRITE_REFUSAL_RETRY,
} from "./shared";

export const dispatch_ask = {
  name: "dispatch_ask",
  order: 600,
  example: {
    issue: "DSP-1",
    question: "Release 4.2 is due Friday. The migration still needs review. When should it ship?",
    options: RELEASE_ASK_OPTIONS,
  },
  description:
    `${ASK_IS_FOR_A_PERSON} ${ASK_WAITS_ON_THE_ASSIGNEE} ` +
    "Open a to-do or permission only a human can give, or a decision that has no document to " +
    "live in. Ask for a decision only when two or more choices are real. Where only one is " +
    "real, make it, and tell the person what you did and why. A question about the design an " +
    "issue's document records is not this tool: write " +
    "it into that document as an ask block (dispatch doc-edit inserting an ask block at the " +
    "end of the section it concerns), at every phase, approved spec or not; the block reaches " +
    "the Inbox and its answer lands next to its context. Never give an ask an Approve option: a " +
    "document is approved through dispatch request-approval. Do not use this tool for a status " +
    "update or discussion; use dispatch message instead. Never create an issue to park a " +
    "question: the question is an ask on the issue it concerns. " +
    ASK_QUESTION_CONTRACT +
    " " +
    ASK_OPTIONS_CONTRACT +
    " For an action only a human can perform, state what it changes and risks as constraints, " +
    "and a safer alternative as a fact, never as an option. " +
    "Anything that requires a human to do, including a credential or grant renewal, is an ask, " +
    "never a message. Measure what you can first, and put the measurement and the size of the " +
    "population it covers in the question; drop an option that cannot fix most of that " +
    "population, and never offer it cut down. Offer an option not to act (Hold) only where not " +
    "acting is a real choice. Its option says what not acting costs. Set urgency high " +
    "when your work halts on the answer, and keep working on everything else. " +
    "Anchor a to-do about a document passage, thread reply_to/reply_to_ask, or cite a dispatch:// " +
    `reference — it must be answerable from its own text and anchor alone, never "see above". ` +
    `A quote anchor is pinned to its block. ${CLI_ASK_QUESTION_BOUND} ${ASK_BOUND_RULE} ` +
    "Image references count toward the server bound. An ask has at most 8 options. " +
    `${RELATED_CHECK_RESULT} ` +
    `An ask among the related items shows its state and a link to the original ask. ` +
    `${WRITE_REFUSAL_RETRY} ${OWNER_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z.string().describe("Project document artifact id, slug, or filename.").optional(),
    ref: z
      .string()
      .describe(
        "Optional dispatch:// reference (issue, document, block, message, or ask); appended to the question and rendered as a link."
      )
      .optional(),
    question: z
      .string()
      .describe(
        `${CLI_ASK_QUESTION_BOUND} ${ASK_QUESTION_CONTRACT} ${ASK_BOUND_RULE} ${WRITE_RECIPIENTS_RULE}`
      ),
    options: z
      .array(
        z.object({
          label: z.string().describe("Selectable option label."),
          description: z.string().optional().describe("What this option costs."),
        }),
        { max: 8 }
      )
      .optional()
      .describe(`${ASK_OPTIONS_CONTRACT} Up to 8 objects { label, description? }.`),
    multiple: z.boolean().describe("Whether multiple choices may be selected.").optional(),
    urgency: z.enum(ASK_URGENCIES).describe("Optional decision urgency.").optional(),
    anchor: z
      .object({
        artifact: z.string().describe("Artifact slug or id containing the quoted text."),
        quote: z.string().describe("Exact text the decision concerns."),
        occurrence: z
          .number({ int: true, min: 0 })
          .describe("Zero-based occurrence of the quote.")
          .optional(),
      })
      .describe("Optional document location for the question.")
      .optional(),
    images: imagesArgument(z, "the issue (or the project document's project)"),
  }),
  validation: documentOwnerValidation(true),
} as const satisfies DispatchToolSpec;
