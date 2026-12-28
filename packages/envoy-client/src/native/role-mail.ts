import type { RoleLeaseRead, RoleMailCopy, RoleReleaseMode } from "@legion/contracts/envoy-native";
import { type NativeClock, systemClock } from "./clock";
import type { CopyReading } from "./hand-over";
import {
  type HeartbeatAnswer,
  type HeartbeatEvent,
  heartbeatStep,
  newHeartbeat,
} from "./heartbeat";
import type { RoleHost, RoleName } from "./host";
import { type Definite, isGone } from "./lease";
import { isSettled, type Role } from "./role";
import { RoleActor, type RoleActorOptions, type RoleLine } from "./role-actor";

/** The end of a program: how long the open calls of the host have, then their receipts, then the end
 *  of the session's presence. */
const HOST_END_MS = 4_000;
const RECEIPTS_END_MS = 4_400;
/** The bound of a release and of the end of a program. */
export const END_MS = 5_000;

/** The way to the services, over whatever connection stands. */
export interface RoleWire {
  readonly send: RoleActorOptions["send"];
  /** Says once that the session is present, or that this process of it ends. */
  readonly beat: (end: boolean, answer: (answer: HeartbeatAnswer) => void) => () => void;
}

export interface RoleMailOptions {
  readonly session: string;
  /** Names this process of the session, and no other one ever. */
  readonly process: string;
  readonly wire: RoleWire;
  readonly host: RoleHost;
  readonly read: (mail: RoleMailCopy) => CopyReading;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly clock?: NativeClock;
  readonly random?: () => number;
}

/** Who holds a role, as the service says it, or "not-known" where it did not say it in 5 seconds. */
export type RoleHolder = Definite<RoleLeaseRead> | "not-known";

/** The roles of one session in one process. */
export class RoleMail {
  readonly #options: RoleMailOptions;
  readonly #clock: NativeClock;
  readonly #random: () => number;
  readonly #actors = new Map<string, RoleActor>();
  readonly #questions = new Map<number, (holder: RoleHolder) => void>();
  readonly #watchers = new Set<() => void>();
  #up = false;
  #asked = 0;
  #heartbeat = newHeartbeat();
  #dropBeat: (() => void) | undefined;
  #cancelBeat: (() => void) | undefined;
  #closing: Promise<void> | undefined;
  #ended = false;

  constructor(options: RoleMailOptions) {
    this.#options = options;
    this.#clock = options.clock ?? systemClock;
    this.#random = options.random ?? Math.random;
  }

  /** Takes the role if nobody live has it. `previous` is the session that this one goes on from. */
  want(role: RoleName, previous?: string): void {
    this.#actor(role).on({ kind: "want", ...(previous === undefined ? {} : { previous }) });
  }

  /** Takes the role from the holder that `holder` named with the epoch `seen`, and from nobody who
   *  came after it. Without an epoch the claim is not repeated by itself. */
  take(role: RoleName, seen?: bigint): void {
    this.#actor(role).on({ kind: "take", ...(seen === undefined ? {} : { seen }) });
  }

