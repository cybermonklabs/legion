import type { BroadcastRequest } from "../agents/broadcast-plan";
import { broadcastKindParts, keptBroadcastInput } from "../agents/broadcast-queue";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

interface ComposedSend {
  readonly input: BroadcastRequest;
}

export const composeBroadcast = defineWriteKind<ComposedSend>({
  ...broadcastKindParts<ComposedSend>(),
  kept: shape.record({ input: keptBroadcastInput }) satisfies Shape<ComposedSend>,
  name: "inbox-compose-broadcast",
  recoverInIndicator: () => true,
});
