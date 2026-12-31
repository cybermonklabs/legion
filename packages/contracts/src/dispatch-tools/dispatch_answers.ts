import { asOfArgument, type DispatchToolSpec } from "./shared";

export function dispatch_answers() {
  return {
    name: "dispatch_answers",
    order: 5600,
    example: {},
    description:
      "Read what people wrote to this session in the last 72 hours, newest first. " +
      "It includes answers, messages and their replies, mentions, and replies in your ask and comment threads. " +
      "It also includes comments on your documents and comments on issues routed to you. " +
      "Read the sender, time, item kind, and full text of posts that still have a body. " +
      "Use the item link, or the ID for a direct message. Answers show the selected options and a question preview. " +
      "Use it when the list of people's answers in your model request omits older items. A subagent reads its parent's items.",
    arguments: (z) => ({
      as_of: asOfArgument(z, "List the 72 hours before this time, with no later items."),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
