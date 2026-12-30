import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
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

/** A thread's Dismiss (Move to Inbox in Done) and, where the server allows new mutes, its Mute.
 *  `mute` false leaves Mute out. The Inbox page's rows do: the open thread's header holds Mute
 *  from 1280 px and its strip's More below that, and `m` mutes the selected row, so a row's
 *  title keeps the room it has with mutes held. The drawer's cards keep Mute beside Dismiss. */
export function DismissControl({
  mute = true,
  shown = false,
  thread,
}: {
  mute?: boolean;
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
  const placeClass = `inline-flex min-h-11 shrink-0 items-center md:min-h-8 ${
    shown
      ? ""
      : "opacity-0 focus-within:opacity-100 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100"
  }`;
  return (
    <ThreadLine thread={thread}>
      {(line) => {
        const control = (text: string, mute = false) => (
          <span className={placeClass}>
            <Button
              aria-label={`${text}: ${line ?? ""}`}
              data-inbox-dismiss={mute ? undefined : named.id}
              data-inbox-mute={mute ? named.id : undefined}
              onClick={(event) => {
                if (event.detail > 1) return;
                armHeldClick(event);
                if (mute) dismiss.dismiss(named, true);
                else dismiss.dismiss(named);
              }}
              pending={pending !== undefined}
              variant="link"
            >
              {text}
            </Button>
          </span>
        );
        return (
          <>
            {restoring && named.muted ? <span className="shrink-0 text-xs">Muted</span> : null}
            {!mute || named.muted || dismiss.canMute !== true
              ? null
              : control(pending?.action === "mute" ? "Muting…" : "Mute", true)}
            {control(label)}
          </>
        );
      }}
    </ThreadLine>
  );
}
