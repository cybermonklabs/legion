import { useWriteSelection, useWrites } from "../writes/useWrites";
import { isLive, isRefused, lastMadeOf, type Write } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";

export function declineSubject(askId: string): string {
  return `decline:${askId}`;
}

export interface HeldDecline {
  readonly refusal: Error;
  readonly note: string;
  readonly discard: () => void;
  readonly retry: () => void;
  readonly supersede: () => void;
}

function noteOf(writes: Writes, row: Write): string {
  const body = writes.requestOf(row.id)?.body;
  const reason = typeof body === "object" && body !== null && "reason" in body ? body.reason : "";
  return typeof reason === "string" ? reason : "";
}

export function useHeldDecline(askId: string): HeldDecline | undefined {
  const writes = useWrites();
  const subject = declineSubject(askId);
  const row = useWriteSelection(subject, [{ subject }], (rows) =>
    lastMadeOf(rows.filter(isRefused))
  );
  if (row === undefined) return undefined;
  return {
    discard: () => {
      writes.discard(row.id);
    },
    note: noteOf(writes, row),
    refusal: row.refusal,
    retry: () => {
      writes.retry(row.id);
    },
    supersede: () => {
      writes.supersede(row.id);
    },
  };
}

export interface DeclineOut {
  readonly late: { readonly stopping: boolean } | undefined;
  readonly note: string;
  readonly stop: () => void;
}

export function useDeclineOut(askId: string): DeclineOut | undefined {
  const writes = useWrites();
  const subject = declineSubject(askId);
  const row = useWriteSelection(`out:${subject}`, [{ subject }], (rows) =>
    lastMadeOf(rows.filter(isLive))
  );
  if (row === undefined) return undefined;
  return {
    late: row.status === "late" ? { stopping: row.stopping } : undefined,
    note: noteOf(writes, row),
    stop: () => {
      writes.stop(row.id);
    },
  };
}
