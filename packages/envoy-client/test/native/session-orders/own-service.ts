import { SessionService } from "../session-mail/service";
import type { Call, ServiceState } from "../session-mail/types";
import { HeldClock, SESSION } from "./wire";

const PAGE_COPIES = 2;
const OVER: Call = {
  at: 0,
  connection: "",
  verb: "list",
  request: { subject: "", headers: [], body: new Uint8Array() },
  arrivals: [],
  answers: [],
};

function trimmed(state: ServiceState): ServiceState {
  const connections = Object.fromEntries(
    Object.entries(state.connections).filter(([, { up }]) => up)
  );
  return { ...state, connections, presences: new Map(), notices: [], output: [] };
}

/** @internal The service of one world. Its plain state is shared with the worlds that branch off, and a service of its own
 * is made from that only once something happens to it. */
export class OwnService {
  #live: SessionService | undefined;
  #plain: ServiceState | undefined;
  #clock: HeldClock;

  constructor(now: number, from?: OwnService) {
    this.#clock = new HeldClock(now);
    this.#plain = from?.plain;
    if (from !== undefined) return;
    this.#live = new SessionService(this.#clock);
    this.#live.settings.pageSize = PAGE_COPIES;
  }

  get live(): SessionService {
    this.#live ??= new SessionService(this.#clock, this.#plain);
    this.#plain = undefined;
    return this.#live;
  }

  get plain(): ServiceState {
    this.#plain ??= trimmed(this.live.snapshot());
    return this.#plain;
  }

  get broken(): SessionService["broken"] {
    return this.#live?.broken ?? [];
  }

  /** @internal How many frames are on their way. */
  get frames(): number {
    return this.#live === undefined ? this.plain.pending.length : this.#clock.timers.length;
  }

  passes(now: number): void {
    this.#clock.time = now;
  }

  /** @internal Frame `at` reaches its end. A call that is over leaves nothing behind. */
  runs(at: number, asked?: number): void {
    const { live } = this;
    const [run] = this.#clock.timers.splice(at, 1);
    if (run === undefined) throw new Error("no such frame is on its way");
    run();
    if (asked !== undefined) live.asked[asked] = OVER;
  }

  gives(copies: number, give: () => void): void {
    this.live.settings.pageSize = copies;
    give();
    this.live.settings.pageSize = PAGE_COPIES;
  }

  /** @internal The frames from `first` on never arrive anywhere. */
  loses(first: number): void {
    const { plain } = this;
    this.#becomes({ ...plain, pending: plain.pending.slice(0, first) });
  }

  /** @internal On the way out no message gets a second number, and only that needs the texts of the log. */
  forgetsTexts(): void {
    const { plain } = this;
    this.#becomes({ ...plain, log: { ...plain.log, messages: new Map() } });
  }

  /** @internal To a new program its host has not said yet what it has open or handled. */
  forgetsHost(): void {
    const { plain } = this;
    const host = plain.hosts.get(SESSION);
    if (host === undefined) return;
    const hosts = new Map(plain.hosts).set(SESSION, { ...host, open: [], handled: [] });
    this.#becomes({ ...plain, hosts });
  }

  #becomes(plain: ServiceState): void {
    this.#plain = plain;
    this.#live = undefined;
    this.#clock = new HeldClock(this.#clock.time);
  }
}
