import { pressOfWrite, type WritePress } from "../../components/focus-place";

/**
 * The reader's Cancel of a change to an ask's recorded answer, by the ask or thread it was made
 * on: a press that writes nothing. The reading column draws a row past its list while a change is
 * open on it (`changeUnderWay` in `pane-selection.ts`), so when Cancel ends that keep the row's
 * going is no write's. The Inbox's hand-off reads this record beside the reader's own writes
 * (`takenByReader`) once the column no longer shows the item: the Cancel took it, and the focus
 * goes on as from a press of theirs. A Cancel is recorded whether its row is kept or still listed,
 * and each record counts only while its press is live.
 */
const ended = new Map<string, WritePress>();

/** The ask or thread an id names, whether an Inbox row's (`rowId`: an ask by its id, a thread by
 *  its kind and its thread id) or the ask's or thread's own. */
function subjectOf(id: string): string {
  return id.slice(id.indexOf(":") + 1);
}

/** Records the press armed now as the reader's Cancel of a change on the item `id` names. With no
 *  press armed it records nothing. */
export function markEndedByReader(id: string): void {
  const press = pressOfWrite();
  if (press !== null) ended.set(subjectOf(id), press);
}

/** Whether a Cancel of the reader's on the item `id` names is still live. */
export function endedByReader(id: string): boolean {
  const key = subjectOf(id);
  const press = ended.get(key);
  if (press === undefined) return false;
  if (press === pressOfWrite()) return true;
  ended.delete(key);
  return false;
}
