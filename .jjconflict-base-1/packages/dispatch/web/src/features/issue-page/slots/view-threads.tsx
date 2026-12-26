import { type ReactNode, useEffect } from "react";

import { ThreadsView } from "../threads/ThreadsView";
import type { ViewSlotProps } from "./stage";

export function ViewThreadsSlot({ acts, issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  return (
    <ThreadsView
      {...(acts === undefined ? {} : { addressActs: acts })}
      issue={issue}
      route={route}
    />
  );
}
