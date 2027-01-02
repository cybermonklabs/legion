import type { MyReplyRow } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";
import type { MoreRowProps } from "../../components/BarAction";
import { heldPress } from "../../components/held-press";
import type { PlainHeadlineReads } from "../refs/plain-text";
import type { InboxShow } from "../refs/routes";
import { RowsLeftContext } from "./rows-left";
import { ThreadLine, useThreadLine } from "./ThreadTitle";
import {
  dismissThreadRow,
  type InboxDismissRow,
  offersMute,
  type PendingDismiss,
} from "./useInboxDismiss";

export interface RowDismiss {
  dismiss: (row: InboxDismissRow, mute?: boolean) => void;
  pending: ReadonlyMap<string, PendingDismiss>;
  show: InboxShow;
}

export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);

const HEAD_LINE = "inline-flex shrink-0 items-center [&_button]:h-7 pointer-coarse:[&_button]:h-9";
const ROW_LINE = "inline-flex min-h-11 items-center md:min-h-8";
const ROW_LINE_AT_HAND = `${ROW_LINE} opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 any-pointer-coarse:opacity-100`;

function ThreadPress({
  children,
  onPress,
  pending,
  ...marks
}: {
  readonly "aria-label": string;
  readonly children: string;
  readonly "data-inbox-dismiss"?: string;
  readonly "data-inbox-mute"?: string;
  readonly onPress: () => void;
  readonly pending: boolean;
}): ReactNode {
  const press = heldPress(pending, onPress);
  return (
    <Button
      {...marks}
      onClick={(event) => {
        if (event.detail <= 1) press.onClick(event);
      }}
      pending={pending}
      variant="link"
    >
      {children}
    </Button>
  );
}

export function useMuteOffered(thread: MyReplyRow | undefined): boolean {
  const dismiss = useContext(RowDismissContext);
  const left = useContext(RowsLeftContext);
  if (thread === undefined || dismiss === undefined) return false;
  return offersMute(thread) && !left.has(dismissThreadRow(thread).id);
}

export function useMutedInDone(thread: MyReplyRow | undefined): boolean {
  const dismiss = useContext(RowDismissContext);
  return thread?.muted === true && dismiss?.show === "done";
}

export function useMuteRow(thread: MyReplyRow | undefined): {
  reads: PlainHeadlineReads;
  row: MoreRowProps | undefined;
} {
  const dismiss = useContext(RowDismissContext);
  const offered = useMuteOffered(thread);
  const { line, reads } = useThreadLine(offered ? thread : undefined);
  if (thread === undefined || dismiss === undefined || !offered) return { reads, row: undefined };
  const named = dismissThreadRow(thread);
  const pending = dismiss.pending.get(named.id);
  const label = pending?.action === "mute" ? "Muting…" : "Mute";
  return {
    reads,
    row: {
      held: pending !== undefined,
      id: "mute",
      label,
      name: `${label}: ${line ?? ""}`,
      onPress: () => dismiss.dismiss(named, true),
    },
  };
}

export function MuteControl({ thread }: { thread: MyReplyRow }): ReactNode {
  const dismiss = useContext(RowDismissContext);
  const offered = useMuteOffered(thread);
  if (dismiss === undefined || !offered) return null;
  const named = dismissThreadRow(thread);
  const pending = dismiss.pending.get(named.id);
  const label = pending?.action === "mute" ? "Muting…" : "Mute";
  return (
    <ThreadLine thread={thread}>
      {(title) => (
        <span className={HEAD_LINE}>
          <ThreadPress
            aria-label={`${label}: ${title ?? ""}`}
            data-inbox-mute={named.id}
            onPress={() => dismiss.dismiss(named, true)}
            pending={pending !== undefined}
          >
            {label}
          </ThreadPress>
        </span>
      )}
    </ThreadLine>
  );
}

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
  const pending = dismiss.pending.get(named.id);
  const taking = pending?.action === (restoring ? "restore" : "dismiss");
  const idleLabel = restoring ? "Move to Inbox" : "Dismiss";
  const label = taking ? (restoring ? "Moving…" : "Dismissing…") : idleLabel;
  return (
    <ThreadLine thread={thread}>
      {(title) => (
        <>
          {restoring && thread.muted === true && !inHead ? (
            <span className="shrink-0 text-xs">Muted</span>
          ) : null}
          <span
            className={inHead ? HEAD_LINE : shown ? ROW_LINE : ROW_LINE_AT_HAND}
            data-head-dismiss={inHead ? "" : undefined}
          >
            <ThreadPress
              aria-label={`${label}: ${title ?? ""}`}
              data-inbox-dismiss={named.id}
              onPress={() => dismiss.dismiss(named)}
              pending={pending !== undefined}
            >
              {label}
            </ThreadPress>
          </span>
        </>
      )}
    </ThreadLine>
  );
}
