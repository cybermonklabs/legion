import {
  decodeSessionListAnswer,
  decodeSessionMailAnswer,
  decodeSessionReadOneAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  encodeSessionListRequest,
  encodeSessionMailRequest,
  encodeSessionReadOneRequest,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import {
  heartbeatFence,
  newSession,
  type SessionAct,
  type SessionAnswer,
  type SessionRequest,
} from "../../src/native/session";
import { type Rig, type RigOptions, withOptions } from "./session-bench";
import type { Program } from "./session-mail/bench";
import { SESSION } from "./session-mail/words";
import { SessionRecord } from "./session-record";

export type LibraryCall = Extract<SessionAct, { readonly kind: "call" }>;

/** @internal The library's own step in place of a program's calls: the stand-in answers it, and its host saves and handles at once. */
export class LibraryProgram {
  readonly record: SessionRecord;
  readonly rig: Rig;
  readonly calls: { readonly request: SessionRequest; readonly answer: SessionAnswer }[] = [];
  /** @internal The host leaves what it is given open. */
  isHeld = false;
  #done = 0;

  constructor(
    readonly program: Program,
    options: RigOptions,
    readonly topics: readonly string[] = []
  ) {
    const now = program.clock.now();
    this.record = new SessionRecord(options);
    this.rig = withOptions(options);
    this.rig.now = now;
    this.rig.state = newSession({
      session: SESSION,
      options: { listConfirmedAt: now, ...options },
    });
    this.rig.event({ kind: "capabilities", capabilities: ["steer"] });
    this.connects();
  }

  connects(): this {
    const { context, rights } = this.program;
    this.rig.event({ kind: "up", under: { context_id: context, rights } }).run();
    return this;
  }

  lists() {
    return this.calls.flatMap(({ request: { verb, request }, answer }) =>
      verb === "list" && !("end" in request) ? [{ request, answer }] : []
    );
  }

  async settles(): Promise<this> {
    for (let act = this.rig.acts[this.#done]; act !== undefined; act = this.rig.acts[this.#done]) {
      this.#done += 1;
      if (act.kind === "call") {
        const answer = await this.asks(act);
        if (answer === undefined) continue;
        this.calls.push({ request: act.request, answer });
        this.rig.event({ kind: "answer", call: act.call, answer }).run();
      } else if (act.kind === "save" && act.id === this.rig.state.saving?.id)
        this.record.save(this.rig);
      else if (act.kind === "whole")
        this.record.whole(
          this.rig,
          this.topics.map((topic) => ({ id: `whole ${topic}`, topic, kind: "follow" }))
        );
      else if (act.kind === "give" && !this.isHeld)
        this.rig.event({ kind: "word", call: act.call, word: "handled" }).run();
    }
    return this;
  }

  async beats(): Promise<this> {
    const fence = heartbeatFence(this.rig.state, this.rig.now);
    this.rig.event({ kind: "beat" }).run();
    const { mail } = await this.program.beat();
    this.rig.event({ kind: "heartbeat", fence, mail }).run();
    return this.settles();
  }

  /** @internal The time goes on to each moment at which the step has something to do. */
  async passes(ms: number): Promise<this> {
    const { clock } = this.program;
    const end = clock.now() + ms;
    for (let now = clock.now(); now < end; now = clock.now()) {
      await clock.runUntil(Math.min(end, Math.max(now + 1, this.rig.at ?? end)));
      this.rig.advance(clock.now());
      await this.settles();
    }
    return this;
  }

  /** @internal A test that keeps a call back in the network gives no answer. */
  protected async asks(act: LibraryCall): Promise<SessionAnswer | undefined> {
    const { program } = this;
    const { verb, request } = act.request;
    const request_id = program.id();
    switch (verb) {
      case "list": {
        const isStart = !("end" in request) && request.start;
        const body = { ...request, request_id, ...(isStart ? { presence: program.presence } : {}) };
        return decodeSessionListAnswer(await program.ask(verb, encodeSessionListRequest(body)));
      }
      case "mail": {
        const body = encodeSessionMailRequest({ ...request, request_id });
        return decodeSessionMailAnswer(await program.ask(verb, body));
      }
      case "receipt": {
        const body = encodeSessionReceiptRequest({ ...request, request_id });
        return decodeSessionReceiptAnswer(await program.ask(verb, body));
      }
      case "refuse": {
        const body = encodeSessionRefuseRequest({ ...request, request_id });
        return decodeSessionRefuseAnswer(await program.ask(verb, body));
      }
      case "read": {
        const body = encodeSessionReadOneRequest({ ...request, request_id });
        return decodeSessionReadOneAnswer(await program.ask(verb, body));
      }
    }
  }
}
