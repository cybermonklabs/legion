import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { earlierRepliesLabel } from "./thread-layout";

export function EarlierReplies({
  children,
  count,
  onToggle,
  open,
}: {
  children: (id: string) => ReactNode;
  count: number;
  onToggle: () => void;
  open: boolean;
}): ReactNode {
  const foldId = useId();
  if (count === 0) {
    return null;
  }
  return (
    <>
      <div className={`flex text-sm font-medium ${textPrimaryOnSurface}`}>
        <DisclosureButton aria-controls={foldId} onClick={onToggle} open={open} size="page">
          {open ? "Show fewer replies" : earlierRepliesLabel(count)}
        </DisclosureButton>
      </div>
      {open ? children(foldId) : null}
    </>
  );
}
