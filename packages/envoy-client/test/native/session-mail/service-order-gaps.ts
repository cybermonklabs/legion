import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import type { ServiceOrderEvent } from "./service-order-events";
import { counted, gapsIn, listsIn, newer, RETAIN_MS, type Reader } from "./service-order-reader";
import type { Moment, StoredList } from "./types";

export type GapCredits = ReadonlySet<string>;
const MOST_GAPS = 32;

interface GapLook {
  readonly before: Moment;
  readonly after: Moment;
  readonly reader: Reader;
  readonly now: number;
  readonly base: { readonly log_id: string; readonly list_seq: bigint } | undefined;
  readonly isWhole: boolean;
}

const isSameEntry = (a: StoredList | undefined, b: StoredList) =>
  a?.write_id === b.write_id && a.log_seq === b.log_seq;
const nameOf = ({ list, write_id, log_seq }: StoredList) =>
  `list:${list.log_id}:${write_id}:${log_seq}`;

/** @internal The stores whose identity the session's record does not name yet, or the record itself, where only something else shows
 * that the session has been here. */
function newStores({ log, records, mailboxes, fanout }: Moment, now: number, isKnown: boolean) {
  const record = records.sessions.get(SESSION);
  if (record === undefined || now - record.writtenAt >= RETAIN_MS) return isKnown ? ["record"] : [];
  return [
    ...(record.log_id === log.id ? [] : [`log:${log.id}`]),
    ...(record.records_id === records.id ? [] : [`records:${records.id}`]),
    ...(record.mailbox_id === mailboxes.id ? [] : [`mailboxes:${mailboxes.id}`]),
    ...(record.fanout_id === fanout.id ? [] : [`fanout:${fanout.id}`]),
  ];
}

/** @internal The list entries that the log has lost under its own identity, as far as a call can know of them: by a number above every
 * list that counts, by the copy's number beside what the log holds, by fan-out, which has passed the list and names another one, or by
 * a write, after which the list stands again under a new number. */
function lostLists({ before, after, reader, now }: GapLook): string[] {
  const { log, records } = before;
  const [logged, copy] = [log, records].map(({ lists }) => {
    const list = lists.get(SESSION);
    return list?.list.log_id === log.id && now - list.writtenAt < RETAIN_MS ? list : undefined;
  });
  const row = reader.row?.list.log_id === log.id ? reader.row : undefined;
  const later = [logged, copy].every((list) => (list?.log_seq ?? 0n) < (row?.log_seq ?? 0n))
    ? row
    : undefined;
  const current = newer(logged, copy, records.id);
  const isPassed =
    current !== undefined &&
    later === undefined &&
    reader.read.log_id === log.id &&
    reader.read.log_seq >= current.log_seq &&
    !isSameEntry(row, current);
  const isWrittenAgain =
    current !== undefined &&
    !isSameEntry(logged, current) &&
    listsIn(after).some(
      ({ write_id, log_seq }) => write_id === current.write_id && log_seq > log.last
    );
  const isCopyLost =
    logged !== undefined &&
    copy !== undefined &&
    (logged.write_id === copy.write_id
      ? logged.log_seq > copy.log_seq
      : logged.count > copy.count && logged.log_seq <= copy.log_seq);
  return [
    ...(later === undefined ? [] : [nameOf(later)]),
    ...(isPassed || isWrittenAgain ? [nameOf(current)] : []),
    ...(isCopyLost ? [nameOf(copy)] : []),
  ];
}

/** @internal The causes that a gap has told already. The session's record knows them, so they come back with it and end with it. A gap
 * tells what its own call can know, and no cause that shows only later. */
export class GapCauses {
  #used = new Set<string>();
  #call = 0;

  get used(): GapCredits {
    return new Set(this.#used);
  }

  restored(event: ServiceOrderEvent, used?: GapCredits): void {
    if (event.kind === "restore" && event.stores.includes("records")) this.#used = new Set(used);
  }

  #known(look: GapLook): string[] {
    const { before, after, reader, now, base, isWhole } = look;
    const { log, records, mailboxes } = before;
    const call = ++this.#call;
    const entries = mailboxes.entries.get(SESSION) ?? [];
    const gone = entries.filter(
      (entry) => entry.type === "gap" || entry.lost || now - entry.message.first_at >= RETAIN_MS
    );
    const inForce = counted(before, now)?.list;
    const isBaseLost =
      base?.log_id === log.id &&
      (inForce?.log_id !== base.log_id || base.list_seq > inForce.list_seq);
    const isListStored = listsIn(after).some(({ log_seq }) => log_seq > log.last);
    const isKnown = entries.length > 0 || [log, records].some(({ lists }) => lists.has(SESSION));
    return [
      ...newStores(before, now, isKnown || reader.row !== undefined),
      ...gone.map(({ seq }) => `mail:${mailboxes.id}:${seq}`),
      ...lostLists(look),
      ...(isBaseLost ? [`base-call:${call}`] : []),
      ...(isWhole && isListStored ? [`whole:${call}`] : []),
    ];
  }

  observe(event: ServiceOrderEvent, look: GapLook): string | undefined {
    if (event.kind === "restore") return undefined;
    const { before, after, now } = look;
    const record = before.records.sessions.get(SESSION);
    if (record !== undefined && now - record.writtenAt >= RETAIN_MS) this.#used.clear();
    const old = gapsIn(before);
    const fresh = [...gapsIn(after).keys()].find((name) => !old.has(name));
    if (fresh === undefined) return undefined;
    const available = this.#known(look).filter((cause) => !this.#used.has(cause));
    for (const cause of available) this.#used.add(cause);
    return available.length === 0
      ? `gap ${fresh} has no unused loss, recovery, lost-base or whole-list cause`
      : undefined;
  }
}

/** @internal The gap tells all from `at` on. A gap whose name another one had is named up to 32 milliseconds later, as many as a record
 * holds. */
export function beginsBy(gap: SessionMailPageGap, at: number): boolean {
  return gap.since <= at + MOST_GAPS;
}

export function coversList(
  gap: SessionMailPageGap,
  now: number,
  recovered: boolean,
  fanoutAt?: number
): boolean {
  const at = gap.open_start === true ? now - RETAIN_MS : recovered ? now : fanoutAt;
  return gap.kind === "lost" && gap.session === SESSION && at !== undefined && beginsBy(gap, at);
}

export function badPredecessor(before: Moment, after: Moment): string | undefined {
  let prior = listsIn(before).at(-1);
  for (const list of listsIn(after)) {
    if (list.log_seq <= before.log.last) continue;
    const storedAt = after.log.entries.find(
      (entry) =>
        entry.kind === "list" &&
        entry.entry.write_id === list.write_id &&
        entry.entry.log_seq === list.log_seq
    );
    const at = storedAt?.kind === "list" ? storedAt.storedAt : list.writtenAt;
    const expected =
      prior !== undefined && at - prior.writtenAt < RETAIN_MS ? prior.write_id : undefined;
    if (list.write_before !== expected)
      return `entry ${list.log_seq} names predecessor ${list.write_before}, but the log held ${expected}`;
    prior = list;
  }
  return;
}
