import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { HOUR, SESSION } from "./bench";
import type { ServiceOrderEvent } from "./service-order-events";
import { counted, gapsIn, listsIn, type Reader } from "./service-order-reader";
import type { Moment } from "./types";

export type GapCredits = ReadonlySet<string>;
const RETAIN = 72 * HOUR;

/** @internal The causes that a gap has told already. The session's record knows them, so they come back with it and end with it. */
export class GapCauses {
  #used = new Set<string>();
  #credits = new Set<string>();
  #restore = 0;
  #call = 0;

  get used(): GapCredits {
    return new Set(this.#used);
  }

  restored(event: ServiceOrderEvent, used?: GapCredits): void {
    if (event.kind !== "restore") return;
    if (event.stores.includes("records")) this.#used = new Set(used);
    this.#credits.add(`return:${++this.#restore}`);
  }

  observe(
    event: ServiceOrderEvent,
    before: Moment,
    after: Moment,
    reader: Reader,
    now: number,
    base: { readonly log_id: string; readonly list_seq: bigint } | undefined,
    isWhole: boolean
  ): string | undefined {
    const record = before.records.sessions.get(SESSION);
    if (record !== undefined && now - record.writtenAt >= RETAIN) this.#used.clear();
    const logged = before.log.lists.get(SESSION);
    const copy = before.records.lists.get(SESSION);
    const lists = [logged, copy, reader.row];
    for (const list of lists) {
      if (list === undefined) continue;
      if (now - list.writtenAt >= RETAIN) this.#credits.add(`aged:${list.write_id}`);
      if (
        list.list.log_id === before.log.id &&
        (logged?.write_id !== list.write_id || logged.log_seq !== list.log_seq)
      )
        this.#credits.add(`list:${before.log.id}:${list.write_id}:${list.log_seq}`);
    }
    if (
      copy !== undefined &&
      reader.read.log_id === before.log.id &&
      reader.read.log_seq >= copy.log_seq &&
      reader.row?.write_id !== copy.write_id
    )
      this.#credits.add(`passed:${before.log.id}:${copy.write_id}:${copy.log_seq}`);
    for (const entry of before.mailboxes.entries.get(SESSION) ?? []) {
      const expired =
        now - (entry.type === "copy" ? entry.message.first_at : entry.first_at) >= RETAIN;
      if (entry.type === "gap" || entry.lost || expired)
        this.#credits.add(`${expired ? "expired" : "mail"}:${before.mailboxes.id}:${entry.seq}`);
    }
    const call = ++this.#call;
    const inForce = counted(before)?.list;
    if (
      base?.log_id === before.log.id &&
      (inForce?.log_id !== base.log_id || base.list_seq > inForce.list_seq)
    )
      this.#credits.add(`base-call:${call}`);
    const newLists = listsIn(after).filter(({ log_seq }) => log_seq > before.log.last);
    if (isWhole && newLists.length > 0) this.#credits.add(`whole:${call}`);
    const known = new Set(listsIn(before).map(({ write_id }) => write_id));
    for (const list of newLists)
      if (known.has(list.write_id) || copy?.write_id === list.write_id)
        this.#credits.add(`put-back:${list.write_id}:${list.log_seq}`);
    const old = gapsIn(before);
    const fresh = [...gapsIn(after)].filter(([name]) => !old.has(name));
    if (event.kind === "restore") return;
    if (fresh.length === 0) return;
    const available = [...this.#credits].filter((cause) => !this.#used.has(cause));
    if (available.length === 0)
      return `gap ${fresh[0]?.[0]} has no unused loss, recovery, lost-base or whole-list cause`;
    for (const cause of available) this.#used.add(cause);
    this.#credits.clear();
    return;
  }
}

export function coversList(
  gap: SessionMailPageGap,
  now: number,
  recovered: boolean,
  fanoutAt?: number
): boolean {
  return (
    gap.kind === "lost" &&
    gap.session === SESSION &&
    (gap.open_start === true
      ? gap.since <= now - RETAIN + 32
      : recovered
        ? gap.since <= now
        : fanoutAt !== undefined && gap.since <= fanoutAt)
  );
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
      prior !== undefined && at - prior.writtenAt < RETAIN ? prior.write_id : undefined;
    if (list.write_before !== expected)
      return `entry ${list.log_seq} names predecessor ${list.write_before}, but the log held ${expected}`;
    prior = list;
  }
  return;
}
