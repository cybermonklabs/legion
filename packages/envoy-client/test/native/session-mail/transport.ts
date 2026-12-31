import { sessionServiceReplyPrefix, sessionServiceSubject } from "@legion/contracts/envoy-native";
import { Calls } from "./calls";
import type { Ledger } from "./ledger";
import type { Call, Delivery, Fault, Frame, Pending, Verb } from "./types";
import { requestIdOf } from "./wire";

const bytes = new TextEncoder();
const VERBS: readonly Verb[] = ["list", "mail", "receipt", "refuse", "heartbeat"];

export class Transport {
  readonly listeners = new Map<string, (frame: Delivery) => void>();
  readonly #calls: Calls;

  constructor(readonly ledger: Ledger) {
    this.#calls = new Calls(ledger);
    for (const pending of ledger.state.pending) this.#arm(pending);
  }

  send(connection: string, request: Frame): void {
    const { state, clock } = this.ledger;
    const caller = state.connections[connection];
    if (caller === undefined) throw new Error("unknown connection");
    if (!caller.up) return;
    const verb = VERBS.find(
      (verb) => request.subject === sessionServiceSubject(verb, caller.session, caller.context)
    );
    if (verb === undefined) return;
    const call: Call = {
      at: clock.now(),
      connection,
      verb,
      request: structuredClone(request),
      arrivals: [],
      answers: [],
    };
    const index = state.asked.push(call) - 1;
    const fault = state.faults[verb]?.shift() ?? {};
    if (fault.request === "lost") return;
    const delay =
      typeof fault.request === "object" && "lateBy" in fault.request ? fault.request.lateBy : 0;
    this.queue({
      kind: "request",
      call: index,
      fault,
      at: clock.now() + delay,
      order: state.order++,
    });
    if (typeof fault.request === "object" && "twiceBy" in fault.request)
      this.queue({
        kind: "request",
        call: index,
        fault,
        at: clock.now() + fault.request.twiceBy,
        order: state.order++,
      });
  }

  queue(item: Pending): void {
    this.ledger.state.pending.push(item);
    this.#arm(item);
  }

  #arm(item: Pending): void {
    const { state, clock } = this.ledger;
    clock.setTimer(Math.max(0, item.at - clock.now()), () => {
      const index = state.pending.findIndex(({ order }) => order === item.order);
      if (index === -1) return;
      state.pending.splice(index, 1);
      if (item.kind === "request") this.#arrive(item.call, item.fault);
      else {
        if (!state.connections[item.frame.connection]?.up) return;
        const call = item.call === undefined ? undefined : state.asked[item.call];
        call?.answers.push(item.frame);
        const listener = this.listeners.get(item.frame.connection);
        if (listener === undefined) state.output.push(item.frame);
        else listener(item.frame);
      }
    });
  }

  #arrive(index: number, fault: Fault): void {
    const { state, clock } = this.ledger;
    const call = state.asked[index];
    if (call === undefined) throw new Error("unknown call");
    if (state.settings.isAway) return;
    call.arrivals.push(clock.now());
    const request_id = requestIdOf(call.request.body);
    if (request_id === undefined) return;
    const answerFault = typeof fault.answer === "object" ? fault.answer : undefined;
    let body: string;
    if (answerFault !== undefined && "tryAgain" in answerFault)
      body = this.#calls.refusal(call.verb, request_id, {
        code: "unavailable",
        retry_after_ms: answerFault.tryAgain,
      });
    else if (fault.answer === "bad_request")
      body = this.#calls.refusal(call.verb, request_id, { code: "bad_request" });
    else if (answerFault !== undefined && "unknownCode" in answerFault)
      body = JSON.stringify({ request_id, refusal: { code: answerFault.unknownCode } });
    else {
      body = this.#calls.serve(
        call,
        request_id,
        answerFault !== undefined && "mailUnknown" in answerFault
          ? answerFault.mailUnknown
          : undefined
      );
      if (answerFault !== undefined && "raw" in answerFault)
        body = answerFault.raw.replaceAll("$request_id", request_id);
    }
    if (fault.answer === "lost") return;
    const caller = state.connections[call.connection];
    if (caller === undefined) throw new Error("unknown connection");
    const at =
      clock.now() + (answerFault !== undefined && "lateBy" in answerFault ? answerFault.lateBy : 0);
    const frame: Delivery = {
      kind: "answer",
      connection: call.connection,
      at,
      subject: `${sessionServiceReplyPrefix(caller.session, caller.context)}.${request_id}`,
      headers: [],
      body: bytes.encode(body),
    };
    this.queue({ kind: "delivery", at, frame, call: index, order: state.order++ });
  }
}
