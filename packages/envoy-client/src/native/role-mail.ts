import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts";
import type { RoleLeaseRead, RoleReleaseMode } from "@legion/contracts/envoy-native";
import { type NativeClock, systemClock } from "./clock";
import {
  type HeartbeatAnswer,
  type HeartbeatEvent,
  heartbeatStep,
  isAwaited,
  newHeartbeat,
} from "./heartbeat";
import type { RoleHost, RoleName, SessionNotice } from "./host";
import { type Definite, isDone } from "./lease";
import { readRoleCopy } from "./read-copy";
import { END_MS, type EndTimes, isSettled } from "./role";
import { RoleActor, type RoleActorOptions, type RoleLine } from "./role-actor";

const RELEASED_WITHIN_MS = END_MS + 1_000;

export function sharesOf(withinMs: number): EndTimes {
  const presence = Math.min(600, withinMs * 0.4);
  const receipts = Math.min(400, withinMs * 0.2);
  return {
    host: withinMs - presence - receipts,
    receipts: withinMs - presence,
    askEvery: Math.min(1_000, withinMs / 4),
  };
}

export interface RoleWire {
  readonly send: RoleActorOptions["send"];
  readonly beat: (end: boolean, answer: (answer: HeartbeatAnswer) => void) => () => void;
  readonly close: () => void;
}

export interface RoleMailOptions {
  readonly session: string;
  readonly process: string;
  readonly wire: RoleWire;
  readonly host: RoleHost;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly clock?: NativeClock;
  readonly random?: () => number;
}

export type RoleHolder = Definite<RoleLeaseRead> | "not-known";

export class RoleMail {
  readonly #options: RoleMailOptions;
  readonly #clock: NativeClock;
  readonly #random: () => number;
  readonly #actors = new Map<string, RoleActor>();
  readonly #questions = new Map<number, (holder: RoleHolder) => void>();
  readonly #watchers = new Set<() => void>();
  #up = false;
  #hasRights = true;
  #asked = 0;
  #heartbeat = newHeartbeat();
  readonly #beats = new Map<number, () => void>();
  #cancelBeat: (() => void) | undefined;
  #closing: Promise<void> | undefined;
  #ended = false;

  constructor(options: RoleMailOptions) {
    this.#options = options;
    this.#clock = options.clock ?? systemClock;
    this.#random = options.random ?? Math.random;
  }

  want(role: RoleName, previous?: string): void {
    this.#actor(role).on({ kind: "want", ...(previous === undefined ? {} : { previous }) });
  }

  take(role: RoleName, seen?: bigint): void {
    this.#actor(role).on({ kind: "take", ...(seen === undefined ? {} : { seen }) });
  }

