import type { MyReplyRow } from "@legion/contracts";
import type { CardHeaderPress } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { createContext, type MouseEvent, type ReactNode, useContext } from "react";
import { heldPress } from "../../components/held-press";
import type { InboxShow } from "../refs/routes";
import { RowsLeftContext } from "./rows-left";
import { ThreadLine, useThreadLine } from "./ThreadTitle";
import { dismissThreadRow, type InboxDismissRow } from "./useInboxDismiss";

export interface RowDismiss {
  dismiss: (row: InboxDismissRow) => void;
  pending: ReadonlySet<string>;
  show: InboxShow;
}

export const RowDismissContext = createContext<RowDismiss | undefined>(undefined);

const ROW_LINE = "inline-flex min-h-11 items-center md:min-h-8";
const ROW_LINE_AT_HAND = `${ROW_LINE} opacity-0 group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 any-pointer-coarse:opacity-100`;

interface DismissPress {
  readonly held: boolean;
  readonly id: string;
  readonly label: string;
  readonly onPress: (event: MouseEvent<HTMLElement>) => void;
}

function useDismissPress(thread: MyReplyRow | undefined): DismissPress | undefined {
  const dismiss = useContext(RowDismissContext);
  const left = useContext(RowsLeftContext);
  if (dismiss === undefined || thread === undefined) return undefined;
  const named = dismissThreadRow(thread);
  if (left.has(named.id)) return undefined;
  const restoring = dismiss.show === "done";
  const live = dismiss.pending.has(named.id);
  const idleLabel = restoring ? "Move to Inbox" : "Dismiss";
  const label = live ? (restoring ? "Moving…" : "Dismissing…") : idleLabel;
  const press = heldPress(live, () => dismiss.dismiss(named));
  return {
    held: live,
    id: named.id,
    label,
    onPress: (event) => {
      if (event.detail <= 1) press.onClick(event);
    },
  };
}

export function useHeadDismiss(thread: MyReplyRow | undefined): {
  readonly id: string | undefined;
  readonly press: CardHeaderPress | undefined;
  readonly reads: ReactNode;
} {
  const press = useDismissPress(thread);
  const { line, reads } = useThreadLine(press === undefined ? undefined : thread);
  return {
    id: press?.id,
    press:
      press === undefined
        ? undefined
        : {
            held: press.held,
            label: press.label,
            name: `${press.label}: ${line ?? ""}`,
            onPress: press.onPress,
          },
    reads,
  };
}

export function DismissControl({
  shown = false,
  thread,
}: {
  shown?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const press = useDismissPress(thread);
  if (press === undefined) return null;
  return (
    <ThreadLine thread={thread}>
      {(title) => (
        <span className={shown ? ROW_LINE : ROW_LINE_AT_HAND}>
          <Button
            aria-label={`${press.label}: ${title ?? ""}`}
            data-inbox-dismiss={press.id}
            onClick={press.onPress}
            pending={press.held}
            variant="link"
          >
            {press.label}
          </Button>
        </span>
      )}
    </ThreadLine>
  );
}