  /** Lets the role go, once the host has answered its open calls. It says whether the service has
   *  taken that within the bound of an ending. If not, the library goes on with it. */
  release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    const actor = this.#actor(role);
    actor.on({ kind: "let-go", mode });
    return this.#until(() => isGone(actor.role.lease), END_MS).then((taken) =>
      taken ? "taken" : "going-on"
    );
  }

  holder(role: RoleName): Promise<RoleHolder> {
    if (this.#ended) return Promise.resolve("not-known");
    this.#asked += 1;
    const ask = this.#asked;
    const { promise, resolve } = Promise.withResolvers<RoleHolder>();
    this.#questions.set(ask, resolve);
    this.#actor(role).on({ kind: "who", ask });
    return promise;
  }

  /** A connection stands under the rights that the last one had. */
  up(): void {
    this.#up = true;
    this.#beat({ kind: "up" });
    for (const actor of this.#actors.values()) actor.on({ kind: "up" });
  }

  down(): void {
    this.#up = false;
    this.#beat({ kind: "down" });
    for (const actor of this.#actors.values()) actor.on({ kind: "down" });
  }

  /** A connection stands under other rights. */
  rights(): void {
    this.#up = true;
    this.#beat({ kind: "up" });
    for (const actor of this.#actors.values()) actor.on({ kind: "rights" });
  }

  /** Mail waits for the role of that name which the session holds with `epoch`. */
  push(role: string, epoch: bigint): void {
    for (const actor of this.#actors.values()) {
      if (actor.role.inputs.name.role === role) actor.on({ kind: "push", epoch });
    }
  }

  /** The program ends. The session's roles stay its own, so that waiting mail wakes the next start. */
  close(): Promise<void> {
    this.#closing ??= this.#close();
    return this.#closing;
  }

  async #close(): Promise<void> {
    const actors = [...this.#actors.values()];
    for (const actor of actors) actor.on({ kind: "end" });
    const settled = () => actors.every(({ role }) => isSettled(role));
    const start = this.#clock.now();
    const left = (ms: number) => start + ms - this.#clock.now();
    if (!(await this.#until(settled, left(HOST_END_MS)))) {
      await this.#until(
        () => actors.every(({ role }) => role.mail.endings.length === 0),
        left(RECEIPTS_END_MS)
      );
    }
    for (const actor of actors) actor.end();
    this.#beat({ kind: "end" });
    await this.#until(() => this.#heartbeat.ending === "done", left(END_MS));
    this.crash();
  }

  /** Ends at once, with no word to the service, as the end of the process does. */
  crash(): void {
    this.#ended = true;
    for (const actor of this.#actors.values()) actor.end();
    for (const answer of this.#questions.values()) answer("not-known");
    this.#questions.clear();
    this.#cancelBeat?.();
    this.#dropBeat?.();
    this.#up = false;
    this.#heartbeat = { ...this.#heartbeat, up: false, ending: "done" };
  }

  #actor(name: RoleName): RoleActor {
    const key = JSON.stringify([name.project, name.role]);
    const known = this.#actors.get(key);
    if (known !== undefined) return known;
    const { session, process, wire, host, read } = this.#options;
    const actor = new RoleActor({
      name: { role: name.role, project: name.project },
      me: { session, process },
      read,
      random: this.#random,
      clock: this.#clock,
      host,
      send: wire.send,
      holder: (ask, answer) => {
        this.#questions.get(ask)?.(answer);
        this.#questions.delete(ask);
      },
      moved: () => this.#look(),
      line: (line, role) => this.#line(line, role),
      failed: (what, error) =>
        this.#options.log("error", `${titleOf(name)}: ${what} failed: ${String(error)}`),
    });
    this.#actors.set(key, actor);
    if (this.#ended) actor.end();
    else if (this.#up) actor.on({ kind: "up" });
    return actor;
  }

  #line({ what, since, moves }: RoleLine, role: Role): void {
    const epoch = role.lease.epoch === undefined ? "" : ` (epoch ${role.lease.epoch})`;
    const title = `${titleOf(role.inputs.name)}${epoch}`;
    const waited = WAITS_FOR[what];
    const from = new Date(since).toISOString();
    if (moves)
      this.#options.log("info", `${title} moves again. It waited for ${waited} since ${from}`);
    else this.#options.log(LEVEL_OF[what], `${title} waits for ${waited} since ${from}`);
  }

  #look(): void {
    for (const watcher of this.#watchers) watcher();
  }

  /** Whether `is` came true within `ms`. */
  #until(is: () => boolean, ms: number): Promise<boolean> {
    if (is()) return Promise.resolve(true);
    const { promise, resolve } = Promise.withResolvers<boolean>();
    const end = (came: boolean) => {
      this.#watchers.delete(look);
      cancel();
      resolve(came);
    };
    const look = () => {
      if (is()) end(true);
    };
    const cancel = this.#clock.setTimer(ms, () => end(false));
    this.#watchers.add(look);
    return promise;
  }

  #beat(event: HeartbeatEvent): void {
    const before = this.#heartbeat;
    const { heartbeat, send, regular, tell, at } = heartbeatStep(
      before,
      event,
      this.#clock.now(),
      this.#random
    );
    this.#heartbeat = heartbeat;
    if (heartbeat.open !== before.open) {
      this.#dropBeat?.();
      this.#dropBeat = undefined;
    }
    this.#cancelBeat?.();
    this.#cancelBeat =
      at === undefined
        ? undefined
        : this.#clock.setTimer(at - this.#clock.now(), () => this.#beat({ kind: "time" }));
    if (send !== undefined) {
      const { beat } = send;
      try {
        this.#dropBeat = this.#options.wire.beat(send.end, (answer) =>
          this.#beat({ kind: "answer", beat, answer })
        );
      } catch (error) {
        this.#options.log("error", `the session's heartbeat failed: ${String(error)}`);
      }
    }
    for (const notice of tell) {
      try {
        this.#options.host.tellSession(notice);
      } catch (error) {
        this.#options.log("error", `a word to the host failed: ${String(error)}`);
      }
    }
    if (regular) for (const actor of this.#actors.values()) actor.on({ kind: "beat" });
    this.#look();
  }
}

const WAITS_FOR = {
  host: "its host",
  answer: "an answer of the service",
  pause: "the end of a pause that the service named",
} as const;
const LEVEL_OF = { host: "info", answer: "error", pause: "warn" } as const;

function titleOf({ role, project }: RoleName): string {
  return `role ${role} of ${project}`;
}
