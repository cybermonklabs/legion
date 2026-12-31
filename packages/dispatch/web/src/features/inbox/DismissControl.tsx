import { Button } from "@legion/design/ui";
import { type ComponentProps, createContext, type ReactNode, useContext } from "react";

import type { MyReplyRow } from "../../api/types";
import { dsHeight } from "../../components/design-controls";
import { armHeldClick, heldPress } from "../../components/held-press";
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

function ThreadPress({
  inHead,
  onPress,
  pending,
  ...props
}: Omit<ComponentProps<"button">, "children" | "className" | "onClick" | "type"> & {
  readonly children: string;
  readonly inHead: boolean;
  readonly onPress: () => void;
  readonly pending: boolean;
}): ReactNode {
  if (inHead) {
    const press = heldPress(pending, onPress);
    return (
      <button
        {...props}
        aria-disabled={press["aria-disabled"]}
        className={`ds-control ${dsHeight} shrink-0 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText} ${linkHoverText}`}
        onClick={(event) => {
          if (event.detail <= 1) press.onClick(event);
        }}
        type="button"
      />
    );
  }
  return (
    <Button
      {...props}
      onClick={(event) => {
        if (event.detail > 1) return;
        armHeldClick(event);
        onPress();
      }}
      pending={pending}
      variant="link"
    >
      {props.children}
    </Button>
  );
}

/** A thread's Dismiss (Move to Inbox in Done) and, where the server allows new mutes, its Mute.
 *  `mute` false leaves Mute out. The Inbox page's rows do: the open thread's header holds Mute
 *  from 1280 px and its strip's More below that, and `m` mutes the selected row, so a row's
 *  title keeps the room it has with mutes held. The drawer's cards keep Mute beside Dismiss. */
export function DismissControl({
  inHead = false,
  mute = true,
  shown = inHead,
  thread,
}: {
  inHead?: boolean;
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
  const placeClass = `inline-flex ${inHead ? dsHeight : "min-h-11 md:min-h-8"} shrink-0 items-center ${
    shown
      ? ""
      : "opacity-0 focus-within:opacity-100 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100"
  }`;
  return (
    <ThreadLine thread={thread}>
      {(line) => {
        const control = (text: string, mute = false) => (
          <span className={placeClass}>
            <ThreadPress
              aria-label={`${text}: ${line ?? ""}`}
              data-inbox-dismiss={mute ? undefined : named.id}
              data-inbox-mute={mute ? named.id : undefined}
              inHead={inHead}
              onPress={() => {
                if (mute) dismiss.dismiss(named, true);
                else dismiss.dismiss(named);
              }}
              pending={pending !== undefined}
            >
              {text}
            </ThreadPress>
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
