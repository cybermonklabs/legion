import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { earlierRepliesLabel } from "./thread-layout";

export function EarlierReplies({
  count,
  onToggle,
  open,
  replies,
}: {
  count: number;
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
      <div className="flex min-h-11">
        <Button aria-controls={foldId} aria-expanded={open} onClick={onToggle} variant="link" wrap>
          {open ? "Show fewer replies" : earlierRepliesLabel(count)}
        </Button>
      </div>
      {open ? replies(foldId) : null}
    </>
  );
}
