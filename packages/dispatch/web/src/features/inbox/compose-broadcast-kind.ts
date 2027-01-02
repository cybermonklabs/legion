import type { BroadcastRequest } from "../agents/broadcast-plan";
import { defineBroadcastKind, keptBroadcastInput } from "../agents/broadcast-queue";
import { type Shape, shape } from "../writes/tab-storage";

interface ComposedSend {
  readonly input: BroadcastRequest;
}

export const composeBroadcast = defineBroadcastKind<ComposedSend>({
  kept: shape.record({ input: keptBroadcastInput }) satisfies Shape<ComposedSend>,
  name: "inbox-compose-broadcast",
  recoverInIndicator: () => true,
});
