import type * as SessionModule from "./old/src/native/session";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import type { SessionMailOptions } from "./old/src/native/follows";
import type { HostWord } from "./old/src/native/host";

export type Step = typeof SessionModule;
export type Act = SessionModule.SessionAct;
export type Verb = "list" | "mail" | "receipt" | "refuse" | "end";
export type Ev =
  | { readonly k: "answer"; readonly verb: Verb; readonly back: number; readonly answer: unknown }
  | { readonly k: "malformed"; readonly verb: Verb; readonly back: number }
  | { readonly k: "word"; readonly back: number; readonly word: HostWord }
  | { readonly k: "failure"; readonly back: number }
  | { readonly k: "fence" }
  | {
      readonly k: "beat";
      readonly back: number;
      readonly mail?: HeartbeatMail;
      readonly regular?: boolean;
    }
  | { readonly k: "save"; readonly ok: boolean; readonly back: number }
  | { readonly k: "raw"; readonly event: SessionModule.SessionEvent }
  | { readonly k: "none" };
export interface Input {
  readonly dt: number;
  /** The time passes without the timers of between. */
  readonly jump?: boolean;
  /** No `time` follows the event at once. */
  readonly hold?: boolean;
  readonly ev: Ev;
}
export interface Setup {
  readonly seed: number;
  readonly limit: number;
  readonly options: SessionMailOptions;
}

export const SESSION = "01a267a6-17fb-7979-a5bc-036fb89fb69a";

export const json = (value: unknown): string =>
  JSON.stringify(value, (_key, one: unknown) =>
    typeof one === "bigint"
      ? `${one}n`
      : one instanceof Map
        ? { map: [...one] }
        : one instanceof Set
          ? { set: [...one] }
          : typeof one === "number" && !Number.isFinite(one)
            ? `${one}`
            : one
  );

export const verbOf = (act: Act): Verb | undefined =>
  act.kind !== "call"
    ? undefined
    : act.request.verb === "list" && "end" in act.request.request
      ? "end"
      : act.request.verb;

export type Fact = readonly [now: number, act: Act];

export class Play {
  state: SessionModule.Session;
  now = 0;
  at: number | undefined;
  readonly facts: Fact[] = [];
  readonly calls = new Map<Verb, number[]>();
  readonly given: number[] = [];
  readonly saves: number[] = [];
  readonly fences: SessionModule.HeartbeatFence[] = [];
  isHeld = false;
  spins = false;
  readonly #random: () => number;

