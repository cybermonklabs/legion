import { asOfArgument, type DispatchToolSpec } from "./shared";

export const dispatch_open_asks = {
  name: "dispatch_open_asks",
  order: 5500,
  example: {},
  description:
    "List active unanswered asks, oldest first, with age and whose reply is needed. Omit project to " +
    "see only this session's own authored asks (call before saying you are waiting for human input); " +
    "supply project to see every open ask across that project's issues and documents, whoever authored " +
    "them.",
  arguments: (z) => ({
    project: z
      .string()
      .describe(
        "Project key; when supplied, lists every open ask in the project instead of only this session's own."
      )
      .optional(),
    as_of: asOfArgument(
      z,
      "It lists the asks that were open at that time, and counts each age from that time."
    ),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
