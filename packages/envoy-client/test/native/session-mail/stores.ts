import { RETAIN_MS } from "./recovery-view";
import type { MailboxStore, Moment, ServiceState } from "./types";

export function emptyState(): ServiceState {
  return {
    log: { id: "log-1", last: 0n, entries: [], lists: new Map(), messages: new Map() },
    records: { id: "records-1", sessions: new Map(), lists: new Map() },
    mailboxes: { id: "mailbox-1", last: 0n, entries: new Map() },
    settings: { isAway: false, canWritePresence: true, canNoteGaps: true, pageSize: 100 },
    connections: {},
    presences: new Map(),
    asked: [],
    output: [],
    pending: [],
    faults: {},
    liveFaults: {},
    notices: [],
    topicRules: new Map(),
    cameBy: new Map(),
    holds: {},
    serial: 0,
    connectionSerial: 0,
    noticeSerial: 0,
    order: 0,
    writeSerial: 0,
    gapSerial: 0,
  };
}

function storedAt(mailboxes: MailboxStore, through: bigint): number | undefined {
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
  return at;
}

export function restoreStores(
  state: ServiceState,
  now: number,
  stores: Partial<Moment>,
  ids: { readonly log?: string; readonly records?: string; readonly mailboxes?: string },
  through: bigint
): void {
  if (
    stores.mailboxes !== undefined &&
    (ids.mailboxes === undefined || ids.mailboxes === state.mailboxes.id)
  )
    throw new Error("a mailbox restore needs a new id");
  if (stores.log !== undefined) {
    const before = state.log.id;
    const log = structuredClone(stores.log);
    log.id = ids.log ?? stores.log.id;
    if (log.id !== before)
      log.recovery = {
        before,
        through: log.last,
        at: log.entries.at(-1)?.at ?? now - RETAIN_MS,
      };
    if (log.id !== stores.log.id) {
      for (const entry of log.lists.values()) entry.list = { ...entry.list, log_id: log.id };
      for (const [id, message] of log.messages)
        log.messages.set(id, { ...message, log_id: log.id });
    }
    state.log = log;
  }
  if (stores.records !== undefined) {
    state.records = structuredClone(stores.records);
    state.records.id = ids.records ?? stores.records.id;
  }
  if (stores.mailboxes !== undefined) {
    const before = state.mailboxes.id;
    state.mailboxes = structuredClone(stores.mailboxes);
    state.mailboxes.id = ids.mailboxes ?? stores.mailboxes.id;
    const at = storedAt(state.mailboxes, through) ?? now - RETAIN_MS;
    state.mailboxes.recovery = { before, through, at };
  }
}
