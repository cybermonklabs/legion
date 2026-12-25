import { useSyncExternalStore } from "react";
import { subscribeWarming, warmingNotice } from "./api";

/** The service's own words while a read waits for it, for example during its first data set. */
export function WarmingNotice() {
  const words = useSyncExternalStore(subscribeWarming, warmingNotice, warmingNotice);
  return words === null ? null : (
    <p className="warming-notice" role="status">
      {words}
    </p>
  );
}
