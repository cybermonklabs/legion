import { COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export const dispatch_resolve_comment = {
  name: "dispatch_resolve_comment",
  order: 1000,
  example: { comment: "01234567-0000-4000-8000-000000000001" },
  description:
    "Resolve a review comment thread once it has been addressed - typically your own comment " +
    "after the document was fixed. Any session or human may resolve any open comment on an " +
    "open issue or project document; dispatch reopen-comment reopens a resolved thread. " +
    "Not for asks: use dispatch resolve-ask.",
  arguments: (z) => ({
    comment: z.string().describe(COMMENT_ARGUMENT),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
