import { createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import type { InboxShow } from "../refs/routes";
import { RowsLeftContext } from "./rows-left";
import { ThreadLine } from "./ThreadTitle";
import { dismissThreadRow, type InboxDismissRow, type PendingDismiss } from "./useInboxDismiss";

export interface RowDismiss {
  dismiss: (row: InboxDismissRow, mute?: boolean) => void;
  canMute?: boolean;
  pending: ReadonlyMap<string, PendingDismiss>;
  show: InboxShow;
}

export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);

export function DismissControl({
  shown = false,
  thread,
}: {
  shown?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const dismiss = useContext(RowDismissContext);
  const left = useContext(RowsLeftContext);
  if (dismiss === undefined) return null;
  const named = dismissThreadRow(thread);
  if (left.has(named.id)) return null;
  const restoring = dismiss.show === "done";
  const pending = dismiss.pending.get(named.id);
  const taking = pending?.action === (restoring ? "restore" : "dismiss");
  const idleLabel = restoring ? "Move to Inbox" : "Dismiss";
  const label = taking ? (restoring ? "Moving…" : "Dismissing…") : idleLabel;
  const buttonClass = `min-h-11 shrink-0 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-8 ${linkText} ${linkHoverText} ${
    shown
      ? ""
      : "opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100"
  }`;
  return (
    <ThreadLine thread={thread}>
      {(line) => {
        const control = (text: string, mute = false) => {
          const press = heldPress(pending !== undefined, () =>
            mute ? dismiss.dismiss(named, true) : dismiss.dismiss(named)
          );
          return (
            <button
              aria-disabled={press["aria-disabled"]}
              aria-label={`${text}: ${line ?? ""}`}
              className={buttonClass}
              data-inbox-dismiss={mute ? undefined : named.id}
              data-inbox-mute={mute ? named.id : undefined}
              onClick={(event) => {
                if (event.detail <= 1) press.onClick(event);
              }}
              type="button"
            >
              {text}
            </button>
          );
        };
        return (
          <>
            {restoring && named.muted ? <span className="shrink-0 text-xs">Muted</span> : null}
            {named.muted || dismiss.canMute !== true
              ? null
              : control(pending?.action === "mute" ? "Muting…" : "Mute", true)}
            {control(label)}
          </>
        );
      }}
    </ThreadLine>
  );
}
