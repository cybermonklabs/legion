import { readThrough } from "./fanout-log";
import { RETAIN_MS } from "./recovery-view";
import type { MailboxStore, Moment, ServiceState } from "./types";

export type StoreIds = { readonly [Store in keyof Moment]?: string };

function mailboxTime(mailboxes: MailboxStore, through: bigint, now: number): number {
  let best = 0n;
  let at: number | undefined;
  for (const entries of mailboxes.entries.values()) {
    for (const entry of entries) {
      if (entry.seq <= through && entry.seq > best) {
        best = entry.seq;
        at = entry.type === "copy" ? entry.storedAt : entry.first_at;
      }
    }
  }
  return at ?? now - RETAIN_MS;
}

function restoreLog(state: ServiceState, stored: Moment["log"], id: string, now: number): void {
  const { id: before, returns } = state.log;
  const log = structuredClone(stored);
  const at = log.last === 0n ? undefined : log.lastAt;
  const end = { at: at ?? now - RETAIN_MS, through: log.last };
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
  if (log !== undefined) restoreLog(state, log, ids.log ?? log.id, now);
  if (records !== undefined)
    state.records = { ...structuredClone(records), id: ids.records ?? records.id };
  if (mailboxes !== undefined)
    state.mailboxes = {
      ...structuredClone(mailboxes),
      id: ids.mailboxes ?? mailboxes.id,
      recovery: {
        before: state.mailboxes.id,
        through,
        at: mailboxTime(mailboxes, through, now),
      },
    };
  if (fanout !== undefined) {
    const id = ids.fanout ?? fanout.id;
    const isNew = id !== state.fanout.id;
    state.fanout = { ...structuredClone(fanout), id };
    if (isNew) {
      const log_seq = readThrough(state.fanout, state.log) + 1n;
      state.fanout = { ...state.fanout, began: { log_id: state.log.id, log_seq }, rows: new Map() };
    }
  }
}
