import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import type { ServiceRestore } from "./service-order-events";
import {
  counted,
  gapsIn,
  inForce,
  isBaseMissing,
  listsIn,
  RETAIN_MS,
  type Reader,
  recordOf,
} from "./service-order-reader";
import type { Moment, StoredList } from "./types";

/** @internal As many gaps as the session's record holds. */
const MOST_GAPS = 32;

interface Cause {
  readonly kind: "store" | "mail" | "list" | "number" | "ended" | "base" | "whole";
  readonly name: string;
}

export type GapCredits = ReadonlyMap<string, Cause>;

interface GapLook {
  readonly before: Moment;
  readonly after: Moment;
  readonly reader: Reader;
  readonly now: number;
  readonly base: SessionListBase | undefined;
  readonly isWhole: boolean;
  readonly isStarting: boolean;
}

const nameOf = ({ list, write_id, log_seq }: StoredList) => `${list.log_id}:${write_id}:${log_seq}`;
const keyOf = ({ kind, name }: Cause) => `${kind}:${name}`;
const causes = (kind: Cause["kind"], ...names: readonly string[]): Cause[] =>
  names.map((name) => ({ kind, name }));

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

function lostLists({ before, after, reader, now }: GapLook): Cause[] {
  const { log, records } = before;
  const look = inForce(before, reader, now);
  const { logged, copy, current, row, isHere, stands } = look;
  const named =
    look.isAbove && !look.isNoted && row !== undefined
      ? causes(current === undefined ? "ended" : "number", nameOf(row))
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
  return [
    ...named,
    ...causes("list", ...(hasLanded ? [nameOf(copy)] : []), ...(isLost ? [nameOf(current)] : [])),
  ];
}

/** @internal Of two `lost` gaps of one session and one mailbox the pair whose later one was noted last, with the newest one before it. */
function newestPair(gaps: readonly SessionMailPageGap[]): readonly SessionMailPageGap[] {
  const pairs = gaps.map((later, index) => {
    const isLike = ({ kind, session, mailbox_id }: SessionMailPageGap) =>
      kind === "lost" && session === later.session && mailbox_id === later.mailbox_id;
    return [...gaps.slice(0, index).filter(isLike).slice(-1), ...[later].filter(isLike)];
  });
  return pairs.filter(({ length }) => length === 2).at(-1) ?? [];
}

/** @internal At the 33rd gap two older ones become one in the place of the later one, which tells no loss of its own. */
function isJoined(
  gap: SessionMailPageGap,
  old: ReadonlyMap<string, SessionMailPageGap>,
  now: ReadonlyMap<string, SessionMailPageGap>
) {
  const others = [...now.values()].filter((other) => other !== gap && !old.has(other.gap_id));
  const all = [...old.values(), ...others];
  const pair = newestPair(all);
  const [older, later] = pair;
  const names = all
    .filter((other) => other !== older)
    .map((other) => (other === later ? gap : other).gap_id);
  return (
    old.size === MOST_GAPS &&
    pair.length === 2 &&
    pair.every((part) => coversGap(gap, part)) &&
    names.join() === [...now.keys()].join()
  );
}

/** @internal The causes that a gap has told already. The session's record knows them, so they come back with it and end with it. A gap
 * tells what its own call can know, and no cause that shows only later. A list that comes back with the log can be lost once more, but
 * not one that the log had all along. A number that fan-out's row still names is known as told only until a program's list is
 * stored: a gap for it later is a new one. So is a gap for a list that a call has found standing again. */
export class GapCauses {
  #used = new Map<string, Cause>();
  #call = 0;

  get used(): GapCredits {
    return new Map(this.#used);
  }

  restored({ stores }: ServiceRestore, used: GapCredits, before: Moment, after: Moment): void {
    if (stores.includes("records")) this.#used = new Map(used);
    if (!stores.includes("log")) return;
    const kept = listsIn(before).map(nameOf);
    const returned = listsIn(after)
      .map(nameOf)
      .filter((name) => !kept.includes(name));
    for (const [key, { name }] of this.#used) if (returned.includes(name)) this.#used.delete(key);
  }

  listStored(): void {
    for (const [key, { kind }] of this.#used)
      if (kind === "ended" || kind === "number") this.#used.delete(key);
  }

  /** @internal A call has given mail or a list while the list in force stands, so that list can be lost once more. */
  listGiven(look: GapLook): void {
    const { current, stands } = inForce(look.before, look.reader, look.now);
    if (current === undefined || !stands) return;
    const key = keyOf({ kind: "list", name: nameOf(current) });
    if (!lostLists(look).map(keyOf).includes(key)) this.#used.delete(key);
  }

  #known(look: GapLook): Cause[] {
    const { before, after, reader, now, base, isWhole, isStarting } = look;
    const { log, records, mailboxes } = before;
    const call = ++this.#call;
    const entries = mailboxes.entries.get(SESSION) ?? [];
    const gone = entries.filter(
      (entry) => entry.type === "gap" || entry.lost || now - entry.message.first_at >= RETAIN_MS
    );
    const isListStored = listsIn(after).some(
      ({ list, log_seq, write_id }) => log_seq > log.last && list.write === write_id
    );
    const isKnown = entries.length > 0 || [log, records].some(({ lists }) => lists.has(SESSION));
    const stores = newStores(before, now, isKnown || reader.row !== undefined);
    const isNew = isStarting && counted(before, now) === undefined && stores.length === 0;
    const isWanted = recordOf(before, now)?.whole_wanted !== undefined;
    return [
      ...causes("store", ...stores),
      ...causes("mail", ...gone.map(({ seq }) => `${mailboxes.id}:${seq}`)),
      ...lostLists(look),
      ...(isBaseMissing(before, base, now) ? causes("base", `${call}`) : []),
      ...(isListStored && (isWanted || (isWhole && !isNew)) ? causes("whole", `${call}`) : []),
    ];
  }

  observe(look: GapLook): string | undefined {
    const { before, after, now } = look;
    if (before.records.sessions.has(SESSION) && recordOf(before, now) === undefined)
      this.#used.clear();
    const [old, gaps] = [gapsIn(before, now), gapsIn(after, now)];
    const [fresh, second] = [...gaps]
      .filter(([name, gap]) => !old.has(name) && !isJoined(gap, old, gaps))
      .map(([name]) => name);
    if (fresh === undefined) return undefined;
    if (second !== undefined) return `one call has noted gap ${second} beside gap ${fresh}`;
    const available = this.#known(look).filter((cause) => !this.#used.has(keyOf(cause)));
    for (const cause of available) this.#used.set(keyOf(cause), cause);
    return available.length === 0
      ? `gap ${fresh} has no unused loss, recovery, lost-base or whole-list cause`
      : undefined;
  }
}

/** @internal The gap tells all that `part`, which it has replaced, had told. */
export function coversGap(gap: SessionMailPageGap, part: SessionMailPageGap): boolean {
  return (
    gap.mailbox_id === part.mailbox_id &&
    gap.since <= part.since &&
    (gap.open_start === true || part.open_start !== true)
  );
}
