import { COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export const dispatch_reopen_comment = {
  name: "dispatch_reopen_comment",
  order: 1100,
  example: { comment: "01234567-0000-4000-8000-000000000001" },
  description:
    "Reopen a resolved comment thread, so it reads as open again, as this session's write. Any " +
    "session or human may reopen any resolved thread on an open issue or project document; a " +
    "thread of a closed issue is refused 409 ISSUE_CLOSED. Name the thread's first comment: a " +
    "reply, or a comment in an ask's thread, is refused 400 INVALID_COMMENT. " +
    "dispatch resolve-comment resolves the thread again.",
  arguments: (z) => ({
    comment: z.string().describe(COMMENT_ARGUMENT),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
