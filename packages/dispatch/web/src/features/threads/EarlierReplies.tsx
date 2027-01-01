import { type ReactNode, useId } from "react";

import { dsGhostControlStart } from "../../components/design-controls";
import { textPrimaryOnSurface } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { earlierRepliesLabel } from "./thread-layout";

export function EarlierReplies({
  count,
  framed = false,
  onToggle,
  open,
  replies,
}: {
  count: number;
  framed?: boolean;
  onToggle: () => void;
  open: boolean;
  replies: (id: string) => ReactNode;
}): ReactNode {
  const foldId = useId();
  if (count === 0) {
    return null;
  }
  return (
    <>
      <button
        aria-controls={foldId}
        aria-expanded={open}
        className={
          framed
            ? `${dsGhostControlStart} ${textPrimaryOnSurface}`
            : `min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`
        }
        onClick={onToggle}
        type="button"
      >
        {open ? "Show fewer replies" : earlierRepliesLabel(count)}
      </button>
      {open ? replies(foldId) : null}
    </>
  );
}
