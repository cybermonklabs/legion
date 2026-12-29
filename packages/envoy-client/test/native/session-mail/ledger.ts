import type {
  CanonicalScope,
  SessionList,
  SessionMailCopy,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { noteGap } from "./gaps";
import type { Clock, Entry, Presence, ServiceState, SessionRecord, StoredList } from "./types";

export const RETAIN_MS = 72 * 60 * 60 * 1_000;

export function maySee(copy: SessionMailCopy, scope: CanonicalScope): boolean {
  return (
    copy.kind === "project_removed" ||
    scope.scope === "all" ||
    !("origin_project" in copy) ||
    copy.origin_project === "" ||
    scope.projects.includes(copy.origin_project)
  );
}

interface GapSpec {
  readonly since?: number;
  readonly open_start?: true;
}

interface Recovery {
  readonly record: SessionRecord;
  readonly chosen?: StoredList;
  readonly rewrite: boolean;
  readonly identityLoss: boolean;
  readonly listLoss: boolean;
  readonly both: boolean;
  readonly lossGap?: GapSpec;
  readonly untold: readonly Entry[];
}

export class Ledger {
  constructor(
    readonly state: ServiceState,
    readonly clock: Clock
  ) {}

  fresh(session: string): SessionRecord {
    const prior = this.current(session);
    const missing =
      prior !== undefined || (this.state.mailboxes.entries.get(session)?.length ?? 0) > 0;
    return {
      mailbox_id: this.state.mailboxes.id,
      log_id: prior?.writtenLog ?? this.state.log.id,
      records_id: missing ? "" : this.state.records.id,
      stated_records_id: missing ? "" : this.state.records.id,
      writtenAt: this.clock.now(),
      place: { seq: 0n, log_id: this.state.log.id, log_seq: 0n },
      refused: [],
      gaps: [],
      told: [],
    };
  }

  record(session: string): SessionRecord {
    let record = this.state.records.sessions.get(session);
    if (record === undefined) {
      record = this.fresh(session);
      this.state.records.sessions.set(session, record);
    }
    return record;
  }

  presences(session: string): Map<string, Presence> {
    let own = this.state.presences.get(session);
    if (own === undefined) {
      own = new Map();
      this.state.presences.set(session, own);
    }
    return own;
  }

  entries(session: string): Entry[] {
    let own = this.state.mailboxes.entries.get(session);
    if (own === undefined) {
      own = [];
      this.state.mailboxes.entries.set(session, own);
    }
    return own;
  }

  newest(session: string): Entry | undefined {
    const ceiling = this.state.settings.seesUpTo;
    const entries = this.state.mailboxes.entries.get(session) ?? [];
    for (let i = entries.length - 1; i >= 0; i -= 1) {
      const entry = entries[i];
      if (entry !== undefined && (ceiling === undefined || entry.seq <= ceiling)) return entry;
    }
    return undefined;
  }

  expired(entry: Entry): boolean {
    const first = entry.type === "copy" ? entry.message.first_at : entry.first_at;
    return this.clock.now() - first >= RETAIN_MS;
  }

  gone(entry: Entry): boolean {
    return (entry.type === "copy" && entry.lost) || this.expired(entry);
  }

  refused(session: string, seq: bigint): boolean {
    return (
      this.state.records.sessions.get(session)?.refused.some((copy) => copy.seq === seq) ?? false
    );
  }

  current(session: string): StoredList | undefined {
    const entry = this.state.records.lists.get(session) ?? this.state.log.lists.get(session);
    return entry === undefined || this.clock.now() - entry.writtenAt >= RETAIN_MS
      ? undefined
      : entry;
  }

  base(session: string, base: { readonly log_id: string; readonly list_seq: bigint } | null) {
    if (base === null || base.log_id !== this.state.log.id) return null;
    let known = 0n;
    for (const store of [this.state.log, this.state.records]) {
      const list = store.lists.get(session)?.list;
      if (list?.log_id === base.log_id && list.list_seq > known) known = list.list_seq;
    }
    const wanted = this.state.records.sessions.get(session)?.whole_wanted;
    if (wanted?.log_id === base.log_id && (wanted.above ?? 0n) > known) known = wanted.above ?? 0n;
    return base.list_seq > known + 1_000_000n ? null : base;
  }

  note(
    session: string,
    options: {
      readonly last_lost?: bigint;
      readonly since?: number;
      readonly kind?: string;
      readonly open_start?: true;
    } = {}
  ): SessionMailPageGap {
    const open = options.open_start === true;
    return noteGap(this.record(session), {
      kind: options.kind ?? "lost",
      session,
      mailbox_id: this.state.mailboxes.id,
      since: options.since ?? (open ? this.clock.now() - RETAIN_MS : this.clock.now()),
      ...(options.last_lost === undefined ? {} : { last_lost: options.last_lost }),
      ...(open ? { open_start: true as const } : {}),
    });
  }

  write(
    session: string,
    list: SessionList,
    prior: Pick<StoredList, "context" | "scope" | "waiting">,
    ended = false
  ): StoredList {
    const { log, records } = this.state;
    const logged = log.lists.get(session)?.count ?? 0n;
    const saved = records.lists.get(session)?.count ?? 0n;
    const entry: StoredList = {
      ...prior,
      list: {
        ...list,
        log_id: log.id,
        list_seq: ++log.last,
        leaves_out: list.topics.flatMap((topic) => {
          const rule = this.state.topicRules.get(topic);
          return rule !== undefined && "leaves_out" in rule
            ? [{ topic, what: rule.leaves_out }]
            : [];
        }),
      },
      count: (logged > saved ? logged : saved) + 1n,
      write_id: (++this.state.writeSerial).toString(16).padStart(32, "0"),
      writtenLog: log.id,
      ended,
      writtenAt: this.clock.now(),
    };
    log.lastAt = entry.writtenAt;
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
    return entry;
  }

  #expire(session: string): void {
    const { log, records } = this.state;
    const record = records.sessions.get(session);
    if (record !== undefined && this.clock.now() - record.writtenAt >= RETAIN_MS)
      records.sessions.delete(session);
    for (const store of [log, records]) {
      const entry = store.lists.get(session);
      if (entry !== undefined && this.clock.now() - entry.writtenAt >= RETAIN_MS)
        store.lists.delete(session);
    }
  }

  #cut(session: string, record: SessionRecord): void {
    const { mailboxes, log } = this.state;
    if (record.mailbox_id === mailboxes.id) return;
    const through =
      mailboxes.recovery?.before === record.mailbox_id ? mailboxes.recovery.through : 0n;
    if (record.place.seq > through) {
      let last: Entry | undefined;
      for (const entry of mailboxes.entries.get(session) ?? []) {
        if (entry.seq > through) break;
        last = entry;
      }
      record.place =
        last === undefined
          ? { seq: 0n, log_seq: 0n, log_id: log.id }
          : { seq: last.seq, log_seq: last.log_seq, log_id: last.log_id };
    }
    record.refused = record.refused.filter(({ seq }) => seq <= through);
    record.told = record.told.filter((seq) => seq <= through);
  }

  #recovery(session: string): Recovery {
    const { log, records, mailboxes } = this.state;
    const existing = records.sessions.get(session);
    const saved = records.lists.get(session);
    const logged = log.lists.get(session);
    const chosen =
      saved === undefined
        ? logged
        : logged === undefined || saved.count >= logged.count
          ? saved
          : logged;
    const missing =
      existing === undefined && (chosen !== undefined || this.entries(session).length > 0);
    const record = structuredClone(existing ?? this.fresh(session));
    const newLog =
      existing === undefined
        ? missing && chosen?.writtenLog !== undefined && chosen.writtenLog !== log.id
        : record.log_id !== log.id;
    const newRecords = record.records_id !== records.id || missing;
    const newMailbox = record.mailbox_id !== mailboxes.id;
    const identityLoss = newLog || newRecords || newMailbox;
    const rewrite =
      chosen !== undefined &&
      (chosen.writtenLog !== log.id ||
        logged === undefined ||
        logged.count < chosen.count ||
        logged.write_id !== chosen.write_id);
    const listLoss = rewrite && !newLog;
    const lossGap = this.#lossGap(record, newMailbox, newLog, newRecords, listLoss);
    this.#cut(session, record);
    if (missing) record.stated_records_id = "";
    record.told = record.told.filter((seq) =>
      this.entries(session).some(
        (entry) => entry.seq === seq && (entry.type === "gap" || this.gone(entry))
      )
    );
    const untold = this.entries(session).filter(
      (entry) =>
        entry.seq > record.place.seq &&
        !record.told.includes(entry.seq) &&
        !record.refused.some(({ seq }) => seq === entry.seq) &&
        (entry.type === "gap" || this.gone(entry))
    );
    return {
      record,
      chosen,
      rewrite,
      identityLoss,
      listLoss,
      both: newLog && newRecords,
      lossGap,
      untold,
    };
  }

  #lossGap(
    record: SessionRecord,
    newMailbox: boolean,
    newLog: boolean,
    newRecords: boolean,
    listLoss: boolean
  ): GapSpec | undefined {
    const { log, mailboxes } = this.state;
    const parts: { readonly since: number; readonly open: boolean }[] = [];
    const unknown = this.clock.now() - RETAIN_MS;
    const add = (
      recovery: { readonly before: string; readonly at: number } | undefined,
      before: string
    ) => {
      const match = recovery !== undefined && recovery.before === before;
      parts.push({ since: match ? recovery.at : unknown, open: !match });
    };
    if (newMailbox) add(mailboxes.recovery, record.mailbox_id);
    if (newLog) add(log.recovery, record.log_id);
    if (newRecords || listLoss) parts.push({ since: unknown, open: true });
    const first = parts[0];
    if (first === undefined) return undefined;
    const since = parts.reduce((min, part) => (part.since < min ? part.since : min), first.since);
    return parts.some((part) => part.open) ? { since, open_start: true } : { since };
  }

  #copyList(session: string, recovery: Recovery): void {
    const { chosen, rewrite } = recovery;
    if (chosen === undefined) return;
    const { log, records } = this.state;
    const repaired = rewrite
      ? {
          ...chosen,
          list: { ...chosen.list, log_id: log.id, list_seq: ++log.last },
          writtenAt: this.clock.now(),
          writtenLog: log.id,
        }
      : { ...chosen, writtenAt: this.clock.now() };
    if (rewrite) log.lastAt = repaired.writtenAt;
    log.lists.set(session, structuredClone(repaired));
    records.lists.set(session, structuredClone(repaired));
    recovery.record.context = chosen.context;
  }

  settle(session: string, floor?: { readonly log_id: string; readonly list_seq: bigint }): boolean {
    this.#expire(session);
    if (floor?.log_id === this.state.log.id) {
      const record = this.record(session);
      if (record.list_floor?.log_id !== floor.log_id || record.list_floor.list_seq < floor.list_seq)
        record.list_floor = floor;
    }
    const recovery = this.#recovery(session);
    const { record, chosen, rewrite, identityLoss, listLoss, both, lossGap, untold } = recovery;
    const { log, records, mailboxes, settings } = this.state;
    const named = record.list_floor?.log_id === log.id ? record.list_floor.list_seq : 0n;
    if (log.last < named) return false;
    if (rewrite && chosen?.list.log_id === log.id && log.last < chosen.list.list_seq) return false;
    const inForce = chosen?.list.log_id === log.id ? chosen.list.list_seq : 0n;
    const lostBase = named > inForce && (record.whole_wanted?.above ?? 0n) < named;
    if ((identityLoss || listLoss || lostBase || untold.length > 0) && !settings.canNoteGaps)
      return false;
    records.sessions.set(session, record);
    if (lossGap !== undefined) {
      this.note(session, lossGap);
      if (both || chosen === undefined)
        record.whole_wanted = { log_id: log.id, since: this.clock.now() };
    }
    if (record.whole_wanted !== undefined && record.whole_wanted.log_id !== log.id)
      record.whole_wanted = { log_id: log.id, since: record.whole_wanted.since };
    if (lostBase) {
      if (record.whole_wanted === undefined || record.whole_wanted.above !== undefined)
        this.note(session, { open_start: true });
      record.whole_wanted = {
        log_id: log.id,
        above: named,
        below: record.whole_wanted?.below ?? inForce,
        since: record.whole_wanted?.since ?? this.clock.now(),
      };
    }
    delete record.list_floor;
    record.mailbox_id = mailboxes.id;
    record.log_id = log.id;
    record.records_id = records.id;
    record.writtenAt = this.clock.now();
    this.#copyList(session, recovery);
    const isCovered = identityLoss && lossGap?.open_start === true;
    this.#noteUntold(session, record, isCovered, untold);
    return true;
  }

  #noteUntold(
    session: string,
    record: SessionRecord,
    isCovered: boolean,
    untold: readonly Entry[]
  ): void {
    if (!isCovered) {
      const copies = untold.filter((entry) => entry.type === "copy");
      const first = copies[0];
      const last = copies.at(-1);
      if (first !== undefined && last !== undefined) {
        const all = this.entries(session);
        const prev = all[all.indexOf(first) - 1];
        if (
          !copies.some((entry) => this.expired(entry)) &&
          prev?.type === "copy" &&
          !this.gone(prev)
        )
          this.note(session, { last_lost: last.seq, since: prev.storedAt });
        else this.note(session, { last_lost: last.seq, open_start: true });
      }
    }
    for (const entry of untold) {
      if (entry.type === "gap") this.note(session, { since: entry.first_at });
      record.told.push(entry.seq);
    }
  }

  place(session: string): SessionPlace {
    return (
      this.state.records.sessions.get(session)?.place ?? {
        seq: 0n,
        log_seq: 0n,
        log_id: this.state.log.id,
      }
    );
  }
}
