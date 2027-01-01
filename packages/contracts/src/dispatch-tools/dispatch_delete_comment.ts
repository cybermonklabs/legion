import { COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export function dispatch_delete_comment() {
  return {
    name: "dispatch_delete_comment",
    order: 2000,
    example: { comment: "01234567-0000-4000-8000-000000000001" },
    description:
      "Delete a comment or suggestion you wrote, even on a closed issue. " +
      "Use dispatch edit-comment for a correction. Use dispatch resolve-comment for addressed feedback. " +
      "The thread keeps the comment ID and replies. Reads, including history, show the deletion and omit the body and block text. " +
      "Deletion does not erase stored bodies. Earlier events may still show previews of the deleted text. Search stops matching it. " +
      "Dispatch marks pending mention sends as failed and removes pending replacements from live documents. " +
      "Accepted replacements stay. A suggestion in a retired document stays visible there. Dispatch writes no new version of that document. " +
      "If you get DELETE_CONTENDED or EDIT_LOST_TO_CONCURRENT_CHANGE, nothing changed. Run the same command again.",
    arguments: (z) => ({
      comment: z.string().describe(COMMENT_ARGUMENT),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
