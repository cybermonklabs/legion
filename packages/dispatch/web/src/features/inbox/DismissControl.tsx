import { Button } from "@legion/design/ui";
import { type ComponentProps, createContext, type ReactNode, useContext, useEffect } from "react";
import { createPortal } from "react-dom";

import type { MyReplyRow } from "../../api/types";
import { dsHeight } from "../../components/design-controls";
import { armHeldClick, heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { RefusalHost } from "../../components/refusal-host";
import { StripMeasure } from "../../components/strip-text";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import type { InboxShow } from "../refs/routes";
import { RowsLeftContext } from "./rows-left";
import { ThreadLine } from "./ThreadTitle";
import {
  dismissThreadRow,
  type InboxDismissRow,
  type MuteRefusal,
  type PendingDismiss,
} from "./useInboxDismiss";

export interface RowDismiss {
  dismiss: (row: InboxDismissRow, mute?: boolean) => void;
  canMute?: boolean;
  muteRefusal?: MuteRefusal;
  pending: ReadonlyMap<string, PendingDismiss>;
  show: InboxShow;
  takeMuteNote?: (id: string) => () => void;
}

export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);

/** Whether Done draws this thread as a muted one, which the card head says in its status place
 *  (`HeadControlsPlace`) rather than beside its Move to Inbox. */
export function useMutedInDone(thread: MyReplyRow | undefined): boolean {
  const dismiss = useContext(RowDismissContext);
  if (thread === undefined || dismiss === undefined || dismiss.show !== "done") return false;
  return dismissThreadRow(thread).muted === true;
}

const MUTING = "Muting…";

type ThreadPlace = "head" | "menu" | "row";

function ThreadPress({
  onPress,
  pending,
  place,
  ...props
}: Omit<ComponentProps<"button">, "children" | "className" | "onClick" | "type"> & {
  readonly children: string;
  readonly onPress: () => void;
  readonly pending: boolean;
  readonly place: ThreadPlace;
}): ReactNode {
  if (place === "head") {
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

function MuteAction({
  dismiss,
  line,
  named,
  pending,
  place,
  placeClass,
}: {
  dismiss: RowDismiss;
  line: string | undefined;
  named: InboxDismissRow;
  pending: PendingDismiss | undefined;
  place: ThreadPlace;
  placeClass: string;
}): ReactNode {
  const host = useContext(RefusalHost);
  const { takeMuteNote } = dismiss;
  const { id } = named;
  useEffect(() => (host === null ? undefined : takeMuteNote?.(id)), [host, id, takeMuteNote]);
  const muting = pending?.action === "mute";
  const label = muting ? MUTING : "Mute";
  const refused = dismiss.muteRefusal;
  const note =
    host === null || refused === undefined || !refused.ids.includes(id) ? null : (
      <QueryError alert compact message={refused.note} onRetry={refused.retry} retrying={muting} />
    );
  return (
    <span className={placeClass}>
      <span className="grid items-center *:col-start-1 *:row-start-1">
        <ThreadPress
          aria-label={`${label}: ${line ?? ""}`}
          data-inbox-mute={id}
          onPress={() => dismiss.dismiss(named, true)}
          pending={pending !== undefined}
          place={place}
          role={place === "menu" ? "menuitem" : undefined}
        >
          {label}
        </ThreadPress>
        <StripMeasure className="whitespace-nowrap text-sm font-medium" text={MUTING} />
      </span>
      {note === null || host === null ? null : createPortal(note, host)}
    </span>
  );
}

/** A thread's Dismiss (Move to Inbox in Done) and, where the server allows new mutes, its Mute.
 *  `mute` false leaves Mute out, as the list's own rows do: their titles keep the room they have
 *  with mutes held, and `m` mutes the row in hand. A card's head holds Mute beside Dismiss
 *  (`place` "head"), or in the head's More where the band has no room for it (`place` "menu"),
 *  and says "Muted" in its status place rather than here. */
export function DismissControl({
  mute = true,
  place = "row",
  shown = false,
  thread,
}: {
  mute?: boolean;
  place?: ThreadPlace;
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
  const inMenu = place === "menu";
  const placeClass = `inline-flex ${place === "head" ? dsHeight : "min-h-11 md:min-h-8"} shrink-0 items-center ${
    shown || inMenu
      ? ""
      : "opacity-0 focus-within:opacity-100 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100"
  }`;
  const muteOffered = mute && !named.muted && dismiss.canMute === true;
  if (inMenu && !muteOffered) return null;
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <>
          {restoring && named.muted && place === "row" ? (
            <span className="shrink-0 text-xs">Muted</span>
          ) : null}
          {muteOffered ? (
            <MuteAction
              dismiss={dismiss}
              line={line}
              named={named}
              pending={pending}
              place={place}
              placeClass={placeClass}
            />
          ) : null}
          {inMenu ? null : (
            <span className={placeClass}>
              <ThreadPress
                aria-label={`${label}: ${line ?? ""}`}
                data-inbox-dismiss={named.id}
                onPress={() => dismiss.dismiss(named)}
                pending={pending !== undefined}
                place={place}
              >
                {label}
              </ThreadPress>
            </span>
          )}
        </>
      )}
    </ThreadLine>
  );
}
