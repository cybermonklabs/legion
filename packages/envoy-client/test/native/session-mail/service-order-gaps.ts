import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import type { ServiceRestore } from "./service-order-events";
import {
  beginsBy,
  counted,
  gapsIn,
  inForce,
  isBaseAbove,
  type ListNumber,
  listsIn,
  RETAIN_MS,
  type Reader,
  recordOf,
  toldNumber,
} from "./service-order-reader";
import type { Moment, StoredList } from "./types";

/** @internal As many gaps as the session's record holds. */
const MOST_GAPS = 32;

export type GapCredits = ReadonlySet<string>;

interface GapLook {
  readonly before: Moment;
  readonly after: Moment;
  readonly reader: Reader;
  readonly now: number;
  readonly base: ListNumber | undefined;
  readonly isWhole: boolean;
  readonly isStarting: boolean;
}

const nameOf = ({ list, write_id, log_seq }: StoredList) =>
  `list:${list.log_id}:${write_id}:${log_seq}`;

function newStores(moment: Moment, now: number, isKnown: boolean) {
  const { log, records, mailboxes, fanout } = moment;
  const record = recordOf(moment, now);
  if (record === undefined) return isKnown ? ["record"] : [];
  return [
    ...(record.log_id === log.id ? [] : [`log:${log.id}`]),
    ...(record.records_id === records.id ? [] : [`records:${records.id}`]),
    ...(record.mailbox_id === mailboxes.id ? [] : [`mailboxes:${mailboxes.id}`]),
    ...(record.fanout_id === fanout.id ? [] : [`fanout:${fanout.id}`]),
  ];
}

function lostLists({ before, after, reader, now }: GapLook): string[] {
  const { log, records } = before;
  const look = inForce(before, reader, now);
  const { logged, copy, current, row, isHere, stands } = look;
  const named =
    look.isAbove && row !== undefined && row.log_seq > toldNumber(before, now)
      ? [`${current === undefined ? "ended" : "number"}:${nameOf(row)}`]
      : [];
  if (current === undefined) return named;
  const isBelowCopy =
    current === logged &&
    isHere(copy) &&
    copy.writtenRecords === records.id &&
    logged.log_seq <= copy.log_seq;
  const isWrittenAgain =
    !stands &&
    listsIn(after).some(
      ({ write_id, log_seq }) => write_id === current.write_id && log_seq > log.last
    );
  const hasLanded =
    isHere(copy) &&
    logged?.write_id === copy.write_id &&
    logged.writtenLog === log.id &&
    logged.log_seq > copy.log_seq;
  const isLost = look.isPassed || look.isGone || isBelowCopy || isWrittenAgain;
  return [...named, ...(hasLanded ? [nameOf(copy)] : []), ...(isLost ? [nameOf(current)] : [])];
}

/** @internal At the 33rd gap the two newest ones of a mailbox become one, which tells no loss of its own. */
function isJoined(
  gap: SessionMailPageGap,
  old: ReadonlyMap<string, SessionMailPageGap>,
  now: ReadonlyMap<string, SessionMailPageGap>
) {
  const parts = [...old].filter(([name]) => !now.has(name));
  return (
    old.size === MOST_GAPS && parts.length === 2 && parts.every(([, part]) => coversGap(gap, part))
  );
}

/** @internal The causes that a gap has told already. The session's record knows them, so they come back with it and end with it. A gap
 * tells what its own call can know, and no cause that shows only later. A list that comes back with the log can be lost once more, but
 * not one that the log had all along. A number that fan-out's row still names is known as told only until a program's list is
 * stored: a gap for it later is a new one. So is a gap for a list that a call has found standing again. */
export class GapCauses {
  #used = new Set<string>();
  #call = 0;

