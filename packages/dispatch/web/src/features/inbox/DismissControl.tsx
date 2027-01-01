import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { dsHeight } from "../../components/design-controls";
import { heldPress } from "../../components/held-press";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import type { InboxShow } from "../refs/routes";
import { RowsLeftContext } from "./rows-left";
import { ThreadLine } from "./ThreadTitle";
import { dismissThreadRow, type InboxDismissRow } from "./useInboxDismiss";

export interface RowDismiss {
  dismiss: (row: InboxDismissRow) => void;
  pending: ReadonlySet<string>;
  show: InboxShow;
}

export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);

const ROW_LINE = "inline-flex min-h-11 items-center md:min-h-8";
const ROW_LINE_AT_HAND = `${ROW_LINE} opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 any-pointer-coarse:opacity-100`;

export function DismissControl({
  inHead = false,
  shown = false,
  thread,
}: {
  inHead?: boolean;
  shown?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const dismiss = useContext(RowDismissContext);
  const left = useContext(RowsLeftContext);
  if (dismiss === undefined) return null;
  const named = dismissThreadRow(thread);
  if (left.has(named.id)) return null;
  const restoring = dismiss.show === "done";
  const live = dismiss.pending.has(named.id);
  const idleLabel = restoring ? "Move to Inbox" : "Dismiss";
  const label = live ? (restoring ? "Moving…" : "Dismissing…") : idleLabel;
  const press = heldPress(live, () => dismiss.dismiss(named));
  const onClick: typeof press.onClick = (event) => {
    if (event.detail <= 1) press.onClick(event);
  };
  return (
    <ThreadLine thread={thread}>
      {(title) => {
        const name = `${label}: ${title ?? ""}`;
        return inHead ? (
          // biome-ignore lint/plugin/native-control: every control of a card's head is as high as the others, 28 px with a mouse and 36 px by touch; the design's link button is one line of text
          <button
            aria-disabled={press["aria-disabled"]}
            aria-label={name}
            className={`ds-control ${dsHeight} shrink-0 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText} ${linkHoverText}`}
            data-inbox-dismiss={named.id}
            onClick={onClick}
            type="button"
          >
            {label}
          </button>
        ) : (
          <span className={shown ? ROW_LINE : ROW_LINE_AT_HAND}>
            <Button
              aria-label={name}
              data-inbox-dismiss={named.id}
              onClick={onClick}
              pending={live}
              variant="link"
            >
              {label}
            </Button>
          </span>
        );
      }}
    </ThreadLine>
  );
}
