import type { NativeClock } from "./clock";
import type { RoleHost, RoleWord } from "./host";
import {
  newRole,
  openCalls,
  type Role,
  type RoleAct,
  type RoleAnswer,
  type RoleEvent,
  type RoleInputs,
  type RoleRequest,
  step,
} from "./role";

export type RoleLine = Extract<RoleAct, { kind: "line" }>;

export interface RoleActorOptions extends RoleInputs {
  readonly clock: NativeClock;
  readonly host: RoleHost;
  readonly send: (request: RoleRequest, answer: (answer: RoleAnswer) => void) => () => void;
  readonly holder: (ask: number, answer: Extract<RoleAct, { kind: "holder" }>["answer"]) => void;
  readonly moved: () => void;
  readonly line: (line: RoleLine) => void;
  readonly failed: (what: string, error: unknown) => void;
}

export class RoleActor {
  readonly #options: RoleActorOptions;
  #role: Role;
  #ended = false;
  #state: "resting" | "heard" | "acting" = "resting";
  #at: number | undefined;
  #cancelTimer: (() => void) | undefined;
  #isStarting = false;
  readonly #acts: RoleAct[] = [];
  readonly #open = new Map<number, () => void>();

  constructor(options: RoleActorOptions) {
    this.#options = options;
    this.#role = newRole(options);
  }

  get role(): Role {
    return this.#role;
  }

  get isResting(): boolean {
    return this.#state === "resting";
  }

  on(event: RoleEvent): void {
    this.hear(event);
    this.act();
  }

  hear(event: RoleEvent): void {
    if (this.#ended) return;
    if (this.#state === "resting") this.#state = "heard";
    this.#take(event);
  }

  act(): void {
    if (this.#ended || this.#state === "acting") return;
    this.#state = "acting";
    for (;;) {
      const act = this.#acts.shift();
      if (act !== undefined) this.#carryOut(act);
      else if (this.#dropsOne()) continue;
      else if (this.#isDue()) this.#take({ kind: "time", isStarting: this.#isStarting });
      else break;
    }
    this.#state = "resting";
    if (!this.#ended) this.#setTimer();
    this.#options.moved();
  }

  end(): readonly (() => void)[] {
    this.#ended = true;
    this.#acts.length = 0;
    this.#cancelTimer?.();
    const drops = [...this.#open.values()];
    this.#open.clear();
    return drops;
  }

  #isDue(): boolean {
    return !this.#ended && this.#at !== undefined && this.#at <= this.#options.clock.now();
  }

  #take(event: RoleEvent): void {
    const { role, acts, at } = step(this.#role, event, this.#options.clock.now());
    this.#role = role;
    this.#acts.push(...acts);
    this.#at = at;
  }

  #dropsOne(): boolean {
    const open = openCalls(this.#role);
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
    const { clock } = this.#options;
    const at = this.#isStarting ? clock.now() : this.#at;
    if (at === undefined) return;
    this.#cancelTimer = clock.setTimer(at - clock.now(), () => {
      this.#isStarting = false;
      this.on({ kind: "time" });
    });
  }

  #carryOut(act: RoleAct): void {
    const { host, name } = this.#options;
    switch (act.kind) {
      case "call":
        if (!openCalls(this.#role).has(act.call)) break;
        this.#attempt(act.request.verb, () => {
          const { call } = act;
          const drop = this.#options.send(act.request, (answer) =>
            this.on({ kind: "answer", call, answer })
          );
          if (openCalls(this.#role).has(call) && !this.#ended) this.#open.set(call, drop);
          else drop();
        });
        break;
      case "give": {
        const { call, item } = act;
        const answer = (word: RoleWord) => this.on({ kind: "word", call, word });
        const failed = (error: unknown) => this.on({ kind: "failure", call, error });
        try {
          const going = host.give({ role: name, ...item, answer });
          if (going === undefined) break;
          going.catch(failed);
          this.#isStarting = true;
        } catch (error) {
          failed(error);
        }
        break;
      }
      case "failed":
        this.#options.failed("give", act.error);
        break;
      case "tell":
        this.#attempt("tell", () => host.tell(name, act.notice));
        break;
      case "holder":
        this.#options.holder(act.ask, act.answer);
        break;
      case "line":
        this.#options.line(act);
        break;
    }
  }

  #attempt(what: string, run: () => void): void {
    try {
      run();
    } catch (error) {
      this.#options.failed(what, error);
    }
  }
}
