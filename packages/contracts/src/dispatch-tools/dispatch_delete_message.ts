import { type DispatchToolSpec, MESSAGE_ARGUMENT } from "./shared";

export function dispatch_delete_message() {
  return {
    name: "dispatch_delete_message",
    order: 2300,
    example: { message: "01234567-0000-4000-8000-000000000001" },
    description:
      "Delete an issue message you wrote, even on a closed issue. To correct the wording instead, use dispatch edit-message. " +
      "The thread keeps the message ID and replies. Reads, including history, show the deletion and omit the body and block text. " +
      "Deletion does not erase stored bodies. Earlier events may still show previews of the deleted text. Search stops matching it. " +
      "Dispatch marks pending sends as failed. If you get DELETE_CONTENDED, read the message. If it is not deleted, run the same command again.",
    arguments: (z) => ({
      message: z.string().describe(MESSAGE_ARGUMENT),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
