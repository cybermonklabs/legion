import {
  decodeSessionListRequest,
  decodeSessionMailRequest,
  decodeSessionReceiptRequest,
  decodeSessionRefuseRequest,
  type SessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { sameGap } from "./gaps";
import { type Ledger, maySee } from "./ledger";
import type { Call, Connection, ProgramState } from "./types";
import { readable, scopeOf } from "./wire";

/** @internal The reads without an answer, each by its place among all calls. */
export function openReads({ outstanding }: Connection): number[] {
  return Object.keys(outstanding.mail ?? {}).map(Number);
}

export class Callers {
  constructor(readonly ledger: Ledger) {}

  program(connection: Connection): ProgramState {
    const { programs } = this.ledger.state;
    const name = `${connection.session}/${connection.program}`;
    let program = programs.get(name);
    if (program === undefined) {
      program = { started: false, whole: false, waits: {}, refused: [], refusing: [], bad: [] };
      programs.set(name, program);
    }
    return program;
  }

  break(rule: string, call: Pick<Call, "connection" | "verb">, seq?: bigint): void {
    this.ledger.state.broken.push({
      at: this.ledger.clock.now(),
      rule,
      connection: call.connection,
      verb: call.verb,
      ...(seq === undefined ? {} : { seq }),
    });
  }

  asked(call: Call): void {
    const connection = this.ledger.state.connections[call.connection];
    if (connection === undefined) throw new Error("unknown caller");
    const program = this.program(connection);
    this.#pace(call, connection, program);
    if (call.verb === "heartbeat") {
      program.bad = [];
      return;
    }
    if (program.bad.includes(call.verb)) this.break("after_bad_request", call);
    if (scopeOf(call.request, connection) === undefined) this.break("authority", call);
    switch (call.verb) {
      case "list":
        this.#list(call, connection, program);
        return;
      case "mail":
        this.#mail(call, connection, program);
        return;
      case "receipt": {
        const request = readable(decodeSessionReceiptRequest, call.request.body);
        if (request === undefined) this.break("malformed", call);
        else this.#receipt(call, connection, request);
        return;
      }
      case "refuse":
        this.#refuse(call, connection, program);
    }
  }

  #pace(call: Call, connection: Connection, program: ProgramState): void {
    const { verb } = call;
    const now = this.ledger.clock.now();
    connection.outstanding[verb] ??= {};
    const open = connection.outstanding[verb];
    if (
      (verb === "list" || verb === "mail" || verb === "receipt") &&
      Object.values(open).some((at) => now - at < 5_000)
    )
      this.break("one_at_a_time", call);
    open[this.ledger.state.asked.length] = now;
    const page = program.pageWait;
    if (
      (program.waits[verb] ?? 0) > now ||
      (verb === "mail" &&
        page !== undefined &&
        page.until > now &&
        page.mailbox === (connection.mailbox ?? page.mailbox))
    )
      this.break("before_wait", call);
  }

  #list(call: Call, connection: Connection, program: ProgramState): void {
    const list = readable(decodeSessionListRequest, call.request.body);
    if (list === undefined) {
      this.break("malformed", call);
      return;
    }
    if ("end" in list) return;
    if (list.start) {
      connection.openAtSignIn = openReads(connection);
      connection.owed = 0n;
    }
    if (!program.started && !list.start) this.break("no_start", call);
    if (list.whole && !program.whole) this.break("whole", call);
    if (list.new_session && program.started) this.break("new_session", call);
  }

  #mail(call: Call, connection: Connection, program: ProgramState): void {
    const mail = readable(decodeSessionMailRequest, call.request.body);
    if (mail === undefined) {
      this.break("malformed", call);
      return;
    }
    if (program.context !== connection.context) this.break("mail_before_list", call);
    const after = mail.after.get(connection.session);
    if (
      after !== undefined &&
      (!connection.firstPage ||
        mail.mailbox_id !== connection.mailbox ||
        after > connection.reading)
    )
      this.break("beyond_reading", call);
    const newest = this.ledger.entries(connection.session).at(-1)?.seq ?? 0n;
    if (
      mail.mailbox_id === this.ledger.state.mailboxes.id &&
      mail.reach !== undefined &&
      mail.reach > newest
    )
      this.break("reach", call);
  }

  #refuse(call: Call, connection: Connection, program: ProgramState): void {
    const refusal = readable(decodeSessionRefuseRequest, call.request.body);
    if (refusal === undefined) {
      this.break("malformed", call);
      return;
    }
    const entry =
      refusal.mailbox_id === this.ledger.state.mailboxes.id
        ? this.ledger.entries(connection.session).find((entry) => entry.seq === refusal.seq)
        : undefined;
    call.refusal = {
      mailbox_id: refusal.mailbox_id,
      seq: refusal.seq,
      ...(entry?.type === "copy" ? { message_id: entry.copy.message_id } : {}),
    };
    if (
      !program.refusing.some(
        (other) => other.mailbox_id === refusal.mailbox_id && other.seq === refusal.seq
      )
    )
      program.refusing.push(call.refusal);
    if (
      refusal.mailbox_id === this.ledger.state.mailboxes.id &&
      (!connection.firstPage || connection.mailbox !== refusal.mailbox_id)
    )
      this.break("before_page", call);
  }

  #receipt(call: Call, connection: Connection, request: SessionReceiptRequest): void {
    if (request.mailbox_id !== this.ledger.state.mailboxes.id) return;
    if (!connection.firstPage || connection.mailbox !== request.mailbox_id)
      this.break("before_page", call);
    const next = request.places.get(connection.session);
    if (next !== undefined && connection.firstPage) {
      if (next.seq > connection.reading) this.break("beyond_reading", call);
      this.#finished(call, connection, next.seq);
      const target = this.ledger.entries(connection.session).find(({ seq }) => seq === next.seq);
      if (
        target !== undefined &&
        (target.log_id !== next.log_id || target.log_seq !== next.log_seq)
      )
        this.break("place_number", call);
    }
    this.#handled(call, connection, request);
    const host = this.ledger.state.hosts.get(connection.session);
    for (const gap of request.gaps)
      if (!host?.gaps.some((saved) => sameGap(saved, gap))) this.break("gap_not_saved", call);
  }

  #finished(call: Call, connection: Connection, next: bigint): void {
    const host = this.ledger.state.hosts.get(connection.session);
    const program = this.program(connection);
    for (const entry of this.ledger.entries(connection.session)) {
      if (
        entry.type !== "copy" ||
        entry.seq <= this.ledger.place(connection.session).seq ||
        entry.seq > next
      )
        continue;
      const id = entry.copy.message_id;
      if (
        !host?.open.includes(id) &&
        (!maySee(entry.copy, connection.rights) || this.ledger.gone(entry))
      )
        continue;
      const pending = program.refusing.some(
        (refusal) =>
          refusal.mailbox_id === connection.mailbox &&
          (refusal.message_id === id || refusal.seq === entry.seq)
      );
      const refused =
        program.refused.includes(id) ||
        (!pending && this.ledger.refused(connection.session, entry.seq));
      if (!host?.handled.includes(id) && !refused) this.break("unfinished", call, entry.seq);
    }
  }

  #handled(call: Call, connection: Connection, request: SessionReceiptRequest): void {
    const target = request.handled;
    if (target === null) return;
    const host = this.ledger.state.hosts.get(connection.session);
    const entries = this.ledger.entries(connection.session);
    if (!host?.handled.includes(target.message_id)) {
      this.break("handled", call);
      return;
    }
    const standing = entries.filter(
      (entry) => entry.type === "copy" && entry.copy.message_id === target.message_id
    );
    if (
      standing.length > 0 &&
      !standing.some(
        ({ log_id, log_seq }) => log_id === target.log_id && log_seq === target.log_seq
      )
    ) {
      this.break("handled_number", call);
      return;
    }
    if (
      entries.some(
        (entry) =>
          entry.type === "copy" &&
          entry.seq <= connection.owed &&
          maySee(entry.copy, connection.rights) &&
          !this.ledger.gone(entry) &&
          entry.copy.message_id !== target.message_id &&
          host.handled.includes(entry.copy.message_id) &&
          (entry.log_id === target.log_id
            ? entry.log_seq > target.log_seq
            : entry.log_id === this.ledger.state.log.id)
      )
    )
      this.break("handled_lower", call);
  }
}
