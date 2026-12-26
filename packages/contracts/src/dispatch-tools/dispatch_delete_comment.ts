import { COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export const dispatch_delete_comment = {
  name: "dispatch_delete_comment",
  order: 2000,
  example: { comment: "01234567-0000-4000-8000-000000000001" },
  description:
    "Withdraw a comment or a suggestion you wrote, where the text itself should not stand. The " +
    "author alone may delete a comment: every other caller is refused 403 NOT_AUTHOR. The " +
    "comment keeps its id and its place in its thread, and no read of it gives any part of its " +
    "body again: each read of it marks it deleted and names who deleted it and when. The " +
    "events of a reply's creation and of each edit of the reply written before the delete keep " +
    "the preview of it they carried, and the document's events written " +
    "before the delete keep the name an accepted suggestion gave its version, which the delete " +
    "renames. Its " +
    "replies keep their own text and their own places, a suggestion's replacement text goes " +
    "from the comment with the body (an accepted one's stays in the document as its own text), " +
    "the document's margin mark holds no text, each mention delivery still waiting is failed, " +
    "and search stops matching it. A suggestion of it still waiting is rejected out of the " +
    "document before the body goes, so the text an insert suggestion put there goes with it. " +
    "A retired document takes no new text, so there the suggestion and the margin mark stay " +
    "as its frozen text holds them, and the delete writes no version of it. " +
    "Every block of it loses the text each revision recorded, so a reference pinned to a block " +
    "of the comment reads none either. A Dispatch of this release keeps the body: " +
    "dispatch read --ref dispatch://KEY/comment/<id> --history then marks the comment deleted " +
    "and lists no body. Correct a wording with dispatch edit-comment instead, and close an " +
    "addressed thread with dispatch resolve-comment. A comment of a closed issue is deleted " +
    "too, and a second delete is refused 409 POST_DELETED. A mention delivery its sender moves " +
    "while the delete is being written is 409 DELETE_CONTENDED, with nothing written: run the " +
    "same command again.",
  arguments: (z) => ({
    comment: z.string().describe(COMMENT_ARGUMENT),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
