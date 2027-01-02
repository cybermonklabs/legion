import type { PendingState } from "@legion/proof-editor/transport";
import { useEffect, useState } from "react";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { awaitsAcknowledgement, type ConnectionState } from "./connection";

export function useAcknowledgementLate(
  connection: ConnectionState,
  pending: PendingState | undefined
): boolean {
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
  return oldestAt === undefined
    ? waitLate
    : lateForOldestAt === oldestAt || oldestAt + SEND_DEADLINE_MS <= Date.now();
}
