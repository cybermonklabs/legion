import type { ReactNode } from "react";

import { unreadDotBg } from "../../theme/classes";

export function UnreadDot(): ReactNode {
  return (
    <span
      aria-label="Unread"
      className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
      role="img"
    />
  );
}
