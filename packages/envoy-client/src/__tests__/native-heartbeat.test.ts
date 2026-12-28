import { describe, expect, test } from "bun:test";
import {
  type HeartbeatAnswer,
  type HeartbeatEvent,
  heartbeatStep,
  newHeartbeat,
} from "../native/heartbeat";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;

class Rig {
  now = 0;
  state = newHeartbeat();
  /** Without one, no beat has an answer. */
  answers: HeartbeatAnswer | undefined;
  readonly #random: () => number;
  #at: number | undefined;
  #seen: string[] = [];

  constructor(random: () => number = () => 0) {
    this.#random = random;
  }

  on(event: HeartbeatEvent): this {
    const { heartbeat, send, regular, tell, at } = heartbeatStep(
      this.state,
      event,
      this.now,
      this.#random
    );
    this.state = heartbeat;
    this.#at = at;
    for (const notice of tell) this.#seen.push(notice.kind);
    if (send === undefined) return this;
    const what = send.end ? "end" : "beat";
    this.#seen.push(`${this.now / SECOND} ${what}${regular ? " regular" : ""}`);
    const { answers: answer } = this;
    return answer === undefined ? this : this.on({ kind: "answer", beat: send.beat, answer });
  }

  answering(answers: HeartbeatAnswer | undefined): this {
    this.answers = answers;
    return this;
  }

  wait(ms: number): this {
    const until = this.now + ms;
    while (this.#at !== undefined && this.#at <= until) {
      if (this.#at < this.now) throw new Error("the heartbeat asks for a time that is over");
      this.now = this.#at;
      this.on({ kind: "time" });
    }
    this.now = until;
    return this;
  }

  since(): string[] {
    return this.#seen.splice(0);
  }
}

const STANDS = { result: "stands" } as const;

describe("the session's heartbeat", () => {
  test("goes at once on a new connection, then every 90 seconds", () => {
    const rig = new Rig()
      .answering(STANDS)
      .wait(SECOND)
      .on({ kind: "up" })
      .wait(200 * SECOND);
    expect(rig.since()).toEqual(["1 beat regular", "91 beat regular", "181 beat regular"]);
    rig.on({ kind: "down" }).wait(200 * SECOND);
    expect(rig.since()).toEqual([]);
    expect(rig.on({ kind: "up" }).since()).toEqual(["401 beat regular"]);
  });

  test("goes at once on the next connection too, and the regular ones keep their time", () => {
    const rig = new Rig()
      .answering(STANDS)
      .on({ kind: "up" })
      .wait(30 * SECOND);
    rig
      .on({ kind: "down" })
      .wait(2 * SECOND)
      .on({ kind: "up" })
      .wait(MINUTE);
    expect(rig.since()).toEqual(["0 beat regular", "32 beat", "90 beat regular"]);
  });

  test("P8: without an answer it goes again after 1 to 30 seconds, and the host is told once", () => {
    for (const random of [() => 0, () => 0.999]) {
      const seen = new Rig(random)
        .on({ kind: "up" })
        .wait(60 * MINUTE)
        .since();
      const times = seen
        .filter((what) => what.includes("beat"))
        .map((what) => Number.parseFloat(what));
      const waits = times.slice(1).map((at, i) => at - (times[i] ?? 0));
      expect(Math.max(...waits)).toBeLessThanOrEqual(30);
      expect(Math.min(...waits)).toBeGreaterThan(0);
      expect(waits[0]).toBeGreaterThanOrEqual(1);
      expect(seen.filter((what) => !what.includes("beat"))).toEqual(["presence-silent"]);
      expect(seen.filter((what) => what.includes("regular"))).toHaveLength(41);
    }
  });

  test("P11: one lost one is no silence", () => {
    const rig = new Rig()
      .on({ kind: "up" })
      .answering(STANDS)
      .wait(5 * MINUTE);
    expect(rig.since().filter((what) => !what.includes("beat"))).toEqual([]);
  });

  test("the first confirmation after a silence is told, and starts the waits anew", () => {
    const rig = new Rig()
      .on({ kind: "up" })
      .wait(3 * MINUTE)
      .answering(STANDS)
      .wait(MINUTE);
    expect(rig.since().filter((what) => !what.includes("beat"))).toEqual([
      "presence-silent",
      "presence-answers",
    ]);
    rig.answering(undefined).on({ kind: "down" }).on({ kind: "up" }).since();
    expect(rig.wait(SECOND).since()).toEqual([`${rig.now / SECOND} beat`]);
  });

  test("unavailable is no confirmation", () => {
    const rig = new Rig()
      .answering({ result: "unavailable" })
      .on({ kind: "up" })
      .wait(3 * SECOND);
    expect(rig.since()).toEqual(["0 beat regular", "1 beat", "3 beat"]);
  });

  test("P9: a wrong one is not repeated, is told once, and the next regular one goes", () => {
    const rig = new Rig().answering({ result: "refused", code: "bad_request" }).on({ kind: "up" });
    expect(rig.wait(100 * SECOND).since()).toEqual([
      "0 beat regular",
      "presence-refused",
      "90 beat regular",
    ]);
  });

  test("an answer to an earlier one confirms nothing", () => {
    const rig = new Rig().on({ kind: "up" }).wait(SECOND);
    rig.on({ kind: "answer", beat: 1, answer: STANDS });
    expect(rig.state.since).toBe(0);
  });

  test("E1: after the end only the end goes, again until it is confirmed", () => {
    const rig = new Rig()
      .answering(STANDS)
      .on({ kind: "up" })
      .wait(89 * SECOND)
      .answering(undefined);
    rig.since();
    rig
      .on({ kind: "end" })
      .wait(SECOND / 2)
      .answering({ result: "ended" })
      .wait(5 * MINUTE);
    expect(rig.since()).toEqual(["89 end", "89.25 end", "89.5 end", "89.75 end"]);
    expect(rig.on({ kind: "down" }).on({ kind: "up" }).wait(MINUTE).since()).toEqual([]);
  });
});
