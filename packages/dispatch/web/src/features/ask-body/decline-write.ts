import { useWriteSelection, useWrites, type Write } from "../writes/write-store";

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
  const row = useWriteSelection(subject, [{ subject }], (rows): Write | undefined => {
    for (let i = rows.length - 1; i >= 0; i -= 1) {
      const each = rows[i];
      if (each?.subject === subject && each.status === "refused") return each;
    }
    return undefined;
  });
  if (row?.status !== "refused") return undefined;
  const body = writes.requestOf(row.id)?.body;
  const note = typeof body === "object" && body !== null && "note" in body ? body.note : "";
  return {
    discard: () => {
      writes.discard(row.id);
    },
    note: typeof note === "string" ? note : "",
    refusal: row.refusal,
    supersede: () => {
      writes.supersede(row.id);
    },
  };
}
