import {
  decodeSessionLiveCopy,
  encodeSessionLiveCopy,
  formatNatsTimeStamp,
  type NativeHeaders,
  type SessionMailCopy,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { contentOf } from "./copies";
import type { Ledger } from "./ledger";
import { growLog } from "./log";
import type { StoredMessage } from "./mailbox";
import { RETAIN_MS } from "./recovery-view";
import type {
  Delivery,
  Entry,
  FanoutRow,
  FanoutStore,
  LogStore,
  Message,
  StoredList,
} from "./types";

const bytes = new TextEncoder();

/** @internal The row after fan-out has read `entry`. A list that rests on another one than the row names shows a loss, unless the
 * row's number belongs to another log, or its list had ended by age when `entry` was stored. */
function nextRow(row: FanoutRow | undefined, entry: StoredList, storedAt: number): FanoutRow {
  const isBroken =
    row !== undefined &&
    storedAt - row.writtenAt < RETAIN_MS &&
    row.list.log_id === entry.list.log_id &&
    row.write_id !== entry.write_id &&
    row.write_id !== entry.write_before;
  return { ...structuredClone(entry), isGapDue: isBroken || row?.isGapDue === true };
}

/** @internal The number up to which fan-out has read the present log: its place, or the lowest end that the log came back with since. */
function readThrough({ place }: FanoutStore, { id, returns }: LogStore): bigint {
  const since =
    place.log_id === id ? returns.length : returns.findIndex((one) => one.before === place.log_id);
  const ends = returns.slice(since).map(({ through }) => through);
  return ends.reduce((low, through) => (through < low ? through : low), place.log_seq);
}

/** @internal Fan-out alone writes its own store and the mailboxes, and `send` takes each entry there to the live readers. */
export class Fanout {
  constructor(
    readonly ledger: Ledger,
    readonly send: (session: string, entry: Entry) => void
  ) {}

  store(session: string, input: StoredMessage): Entry | undefined {
    const { state, clock } = this.ledger;
    const message: Message = {
      id: input.id,
      body: input.body,
      project: input.project ?? "ACME",
      kind: input.kind ?? "message",
      isDamaged: input.isDamaged ?? false,
      first_at: clock.now(),
      log_id: state.log.id,
      log_seq: growLog(state, clock.now()),
      since: ++state.writeSerial,
      origin_subject:
        input.origin_subject ?? `notifications.dispatch.${input.project ?? "ACME"}-1.changed`,
      publisher: input.publisher ?? "dispatch",
    };
    state.log.entries.push({ kind: "message", session, message });
    this.read();
    return this.#copyOf(session, message.id);
  }

  #copyOf(session: string, id: string): Entry | undefined {
    return this.ledger
      .entries(session)
      .find((entry) => entry.type === "copy" && entry.message.id === id);
  }

  /** @internal Reads the log from fan-out's place to the end: a list goes into the session's row, and a message is copied by the
   * list that stood before it, unless the mailbox holds it already. A log that was set back under its own identity is read again only
   * above the place, so fan-out goes on by a list that the log has lost until a later one comes. In a log of a new identity it
   * takes each session's list wherever it stands, and copies what came after the restore and what it had not read before. How late
   * it reads changes nothing: what held when a message was stored decides on it. */
  read(): void {
    const { log, fanout, settings } = this.ledger.state;
    if (settings.isFanoutHeld) return;
    const isNew = fanout.place.log_id !== log.id;
    const from = readThrough(fanout, log);
    for (const read of log.entries) {
      const row = fanout.rows.get(read.session);
      if (read.kind === "list" && row?.write_id === read.entry.write_id)
        row.writtenAt = Math.max(row.writtenAt, read.entry.writtenAt);
    }
    for (const read of log.entries) {
      const row = fanout.rows.get(read.session);
      if (read.kind === "message") {
        const { message } = read;
        if (message.log_seq > from && this.#copyOf(read.session, message.id) === undefined)
          this.copy(read.session, message);
      } else if (isNew)
        fanout.rows.set(read.session, {
          ...structuredClone(read.entry),
          isGapDue: row?.isGapDue === true,
        });
      else if (read.entry.log_seq > from)
        fanout.rows.set(read.session, nextRow(row, read.entry, read.storedAt));
    }
    if (isNew || log.last > from) fanout.place = { log_id: log.id, log_seq: log.last };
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

  copy(session: string, message: Message): Entry | undefined {
    const row = this.ledger.state.fanout.rows.get(session);
    const isWanted =
      row !== undefined &&
      row.since < message.since &&
      message.first_at - row.writtenAt < RETAIN_MS;
    return isWanted ? this.#copyBy(row, session, message) : undefined;
  }

  #copyBy(row: FanoutRow, session: string, message: Message): Entry {
    if (row.isGapDue) {
      row.isGapDue = false;
      this.#gapBy(row, session);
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
      lost: false,
    });
  }

  gap(session: string, last_lost_log_seq?: bigint): Entry {
    const row = this.ledger.state.fanout.rows.get(session);
    if (row === undefined) throw new Error("a gap entry needs a list");
    return this.#gapBy(row, session, last_lost_log_seq);
  }

  #gapBy(row: FanoutRow, session: string, last_lost_log_seq?: bigint): Entry {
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
      first_at: clock.now(),
    });
  }

  #wire(session: string, entry: Entry): { headers: NativeHeaders; body: string } {
    const { state } = this.ledger;
    if (entry.type === "gap")
      return {
        headers: [
          ["Envoy-Mailbox-Id", state.mailboxes.id],
          ["Envoy-Mailbox-Before", entry.before.toString()],
          ["Envoy-Log-Id", entry.log_id],
          ["Envoy-Log-Seq", entry.log_seq.toString()],
          ["Envoy-List-Seq", entry.list_seq.toString()],
          ["Envoy-Kind", "gap"],
        ],
        body: "{}",
      };
    const { copy, message } = entry;
    const name = {
      session,
      before: copy.before ?? 0n,
      log_id: copy.log_id,
      log_seq: copy.log_seq,
      list_seq: copy.list_seq ?? 1n,
      message_id: copy.message_id,
    };
    if (message.kind === "project_removed")
      return encodeSessionLiveCopy(state.mailboxes.id, {
        ...name,
        kind: "project_removed",
        first_at: message.first_at,
        origin_project: message.project,
      });
    const encoded = encodeSessionLiveCopy(state.mailboxes.id, {
      ...name,
      ...contentOf(message),
      kind: message.kind === "too_large" ? "too_large" : "message",
    });
    return {
      headers: encoded.headers.map(([key, value]) => [
        key,
        key === "Envoy-Kind" ? message.kind : value,
      ]),
      body: message.isDamaged ? "{" : encoded.body,
    };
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
    const wire = this.#wire(session, entry);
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
