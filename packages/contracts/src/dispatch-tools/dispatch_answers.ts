import { asOfArgument, type DispatchToolSpec } from "./shared";

export const dispatch_answers = {
  name: "dispatch_answers",
  order: 5600,
  example: {},
  description:
    "List every answer and comment a person wrote to this session in the last 72 hours, newest first, each in full: " +
    "answers to its asks, replies on its asks and in its comment threads, comments on its documents and on issues routed to it, " +
    "mentions of it, messages to it and replies to its messages. Each item names its time, its writer, what it is, its " +
    "dispatch:// reference and its issue or document, an answer's question and choices, and the words, never cut. " +
    "Run it when the list of people's answers on a model request says it left older items out. " +
    "dispatch unfollow --comment <id> leaves a comment thread: its later replies stop reaching this session, except a reply that mentions it, " +
    "every reply until this session releases the issue's claim if it holds it (dispatch claim --release), and every reply while the issue's route names it. " +
    "It reads this session's id from CLAUDE_CODE_SESSION_ID under Claude Code and DISPATCH_SESSION_ID elsewhere, so a subagent reads its parent's.",
  arguments: (z) => ({
    as_of: asOfArgument(
      z,
      "It lists what people wrote in the 72 hours before that time, and nothing written after it."
    ),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
