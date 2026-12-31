import { SessionService } from "../session-mail/service";
import type { Call, ServiceState } from "../session-mail/types";
import { HeldClock } from "./wire";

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

  /** @internal The request on its way at `at` hears this refusal, and the service does nothing for it. */
  refuses(at: number, code: string): void {
    const { plain } = this;
    this.becomes({
      ...plain,
      pending: plain.pending.map((item, i) =>
        i === at && item.kind === "request"
          ? { ...item, fault: { answer: { unknownCode: code } } }
          : item
      ),
    });
  }

  /** @internal The frames from `first` on never arrive anywhere. */
  loses(first: number): void {
    const { plain } = this;
    this.becomes({ ...plain, pending: plain.pending.slice(0, first) });
  }

  becomes(plain: ServiceState): void {
    this.#plain = plain;
    this.#live = undefined;
    this.#clock = new HeldClock(this.#clock.time);
  }
}
