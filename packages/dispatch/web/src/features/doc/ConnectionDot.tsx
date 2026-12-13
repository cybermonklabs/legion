import { Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import type { PendingState } from "@legion/proof-editor/transport";
import { type ReactNode, useEffect, useState } from "react";
import { usePageWords } from "../../components/tooltips";
import {
  connectionDotConnected,
  connectionDotConnecting,
  connectionDotFailed,
  connectionDotOffline,
} from "../../theme/classes";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import {
  awaitsAcknowledgement,
  type ConnectionState,
  connectionLabel,
  pendingNotice,
} from "./connection";

const DOT_CLASS_BY_STATE: Record<ConnectionState, string> = {
  connected: connectionDotConnected,
  connecting: connectionDotConnecting,
  failed: connectionDotFailed,
  offline: connectionDotOffline,
};

/** The document's live-connection indicator. A pending-edit notice expands it only while the
 * reader needs one; otherwise it stays a compact dot in the document header. */
export function ConnectionDot({
  connection,
  pending,
}: {
  connection: ConnectionState;
  pending: PendingState | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const waitingForAcknowledgement = awaitsAcknowledgement(connection, pending);
  // Give the room time to acknowledge an edit before the status region announces it, timed from
  // when the oldest edit still unacknowledged was recorded. More typing does not restart the wait
  // for an edit the room has not acknowledged, and its acknowledgement starts the next edit's
  // wait from that edit's own recording, so a room that acknowledges every edit in time is never
  // late however long the typing runs.
  const oldestAt = waitingForAcknowledgement ? pending?.oldestAt : undefined;
  // The oldest edit whose wait ran out while this drew it, by its `oldestAt`: the acknowledgement
  // that moves `oldestAt` on leaves it behind in the same render.
  const [lateForOldestAt, setLateForOldestAt] = useState<number | undefined>(undefined);
  // A report that names no oldest edit is timed from when its wait began.
  const [waitLate, setWaitLate] = useState(false);
  useEffect(() => {
    if (!waitingForAcknowledgement) {
      setWaitLate(false);
      return;
    }
    if (oldestAt === undefined) {
      const deadline = setTimeout(() => setWaitLate(true), SEND_DEADLINE_MS);
      return () => clearTimeout(deadline);
    }
    const remaining = oldestAt + SEND_DEADLINE_MS - Date.now();
    if (remaining <= 0) {
      return;
    }
    const deadline = setTimeout(() => setLateForOldestAt(oldestAt), remaining);
    return () => clearTimeout(deadline);
  }, [waitingForAcknowledgement, oldestAt]);
  const acknowledgementLate =
    oldestAt === undefined
      ? waitLate
      : lateForOldestAt === oldestAt || oldestAt + SEND_DEADLINE_MS <= Date.now();
  const notice = pendingNotice(connection, pending, acknowledgementLate);
  const label = connectionLabel(connection, notice);
  // NoTooltips suppresses the tooltip, not the status name. The socket's state and the count
  // of unacknowledged edits are readings of the document, not words of the page.
  return (
    <Tooltip content={label}>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the status has no existing focus owner, so it takes a stop of its own while its name is a tooltip. */}
      <span
        aria-label={label}
        className={
          notice === undefined
            ? "inline-flex shrink-0 items-center"
            : "inline-flex items-center gap-1"
        }
        role="status"
        tabIndex={tooltips ? 0 : undefined}
      >
        <span
          aria-hidden
          className={`h-2.5 w-2.5 rounded-full ${DOT_CLASS_BY_STATE[connection]}`}
        />
        {notice === undefined ? null : (
          // Inside `NoTooltips` the notice is a reading of the document, a value, so it keeps
          // `max-w-full` and breaks anywhere.
          <span
            aria-hidden
            className={`type-meta text-text-muted ${tooltips ? "" : "max-w-full [overflow-wrap:anywhere]"}`}
            {...page?.authorText}
          >
            {notice}
          </span>
        )}
        <span className="sr-only" {...page?.authorText}>
          {label}
        </span>
      </span>
    </Tooltip>
  );
}
