import type { Message } from "@legion/contracts";

export function messageCorrectionFields(): Pick<
  Message,
  "deleted_at" | "deleted_by" | "edited_at"
> {
  return { deleted_at: null, deleted_by: null, edited_at: null };
}
