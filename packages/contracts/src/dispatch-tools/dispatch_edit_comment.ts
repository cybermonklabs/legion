import { BODY_BLOCK_RULE, COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export const dispatch_edit_comment = {
  name: "dispatch_edit_comment",
  order: 1900,
  example: {
    comment: "01234567-0000-4000-8000-000000000001",
    body: "Corrected: the retry window is 72 hours, not 24.",
  },
  description:
    "Replace the body of a comment or a suggestion you wrote, to correct it. The author alone " +
    "may edit a comment: every other caller is refused 403 NOT_AUTHOR. The comment keeps its " +
    "id, its place in its thread and its anchor, and every read of it carries the time of the " +
    "edit. A Dispatch of this release keeps the body you replace: " +
    "dispatch read --ref dispatch://KEY/comment/<id> --history lists each earlier body with the " +
    "actor that replaced it and the time. Use it to correct what you wrote, never to answer: a " +
    "new point is a reply (dispatch comment --reply-to), which the thread shows in its own " +
    "place. A comment of a closed issue is edited too, and a deleted comment is refused 409 " +
    `POST_DELETED. ${BODY_BLOCK_RULE}`,
  arguments: (z) => ({
    comment: z.string().describe(COMMENT_ARGUMENT),
    body: z
      .string()
      .describe(`The comment's new body, which replaces the old one whole. ${BODY_BLOCK_RULE}`),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
