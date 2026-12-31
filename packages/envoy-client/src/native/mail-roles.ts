import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { NativeClock } from "./clock";
import type { RoleName } from "./host";
import type { NativeMailOptions, RoleHolder } from "./mail-options";
import type { MailWaiters } from "./mail-waiters";
import { readRoleCopy, showsDelivery } from "./read-copy";
import { END_MS, type EndTimes, hasEnded, type RoleEvent } from "./role";
import { RoleActor, type RoleLine } from "./role-actor";

/** Owns the role actors while the session object owns their common connection and bound. */
export class MailRoles {
  readonly #actors = new Map<string, RoleActor>();
  readonly #questions = new Map<number, (holder: RoleHolder) => void>();
  #asked = 0;
  #over = false;
  up = false;
  hasRights = true;

  constructor(
    readonly options: NativeMailOptions,
    readonly clock: NativeClock,
    readonly random: () => number,
    readonly waiters: MailWaiters,
    readonly endAt: () => EndTimes | undefined,
    readonly log: NativeMailOptions["log"]
  ) {}

  want(name: RoleName, previous?: string): void {
    this.#actor(name).on({ kind: "want", ...(previous === undefined ? {} : { previous }) });
  }

  take(name: RoleName, seen?: bigint): void {
    this.#actor(name).on({ kind: "take", ...(seen === undefined ? {} : { seen }) });
  }

  release(name: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    if (this.#over) return Promise.resolve("going-on");
    const actor = this.#actor(name);
    actor.on({ kind: "let-go", mode });
    const { letsGo } = actor.role;
    const by = this.clock.now() + END_MS + 1000;
    return this.waiters
      .until(
        () => actor.role.hasLetGo >= letsGo,
        () => (this.#over ? this.clock.now() : by)
      )
      .then((taken) => (taken ? "taken" : "going-on"));
  }

  holder(name: RoleName): Promise<RoleHolder> {
    if (this.#over) return Promise.resolve("not-known");
    const ask = ++this.#asked;
    const { promise, resolve } = Promise.withResolvers<RoleHolder>();
    this.#questions.set(ask, resolve);
    this.#actor(name).on({ kind: "who", ask });
    return promise;
  }

  push(role: string, epoch: bigint): void {
    for (const actor of this.#actors.values())
      if (actor.role.inputs.name.role === role) actor.on({ kind: "push", epoch });
  }

  hear(event: RoleEvent): readonly RoleActor[] {
    const actors = [...this.#actors.values()];
    for (const actor of actors) actor.hear(event);
    return actors;
  }

  tell(event: RoleEvent): void {
    for (const actor of this.hear(event)) actor.act();
  }

  done(cutOff: boolean): boolean {
    return [...this.#actors.values()].every(
      (actor) => actor.isResting && hasEnded(actor.role, this.clock.now(), cutOff)
    );
  }

  end(): void {
    this.#over = true;
    const drops = [...this.#actors.values()].flatMap((actor) => actor.end());
    for (const answer of this.#questions.values()) answer("not-known");
    this.#questions.clear();
    for (const drop of drops) drop();
    this.waiters.look();
  }

  #actor(name: RoleName): RoleActor {
    const key = JSON.stringify([name.project, name.role]);
    const known = this.#actors.get(key);
    if (known !== undefined) return known;
    const { session, process, wire, host } = this.options;
    const actor = new RoleActor({
      name: { role: name.role, project: name.project },
      me: { session, process },
      read: (mail) => readRoleCopy(name, mail),
      shows: (envelope) => showsDelivery(envelope, this.options.capabilities()),
      random: this.random,
      end: this.endAt,
      clock: this.clock,
      host,
      send: wire.send,
      holder: (ask, answer) => {
        this.#questions.get(ask)?.(answer);
        this.#questions.delete(ask);
      },
      moved: () => this.waiters.look(),
      line: (line) => this.#line(line, name),
      failed: (what, error) =>
        this.log("error", `${titleOf(name)}: ${what} failed: ${String(error)}`),
    });
    this.#actors.set(key, actor);
    if (this.#over) actor.end();
    else if (this.endAt() !== undefined) actor.on({ kind: "end" });
    else if (this.up) actor.on({ kind: "up" });
    else if (!this.hasRights) actor.on({ kind: "no-rights" });
    return actor;
  }

  #line({ what, since, moves, epoch }: RoleLine, name: RoleName): void {
    const title = `${titleOf(name)}${epoch === undefined ? "" : ` (epoch ${epoch})`}`;
    const waited = WAITS_FOR[what];
    const from = new Date(since).toISOString();
    if (moves) this.log("info", `${title} moves again. It waited for ${waited} since ${from}`);
    else this.log(LEVEL_OF[what], `${title} waits for ${waited} since ${from}`);
  }
}
const WAITS_FOR = {
  host: "its host",
  "refused-gap": "its host to save a gap, which it answered with never",
  answer: "an answer of the service",
  page: "a page of its mail",
  "no-page": "a page of its mail",
  claim: "a claim that is held",
  pause: "the end of a pause that the service named",
} as const;
const LEVEL_OF = {
  host: "info",
  "refused-gap": "error",
  answer: "error",
  page: "error",
  "no-page": "warn",
  claim: "warn",
  pause: "warn",
} as const;
function titleOf({ role, project }: RoleName): string {
  return `role ${role} of ${project}`;
}
