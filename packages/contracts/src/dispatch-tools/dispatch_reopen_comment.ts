import { COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export function dispatch_reopen_comment() {
  return {
    name: "dispatch_reopen_comment",
    order: 1100,
    example: { comment: "01234567-0000-4000-8000-000000000001" },
    description:
      "Reopen a resolved comment thread on an open issue or a project document. You need not be its author. " +
      "Pass the first comment in the thread. Dispatch refuses replies and comments under asks.",
    arguments: (z) => ({
      comment: z.string().describe(COMMENT_ARGUMENT),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
