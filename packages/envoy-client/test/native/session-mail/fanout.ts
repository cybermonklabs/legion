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
import type { Delivery, Entry, Message, StoredList } from "./types";

const bytes = new TextEncoder();

export class Fanout {
  constructor(readonly ledger: Ledger) {}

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
      origin_subject:
        input.origin_subject ?? `notifications.dispatch.${input.project ?? "ACME"}-1.changed`,
      publisher: input.publisher ?? "dispatch",
    };
    state.log.messages.set(message.id, message);
    state.log.entries.push({ kind: "message", session, message });
    this.ledger.readLog();
    return this.#copyOf(session, message.id);
  }

  #copyOf(session: string, id: string): Entry | undefined {
    return this.ledger
      .entries(session)
      .find((entry) => entry.type === "copy" && entry.message.id === id);
  }

  /** @internal A message that the mailbox holds already is not copied again. */
  read(session: string, message: Message): Entry | undefined {
    return this.#copyOf(session, message.id) === undefined
      ? this.copy(session, message)
      : undefined;
  }

  /** @internal The list by which fan-out copies: the last one that it has read. */
  #list(session: string): StoredList | undefined {
    const { fanout, settings } = this.ledger.state;
    if (settings.isFanoutHeld) throw new Error("fan-out is held back");
    const row = fanout.rows.get(session);
    return row !== undefined && this.ledger.clock.now() - row.writtenAt < RETAIN_MS
      ? row
      : undefined;
  }

  copy(session: string, message: Message): Entry | undefined {
    const current = this.#list(session);
    if (current === undefined) return undefined;
    const own = this.ledger.entries(session);
    const name = {
      session,
      seq: ++this.ledger.state.mailboxes.last,
      before: own.at(-1)?.seq ?? 0n,
      log_id: message.log_id,
      log_seq: message.log_seq,
      list_seq: current.list.list_seq,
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
    const stored: Entry = {
      type: "copy",
      seq: copy.seq,
      log_id: copy.log_id,
      log_seq: copy.log_seq,
      copy,
      message,
      context: current.context,
      storedAt: this.ledger.clock.now(),
      lost: false,
    };
    own.push(stored);
    return stored;
  }

  gap(session: string, last_lost_log_seq?: bigint): Entry {
    const { state, clock } = this.ledger;
    const current = this.#list(session);
    if (current === undefined) throw new Error("a gap entry needs a list");
    const own = this.ledger.entries(session);
    const before = own.at(-1);
    const entry: Entry = {
      type: "gap",
      seq: ++state.mailboxes.last,
      before: before?.seq ?? 0n,
      log_id: last_lost_log_seq === undefined ? (before?.log_id ?? state.log.id) : state.log.id,
      log_seq: last_lost_log_seq ?? before?.log_seq ?? 0n,
      context: current.context,
      list_seq: current.list.list_seq,
      first_at: clock.now(),
    };
    own.push(entry);
    return entry;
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
    const { state } = this.ledger;
    const current = this.#list(session);
    if (current === undefined) return [];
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
