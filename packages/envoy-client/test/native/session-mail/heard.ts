import {
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type SessionCallRefusal,
  type SessionListResult,
  type SessionMailPage,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { type Callers, openReads } from "./callers";
import type { Ledger } from "./ledger";
import type { Call, Connection, Delivery, ProgramState } from "./types";
import { readable, requestIdOf } from "./wire";

const HOST_CALLS = 16;

export class Heard {
  constructor(
    readonly ledger: Ledger,
    readonly callers: Callers
  ) {}

  hear(frame: Delivery, call?: Call): void {
    const connection = this.ledger.state.connections[frame.connection];
    if (connection === undefined) throw new Error("unknown reader");
    const program = this.callers.program(connection);
    if (frame.kind === "live") {
      this.#live(frame, connection, program);
      return;
    }
    if (call === undefined) return;
    const answered = requestIdOf(frame.body);
    if (answered !== undefined && answered !== requestIdOf(call.request.body)) return;
    const open = connection.outstanding[call.verb];
    const index = this.ledger.state.asked.indexOf(call);
    if (open?.[index] === undefined) return;
    delete open[index];
    this.#answer(frame, call, connection, program);
    connection.openAtSignIn = connection.openAtSignIn.filter((open) => open !== index);
    connection.overtaken = connection.overtaken.filter((open) => open !== index);
  }

  #answer(frame: Delivery, call: Call, connection: Connection, program: ProgramState): void {
    switch (call.verb) {
      case "list": {
        const answer = readable(decodeSessionListAnswer, frame.body);
        if (answer === undefined || this.#failed(answer, call, connection, program)) return;
        if ("result" in answer) this.#list(answer.result, connection, program);
        return;
      }
      case "mail": {
        const answer = readable(decodeSessionMailAnswer, frame.body);
        if (answer === undefined || this.#failed(answer, call, connection, program)) return;
        if ("result" in answer) this.#page(call, connection, answer.result, program);
        return;
      }
      case "refuse": {
        const answer = readable(decodeSessionRefuseAnswer, frame.body);
        if (answer === undefined || this.#failed(answer, call, connection, program)) return;
        this.#settled(call, program);
        return;
      }
      case "heartbeat": {
        const answer = readable(decodeHeartbeatAnswer, frame.body);
        if (answer === undefined || this.#failed(answer, call, connection, program)) return;
        if ("result" in answer && answer.result.mail?.state === "known")
          this.#mailbox(connection, answer.result.mail.mailbox_id, program);
        return;
      }
      case "receipt": {
        const answer = readable(decodeSessionReceiptAnswer, frame.body);
        if (answer !== undefined) this.#failed(answer, call, connection, program);
      }
    }
  }

  #failed(
    answer: { readonly refusal: SessionCallRefusal } | { readonly result: unknown },
    call: Call,
    connection: Connection,
    program: ProgramState
  ): boolean {
    if ("refusal" in answer) {
      this.#refusal(answer.refusal, call, connection, program);
      return true;
    }
    program.bad = program.bad.filter((verb) => verb !== call.verb);
    return false;
  }

  #live(frame: Delivery, connection: Connection, program: ProgramState): void {
    const live = readable(
      () => decodeSessionLiveCopy(connection.session, frame.headers, frame.body),
      frame.body
    );
    if (live === undefined) return;
    const subject = frame.headers.filter(([name]) => name === "Nats-Subject");
    if (
      !frame.headers.some(([name]) => name === "Nats-Stream") ||
      subject.length !== 1 ||
      subject[0]?.[1] !== sessionMailboxSubject(connection.session, connection.context)
    )
      return;
    if (live.mailbox_id !== connection.mailbox) {
      if (live.mailbox_id === this.ledger.state.mailboxes.id)
        this.#mailbox(connection, live.mailbox_id, program);
      return;
    }
    const { hosts, settings } = this.ledger.state;
    const open = hosts.get(connection.session)?.open.length ?? 0;
    if (!connection.firstPage || connection.pageRest || open >= (settings.hostCalls ?? HOST_CALLS))
      return;
    const { copy } = live;
    const first = program.firstList;
    if (
      copy.kind === "gap" ||
      first === undefined ||
      copy.log_id !== first.log_id ||
      copy.list_seq === undefined ||
      copy.list_seq < first.list_seq ||
      copy.before !== connection.reading
    )
      return;
    connection.reading = copy.seq;
    connection.owed = copy.seq;
  }

  #refusal(
    refusal: SessionCallRefusal,
    call: Call,
    connection: Connection,
    program: ProgramState
  ): void {
    if (refusal.code === "unavailable")
      program.waits[call.verb] =
        this.ledger.clock.now() +
        Math.max(1_000, Math.min(86_400_000, refusal.retry_after_ms ?? 1_000));
    else if (
      refusal.code === "other_mailbox" &&
      "mailbox_id" in refusal &&
      typeof refusal.mailbox_id === "string"
    )
      this.#mailbox(connection, refusal.mailbox_id, program);
    else if (
      refusal.code !== "no_list" &&
      refusal.code !== "list_too_large" &&
      !program.bad.includes(call.verb)
    )
      program.bad.push(call.verb);
  }

  #list(result: SessionListResult, connection: Connection, program: ProgramState): void {
    if (result.status === "no_list") program.whole = true;
    if (result.status !== "stored") return;
    const previous = program.firstList;
    if (
      program.context !== connection.context ||
      previous?.log_id !== result.list.log_id ||
      previous.list_seq > result.list.list_seq
    )
      program.firstList = { log_id: result.list.log_id, list_seq: result.list.list_seq };
    program.started = true;
    program.whole = false;
    program.context = connection.context;
  }

  #page(call: Call, connection: Connection, page: SessionMailPage, program: ProgramState): void {
    if (this.#isOld(connection, page.mailbox_id)) return;
    this.#mailbox(connection, page.mailbox_id, program);
    const asked = this.ledger.state.asked.indexOf(call);
    const through = page.through.get(connection.session);
    if (through !== undefined) {
      connection.firstPage = true;
      const isSince = !connection.openAtSignIn.includes(asked);
      if (through.seq > connection.reading) connection.reading = through.seq;
      if (isSince && through.seq > connection.owed) connection.owed = through.seq;
    }
    if (!connection.overtaken.includes(asked)) {
      connection.overtaken = openReads(connection).filter((open) => open < asked);
      connection.pageRest = page.more || page.retry_after_ms !== undefined;
    }
    if (page.retry_after_ms !== undefined)
      program.pageWait = {
        mailbox: page.mailbox_id,
        until: this.ledger.clock.now() + Math.max(1_000, Math.min(86_400_000, page.retry_after_ms)),
      };
  }

  #settled(call: Call, program: ProgramState): void {
    const settled = call.refusal;
    if (settled === undefined) return;
    program.refusing = program.refusing.filter(
      (other) => other.mailbox_id !== settled.mailbox_id || other.seq !== settled.seq
    );
    if (settled.message_id !== undefined && !program.refused.includes(settled.message_id))
      program.refused.push(settled.message_id);
  }

  #isOld({ mailbox, left }: Connection, named: string): boolean {
    if (named === mailbox) return false;
    return mailbox === this.ledger.state.mailboxes.id || (left?.includes(named) ?? false);
  }

  #mailbox(connection: Connection, mailbox: string, program: ProgramState): void {
    if (connection.mailbox === mailbox || this.#isOld(connection, mailbox)) return;
    if (connection.mailbox !== undefined)
      connection.left = [...(connection.left ?? []), connection.mailbox];
    connection.mailbox = mailbox;
    connection.firstPage = false;
    connection.pageRest = false;
    connection.reading = 0n;
    connection.owed = 0n;
    program.refusing = program.refusing.filter((refusal) => refusal.mailbox_id === mailbox);
  }
}
