import { SESSION_HEARTBEAT_MS } from "@legion/contracts";

export const OUTAGE_MS = 35_000;
export const WITHIN_MS = 15_000;

export interface Sent {
  readonly atMs: number;
  readonly sessionID: string;
  readonly accepted: boolean;
}

export function unresolvedName(): TypeError {
  return Object.assign(new TypeError("getaddrinfo ENOTFOUND listener"), {
    code: "ENOTFOUND",
    syscall: "getaddrinfo",
  });
}

export function restoredAfter(sent: readonly Sent[], sessionID?: string): number | undefined {
  return sent.find(
    (each) =>
      each.accepted &&
      each.atMs >= OUTAGE_MS &&
      (sessionID === undefined || each.sessionID === sessionID)
  )?.atMs;
}

export function sentAfterRestored(sent: readonly Sent[]): number[] {
  const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY;
  return sent.filter((each) => each.atMs > restored).map(({ atMs }) => atMs);
}

export function outageRunEnd(restored: number | undefined): number {
  return restored === undefined
    ? OUTAGE_MS + SESSION_HEARTBEAT_MS * 2
    : restored + SESSION_HEARTBEAT_MS;
}

export function retryGaps(atMs: readonly number[]): number[] {
  return atMs.slice(1).map((at, index) => at - (atMs[index] ?? 0));
}

interface TimelineTimer {
  readonly atMs: number;
  readonly run: () => unknown;
  readonly everyMs?: number;
}

export class Timeline {
  now: number;
  private readonly timers: TimelineTimer[] = [];

  constructor(startMs: number) {
    this.now = startMs;
  }

  at(atMs: number, run: () => unknown): () => void {
    const timer: TimelineTimer = { atMs, run };
    this.timers.push(timer);
    return () => {
      const index = this.timers.indexOf(timer);
      if (index !== -1) this.timers.splice(index, 1);
    };
  }

  after(delayMs: number, run: () => unknown): () => void {
    return this.at(this.now + delayMs, run);
  }

  every(everyMs: number, run: () => unknown, firstAtMs = this.now + everyMs): void {
    this.timers.push({ atMs: firstAtMs, run, everyMs });
  }

  async run(endsAt: () => number, afterStep: () => Promise<void>): Promise<void> {
    for (;;) {
      this.timers.sort((a, b) => a.atMs - b.atMs);
      const next = this.timers[0];
      if (next === undefined || next.atMs > endsAt()) return;
      this.timers.shift();
      this.now = next.atMs;
      if (next.everyMs !== undefined) {
        this.timers.push({ ...next, atMs: this.now + next.everyMs });
      }
      await next.run();
      await afterStep();
    }
  }
}