  release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    if (this.#ended) return Promise.resolve("going-on");
    const actor = this.#actor(role);
    actor.on({ kind: "let-go", mode });
    const { letsGo } = actor.role;
    return this.#until(() => actor.role.hasLetGo >= letsGo, RELEASED_WITHIN_MS).then((taken) =>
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

  up(): void {
    this.#connected("up");
  }

  heartbeatUp(): void {
    this.#beat({ kind: "up" });
  }

  down(): void {
    this.#beat({ kind: "down" });
    this.rightsEnd();
  }

  rightsEnd(): void {
    this.#up = false;
    for (const actor of this.#actors.values()) actor.on({ kind: "down" });
  }

  rights(): void {
    this.#connected("rights");
  }

  #connected(kind: "up" | "rights"): void {
    this.#up = true;
    this.#hasRights = true;
    this.#beat({ kind: "up" });
    for (const actor of this.#actors.values()) actor.on({ kind });
  }

  noRights(): void {
    this.#up = false;
    this.#hasRights = false;
    this.#beat({ kind: "no-rights" });
    for (const actor of this.#actors.values()) actor.on({ kind: "no-rights" });
    this.#tellSession({ kind: "no-rights" });
  }

  push(role: string, epoch: bigint): void {
    for (const actor of this.#actors.values()) {
      if (actor.role.inputs.name.role === role) actor.on({ kind: "push", epoch });
    }
  }

  close(withinMs = END_MS): Promise<void> {
    this.#closing ??= this.#close(withinMs);
    return this.#closing;
  }

  #close(withinMs: number): Promise<void> {
    if (this.#hasRights && this.#heartbeat.beats > 0) return this.#sayTheEnd(withinMs);
    this.crash();
    return Promise.resolve();
  }

  async #sayTheEnd(withinMs: number): Promise<void> {
    const { host, receipts, askEvery } = sharesOf(withinMs);
    const actors = [...this.#actors.values()];
    const start = this.#clock.now();
    const until = { host: start + host, receipts: start + receipts, askEvery };
    for (const actor of actors) actor.on({ kind: "end", until });
    const settled = () => actors.every(({ role }) => isDone(role.lease) && isSettled(role));
    const left = (ms: number) => start + ms - this.#clock.now();
    if (!(await this.#until(settled, left(host)))) {
      await this.#until(
        () => actors.every(({ role }) => isDone(role.lease) && role.mail.endings.length === 0),
        left(receipts)
      );
    }
    for (const actor of actors) actor.end();
    this.#beat({ kind: "end" });
    await this.#until(() => this.#heartbeat.ending === "done", left(withinMs));
    this.crash();
  }

  crash(): void {
    this.#ended = true;
    for (const actor of this.#actors.values()) actor.end();
    for (const answer of this.#questions.values()) answer("not-known");
    this.#questions.clear();
    this.#cancelBeat?.();
    this.#up = false;
    this.#heartbeat = { ...this.#heartbeat, ending: "done" };
    this.#dropBeats();
    this.#options.wire.close();
  }

  #log(level: "info" | "warn" | "error", text: string): void {
    try {
      this.#options.log(level, text);
    } catch {
      return;
    }
  }

  #tellSession(notice: SessionNotice): void {
    try {
      this.#options.host.tellSession(notice);
    } catch (error) {
      this.#log("error", `a word to the host failed: ${String(error)}`);
    }
  }

  #actor(name: RoleName): RoleActor {
    const key = JSON.stringify([name.project, name.role]);
    const known = this.#actors.get(key);
    if (known !== undefined) return known;
    const { session, process, wire, host } = this.#options;
    const actor = new RoleActor({
      name: { role: name.role, project: name.project },
      me: { session, process },
      read: (mail) => readRoleCopy(name, mail),
      random: this.#random,
      clock: this.#clock,
      host,
      send: wire.send,
      holder: (ask, answer) => {
        this.#questions.get(ask)?.(answer);
        this.#questions.delete(ask);
      },
      moved: () => this.#look(),
      line: (line) => this.#line(line, name),
      failed: (what, error) =>
        this.#log("error", `${titleOf(name)}: ${what} failed: ${String(error)}`),
    });
    this.#actors.set(key, actor);
    if (this.#ended) actor.end();
    else if (this.#closing !== undefined) actor.on({ kind: "end" });
    else if (this.#up) actor.on({ kind: "up" });
    else if (!this.#hasRights) actor.on({ kind: "no-rights" });
    return actor;
  }

  #line({ what, since, moves, epoch }: RoleLine, name: RoleName): void {
    const title = `${titleOf(name)}${epoch === undefined ? "" : ` (epoch ${epoch})`}`;
    const waited = WAITS_FOR[what];
    const from = new Date(since).toISOString();
    if (moves) this.#log("info", `${title} moves again. It waited for ${waited} since ${from}`);
    else this.#log(LEVEL_OF[what], `${title} waits for ${waited} since ${from}`);
  }

  #endRefused(code: string): void {
    const live = SESSION_LIVE_WINDOW_MS / 1_000;
    this.#log(
      "warn",
      `the service refused the end of the session's presence (${code}), so the session can look alive for ${live} seconds`
    );
  }

  #look(): void {
    for (const watcher of this.#watchers) watcher();
  }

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

  #beatRoles(event: HeartbeatEvent): void {
    if (!this.#beat(event)) return;
    for (const actor of this.#actors.values()) actor.on({ kind: "beat" });
  }

  #dropBeats(): void {
    for (const [beat, drop] of this.#beats) {
      if (isAwaited(this.#heartbeat, beat)) continue;
      this.#beats.delete(beat);
      drop();
    }
  }

  #beat(event: HeartbeatEvent): boolean {
    const { heartbeat, send, regular, tell, at } = heartbeatStep(
      this.#heartbeat,
      event,
      this.#clock.now(),
      this.#random
    );
    this.#heartbeat = heartbeat;
    this.#dropBeats();
    this.#cancelBeat?.();
    this.#cancelBeat =
      at === undefined
        ? undefined
        : this.#clock.setTimer(at - this.#clock.now(), () => this.#beatRoles({ kind: "time" }));
    if (send !== undefined) {
      const { beat } = send;
      try {
        const drop = this.#options.wire.beat(send.end, (answer) => {
          if (send.end && answer.result === "refused") this.#endRefused(answer.code);
          this.#beatRoles({ kind: "answer", beat, answer });
        });
        this.#beats.set(beat, drop);
      } catch (error) {
        this.#log("error", `the session's heartbeat failed: ${String(error)}`);
      }
    }
    for (const notice of tell) this.#tellSession(notice);
    this.#look();
    return regular;
  }
}

const WAITS_FOR = {
  host: "its host",
  "refused-gap": "its host to save a gap, which it answered with never",
  answer: "an answer of the service",
  pause: "the end of a pause that the service named",
} as const;
const LEVEL_OF = {
  host: "info",
  "refused-gap": "error",
  answer: "error",
  pause: "warn",
} as const;

function titleOf({ role, project }: RoleName): string {
  return `role ${role} of ${project}`;
}
