import { BODY_BLOCK_RULE, type DispatchToolSpec, MESSAGE_ARGUMENT } from "./shared";

export const dispatch_edit_message = {
  name: "dispatch_edit_message",
  order: 2200,
  example: {
    message: "01234567-0000-4000-8000-000000000001",
    body: "Corrected: the export runs at 02:00 UTC, not 02:00 local.",
  },
  description:
    "Replace the body of an issue message you wrote, to correct it. The author alone may edit a " +
    "message: every other caller is refused 403 NOT_AUTHOR. Only a message on an issue is " +
    "edited; a message of a direct conversation, which names no issue, is refused 409 " +
    "NOT_AN_ISSUE_MESSAGE. The message keeps its id and its place in its thread, and every read " +
    "of it carries the time of the edit. A Dispatch of this release keeps the body you replace: " +
    "dispatch read --ref dispatch://KEY/message/<id> --history lists each earlier body with the " +
    "actor that replaced it and the time. Use it to correct what you wrote, never to answer: a " +
    "new point is a reply (dispatch message --in-reply-to). The block ids follow the new text, " +
    "so a reply that names a block of this message may name a block the edit removed. A message " +
    `of a closed issue is edited too, and a deleted message is refused 409 POST_DELETED. ${BODY_BLOCK_RULE}`,
  arguments: (z) => ({
    message: z.string().describe(MESSAGE_ARGUMENT),
    body: z
      .string()
      .describe(`The message's new body, which replaces the old one whole. ${BODY_BLOCK_RULE}`),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
