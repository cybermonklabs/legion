import type { MyReplyRow } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type ComponentProps, createContext, type ReactNode, useContext } from "react";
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

export function useMuteOffered(thread: MyReplyRow | undefined): boolean {
  const dismiss = useContext(RowDismissContext);
  const left = useContext(RowsLeftContext);
  if (thread === undefined || dismiss?.canMute !== true) return false;
  const named = dismissThreadRow(thread);
  return named.muted !== true && !left.has(named.id);
}

export function useMutedInDone(thread: MyReplyRow | undefined): boolean {
  const dismiss = useContext(RowDismissContext);
  if (thread === undefined || dismiss?.show !== "done") return false;
  return dismissThreadRow(thread).muted === true;
}

export function MuteControl({
  place,
  thread,
}: {
  place: "head" | "menu";
  thread: MyReplyRow;
}): ReactNode {
  const dismiss = useContext(RowDismissContext);
  const offered = useMuteOffered(thread);
  if (dismiss === undefined || !offered) return null;
  const named = dismissThreadRow(thread);
  const pending = dismiss.pending.get(named.id);
  const label = pending?.action === "mute" ? "Muting…" : "Mute";
  const inHead = place === "head";
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <span className={`inline-flex ${inHead ? dsHeight : ""} shrink-0 items-center`}>
          <ThreadPress
            aria-label={`${label}: ${line ?? ""}`}
            data-inbox-mute={inHead ? named.id : undefined}
            inHead={inHead}
            onPress={() => dismiss.dismiss(named, true)}
            pending={pending !== undefined}
            role={inHead ? undefined : "menuitem"}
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
  const pending = dismiss.pending.get(named.id);
  const taking = pending?.action === (restoring ? "restore" : "dismiss");
  const idleLabel = restoring ? "Move to Inbox" : "Dismiss";
  const label = taking ? (restoring ? "Moving…" : "Dismissing…") : idleLabel;
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <>
          {restoring && named.muted && !inHead ? (
            <span className="shrink-0 text-xs">Muted</span>
          ) : null}
          <span
            className={`inline-flex ${inHead ? dsHeight : "min-h-11 md:min-h-8"} shrink-0 items-center ${
              shown
                ? ""
                : "opacity-0 focus-within:opacity-100 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(any-pointer:coarse)]:opacity-100"
            }`}
          >
            <ThreadPress
              aria-label={`${label}: ${line ?? ""}`}
              data-inbox-dismiss={named.id}
              inHead={inHead}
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
