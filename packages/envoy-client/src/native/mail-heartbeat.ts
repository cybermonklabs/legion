import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts";
import type { HeartbeatMailRequest } from "@legion/contracts/envoy-native";
import type { NativeClock } from "./clock";
import {
  type HeartbeatAnswer,
  type HeartbeatEvent,
  heartbeatStep,
  isAwaited,
  newHeartbeat,
} from "./heartbeat";
import type { SessionNotice } from "./host";
import type { MailWire } from "./mail-options";
import type { HeartbeatFence } from "./session";

export interface MailHeartbeatOptions {
  readonly clock: NativeClock;
  readonly random: () => number;
  readonly wire: MailWire;
  readonly mail: () =>
    | { readonly mail: HeartbeatMailRequest; readonly fence?: HeartbeatFence }
    | undefined;
  readonly answered: (fence: HeartbeatFence, answer: HeartbeatAnswer) => void;
  readonly regular: () => void;
  readonly tell: (notice: SessionNotice) => void;
  readonly log: (level: "warn" | "error", text: string) => void;
  readonly moved: () => void;
}

/** Owns the one timer and request set of the session's presence. */
export class MailHeartbeat {
  state = newHeartbeat();
  readonly #beats = new Map<number, () => void>();
  #cancel: (() => void) | undefined;

  constructor(readonly options: MailHeartbeatOptions) {}

  /** Takes the event in, and tells the actors if a regular heartbeat went out for it. */
  take(event: HeartbeatEvent): void {
    if (this.on(event)) this.options.regular();
  }

  /** Takes the event in, and answers whether a regular heartbeat went out for it. */
  on(event: HeartbeatEvent): boolean {
    const { heartbeat, send, regular, tell, at } = heartbeatStep(
      this.state,
      event,
      this.options.clock.now(),
      this.options.random
    );
    this.state = heartbeat;
    this.#drop();
    this.#cancel?.();
    this.#cancel =
      at === undefined
        ? undefined
        : this.options.clock.setTimer(at - this.options.clock.now(), () =>
            this.take({ kind: "time" })
          );
    if (send !== undefined) this.#send(send);
    for (const notice of tell) this.options.tell(notice);
    this.options.moved();
    return regular;
  }

  stop(): void {
    this.#cancel?.();
    this.state = { ...this.state, ending: "done" };
    this.#drop();
  }

  #send({ beat, end }: { readonly beat: number; readonly end: boolean }): void {
    const mail = end ? undefined : this.options.mail();
    try {
      const drop = this.options.wire.beat(
        end,
        (answer) => {
          if (end && answer.result === "refused") this.#endRefused(answer.code);
          const isRegular = this.on({ kind: "answer", beat, answer });
          if (mail?.fence !== undefined) this.options.answered(mail.fence, answer);
          if (isRegular) this.options.regular();
        },
        mail?.mail
      );
      if (isAwaited(this.state, beat)) this.#beats.set(beat, drop);
      else drop();
    } catch (error) {
      this.options.log("error", `the session's heartbeat failed: ${String(error)}`);
    }
  }

  #endRefused(code: string): void {
    const live = SESSION_LIVE_WINDOW_MS / 1_000;
    this.options.log(
      "warn",
      `the service refused the end of the session's presence (${code}), so the session can look alive for ${live} seconds`
    );
  }

  #drop(): void {
    for (const [beat, drop] of this.#beats) {
      if (isAwaited(this.state, beat)) continue;
      this.#beats.delete(beat);
      drop();
    }
  }
}
