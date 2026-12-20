import { useWriteSelection, useWrites, type Write, type Writes } from "../writes/write-store";

/** The subject of a decline of an ask (`WriteSpec.subject`), which every card drawn for the ask
 *  reads its held decline by (`useHeldDecline`). */
export function declineSubject(askId: string): string {
  return `decline:${askId}`;
}

/** A decline the app's write store holds refused, or ended without Dispatch's verdict, until the
 *  reader makes it again or gives it up: its refusal and the note it carried. */
export interface HeldDecline {
  readonly refusal: Error;
  readonly note: string;
  /** Gives the decline up (`Writes.discard`). */
  readonly discard: () => void;
  /** Lets it go for the press that takes its place (`Writes.supersede`). */
  readonly supersede: () => void;
}

/** The newest write under `subject` that `wanted` picks, read by `useWriteSelection`. */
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

/** The note a decline the store holds carries, from the body of its request. */
function noteOf(writes: Writes, row: Write): string {
  const body = writes.requestOf(row.id)?.body;
  const note = typeof body === "object" && body !== null && "note" in body ? body.note : "";
  return typeof note === "string" ? note : "";
}

/**
 * The newest decline of `askId` the app's write store holds refused. The store outlives every
 * Inbox and every page, and keeps the decline for a reload too, so a card drawn for the ask in a
 * new Inbox, in the drawer or on another page shows the refusal and reopens Decline to answer on
 * the note, and Pending changes lists the decline with its Retry and Discard, which act on the
 * same write.
 */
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

/** A decline of an ask the app's write store has out: the note it sends. */
export interface DeclineOut {
  readonly note: string;
}

/**
 * The newest decline of `askId` the app's write store has out - waiting its turn, sending or
 * late - whichever press made it: a card's own, or Retry in Pending changes, which no card's
 * write knows of. A card holds Decline to answer while one is out, as for its own press, since a
 * second decline would reach Dispatch after the first closed the question.
 */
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
