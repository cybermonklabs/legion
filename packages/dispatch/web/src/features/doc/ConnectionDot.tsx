import { type ReactNode, useEffect, useState, useSyncExternalStore } from "react";
import { Link } from "react-router-dom";

import { usePageWords, useTooltips } from "../../components/tooltips";
import {
  connectionDotConnected,
  connectionDotConnecting,
  connectionDotFailed,
  connectionDotOffline,
  pageWaitingBg,
} from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  pageQuietText,
  pageSegmentDoneBg,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { KeptEditsLink } from "../kept-edits/KeptEdits";
import { keptEditsPath } from "../kept-edits/kept-rows";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import {
  awaitsAcknowledgement,
  type ConnectionState,
  connectionLabel,
  type PendingReports,
  pendingNotice,
} from "./connection";

const DOT_CLASS_BY_STATE: Record<ConnectionState, string> = {
  connected: connectionDotConnected,
  connecting: connectionDotConnecting,
  failed: connectionDotFailed,
  offline: connectionDotOffline,
};

/** Each dot inside `NoTooltips`, in the new issue page's colours: connected is the passed
 *  green (`pageSegmentDoneBg` is that fill), connecting the waiting orange, failed the failed
 *  red and offline the not-run grey. The dot is decoration; its name says the state. */
const PAGE_DOT_CLASS_BY_STATE: Record<ConnectionState, string> = {
  connected: pageSegmentDoneBg,
  connecting: pageWaitingBg,
  failed: "bg-page-failed",
  offline: "bg-page-not-run",
};

const noReports = () => () => {};

/** The document's live-connection indicator. A pending-edit notice expands it only while the
 * reader needs one; otherwise it stays a compact dot in the document header. While the page keeps
 * rows of `artifactId` it cannot send, it shows the line to them (`KeptEditsLink`), and a
 * read-only document's notice opens the panel of the rows it holds. */
export function ConnectionDot({
  artifactId,
  connection,
  pending,
}: {
  artifactId: string;
  connection: ConnectionState;
  pending: PendingReports | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const subscribe = pending?.subscribe ?? noReports;
  // A count change alone draws nothing until the wait is late.
  const waitingForAcknowledgement = useSyncExternalStore(subscribe, () =>
    awaitsAcknowledgement(connection, pending?.read())
  );
  // Give the room time to acknowledge an edit before the status region announces it, timed from
  // when the oldest edit still unacknowledged was recorded. More typing does not restart the wait
  // for an edit the room has not acknowledged, and its acknowledgement starts the next edit's
  // wait from that edit's own recording, so a room that acknowledges every edit in time is never
  // late however long the typing runs.
  const oldestAt = useSyncExternalStore(subscribe, () => {
    const report = pending?.read();
    return awaitsAcknowledgement(connection, report) ? report?.oldestAt : undefined;
  });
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
  const notice = useSyncExternalStore(subscribe, () =>
    pendingNotice(connection, pending?.read(), acknowledgementLate)
  );
  const label = connectionLabel(connection, notice);
  // What the links read of the store's report: whether the document is read-only, and whether
  // the page keeps rows it cannot send. Each is read as a value of its own, so a count change
  // alone redraws nothing here.
  const readOnly = useSyncExternalStore(subscribe, () => pending?.read()?.readOnly === true);
  const keepsRows = useSyncExternalStore(subscribe, () => (pending?.read()?.kept ?? 0) > 0);
  const readOnlyNotice = notice !== undefined && readOnly;
  const keptLink = keepsRows ? <KeptEditsLink artifactId={artifactId} /> : null;
  // Inside `NoTooltips` the dot is named by `aria-label`, not by a `title`: that surface draws
  // no tooltip (`components/tooltips.tsx`, the new issue page), and the indicator still has to
  // say which state it is in. The socket's state and the count of unacknowledged edits are
  // readings of the document, not words of the page. The status region holds the reading alone;
  // the links a reader follows from it sit beside it, so its text stays what it announces.
  const status = (
    <span
      aria-label={tooltips ? undefined : label}
      className={
        notice === undefined || readOnlyNotice
          ? "inline-flex shrink-0 items-center"
          : "inline-flex items-center gap-1"
      }
      role="status"
      title={tooltips ? label : undefined}
    >
      <span
        aria-hidden
        className={`h-2.5 w-2.5 rounded-full ${(tooltips ? DOT_CLASS_BY_STATE : PAGE_DOT_CLASS_BY_STATE)[connection]}`}
      />
      {notice === undefined || readOnlyNotice ? null : (
        // Inside `NoTooltips` the notice is a reading of the document, a value, so it keeps
        // `max-w-full` and breaks anywhere.
        <span
          aria-hidden
          className={`text-xs ${tooltips ? textMutedOnSurface : `max-w-full [overflow-wrap:anywhere] ${pageQuietText}`}`}
          {...page?.authorText}
        >
          {notice}
        </span>
      )}
      <span className="sr-only" {...page?.authorText}>
        {label}
      </span>
    </span>
  );
  if (!readOnlyNotice && keptLink === null) {
    return status;
  }
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      {status}
      {readOnlyNotice ? (
        // The rows a read-only document holds wait until it is writable again, and only Discard
        // removes one: the notice opens the panel that shows them.
        <Link
          className={`text-xs underline ${linkText} ${linkHoverText}`}
          to={keptEditsPath(artifactId, { readOnly: true })}
        >
          {notice}
        </Link>
      ) : null}
      {keptLink}
    </span>
  );
}
