import type {
  CanonicalScope,
  SessionList,
  SessionMailCopy,
  SessionMailGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import type { Clock, Entry, Presence, ServiceState, SessionRecord, StoredList } from "./types";

export const RETAIN_MS = 72 * 60 * 60 * 1_000;

export function sameGap(a: SessionMailGap, b: SessionMailGap): boolean {
  return (
    a.kind === b.kind &&
    a.session === b.session &&
    a.mailbox_id === b.mailbox_id &&
    a.last_lost === b.last_lost &&
    a.since === b.since &&
    a.to === b.to
  );
}

export function maySee(copy: SessionMailCopy, scope: CanonicalScope): boolean {
  return (
    copy.kind === "project_removed" ||
    scope.scope === "all" ||
    !("origin_project" in copy) ||
    copy.origin_project === "" ||
    scope.projects.includes(copy.origin_project)
  );
}

export class Ledger {
  constructor(
    readonly state: ServiceState,
    readonly clock: Clock
  ) {}

  record(session: string): SessionRecord {
    this.state.records.sessions[session] ??= {
      mailbox_id: this.state.mailboxes.id,
      log_id: this.state.log.id,
      records_id: this.state.records.id,
      stated_records_id: this.state.records.id,
      writtenAt: this.clock.now(),
      place: { seq: 0n, log_id: this.state.log.id, log_seq: 0n },
      refused: [],
      gaps: [],
      told: [],
      lostListNoted: false,
    };
    return this.state.records.sessions[session];
  }

  presences(session: string): Record<string, Presence> {
    this.state.presences[session] ??= {};
    return this.state.presences[session];
  }

  entries(session: string): Entry[] {
    this.state.mailboxes.entries[session] ??= [];
    return this.state.mailboxes.entries[session];
  }

  newest(session: string): Entry | undefined {
    const ceiling = this.state.settings.seesUpTo;
    const entries = this.state.mailboxes.entries[session] ?? [];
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

  current(session: string): StoredList | undefined {
    const entry = this.state.records.lists[session] ?? this.state.log.lists[session];
    return entry === undefined || this.clock.now() - entry.writtenAt >= RETAIN_MS
      ? undefined
      : entry;
  }

  note(
    session: string,
    options: { readonly last_lost?: bigint; readonly since?: number; readonly kind?: string } = {}
  ): SessionMailGap {
    const record = this.record(session);
    let gap: SessionMailGap = {
      kind: options.kind ?? "lost",
      session,
      mailbox_id: this.state.mailboxes.id,
      since: options.since ?? this.clock.now(),
      ...(options.last_lost === undefined ? {} : { last_lost: options.last_lost }),
    };
    while (record.gaps.some((other) => sameGap(other, gap))) gap = { ...gap, since: gap.since + 1 };
    record.gaps.push(gap);
    if (record.gaps.length > 32) {
      let older = -1;
      let newer = -1;
      for (let i = record.gaps.length - 1; i >= 0 && older === -1; i -= 1) {
        const first = record.gaps[i];
        if (first?.kind !== "lost") continue;
        for (let j = i - 1; j >= 0; j -= 1) {
          const second = record.gaps[j];
          if (second?.kind === "lost" && second.mailbox_id === first.mailbox_id) {
            older = j;
            newer = i;
            break;
          }
        }
      }
      const first = record.gaps[older];
      const second = record.gaps[newer];
      if (first === undefined || second === undefined)
        throw new Error("32 gaps without two lost names to join");
      const last =
        first.last_lost === undefined || second.last_lost === undefined
          ? undefined
          : first.last_lost > second.last_lost
            ? first.last_lost
            : second.last_lost;
      gap = {
        kind: "lost",
        session,
        mailbox_id: first.mailbox_id,
        since: Math.min(first.since, second.since) - 1,
        ...(last === undefined ? {} : { last_lost: last }),
      };
      record.gaps.splice(newer, 1);
      record.gaps.splice(older, 1);
      record.gaps.push(gap);
    }
    return gap;
  }

  write(
    session: string,
    list: SessionList,
    prior: Pick<StoredList, "context" | "scope" | "waiting">,
    ended = false
  ): StoredList {
    const { log, records } = this.state;
    const count =
      [log.lists[session]?.count ?? 0n, records.lists[session]?.count ?? 0n].reduce((a, b) =>
        a > b ? a : b
      ) + 1n;
    const entry: StoredList = {
      ...prior,
      list: { ...list, log_id: log.id, list_seq: ++log.last },
      count,
      ended,
      writtenAt: this.clock.now(),
    };
    log.lists[session] = structuredClone(entry);
    records.lists[session] = structuredClone(entry);
    return entry;
  }

  settle(session: string): boolean {
    const { log, records, mailboxes, settings } = this.state;
    let existing: SessionRecord | undefined = records.sessions[session];
    if (existing !== undefined && this.clock.now() - existing.writtenAt >= RETAIN_MS) {
      delete records.sessions[session];
      existing = undefined;
    }
    for (const store of [log, records]) {
      const entry = store.lists[session];
      if (entry !== undefined && this.clock.now() - entry.writtenAt >= RETAIN_MS)
        delete store.lists[session];
    }
    const saved = records.lists[session];
    const logged = log.lists[session];
    const evidence = saved ?? logged;
    const missingRecord =
      existing === undefined &&
      (evidence !== undefined || (mailboxes.entries[session]?.length ?? 0) > 0);
    const record = this.record(session);
    const newLog = record.log_id !== log.id;
    const newRecords = record.records_id !== records.id || missingRecord;
    const newMailbox = record.mailbox_id !== mailboxes.id;
    const chosen =
      saved === undefined
        ? logged
        : logged === undefined
          ? saved
          : logged.count >= saved.count
            ? logged
            : saved;
    const rewrite = chosen !== undefined && (logged === undefined || logged.count < chosen.count);
    const silentLogLoss = rewrite && !newLog;
    if ((newLog || newRecords || newMailbox || silentLogLoss) && !settings.canNoteGaps)
      return false;
    if (rewrite && chosen.list.log_id === log.id && log.last < chosen.list.list_seq) return false;
    if (newMailbox) {
      const recovery = mailboxes.recovery;
      const through = recovery?.before === record.mailbox_id ? recovery.through : 0n;
      if (record.place.seq > through) {
        let entry: Entry | undefined;
        for (const candidate of mailboxes.entries[session] ?? []) {
          if (candidate.seq > through) break;
          entry = candidate;
        }
        record.place =
          entry === undefined
            ? { seq: 0n, log_seq: 0n, log_id: log.id }
            : { seq: entry.seq, log_seq: entry.log_seq, log_id: entry.log_id };
      }
      record.refused = record.refused.filter(({ seq }) => seq <= through);
      record.told = record.told.filter((seq) => seq <= through);
    }
    if (newLog || newRecords || newMailbox || silentLogLoss) {
      this.note(session);
      record.lostListNoted = true;
      if (newLog && newRecords) record.whole_wanted = { since: this.clock.now() };
      else if (newLog && record.whole_wanted !== undefined)
        record.whole_wanted = { since: record.whole_wanted.since };
      if (missingRecord) record.stated_records_id = "";
    }
    record.mailbox_id = mailboxes.id;
    record.log_id = log.id;
    record.records_id = records.id;
    record.writtenAt = this.clock.now();
    if (chosen !== undefined) {
      if (rewrite) {
        const repaired = this.write(session, chosen.list, chosen, chosen.ended);
        repaired.count = chosen.count;
        log.lists[session] = structuredClone(repaired);
        records.lists[session] = structuredClone(repaired);
      } else {
        const checked = { ...chosen, writtenAt: this.clock.now() };
        records.lists[session] = structuredClone(checked);
        log.lists[session] = structuredClone(checked);
      }
      record.context = chosen.context;
    }
    const untold = (mailboxes.entries[session] ?? []).filter(
      (entry) =>
        entry.seq > record.place.seq &&
        !record.told.includes(entry.seq) &&
        !record.refused.some(({ seq }) => seq === entry.seq) &&
        (entry.type === "gap" || entry.lost || this.expired(entry))
    );
    if (untold.length > 0 && !settings.canNoteGaps) return false;
    const lostCopies = untold.filter((entry) => entry.type === "copy");
    if (lostCopies.length > 0 && !record.lostListNoted)
      this.note(session, { last_lost: lostCopies.at(-1)?.seq });
    for (const entry of untold) {
      if (entry.type === "gap") this.note(session);
      record.told.push(entry.seq);
    }
    return true;
  }

  place(session: string): SessionPlace {
    return (
      this.state.records.sessions[session]?.place ?? {
        seq: 0n,
        log_seq: 0n,
        log_id: this.state.log.id,
      }
    );
  }
}
