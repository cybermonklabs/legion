import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import { dsGhostControlStart } from "../../components/design-controls";
import { textPrimaryOnSurface } from "../../theme/classes";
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
  // biome-ignore lint/plugin/free-element-prop: a render callback, so the replies are built only while they are shown, under the id that the button names (aria-controls)
  replies: (id: string) => ReactNode;
}): ReactNode {
  const foldId = useId();
  if (count === 0) {
    return null;
  }
  const words = open ? "Show fewer replies" : earlierRepliesLabel(count);
  return (
    <>
      {framed ? (
        // biome-ignore lint/plugin/native-control: the fold on the Inbox card, a ghost control (dsGhostControlStart: 8 px inset, 28 px tall, 36 px on touch), which no variant of the shared Button is
        <button
          aria-controls={foldId}
          aria-expanded={open}
          className={`${dsGhostControlStart} ${textPrimaryOnSurface}`}
          onClick={onToggle}
          type="button"
        >
          {words}
        </button>
      ) : (
        <div className="flex min-h-11">
          <Button
            aria-controls={foldId}
            aria-expanded={open}
            onClick={onToggle}
            variant="link"
            wrap
          >
            {words}
          </Button>
        </div>
      )}
      {open ? replies(foldId) : null}
    </>
  );
}
