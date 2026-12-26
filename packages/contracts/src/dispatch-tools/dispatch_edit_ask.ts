import { ASK_URGENCIES } from "../dispatch-tools-constants";
import {
  ASK_BOUND_RULE,
  ASK_IS_FOR_A_PERSON,
  ASK_OPTIONS_CONTRACT,
  ASK_QUESTION_CONTRACT,
  ASK_WAITS_ON_THE_ASSIGNEE,
  type DispatchToolSpec,
  deleteCountArgument,
  RELEASE_ASK_OPTIONS,
} from "./shared";

export const dispatch_edit_ask = {
  name: "dispatch_edit_ask",
  order: 700,
  example: {
    ask: "01234567-0000-4000-8000-000000000001",
    question: "The release 4.2 migration review is scheduled for Monday. When should it ship?",
    options: RELEASE_ASK_OPTIONS,
  },
  description:
    `${ASK_IS_FOR_A_PERSON} ${ASK_WAITS_ON_THE_ASSIGNEE} ` +
    "Edit an open question in place. Use it to correct or refine the same decision; retract the " +
    "old ask and open a new one when the decision itself changes. " +
    ASK_QUESTION_CONTRACT +
    " " +
    ASK_OPTIONS_CONTRACT +
    " Previous text remains in the event log. Only the asking session can edit it; answered or " +
    "resolved asks cannot be edited. An ask that lives as an `ask` block in a document is written " +
    "in the document too, changing only the fields you name - pass urgency alone and the " +
    "question's wording, formatting, links and comment anchors are untouched - so the edit " +
    "writes a document version and closes a spec's design gate until that version is approved; " +
    "text the block cannot carry back unchanged is refused, naming the field - an option label " +
    'containing ": ", the separator between a label and its description, is one example.',
  arguments: (z) => ({
    ask: z
      .string()
      .describe(
        "Ask id (uuid); an 8+ hex prefix unique among this session's own open asks works too."
      ),
    question: z
      .string()
      .optional()
      .describe(`${ASK_QUESTION_CONTRACT} Replaces the ask's question. ${ASK_BOUND_RULE}`),
    options: z
      .array(
        z.object({
          label: z.string().describe("Selectable option label."),
          description: z.string().optional().describe("What this option costs."),
        }),
        { max: 8 }
      )
      .optional()
      .describe(
        `${ASK_OPTIONS_CONTRACT} Replaces the ask's options; up to 8 objects { label, description? }.`
      ),
    multiple: z.boolean().describe("Whether multiple choices may be selected.").optional(),
    urgency: z.enum(ASK_URGENCIES).describe("Replacement decision urgency.").optional(),
    delete_count: deleteCountArgument(z),
  }),
  validation: {
    check: (value) => {
      const input = value as {
        readonly question?: unknown;
        readonly options?: unknown;
        readonly multiple?: unknown;
        readonly urgency?: unknown;
      };
      return (
        typeof input.question === "string" ||
        Array.isArray(input.options) ||
        typeof input.multiple === "boolean" ||
        typeof input.urgency === "string"
      );
    },
    message: "Ask edit requires at least one field besides ask.",
  },
} as const satisfies DispatchToolSpec;
