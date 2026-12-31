import { Actor, type Step } from "./actor";
import type { NativeClock } from "./clock";
import type { HostWord, RoleHost } from "./host";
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

export class RoleActor extends Actor<Role, RoleEvent, RoleAct> {
  readonly #options: RoleActorOptions;

  constructor(options: RoleActorOptions) {
    super(options.clock, newRole(options));
    this.#options = options;
  }

  get role(): Role {
    return this.known;
  }

  protected step(before: Role, event: RoleEvent, now: number): Step<Role, RoleAct> {
    const { role, ...rest } = step(before, event, now);
    return { ...rest, state: role };
  }

  protected openCalls(role: Role): ReadonlySet<number> {
    return openCalls(role);
  }

  protected moved(): void {
    this.#options.moved();
  }

  protected carryOut(act: RoleAct): void {
    const { host, name } = this.#options;
    switch (act.kind) {
      case "call": {
        const { call, request } = act;
        this.#attempt(request.verb, () =>
          this.request(call, () =>
            this.#options.send(request, (answer) => this.on({ kind: "answer", call, answer }))
          )
        );
        break;
      }
      case "give": {
        const { call, item } = act;
        const answer = (word: HostWord) => this.on({ kind: "word", call, word });
        const failed = (error: unknown) => this.on({ kind: "failure", call, error });
        try {
          const given =
            item.kind === "unreadable" ? { kind: item.kind, copy: item.mail.copy } : item;
          const going = host.give({ role: name, ...given, answer });
          if (going === undefined) break;
          going.catch(failed);
          this.awaitStart();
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
