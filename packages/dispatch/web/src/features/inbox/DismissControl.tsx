import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { dsHeight } from "../../components/design-controls";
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

export function DismissControl({
  inHead = false,
  shown = inHead,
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
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <span
          className={`inline-flex shrink-0 items-center ${inHead ? dsHeight : "max-md:not-any-pointer-coarse:min-h-11 md:min-h-8"} ${
            shown
              ? ""
              : "opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100"
          }`}
        >
          <Button
            aria-label={`${label}: ${line ?? ""}`}
            data-inbox-dismiss={named.id}
            onClick={(event) => {
              if (event.detail <= 1) press.onClick(event);
            }}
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
