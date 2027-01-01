import {
  CONVERSATION_NODE_ANSWER,
  CONVERSATION_SOURCES,
  conversationNodeRevision,
  type DispatchToolSpec,
  firstCheckArguments,
  ISSUE_REFERENCE,
} from "./shared";

export function dispatch_requirement() {
  return {
    name: "dispatch_requirement",
    order: 6750,
    example: {
      issue: "DSP-1",
      under: "dispatch://DSP-1/ask/01234567-0000-4000-8000-000000000001",
      text: "A reload keeps every saved row.",
    },
    description:
      "Propose one requirement of an issue's spec, under the exchange with a person that decided it. " +
      `--under names that source on this issue: ${CONVERSATION_SOURCES}. ` +
      "On an issue with a parent issue it names instead the requirement of the parent issue (dispatch://requirement/<uuid>) or the step of its plan (dispatch://KEY/plan#b-<id>) that the requirement serves. " +
      "Dispatch refuses any other parent with 400 NODE_NEEDS_SOURCE: ask the person first with dispatch ask, then write the requirement under the answer. " +
      "Name with --informed-by each other ask, comment, message or constraint of the issue that also informed the requirement; it never replaces --under. " +
      "With --node dispatch://requirement/<uuid>, change its --text, replace its --informed-by list or empty it with --clear-informed-by, move it --under another source, or --delete it. " +
      "A change of the informed-by list needs --revision, and alone leaves an accepted requirement accepted. " +
      "With --check-text and the other --check-<flag> flags, each a flag of dispatch check, propose its first check in the same write; a refused check writes no requirement. " +
      CONVERSATION_NODE_ANSWER,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      under: z
        .string({ min: 1 })
        .describe("The source address the requirement stands under. Required to create.")
        .optional(),
      informed_by: z
        .array(z.string({ min: 1 }))
        .describe(
          "An ask, comment, message or constraint of this issue, other than the source, that informed the requirement. Repeat it for each one. " +
            "With --node it replaces the whole list and needs --revision: read the present list and the revision with `dispatch read --issue KEY --view conversation`, and name again each address to keep."
        )
        .optional(),
      text: z
        .string({ min: 1 })
        .describe("The requirement: one decision, in the person's terms. Required to create.")
        .optional(),
      node: z
        .string({ min: 1 })
        .describe("The dispatch://requirement/<uuid> to change or delete.")
        .optional(),
      revision: conversationNodeRevision(z, ", or the informed-by list"),
      delete: z
        .boolean()
        .describe(
          "With --node: delete the requirement. A session deletes only a proposal it wrote that a person never accepted; for any other requirement Dispatch refuses with DELETE_NOT_PERMITTED, and a person rejects it in the issue's Conversation tab. Dispatch refuses with REQUIREMENT_HAS_CHECKS while a check serves this requirement alone."
        )
        .optional(),
      ...firstCheckArguments(z),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
