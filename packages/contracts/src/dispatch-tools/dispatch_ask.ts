import { ASK_URGENCIES, DISPATCH_ASK_OPTIONS_MAX } from "../dispatch-tools-constants";
import {
  ASK_BLOCK_FORM,
  ASK_BOUND_RULE,
  ASK_OPTIONS_CONTRACT,
  ASK_QUESTION_CONTRACT,
  ASK_WAITS_ON_THE_ASSIGNEE,
  askValidation,
  CLI_ASK_QUESTION_BOUND,
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  imagesArgument,
  OWNER_REFERENCE,
  RELATED_CHECK_RESULT,
  RELEASE_ASK_OPTIONS,
  WRITE_REFUSAL_RETRY,
} from "./shared";

export function dispatch_ask() {
  return {
    name: "dispatch_ask",
    order: 600,
    example: {
      issue: "DSP-1",
      question: "Release 4.2 is due Friday. The migration still needs review. When should it ship?",
      options: RELEASE_ASK_OPTIONS,
    },
    description:
      "Ask a person for an action, permission, or a choice that needs their judgment. " +
      `Ask another agent through Envoy or in an issue comment. ${ASK_WAITS_ON_THE_ASSIGNEE} ` +
      "For a decision about a design a document records, put an ask block in its section with dispatch doc-edit, even after approval.\n\n" +
      `${ASK_BLOCK_FORM}\n\n` +
      "Use dispatch plan-approve to record a plan review. Use dispatch request-approval for a person's approval of another document version. " +
      "Use dispatch comment --mention-person <login> for information a person needs now. " +
      "The command first compares the question with earlier answers. If a person may already have answered it, the command creates no question, shows those answers and exits 1. " +
      "Act on an answer that settles your question. If none does, ask again with --force. " +
      `${RELATED_CHECK_RESULT} Related asks have links and show their answer state when available. ` +
      `${WRITE_REFUSAL_RETRY} ${OWNER_REFERENCE}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "Document ID, slug, or filename. Required with --project. Use --anchor-json to quote a passage."
        )
        .optional(),
      ref: z
        .string()
        .describe(
          "Pass a dispatch:// reference to an issue, document, block, message, or ask. " +
            "An updated Dispatch server attaches it to the ask and adds a Ref: line only when the question does not already cite it. " +
            "With an older Dispatch server, the CLI writes the Ref: line into the question, also when the question cites the reference."
        )
        .optional(),
      under: z
        .string()
        .describe(
          "Pass the dispatch:// address of the issue, or of an ask, comment, message, requirement or check of it, to write the ask under that node of the issue's conversation tree."
        )
        .optional(),
      after: z
        .string()
        .describe(
          "With --under, pass the dispatch:// address of the node right above the ask's place among the nodes right under that node, or the --under address itself for the first place."
        )
        .optional(),
      responds_to: z
        .string()
        .describe(
          "Pass the dispatch:// address of the earlier ask or comment of the issue that the ask responds to, one that stands right under the same node: without --under the ask goes under that node too, and without --after right after that row and the rows that respond to it."
        )
        .optional(),
      question: z
        .string()
        .describe(
          `Write one question the person can answer from its text and anchor. ${ASK_QUESTION_CONTRACT} ` +
            "Measure first when you can. Include the result and how many items it covers. " +
            "For a request to act, state the risks and any safer alternative in the question, not in the options. " +
            `${CLI_ASK_QUESTION_BOUND} ${ASK_BOUND_RULE} ` +
            "When the result lists an audience, Dispatch calculates it at reply time and recalculates it on replay. " +
            "This list is not a delivery receipt. Unknown or missing does not mean nobody."
        ),
      options: z
        .array(
          z.object({
            label: z.string().describe("Selectable option label."),
            description: z.string().optional().describe("Consequence of choosing this option."),
          }),
          { max: DISPATCH_ASK_OPTIONS_MAX }
        )
        .optional()
        .describe(
          `Give at most ${DISPATCH_ASK_OPTIONS_MAX} options. ${ASK_OPTIONS_CONTRACT} Keep only options that address most of the measured cases. ` +
            "Offer Hold only if not acting is a real choice. Say what not acting costs."
        ),
      multiple: z.boolean().describe("Whether multiple choices may be selected.").optional(),
      urgency: z
        .enum(ASK_URGENCIES)
        .describe("Use high when work on this issue stops until the person answers.")
        .optional(),
      anchor: z
        .object({
          artifact: z.string().describe("Artifact slug or id containing the quoted text."),
          quote: z.string().describe("Exact text the decision concerns."),
          occurrence: z
            .number({ int: true, min: 0 })
            .describe("Zero-based occurrence of the quote.")
            .optional(),
        })
        .describe(
          "Select the document passage this question concerns. Dispatch marks the quoted text."
        )
        .optional(),
      images: imagesArgument(z, "the issue (or the project document's project)"),
      force: z
        .boolean()
        .describe(
          "Create the question without a comparison with earlier answers. Use this flag after a refusal, only if none of its answers settles your question. Say in the question what is different."
        )
        .optional(),
      refusal: z
        .string()
        .describe(
          "The ID that the refusal printed. Dispatch records which earlier answers you saw. Use it only with --force."
        )
        .optional(),
    }),
    validation: askValidation,
  } as const satisfies DispatchToolSpec;
}
