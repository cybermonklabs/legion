import type { AskPress } from "../../features/inbox/ask-writes";
import type { WritePress } from "../focus-place";

/** An ask's send as the list marked it: the ask, the press that sent it, and the newest write
 *  of that ask the list had seen when it did (`through`), so a later press shows. */
export interface AskSendMark {
  readonly id: string;
  readonly press: AskPress | undefined;
  readonly through: number;
}

/** An ask's send still out, with the rows of the list it holds. */
export interface PendingAskSend {
  readonly ask: AskSendMark;
  readonly rows: readonly string[];
  readonly takesRow: boolean;
}

/** A send of the reader's that landed on a row, or a decline or approval's answer: settled at
 *  the list's commit it was read back after (`settledAt`), else still waiting on that read. */
export interface SendMark {
  readonly ask: AskSendMark | undefined;
  readonly press?: WritePress;
  readonly settledAt: number | undefined;
  readonly takesRow: boolean;
}

/** What the list's own sends have marked: the asks' sends still out (`pending`), the sends that
 *  landed (`sent`), the rows whose send Dispatch refused (`refused`), the rows the hand has kept
 *  past a read that left them out while their send is out (`pastRead`), and the rows an
 *  approval's Request changes reviewed (`reviewed`). Never changed in place: each change makes a
 *  new record one `version` past the one it changed, so of two records the newer is the one
 *  with the higher version. */
export interface OwnMarks {
  readonly pastRead: ReadonlySet<string>;
  readonly pending: ReadonlyMap<string, PendingAskSend>;
  readonly refused: ReadonlySet<string>;
  readonly reviewed: ReadonlySet<string>;
  readonly sent: ReadonlyMap<string, SendMark>;
  readonly version: number;
}

export const NO_MARKS: OwnMarks = {
  pastRead: new Set(),
  pending: new Map(),
  refused: new Set(),
  reviewed: new Set(),
  sent: new Map(),
  version: 0,
};

/** `marks` with `change` made, one version past it. */
export function changedMarks(
  marks: OwnMarks,
  change: Partial<Omit<OwnMarks, "version">>
): OwnMarks {
  return { ...marks, ...change, version: marks.version + 1 };
}

/** Of two records of the marks, the newer. */
export function newerMarks(one: OwnMarks, other: OwnMarks): OwnMarks {
  return one.version >= other.version ? one : other;
}

/** `marks` with the rows `ids` kept past a read, or `marks` itself where it keeps them all. */
export function withPastRead(marks: OwnMarks, ids: readonly string[]): OwnMarks {
  const added = ids.filter((id) => !marks.pastRead.has(id));
  return added.length === 0
    ? marks
    : changedMarks(marks, { pastRead: new Set([...marks.pastRead, ...added]) });
}
