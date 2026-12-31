import { shape } from "../writes/tab-storage";
import { useWriteSelection, useWrites, type Write, type Writes } from "../writes/write-store";

export function declineSubject(askId: string): string {
  return `decline:${askId}`;
}

export interface HeldDecline {
  readonly refusal: Error;
  readonly note: string;
  readonly discard: () => void;
  readonly supersede: () => void;
}

function newestOf(
  rows: readonly Write[],
  subject: string,
  wanted: (row: Write) => boolean
): Write | undefined {
  for (let i = rows.length - 1; i >= 0; i -= 1) {
    const each = rows[i];
    if (each?.subject === subject && wanted(each)) return each;
  }
  return undefined;
}

const declineAtEitherAddress = shape.record({
  note: shape.optional(shape.string),
  reason: shape.optional(shape.string),
});

function noteOf(writes: Writes, row: Write): string {
  const body = writes.requestOf(row.id)?.body;
  if (declineAtEitherAddress(body)) return body.reason ?? body.note ?? "";
  return "";
}

export function useHeldDecline(askId: string): HeldDecline | undefined {
  const writes = useWrites();
  const subject = declineSubject(askId);
  const row = useWriteSelection(subject, [{ subject }], (rows) =>
    newestOf(rows, subject, (each) => each.status === "refused")
  );
  if (row?.status !== "refused") return undefined;
  return {
    discard: () => {
      writes.discard(row.id);
    },
    note: noteOf(writes, row),
    refusal: row.refusal,
    supersede: () => {
      writes.supersede(row.id);
    },
  };
}

export interface DeclineOut {
  readonly note: string;
}

export function useDeclineOut(askId: string): DeclineOut | undefined {
  const writes = useWrites();
  const subject = declineSubject(askId);
  const row = useWriteSelection(`out:${subject}`, [{ subject }], (rows) =>
    newestOf(
      rows,
      subject,
      (each) => each.status === "queued" || each.status === "sending" || each.status === "late"
    )
  );
  return row === undefined ? undefined : { note: noteOf(writes, row) };
}
