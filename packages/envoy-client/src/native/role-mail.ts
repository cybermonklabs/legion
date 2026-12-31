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
import type { Definite } from "./lease";
import { readRoleCopy, showsDelivery } from "./read-copy";
import { END_MS, type EndTimes, endTimes, hasEnded, type RoleEvent } from "./role";
import { RoleActor, type RoleActorOptions, type RoleLine } from "./role-actor";

const RELEASED_WITHIN_MS = END_MS + 1_000;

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
  readonly capabilities: () => readonly string[];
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
  #end: EndTimes | undefined;
  #closing: Promise<void> | undefined;
  #areRolesOver = false;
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
    if (this.#areRolesOver) return Promise.resolve("going-on");
    const actor = this.#actor(role);
    actor.on({ kind: "let-go", mode });
    const { letsGo } = actor.role;
    const by = this.#clock.now() + RELEASED_WITHIN_MS;
    return this.#until(
      () => actor.role.hasLetGo >= letsGo,
      () => (this.#areRolesOver ? this.#clock.now() : by)
    ).then((taken) => (taken ? "taken" : "going-on"));
  }

  holder(role: RoleName): Promise<RoleHolder> {
    if (this.#areRolesOver) return Promise.resolve("not-known");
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
    this.#up = false;
    this.#tellRoles({ kind: "down" }, { kind: "down" });
  }

  rightsEnd(): void {
    this.#up = false;
    this.#tellRoles({ kind: "down" });
  }

  rights(): void {
    this.#connected("rights");
  }

  #connected(kind: "up" | "rights"): void {
    this.#up = true;
    this.#hasRights = true;
    this.#tellRoles({ kind }, { kind: "up" });
  }

  noRights(): void {
    this.#up = false;
    this.#hasRights = false;
    this.#tellRoles({ kind: "no-rights" }, { kind: "no-rights" });
    this.#tellSession({ kind: "no-rights" });
  }

  push(role: string, epoch: bigint): void {
    for (const actor of this.#actors.values()) {
      if (actor.role.inputs.name.role === role) actor.on({ kind: "push", epoch });
    }
  }

  close(withinMs = END_MS): Promise<void> {
    if (this.#ended) return this.#closing ?? Promise.resolve();
    const end = endTimes(this.#clock.now(), withinMs);
    if (this.#end === undefined || end.last < this.#end.last) {
      this.#end = end;
      this.#tellRoles({ kind: "end" });
      this.#look();
    }
    this.#closing ??= this.#close();
    return this.#closing;
  }

  async #close(): Promise<void> {
    if (this.#hasRights && this.#heartbeat.beats > 0) {
      const last = () => this.#end?.last ?? 0;
      const isOver = (actor: RoleActor) =>
        actor.isResting && hasEnded(actor.role, this.#clock.now(), !this.#heartbeat.up);
      await this.#until(() => [...this.#actors.values()].every(isOver), last);
      this.#endRoles();
      this.#beat({ kind: "end" });
      await this.#until(() => this.#heartbeat.ending === "done", last);
    }
    this.crash();
  }

  crash(): void {
    this.#ended = true;
    this.#endRoles();
    this.#cancelBeat?.();
    this.#up = false;
    this.#heartbeat = { ...this.#heartbeat, ending: "done" };
    this.#dropBeats();
    this.#look();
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

  #tellRoles(event: RoleEvent, heartbeat?: HeartbeatEvent): void {
    const actors = [...this.#actors.values()];
    for (const actor of actors) actor.hear(event);
    if (heartbeat !== undefined) this.#beat(heartbeat);
    for (const actor of actors) actor.act();
  }

  #endRoles(): void {
    this.#areRolesOver = true;
    const drops = [...this.#actors.values()].flatMap((actor) => actor.end());
    for (const answer of this.#questions.values()) answer("not-known");
    this.#questions.clear();
    for (const drop of drops) drop();
    this.#look();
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
      shows: (envelope) => showsDelivery(envelope, this.#options.capabilities()),
      random: this.#random,
      end: () => this.#end,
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
    if (this.#areRolesOver) actor.end();
    else if (this.#end !== undefined) actor.on({ kind: "end" });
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

  #until(is: () => boolean, by: () => number): Promise<boolean> {
    if (is()) return Promise.resolve(true);
    const { promise, resolve } = Promise.withResolvers<boolean>();
    let cancel = () => {};
    const look = () => {
      const isIt = is();
      const ms = by() - this.#clock.now();
      cancel();
      if (!isIt && ms > 0) {
        cancel = this.#clock.setTimer(ms, look);
        return;
      }
      this.#watchers.delete(look);
      resolve(isIt);
    };
    this.#watchers.add(look);
    look();
    return promise;
  }

  #beatRoles(event: HeartbeatEvent): void {
    if (!this.#beat(event)) return;
    this.#tellRoles({ kind: "beat" });
  }

  #dropBeats(): void {
    for (const [beat, drop] of this.#beats) {
      if (isAwaited(this.#heartbeat, beat)) continue;
      this.#beats.delete(beat);
      drop();
    }
  }

  #beat(event: HeartbeatEvent): boolean {
    const { heartbeat, send, regular, readsMail, tell, at } = heartbeatStep(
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
    if (readsMail) this.#tellRoles({ kind: "push" });
    this.#look();
    return regular;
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
