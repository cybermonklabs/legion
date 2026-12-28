import type { NativeClock } from "./clock";
import type { RoleHost } from "./host";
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
  readonly moved: (role: Role) => void;
  readonly line: (line: RoleLine, role: Role) => void;
  readonly failed: (what: string, error: unknown) => void;
}

export class RoleActor {
  readonly #options: RoleActorOptions;
  #role: Role;
  #ended = false;
  #busy = false;
  #at: number | undefined;
  #cancelTimer: (() => void) | undefined;
  readonly #acts: RoleAct[] = [];
  readonly #open = new Map<number, () => void>();

  constructor(options: RoleActorOptions) {
    this.#options = options;
    this.#role = newRole(options);
  }

  get role(): Role {
    return this.#role;
  }

  on(event: RoleEvent): void {
    if (this.#ended) return;
    this.#take(event);
    if (this.#busy) return;
    this.#busy = true;
    for (;;) {
      const act = this.#acts.shift();
      if (act !== undefined) this.#carryOut(act);
      else if (this.#isDue()) this.#take({ kind: "time" });
      else break;
    }
    this.#busy = false;
    if (!this.#ended) this.#setTimer();
  }

  end(): void {
    this.#ended = true;
    this.#acts.length = 0;
    this.#cancelTimer?.();
    for (const drop of this.#open.values()) drop();
    this.#open.clear();
  }

  #isDue(): boolean {
    return !this.#ended && this.#at !== undefined && this.#at <= this.#options.clock.now();
  }

  #take(event: RoleEvent): void {
    const { role, acts, at } = step(this.#role, event, this.#options.clock.now());
    this.#role = role;
    this.#acts.push(...acts);
    this.#at = at;
    const open = openCalls(role);
    for (const [call, drop] of this.#open) {
      if (open.has(call)) continue;
      this.#open.delete(call);
      drop();
    }
    this.#options.moved(role);
  }

  #setTimer(): void {
    this.#cancelTimer?.();
    this.#cancelTimer = undefined;
    if (this.#at === undefined) return;
    const { clock } = this.#options;
    this.#cancelTimer = clock.setTimer(this.#at - clock.now(), () => this.on({ kind: "time" }));
  }

  #carryOut(act: RoleAct): void {
    const { host, name } = this.#options;
    switch (act.kind) {
      case "call":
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
        const { call, item, putOffs } = act;
        const answer = (word: Parameters<Parameters<RoleHost["give"]>[0]["answer"]>[0]) => {
          this.on({ kind: "word", call, word });
          return this.#role.mail.putOffs;
        };
        const given = this.#attempt("give", () => host.give({ role: name, item, putOffs, answer }));
        if (!given) this.on({ kind: "word", call, word: "not-now" });
        break;
      }
      case "tell":
        this.#attempt("tell", () => host.tell(name, act.notice));
        break;
      case "holder":
        this.#options.holder(act.ask, act.answer);
        break;
      case "line":
        this.#options.line(act, this.#role);
        break;
    }
  }

  #attempt(what: string, run: () => void): boolean {
    try {
      run();
      return true;
    } catch (error) {
      this.#options.failed(what, error);
      return false;
    }
  }
}