  constructor(
    readonly module: Step,
    readonly setup: Setup
  ) {
    this.#random = () => {
      const mix = Math.imul((setup.seed ^ Math.imul(this.now + 7, 2_654_435_761)) >>> 0, 48_271);
      return [0, 0.5, 0.999, 0.25][(mix >>> 9) & 3] ?? 0;
    };
    this.state = module.newSession({
      session: SESSION,
      options: setup.options,
      limits: { hostCalls: setup.limit },
    });
    this.#event({ kind: "capabilities", capabilities: ["steer"] });
  }

  #event(event: SessionModule.SessionEvent): void {
    const result = this.module.step(this.state, event, this.now, this.#random);
    this.state = result.state;
    this.at = result.at;
    for (const act of result.acts) {
      this.facts.push([this.now, act]);
      const verb = verbOf(act);
      if (act.kind === "call" && verb !== undefined)
        this.calls.set(verb, [...(this.calls.get(verb) ?? []), act.call]);
      if (act.kind === "give") this.given.push(act.call);
      if (act.kind === "save") this.saves.push(act.id);
    }
  }

  resolve(ev: Ev): SessionModule.SessionEvent | "fence" | "none" {
    const of = (list: readonly number[] | undefined, back: number): number =>
      list?.at(-1 - back) ?? -1;
    switch (ev.k) {
      case "answer":
        return {
          kind: "answer",
          call: of(this.calls.get(ev.verb), ev.back),
          answer: ev.answer,
        } as SessionModule.SessionEvent;
      case "malformed":
        return { kind: "malformed", call: of(this.calls.get(ev.verb), ev.back) };
      case "word":
        return { kind: "word", call: of(this.given, ev.back), word: ev.word };
      case "failure":
        return { kind: "failure", call: of(this.given, ev.back), error: "e" };
      case "save":
        return { kind: ev.ok ? "saved" : "save-failed", id: of(this.saves, ev.back) };
      case "beat": {
        const fence = this.fences.at(-1 - ev.back);
        if (fence === undefined) return "none";
        return {
          kind: "heartbeat",
          fence,
          ...(ev.mail === undefined ? {} : { mail: ev.mail }),
          ...(ev.regular === undefined ? {} : { regular: ev.regular }),
        };
      }
      case "raw":
        return ev.event;
      case "fence":
        return "fence";
      case "none":
        return "none";
    }
  }

  /** The timers of the time that passes, and then the event. */
  put(input: Input, event = this.resolve(input.ev)): Fact[] {
    const from = this.facts.length;
    const to = this.now + input.dt;
    if (!input.jump && !(this.isHeld && input.dt === 0)) this.#timers(to);
    this.now = to;
    if (event === "fence") this.fences.push(this.module.heartbeatFence(this.state));
    else if (event !== "none") this.#event(event);
    this.isHeld = input.hold === true;
    if (!this.isHeld) this.#timers(this.now);
    return this.facts.slice(from);
  }

  #timers(to: number): void {
    let n = 0;
    while (this.at !== undefined && this.at <= to) {
      if (this.at > this.now) {
        this.now = this.at;
        n = 0;
      }
      n += 1;
      if (n > 200) {
        this.spins = true;
        this.at = undefined;
        return;
      }
      this.#event({ kind: "time" });
    }
  }

  views(): string {
    const { module, state } = this;
    const beat = module.heartbeatMail(state);
    const { number, reach, answered, movedAt, oldestOpen, handledAbove, live, page, dropped, reads } =
      module.status(state);
    return [
      `beat ${beat.mailbox_id} ${[...(beat.at_host ?? [])].join()}`,
      `open ${[...module.openCalls(state)].join()}`,
      `status ${number.seq} ${reach} ${answered?.seq} ${movedAt} ${oldestOpen} ${handledAbove}`,
      `counts ${live} ${page} ${dropped} ${JSON.stringify(reads)}`,
      `ended ${module.hasEnded(state, this.now)}`,
    ].join(" | ");
  }
}

export interface Difference {
  readonly index: number;
  readonly what: string;
  readonly base: string;
  readonly mutant: string;
}

export interface Record {
  readonly setup: Setup;
  readonly inputs: readonly Input[];
  readonly events: readonly SessionModule.SessionEvent[];
  readonly facts: readonly string[];
  readonly views: readonly string[];
}

export function record(base: Step, setup: Setup, inputs: readonly Input[]): Record | undefined {
  const one = new Play(base, setup);
  const events: unknown[] = [];
  const facts: string[] = [];
  const views: string[] = [];
  for (const input of inputs) {
    const event = one.resolve(input.ev);
    events.push(event);
    facts.push(json(one.put(input, event)));
    views.push(one.views());
    if (one.spins) return undefined;
  }
  return { setup, inputs, events: events as SessionModule.SessionEvent[], facts, views };
}

/** Where the mutant first differs from the record in what a host or the service sees. */
export function against(
  { setup, inputs, events, facts, views }: Record,
  mutant: Step
): { readonly acts?: Difference; readonly view?: Difference } {
  const other = new Play(mutant, setup);
  let view: Difference | undefined;
  for (const [index, input] of inputs.entries()) {
    const event = input.ev.k === "beat" ? other.resolve(input.ev) : events[index];
    const expected = facts[index] ?? "";
    let got: string;
    try {
      got = json(other.put(input, event));
      if (view === undefined) {
        const seen = other.views();
        if (seen !== views[index])
          view = { index, what: "view", base: views[index] ?? "", mutant: seen };
      }
    } catch (error) {
      return { acts: { index, what: "throws", base: "", mutant: String(error) }, view };
    }
    if (other.spins) return { acts: { index, what: "spins", base: expected, mutant: got }, view };
    if (got !== expected) return { acts: { index, what: "acts", base: expected, mutant: got }, view };
  }
  return { view };
}

export function compare(
  base: Step,
  mutant: Step,
  setup: Setup,
  inputs: readonly Input[]
): { readonly acts?: Difference; readonly view?: Difference } {
  const recorded = record(base, setup, inputs);
  return recorded === undefined ? {} : against(recorded, mutant);
}
