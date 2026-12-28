import { useSyncExternalStore } from "react";
import { warmingClass } from "../../shared/page-markers";
import { subscribeWarming, warmingNotice } from "./api";

/** The service's own words while a read waits for it, for example during its first data set. */
export function WarmingNotice() {
  const words = useSyncExternalStore(subscribeWarming, warmingNotice, warmingNotice);
  return words === null ? null : (
    <p className={warmingClass} role="status">
      {words}
    </p>
  );
}
