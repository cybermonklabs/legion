import { COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export function dispatch_resolve_comment() {
  return {
    name: "dispatch_resolve_comment",
    order: 1000,
    example: { comment: "01234567-0000-4000-8000-000000000001" },
    description:
      "Resolve a comment thread. Pass its first comment. A reply ID resolves only that reply, which reopen-comment cannot undo. " +
      "You can resolve someone else's comment on an open issue or a project document. " +
      "Use dispatch reopen-comment to reopen a thread. To close an ask itself, use dispatch resolve-ask.",
    arguments: (z) => ({
      comment: z.string().describe(COMMENT_ARGUMENT),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
