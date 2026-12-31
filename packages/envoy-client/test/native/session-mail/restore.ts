import { readThrough } from "./fanout-log";
import { gone, RETAIN_MS } from "./recovery-view";
import type { FanoutPlace, MailboxStore, Moment, ServiceState } from "./types";

export type StoreIds = { readonly [Store in keyof Moment]?: string };

/** @internal The start of a loss up to which nothing stands. What fan-out had read or named by then lay in the lost store, and
 * nothing in it was older than 72 hours. Without such a time the loss itself can be 72 hours old. */
const unshown = (known: number | undefined, now: number) => (known ?? now - RETAIN_MS) - RETAIN_MS;

function mailboxTime(
  mailboxes: MailboxStore,
  through: bigint,
  named_at: number | undefined,
  now: number
): number {
  let best = 0n;
  let at: number | undefined;
  for (const entries of mailboxes.entries.values()) {
    for (const entry of entries) {
      if (entry.seq <= through && entry.seq > best && !gone(entry, now)) {
        best = entry.seq;
        at = entry.type === "copy" ? entry.storedAt : entry.first_at;
      }
    }
  }
  return at ?? unshown(named_at, now);
}

function restoreLog(
  state: ServiceState,
  stored: Moment["log"],
  id: string,
  log_at: number | undefined,
  now: number
): void {
  const { id: before, returns } = state.log;
  const log = structuredClone(stored);
  const isShown = log.last > 0n && log.lastAt !== undefined && now - log.lastAt < RETAIN_MS;
  const at = isShown ? log.lastAt : undefined;
  const end = { at: at ?? unshown(log_at, now), through: log.last };
  const last = returns.at(-1);
  log.id = id;
  log.returns = returns;
  if (id !== before) log.returns = [...returns, { before, ...end }];
  else if (last !== undefined && end.through < last.through)
    log.returns = [...returns.slice(0, -1), { ...last, ...end }];
  if (id !== stored.id) {
    for (const entry of log.lists.values()) entry.list = { ...entry.list, log_id: id };
    log.entries = log.entries.map((read) =>
      read.kind === "message"
        ? { ...read, message: { ...read.message, log_id: id } }
        : { ...read, entry: { ...read.entry, list: { ...read.entry.list, log_id: id } } }
    );
  }
  state.log = log;
}

/** @internal Sets stores back to an earlier moment, each under its own identity or a new one. The others keep what they hold. */
export function restore(
  state: ServiceState,
  { log, records, mailboxes, fanout }: Partial<Moment>,
  ids: StoreIds,
  through: bigint,
  now: number
): void {
  if (mailboxes !== undefined && (ids.mailboxes ?? state.mailboxes.id) === state.mailboxes.id)
    throw new Error("a mailbox restore needs a new id");
  const isNewBucket = fanout !== undefined && (ids.fanout ?? fanout.id) !== state.fanout.id;
  const known: Partial<FanoutPlace> = isNewBucket ? {} : (fanout ?? state.fanout).place;
  if (log !== undefined) restoreLog(state, log, ids.log ?? log.id, known.log_at, now);
  if (records !== undefined)
    state.records = { ...structuredClone(records), id: ids.records ?? records.id };
  if (mailboxes !== undefined)
    state.mailboxes = {
      ...structuredClone(mailboxes),
      id: ids.mailboxes ?? mailboxes.id,
      recovery: {
        before: state.mailboxes.id,
        through,
        at: mailboxTime(mailboxes, through, known.named_at, now),
      },
    };
  if (fanout !== undefined) {
    const id = ids.fanout ?? fanout.id;
    state.fanout = { ...structuredClone(fanout), id };
    if (isNewBucket) {
      const { log_id, log_seq } = state.fanout.place;
      const began = { log_id: state.log.id, log_seq: readThrough(state.fanout, state.log) + 1n };
      state.fanout = { ...state.fanout, place: { log_id, log_seq }, began, rows: new Map() };
    }
  }
}
