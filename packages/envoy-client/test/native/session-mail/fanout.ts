import { AGENT_TOPIC_PREFIX } from "@legion/contracts";
import {
  decodeSessionLiveCopy,
  formatNatsTimeStamp,
  type NativeHeaders,
  type SessionMailCopy,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { contentOf, wireOf } from "./copies";
import {
  hadRow,
  isRowLost,
  listsWithoutRow,
  nextRow,
  passedFor,
  readThrough,
  taken,
} from "./fanout-log";
import { follow } from "./handover-view";
import type { Ledger } from "./ledger";
import { growLog } from "./log";
import type { StoredMessage } from "./mailbox";
import { RETAIN_MS } from "./recovery-view";
import type { Delivery, Entry, FanoutRow, LogEntry, Message } from "./types";

const bytes = new TextEncoder();

interface FanoutLoss {
  readonly last_lost_log_seq?: bigint;
  readonly reason: string;
  readonly since?: number;
}

/** @internal Fan-out alone writes its own store and the mailboxes, and `send` takes each entry there to the live readers. */
export class Fanout {
  constructor(
    readonly ledger: Ledger,
    readonly send: (session: string, entry: Entry) => void
  ) {}

  /** @internal One entry of the log for these sessions: its copy has the same number of the log in each mailbox. */
  store(sessions: readonly string[], input: StoredMessage): readonly (Entry | undefined)[] {
    const { state, clock } = this.ledger;
    const message: Message = {
      id: input.id,
      body: input.body,
      project: input.project ?? "ACME",
      kind: input.kind ?? "message",
      isDamaged: input.isDamaged ?? false,
      ...(input.isInstruction === undefined ? {} : { isInstruction: input.isInstruction }),
      mentions: input.mentions ?? [],
      first_at: clock.now(),
      log_id: state.log.id,
      log_seq: growLog(state, clock.now()),
      since: ++state.writeSerial,
      origin_subject:
        input.origin_subject ?? `notifications.dispatch.${input.project ?? "ACME"}-1.changed`,
      publisher: input.publisher ?? "dispatch",
      ...(input.event === undefined ? {} : { event: input.event }),
    };
    for (const session of sessions) state.log.entries.push({ kind: "message", session, message });
    this.read();
    return sessions.map((session) => this.#copyOf(session, message.id));
  }

  /** @internal The mailbox into which mail for this session goes: that of the session at the end of its handovers, or its own. */
  #mailboxOf(session: string): string {
    const { back, fanout } = this.ledger.state;
    return follow(session, (at) => (back.has(at) ? undefined : fanout.rows.get(at))).end ?? session;
  }

  #copyOf(session: string, id: string): Entry | undefined {
    return [session, this.#mailboxOf(session)]
      .flatMap((name) => this.ledger.entries(name))
      .find((entry) => entry.type === "copy" && entry.message.id === id);
  }

  /** @internal Reads the log from fan-out's place to the end: a list goes into the session's row, and a message is copied by the
   * list that stood before it, unless the mailbox holds it already. A log that was set back under its own identity is read again only
   * above the place, so fan-out goes on by a list that the log has lost until a later one comes. In a log of a new identity it
   * takes each session's list wherever it stands, and copies what came after the restore and what it had not read before. No log
   * takes time from the list that the row names: an entry of the same write can only raise it. How late it reads changes nothing:
   * what held when a message was stored decides on it. */
  read(): void {
    const { log, fanout, settings } = this.ledger.state;
    if (settings.isFanoutHeld) return;
    const isNew = fanout.place.log_id !== log.id;
    const from = readThrough(fanout, log);
    const before = new Map(fanout.rows);
    for (const read of log.entries) {
      const row = fanout.rows.get(read.session);
      if (read.kind === "list" && row?.write_id === read.entry.write_id)
        row.writtenAt = Math.max(row.writtenAt, read.entry.writtenAt);
    }
    for (const read of log.entries) {
      if (fanout.behind.has(read.session)) continue;
      if (
        read.kind === "message" ? read.message.log_seq > from : isNew || read.entry.log_seq > from
      )
        this.#take(read, before.get(read.session), isNew);
    }
    if (isNew || log.last > from)
      fanout.place = {
        ...fanout.place,
        log_id: log.id,
        log_seq: log.last,
        log_at: log.lastAt ?? fanout.place.log_at,
      };
  }

  /** @internal One entry of the log. `before` is the session's row from before this reading, which keeps its time. */
  #take(read: LogEntry, before: FanoutRow | undefined, isNewLog: boolean): void {
    const { log, records, fanout } = this.ledger.state;
    const { session } = read;
    if (read.kind === "message") {
      if (this.#copyOf(session, read.message.id) === undefined) this.copy(session, read.message);
      return;
    }
    const now = this.ledger.clock.now();
    const row = fanout.rows.get(session);
    const next = isNewLog
      ? taken(read.entry, records, row?.isGapDue)
      : nextRow(row, read, { log, records }, now);
    if (before?.write_id === next.write_id) next.writtenAt = before.writtenAt;
    const hasMail = this.ledger.entries(session).some((entry) => !this.ledger.expired(entry));
    const isLost = row === undefined && isRowLost(fanout, log, read.entry, hasMail);
    fanout.rows.set(session, next);
    if (isLost) this.gap(session, { reason: "row_lost", since: now - RETAIN_MS });
  }

  /** @internal Fan-out falls behind for one session, or copies what it owes this session since then. */
  hold(session: string, isHeld: boolean): void {
    const { log, fanout } = this.ledger.state;
    if (isHeld) {
      const { log_id, log_seq } = fanout.behind.get(session) ?? fanout.place;
      fanout.behind.set(session, { log_id, log_seq });
      return;
    }
    const from = passedFor(fanout, log, session);
    const before = fanout.rows.get(session);
    fanout.behind.delete(session);
    for (const read of log.entries) {
      const at = read.kind === "list" ? read.entry.log_seq : read.message.log_seq;
      if (read.session === session && at > from && at <= fanout.place.log_seq)
        this.#take(read, before, false);
    }
  }

  /** @internal A store that came back needs rows for the lists already passed before its place is used. A row that this bucket had
   * is lost; a row below the bucket's first place was never written there. */
  restored(): void {
    const from = readThrough(this.ledger.state.fanout, this.ledger.state.log);
    const { log, records, fanout } = this.ledger.state;
    const now = this.ledger.clock.now();
    for (const [session, entry] of listsWithoutRow(fanout, log, from, now)) {
      fanout.rows.set(session, taken(entry, records));
      if (hadRow(fanout, log, entry.log_seq))
        this.gap(session, { reason: "row_lost", since: now - RETAIN_MS });
    }
  }

  copyAgain(session: string, id: string): Entry | undefined {
    const read = this.ledger.state.log.entries.find(
      (entry) => entry.kind === "message" && entry.message.id === id
    );
    if (read?.kind !== "message") throw new Error("no message in the log");
    const row = this.ledger.state.fanout.rows.get(session);
    return row === undefined ? undefined : this.#copyBy(row, session, read.message);
  }

  #append(session: string, entry: Entry): Entry {
    this.ledger.entries(session).push(entry);
    this.send(session, entry);
    return entry;
  }

  /** @internal Topics are not copied for a replaced session, and its direct mail goes to the one that reads for it. */
  copy(session: string, message: Message): Entry | undefined {
    const row = this.ledger.state.fanout.rows.get(session);
    const isWanted =
      row !== undefined &&
      row.since < message.since &&
      row.list.came_by === this.ledger.state.cameBy.get(session) &&
      message.first_at - row.writtenAt < RETAIN_MS &&
      !this.ledger.state.back.has(session) &&
      (row.handover === undefined || message.origin_subject.startsWith(AGENT_TOPIC_PREFIX));
    if (!isWanted) return undefined;
    const mailbox = this.#mailboxOf(session);
    const reader = this.ledger.state.fanout.rows.get(mailbox) ?? row;
    return this.#copyBy(reader, mailbox, message);
  }

  #copyBy(row: FanoutRow, session: string, message: Message): Entry {
    if (row.isGapDue) {
      row.isGapDue = false;
      this.#gapBy(row, session, { reason: "list_lost" });
    }
    const name = {
      session,
      seq: ++this.ledger.state.mailboxes.last,
      before: this.ledger.entries(session).at(-1)?.seq ?? 0n,
      log_id: message.log_id,
      log_seq: message.log_seq,
      list_seq: row.list.list_seq,
      message_id: message.id,
    };
    const { fanout } = this.ledger.state;
    const named_at = Math.max(fanout.place.named_at ?? 0, message.first_at);
    fanout.place = { ...fanout.place, named_at };
    let copy: SessionMailCopy;
    if (message.isDamaged)
      copy = {
        ...name,
        kind: "unreadable",
        word: message.kind,
        fault: "stored copy cannot be read",
      };
    else if (message.kind === "project_removed")
      copy = {
        ...name,
        kind: message.kind,
        handled_elsewhere: "no",
        first_at: message.first_at,
        origin_project: message.project,
      };
    else if (message.kind === "message" || message.kind === "too_large")
      copy = { ...name, ...contentOf(message), kind: message.kind, handled_elsewhere: "no" };
    else copy = { ...name, kind: "newer_format", word: message.kind };
    return this.#append(session, {
      type: "copy",
      seq: copy.seq,
      log_id: copy.log_id,
      log_seq: copy.log_seq,
      copy,
      message,
      context: row.context,
      storedAt: this.ledger.clock.now(),
      came_by: row.list.came_by,
      lost: false,
    });
  }

  gap(session: string, loss: FanoutLoss): Entry {
    const row = this.ledger.state.fanout.rows.get(session);
    if (row === undefined) throw new Error("a gap entry needs a list");
    return this.#gapBy(row, session, loss);
  }

  #gapBy(
    row: FanoutRow,
    session: string,
    { last_lost_log_seq, reason, since = this.ledger.clock.now() }: FanoutLoss
  ): Entry {
    const { state, clock } = this.ledger;
    const before = this.ledger.entries(session).at(-1);
    return this.#append(session, {
      type: "gap",
      seq: ++state.mailboxes.last,
      before: before?.seq ?? 0n,
      log_id: last_lost_log_seq === undefined ? (before?.log_id ?? state.log.id) : state.log.id,
      log_seq: last_lost_log_seq ?? before?.log_seq ?? 0n,
      context: row.context,
      list_seq: row.list.list_seq,
      came_by: row.list.came_by,
      first_at: clock.now(),
      reason,
      since,
    });
  }

  frames(session: string, entry: Entry): Delivery[] {
    const { state, clock } = this.ledger;
    const current = state.fanout.rows.get(session);
    if (current === undefined || clock.now() - current.writtenAt >= RETAIN_MS) return [];
    if (
      entry.type === "copy" &&
      entry.message.kind !== "project_removed" &&
      current.scope.scope !== "all" &&
      entry.message.project !== "" &&
      !current.scope.projects.includes(entry.message.project)
    )
      return [];
    let previous = 0n;
    for (const other of this.ledger.entries(session)) {
      if (other.seq >= entry.seq) break;
      if (other.context === entry.context) previous = other.seq;
    }
    const wire = wireOf(state.mailboxes.id, session, entry);
    const first = entry.type === "copy" ? entry.message.first_at : entry.first_at;
    const headers: NativeHeaders = [
      ...wire.headers,
      ["Nats-Stream", "ENVOY_MAILBOXES"],
      ["Nats-Subject", sessionMailboxSubject(session, entry.context)],
      ["Nats-Sequence", entry.seq.toString()],
      ["Nats-Last-Sequence", previous.toString()],
      ["Nats-Time-Stamp", formatNatsTimeStamp(BigInt(first) * 1_000_000n)],
      ["Envoy-Log-Time", (BigInt(first) * 1_000_000n).toString()],
      ["Envoy-Change", "0"],
    ];
    decodeSessionLiveCopy(session, headers, wire.body);
    return Object.entries(state.connections).flatMap(([name, connection]) => {
      if (!connection.up || connection.session !== session || connection.context !== entry.context)
        return [];
      return this.#deliver(name, entry, headers, wire.body);
    });
  }

  #deliver(name: string, entry: Entry, headers: NativeHeaders, body: string): Delivery[] {
    const { state, clock } = this.ledger;
    const connection = state.connections[name];
    if (connection === undefined) throw new Error("unknown live reader");
    const fault = state.liveFaults[name]?.shift();
    if (fault === "lost") return [];
    let changed = [...headers];
    for (const [key, value] of Object.entries(fault?.headers ?? {})) {
      changed = changed.filter(([other]) => other !== key);
      if (value !== null) changed.push([key, value]);
    }
    const at = Math.max(clock.now() + (fault?.lateBy ?? 0), connection.liveAt);
    connection.liveAt = at;
    return [
      {
        kind: "live",
        connection: name,
        at,
        subject: sessionLiveSubject(connection.session, entry.context),
        headers: changed,
        body: bytes.encode(fault?.body ?? body),
      },
    ];
  }
}
