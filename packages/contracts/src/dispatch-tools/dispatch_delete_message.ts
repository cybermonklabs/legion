import { type DispatchToolSpec, MESSAGE_ARGUMENT } from "./shared";

export const dispatch_delete_message = {
  name: "dispatch_delete_message",
  order: 2300,
  example: { message: "01234567-0000-4000-8000-000000000001" },
  description:
    "Withdraw an issue message you wrote, where the text itself should not stand. The author " +
    "alone may delete a message: every other caller is refused 403 NOT_AUTHOR. Only a message on " +
    "an issue is deleted; a message of a direct conversation, which names no issue, is refused " +
    "409 NOT_AN_ISSUE_MESSAGE. The message keeps its id and its place in its thread, and no read " +
    "of it gives any part of its body again: each read of it marks it deleted and names who " +
    "deleted it and when, and the events of a reply's creation and of each edit of the reply " +
    "written before the delete keep the preview of it they carried. " +
    "Its replies keep their own text, each send still waiting is failed, and search stops " +
    "matching it. A Dispatch of this release keeps the body: dispatch read --ref " +
    "dispatch://KEY/message/<id> " +
    "--history then marks the message deleted and lists no body. Correct a wording with " +
    "dispatch edit-message instead. A message of a closed issue is deleted too, and a second " +
    "delete is refused 409 POST_DELETED. A send its sender moves while the delete is being " +
    "written is 409 DELETE_CONTENDED, with nothing written: run the same command again.",
  arguments: (z) => ({
    message: z.string().describe(MESSAGE_ARGUMENT),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
