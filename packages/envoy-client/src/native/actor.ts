import type { NativeClock } from "./clock";

export interface TimeEvent {
  readonly kind: "time";
  readonly isStarting?: boolean;
}

export interface Step<State, Act> {
  readonly state: State;
  readonly acts: readonly Act[];
  readonly at?: number;
}

export abstract class Actor<State, Event, Act> {
  readonly #clock: NativeClock;
  #known: State;
  #ended = false;
  #state: "resting" | "heard" | "acting" = "resting";
  #at: number | undefined;
  #cancelTimer: (() => void) | undefined;
  #isStarting = false;
  readonly #acts: Act[] = [];
  readonly #open = new Map<number, () => void>();

  constructor(clock: NativeClock, first: State) {
    this.#clock = clock;
    this.#known = first;
  }

  protected abstract step(state: State, event: Event | TimeEvent, now: number): Step<State, Act>;
  protected abstract openCalls(state: State): ReadonlySet<number>;
  protected abstract carryOut(act: Act): void;
  protected abstract moved(): void;

  protected get known(): State {
    return this.#known;
  }

  get isResting(): boolean {
    return this.#state === "resting";
  }

  on(event: Event | TimeEvent): void {
    this.hear(event);
    this.act();
  }

  hear(event: Event | TimeEvent): void {
    if (this.#ended) return;
    if (this.#state === "resting") this.#state = "heard";
    this.#take(event);
  }

  act(): void {
    if (this.#ended || this.#state === "acting") return;
    this.#state = "acting";
    for (;;) {
      (globalThis as { spin?: (n: string, d?: () => unknown) => void }).spin?.("act", () => ({ name: this.constructor.name, at: this.#at, now: this.#clock.now(), acts: this.#acts.length, known: this.#known }));
      const act = this.#acts.shift();
      if (act !== undefined) this.carryOut(act);
      else if (this.#dropsOne()) continue;
      else if (this.#isDue()) this.#take({ kind: "time", isStarting: this.#isStarting });
      else break;
    }
    this.#state = "resting";
    if (!this.#ended) this.#setTimer();
    this.moved();
  }

  end(): readonly (() => void)[] {
    this.#ended = true;
    this.#acts.length = 0;
    this.#cancelTimer?.();
    const drops = [...this.#open.values()];
    this.#open.clear();
    return drops;
  }

  protected request(call: number, send: () => () => void): void {
    if (!this.openCalls(this.#known).has(call)) return;
    const drop = send();
    if (this.openCalls(this.#known).has(call) && !this.#ended) this.#open.set(call, drop);
    else drop();
  }

  protected awaitStart(): void {
    this.#isStarting = true;
  }

  #isDue(): boolean {
    return !this.#ended && this.#at !== undefined && this.#at <= this.#clock.now();
  }

  #take(event: Event | TimeEvent): void {
    const { state, acts, at } = this.step(this.#known, event, this.#clock.now());
    this.#known = state;
    this.#acts.push(...acts);
    this.#at = at;
  }

  #dropsOne(): boolean {
    const open = this.openCalls(this.#known);
    for (const [call, drop] of this.#open) {
      if (open.has(call)) continue;
      this.#open.delete(call);
      drop();
      return true;
    }
    return false;
  }

  #setTimer(): void {
    this.#cancelTimer?.();
    this.#cancelTimer = undefined;
    const at = this.#isStarting ? this.#clock.now() : this.#at;
    if (at === undefined) return;
    this.#cancelTimer = this.#clock.setTimer(at - this.#clock.now(), () => {
      this.#isStarting = false;
      this.on({ kind: "time" });
    });
  }
}
