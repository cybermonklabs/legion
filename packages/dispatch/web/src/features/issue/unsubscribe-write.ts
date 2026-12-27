import { defineWriteKind } from "../writes/write-store";
import { UNSUBSCRIBE_AGAIN_NOTE } from "./unsubscribe-words";

/** What each place that sends an unsubscribe gives `useKeyedWrite`, beside its own request. */
export const unsubscribeWrite = {
  detail: () => null,
  kind: defineWriteKind<null>({
    kept: (value): value is null => value === null,
    name: "unsubscribe",
    retryAnewNote: UNSUBSCRIBE_AGAIN_NOTE,
  }),
  target: () => undefined,
} as const;
