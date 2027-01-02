import type { PendingState } from "@legion/proof-editor/transport";
import { type ReactNode, useEffect, useState } from "react";
import { Link } from "react-router-dom";

import { usePageWords, useTooltips } from "../../components/tooltips";
import { SEND_DEADLINE_MS } from "../../lib/send-deadline";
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

const PAGE_DOT_CLASS_BY_STATE: Record<ConnectionState, string> = {
  connected: pageSegmentDoneBg,
  connecting: pageWaitingBg,
  failed: "bg-page-failed",
  offline: "bg-page-not-run",
};

export function ConnectionDot({
  artifactId,
  connection,
  pending,
}: {
  artifactId: string;
  connection: ConnectionState;
  pending: PendingState | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const waitingForAcknowledgement = awaitsAcknowledgement(connection, pending);
  const oldestAt = waitingForAcknowledgement ? pending?.oldestAt : undefined;
  const [lateForOldestAt, setLateForOldestAt] = useState<number | undefined>(undefined);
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
  const readOnlyNotice = notice !== undefined && pending?.readOnly === true;
  const keptLink =
    pending !== undefined && pending.kept > 0 ? <KeptEditsLink artifactId={artifactId} /> : null;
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