  get used(): GapCredits {
    return new Set(this.#used);
  }

  restored({ stores }: ServiceRestore, used: GapCredits, before: Moment, after: Moment): void {
    if (stores.includes("records")) this.#used = new Set(used);
    if (!stores.includes("log")) return;
    const kept = listsIn(before).map(nameOf);
    const returned = listsIn(after)
      .map(nameOf)
      .filter((name) => !kept.includes(name));
    for (const cause of this.#used)
      if (returned.some((name) => cause.endsWith(name))) this.#used.delete(cause);
  }

  listStored(): void {
    for (const cause of this.#used) if (/^(ended|number):/.test(cause)) this.#used.delete(cause);
  }

  listGiven(look: GapLook): void {
    const { current, stands } = inForce(look.before, look.reader, look.now);
    if (current !== undefined && stands && !lostLists(look).includes(nameOf(current)))
      this.#used.delete(nameOf(current));
  }

  #known(look: GapLook): string[] {
    const { before, after, reader, now, base, isWhole, isStarting } = look;
    const { log, records, mailboxes } = before;
    const call = ++this.#call;
    const entries = mailboxes.entries.get(SESSION) ?? [];
    const gone = entries.filter(
      (entry) => entry.type === "gap" || entry.lost || now - entry.message.first_at >= RETAIN_MS
    );
    const isBaseNew = isBaseAbove(before, base, now) && base.list_seq > toldNumber(before, now);
    const isListStored = listsIn(after).some(({ log_seq }) => log_seq > log.last);
    const isKnown = entries.length > 0 || [log, records].some(({ lists }) => lists.has(SESSION));
    const stores = newStores(before, now, isKnown || reader.row !== undefined);
    const isNew = isStarting && counted(before, now) === undefined && stores.length === 0;
    return [
      ...stores,
      ...gone.map(({ seq }) => `mail:${mailboxes.id}:${seq}`),
      ...lostLists(look),
      ...(isBaseNew ? [`base-call:${call}`] : []),
      ...(isWhole && isListStored && !isNew ? [`whole:${call}`] : []),
    ];
  }

  observe(look: GapLook): string | undefined {
    const { before, after, now } = look;
    if (before.records.sessions.has(SESSION) && recordOf(before, now) === undefined)
      this.#used.clear();
    const [old, gaps] = [gapsIn(before), gapsIn(after)];
    const [fresh, second] = [...gaps]
      .filter(([name, gap]) => !old.has(name) && !isJoined(gap, old, gaps))
      .map(([name]) => name);
    if (fresh === undefined) return undefined;
    if (second !== undefined) return `one call has noted gap ${second} beside gap ${fresh}`;
    const available = this.#known(look).filter((cause) => !this.#used.has(cause));
    for (const cause of available) this.#used.add(cause);
    return available.length === 0
      ? `gap ${fresh} has no unused loss, recovery, lost-base or whole-list cause`
      : undefined;
  }
}

/** @internal A lost list is told by a gap with an open start of 72 hours, or by one that begins where a store itself says that the
 * loss began: `starts` has those times. */
export function coversList(
  gap: SessionMailPageGap,
  now: number,
  starts: readonly number[],
  others: ReadonlyMap<string, SessionMailPageGap>
): boolean {
  const from = gap.open_start === true ? [now - RETAIN_MS] : starts;
  return (
    gap.kind === "lost" && gap.session === SESSION && from.some((at) => beginsBy(gap, at, others))
  );
}

/** @internal The gap tells all that `part`, which it has replaced, had told. */
export function coversGap(gap: SessionMailPageGap, part: SessionMailPageGap): boolean {
  return (
    gap.mailbox_id === part.mailbox_id &&
    gap.since <= part.since &&
    (gap.open_start === true || part.open_start !== true)
  );
}

/** @internal Up to when the present log and the present mailboxes held the same as those that the session's record names. No time
 * stands there where the record names them, or where it slept through more than one new identity. */
export function storeEnds(
  moment: Moment,
  now: number
): { readonly log?: number; readonly mailboxes?: number } {
  const { log, mailboxes } = moment;
  const record = recordOf(moment, now);
  const known = record?.log_id ?? counted(moment, now)?.writtenLog;
  const [end, { recovery }] = [log.returns.at(-1), mailboxes];
  return {
    ...(end !== undefined && end.before === known ? { log: end.at } : {}),
    ...(recovery !== undefined && recovery.before === record?.mailbox_id
      ? { mailboxes: recovery.at }
      : {}),
  };
}
