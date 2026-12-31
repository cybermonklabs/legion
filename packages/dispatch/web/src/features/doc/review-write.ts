import { shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

export const reviewWrite = defineWriteKind<{ readonly reason?: string }>({
  draft: (write) => write.detail.reason,
  kept: shape.record({ reason: shape.optional(shape.string) }),
  name: "review",
});
