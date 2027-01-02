import type { MyReplyRow } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";
import { heldPress } from "../../components/held-press";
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

const HEAD_LINE = "inline-flex shrink-0 items-center [&_button]:h-7 pointer-coarse:[&_button]:h-9";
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
      {(title) => (
        <span
          className={inHead ? HEAD_LINE : shown ? ROW_LINE : ROW_LINE_AT_HAND}
          data-head-dismiss={inHead ? "" : undefined}
        >
          <Button
            aria-label={`${label}: ${title ?? ""}`}
            data-inbox-dismiss={named.id}
            onClick={onClick}
            pending={live}
            variant="link"
          >
            {label}
          </Button>
        </span>
      )}
    </ThreadLine>
  );
}
