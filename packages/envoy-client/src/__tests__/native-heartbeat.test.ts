import { describe, expect, test } from "bun:test";
import { randomFrom } from "../../test/native/random";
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
  answers: HeartbeatAnswer | undefined;
  readonly #random: () => number;
  #at: number | undefined;
  #seen: string[] = [];
  #reads: number[] = [];

  constructor(random: () => number = () => 0) {
    this.#random = random;
  }

  on(event: HeartbeatEvent): this {
    const { heartbeat, send, regular, readRoleMail, tell, at } = heartbeatStep(
      this.state,
      event,
      this.now,
      this.#random
    );
    this.state = heartbeat;
    this.#at = at;
    for (const notice of tell) this.#seen.push(notice.kind);
    if (readRoleMail) this.#reads.push(this.now / SECOND);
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

  reads(): number[] {
    return this.#reads.splice(0);
  }
}

const STANDS = { result: "stands" } as const;

describe("the session's heartbeat", () => {
  test("a repeat just before the regular one takes its place", () => {
    const rig = new Rig(randomFrom(330)).on({ kind: "up" }).wait(20 * MINUTE);
    const times = rig
      .since()
      .filter((what) => what.includes("beat"))
      .map(parseFloat);
    const gaps = times.slice(1).map((at, i) => at - (times[i] ?? 0));
    expect(Math.min(...gaps)).toBeGreaterThanOrEqual(1);
    expect(Math.max(...gaps)).toBeLessThanOrEqual(30);
  });

  test("goes at once on a new connection, then every 90 seconds", () => {
    const rig = new Rig()
      .answering(STANDS)
      .wait(SECOND)
      .on({ kind: "up" })
      .wait(200 * SECOND);
    expect(rig.since()).toEqual(["1 beat regular", "91 beat regular", "181 beat regular"]);
    rig.on({ kind: "down" }).wait(119 * SECOND);
    expect(rig.since()).toEqual([]);
    expect(rig.wait(81 * SECOND).since()).toEqual(["presence-silent"]);
    expect(rig.on({ kind: "up" }).since()).toEqual(["401 beat regular", "presence-answers"]);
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
      .answering({ result: "unavailable", retry_after_ms: 1 })
      .on({ kind: "up" })
      .wait(3 * SECOND);
    expect(rig.since()).toEqual(["0 beat regular", "1 beat", "3 beat"]);
  });

  test("P13: however late each unavailable comes, two are 40 seconds apart at most", () => {
    const random = randomFrom(9025);
    for (let run = 0; run < 200; run += 1) {
      const rig = new Rig(random);
      const late = random() * 45 * SECOND;
      const sentAt: number[] = [];
      const open: { beat: number; at: number }[] = [];
      const note = () => {
        for (const what of rig.since()) {
          if (!what.includes("beat")) continue;
          sentAt.push(rig.now);
          open.push({ beat: rig.state.beats, at: rig.now + late * (0.5 + random() / 2) });
        }
      };
      rig.on({ kind: "up" });
      note();
      for (; rig.now < 10 * MINUTE; note()) {
        rig.wait(100);
        const come = open.findIndex(({ at }) => at <= rig.now);
        const [answered] = come < 0 ? [] : open.splice(come, 1);
        if (answered === undefined) continue;
        const retry_after_ms = Math.ceil(random() * 90 * SECOND);
        rig.on({
          kind: "answer",
          beat: answered.beat,
          answer: { result: "unavailable", retry_after_ms },
        });
      }
      const waits = sentAt.slice(1).map((at, i) => at - (sentAt[i] ?? 0));
      expect(Math.max(...waits)).toBeLessThanOrEqual(40 * SECOND);
    }
  });

  test("HB18 and P13: a wait that the service names counts where it is the longer one, up to 30 seconds", () => {
    for (const [named, again] of [
      [300, 1],
      [20 * SECOND, 20],
      [60 * SECOND, 30],
    ] as const) {
      const rig = new Rig()
        .answering({ result: "unavailable", retry_after_ms: named })
        .on({ kind: "up" })
        .answering(undefined)
        .wait(again * SECOND);
      expect(rig.since()).toEqual(["0 beat regular", `${again} beat`]);
    }
  });

  test("P13: a wait that the service names holds back the regular one too", () => {
    const rig = new Rig().answering(STANDS).on({ kind: "up" }).answering(undefined);
    rig.wait(80 * SECOND).since();
    rig.answering({ result: "unavailable", retry_after_ms: 30 * SECOND }).on({ kind: "up" });
    expect(rig.since()).toEqual(["80 beat"]);
    expect(rig.wait(59 * SECOND).since()).toEqual(["110 beat regular"]);
  });

  test("rule 11: a named wait of less than a second holds back the regular one for a second", () => {
    const rig = new Rig(() => 0.5).answering(STANDS).on({ kind: "up" }).wait(89_500);
    rig.answering({ result: "unavailable", retry_after_ms: 10 });
    rig.on({ kind: "beat-by", at: rig.now }).answering(STANDS);
    expect(rig.wait(2 * SECOND).since()).toEqual([
      "0 beat regular",
      "89.5 beat",
      "90.5 beat regular",
    ]);
  });

  test("rule 14: a wait that the answer to an older one names holds the repeat of the newer one", () => {
    const rig = new Rig().on({ kind: "up" });
    const older = rig.state.beats;
    rig.wait(SECOND);
    expect(rig.state.beats).toBeGreaterThan(older);
    rig.on({
      kind: "answer",
      beat: older,
      answer: { result: "unavailable", retry_after_ms: 20_000 },
    });
    rig.since();
    rig.wait(19_999);
    expect(rig.since()).toEqual([]);
    rig.wait(1);
    expect(rig.since()).toEqual(["21 beat"]);
  });

  test("a wait that the service names outlives a new connection, on which one goes at once", () => {
    const rig = new Rig()
      .answering({ result: "unavailable", retry_after_ms: 20 * SECOND })
      .on({ kind: "up" })
      .answering(undefined)
      .wait(3 * SECOND)
      .on({ kind: "down" })
      .wait(SECOND)
      .on({ kind: "up" });
    expect(rig.since()).toEqual(["0 beat regular", "4 beat"]);
    expect(rig.wait(16 * SECOND).since()).toEqual(["20 beat"]);
  });

  test("rule 11: a shorter wait that a new connection hears ends no longer one", () => {
    const rig = new Rig()
      .answering({ result: "unavailable", retry_after_ms: 30 * SECOND })
      .on({ kind: "up" })
      .wait(3 * SECOND)
      .on({ kind: "down" })
      .answering({ result: "unavailable", retry_after_ms: SECOND })
      .on({ kind: "up" })
      .answering(undefined);
    expect(rig.since()).toEqual(["0 beat regular", "3 beat"]);
    expect(rig.wait(27 * SECOND).since()).toEqual(["30 beat"]);
  });

  test("a confirmation that comes after the 10 seconds still counts", () => {
    const rig = new Rig(() => 0.999).on({ kind: "up" }).wait(70 * SECOND);
    const { beats, open } = rig.state;
    expect(open).toBeDefined();
    rig.wait(15 * SECOND);
    expect(rig.state.beats).toBe(beats);
    rig.on({ kind: "answer", beat: beats, answer: STANDS });
    expect(rig.state.since).toBeUndefined();
  });

  test("P9: a wrong one is not repeated, is told once, and the next regular one goes", () => {
    const rig = new Rig().answering({ result: "refused", code: "bad_request" }).on({ kind: "up" });
    expect(rig.wait(100 * SECOND).since()).toEqual([
      "0 beat regular",
      "presence-refused",
      "90 beat regular",
    ]);
  });

  test("rule 14: before the host has heard the silence, an answer to the heartbeat before the last moves it to two minutes after the last", () => {
    const rig = new Rig().on({ kind: "up" }).wait(116 * SECOND);
    rig.on({ kind: "beat-by", at: rig.now }).wait(SECOND);
    rig.on({ kind: "beat-by", at: rig.now }).wait(SECOND).since();
    const words = () => rig.since().filter((what) => !what.includes("beat"));
    rig.on({ kind: "answer", beat: rig.state.beats - 1, answer: STANDS });
    expect(rig.wait(119 * SECOND - 1).reads()).toEqual([]);
    expect(words()).toEqual([]);
    expect(rig.wait(1).reads()).toEqual([237]);
    expect(words()).toEqual(["presence-silent"]);
  });

  for (const [what, first] of [
    ["none was answered", undefined],
    ["one was refused", { result: "refused", code: "bad_request" }],
    ["one did not fit", { result: "unfit", field: "directory" }],
  ] as const) {
    test(`rule 14: ${what}, one stands whose answer comes after the next has gone out, and the reads without a push end`, () => {
      const twoAreOut = () => {
        const rig = new Rig().answering(first).on({ kind: "up" });
        rig.wait(130 * SECOND).answering(undefined);
        expect(rig.reads()).toHaveLength(first === undefined ? 1 : 2);
        rig.on({ kind: "beat-by", at: rig.now }).on({ kind: "beat-by", at: rig.now }).since();
        return { rig, beat: rig.state.beats - 1 };
      };
      const { rig, beat } = twoAreOut();
      rig.on({ kind: "answer", beat, answer: STANDS });
      expect(rig.since()).toEqual(first === undefined ? ["presence-answers"] : []);
      expect(rig.wait(2 * MINUTE - 1).reads()).toEqual([]);
      expect(rig.wait(1).reads()).toEqual([250]);
      expect(rig.since().filter((what) => !what.includes("beat"))).toEqual(["presence-silent"]);

      const refused = twoAreOut();
      const answer = { result: "refused", code: "bad_request" } as const;
      refused.rig.on({ kind: "answer", beat: refused.beat + 1, answer });
      refused.rig.on({ kind: "answer", beat: refused.beat, answer: STANDS });
      expect(refused.rig.wait(90 * SECOND).reads()).toHaveLength(1);
    });
  }

  test("rule 14: an answer to the heartbeat before the last ends the silence for 10 seconds, and no longer", () => {
    const answeredAfter = (ms: number) => {
      const rig = new Rig().on({ kind: "up" }).wait(130 * SECOND);
      rig.on({ kind: "beat-by", at: rig.now }).wait(3 * SECOND);
      rig.on({ kind: "beat-by", at: rig.now }).since();
      rig.wait(ms - 3 * SECOND);
      return rig.on({ kind: "answer", beat: rig.state.beats - 1, answer: STANDS }).since();
    };
    expect(answeredAfter(10 * SECOND - 1)).toEqual(["presence-answers"]);
    expect(answeredAfter(10 * SECOND)).toEqual([]);
    expect(answeredAfter(14 * SECOND)).toEqual([]);
  });

  test("rule 14: a refusal that comes after the next one has gone out counts against each one before it too", () => {
    const refusal = { result: "refused", code: "bad_request" } as const;
    const rig = new Rig().answering(refusal).on({ kind: "up" }).answering(undefined);
    const sends = () => rig.on({ kind: "down" }).on({ kind: "up" }).state.beats;
    rig.wait(80 * SECOND).reads();
    const [old, refused, next] = [sends(), sends(), sends()];
    rig.on({ kind: "answer", beat: refused, answer: refusal });
    rig.on({ kind: "answer", beat: old, answer: STANDS }).since();
    expect(rig.on({ kind: "answer", beat: next, answer: refusal }).since()).toEqual([]);
    expect(rig.wait(20 * SECOND).reads()).toEqual([90]);
  });

  test("without the rights no read is asked for, though no heartbeat stands, and new rights bring one", () => {
    const rig = new Rig().answering({ result: "refused", code: "bad_request" }).on({ kind: "up" });
    expect(rig.reads()).toEqual([0]);
    rig.on({ kind: "no-rights" });
    expect(rig.wait(10 * MINUTE).reads()).toEqual([]);
    expect(rig.on({ kind: "up" }).reads()).toEqual([600]);
  });

  test("E1: after the end only the end goes, again until it is confirmed", () => {
    const rig = new Rig().answering(STANDS).on({ kind: "up" }).wait(89_900).answering(undefined);
    rig.since();
    rig
      .on({ kind: "end" })
      .wait(SECOND / 2)
      .answering({ result: "ended" })
      .wait(5 * MINUTE);
    expect(rig.since()).toEqual(["89.9 end", "90.15 end", "90.4 end", "90.65 end"]);
    expect(rig.on({ kind: "down" }).on({ kind: "up" }).wait(MINUTE).since()).toEqual([]);
  });

  test("E1: the end goes again after each presence whose answer comes later, or no longer can", () => {
    const ended = { result: "ended" } as const;
    const answered = (rig: Rig, beat: number, answer: HeartbeatAnswer) =>
      rig.on({ kind: "answer", beat, answer });
    const closing = () => new Rig().on({ kind: "up" }).wait(SECOND).on({ kind: "end" });
    const rig = closing();
    expect(rig.since()).toEqual(["0 beat regular", "1 beat", "1 end"]);
    expect(answered(rig, 3, ended).wait(SECOND).since()).toEqual([]);
    expect(answered(rig, 2, STANDS).since()).toEqual(["2 end"]);
    expect(answered(rig, 4, ended).wait(SECOND).since()).toEqual([]);
    expect(answered(rig, 1, STANDS).since()).toEqual(["3 end"]);
    expect(answered(rig, 3, ended).state.ending).toBe("yes");
    expect(answered(rig, 5, ended).state.ending).toBe("done");
    const silent = answered(closing(), 3, ended);
    silent.since();
    expect(silent.answering(ended).wait(MINUTE).since()).toEqual(["10 end", "11 end"]);
    expect(silent.state.ending).toBe("done");
  });

  test("rule 14: the end that an older heartbeat asks for keeps 250 milliseconds from the last one, but on a new connection", () => {
    const rig = new Rig().on({ kind: "up" }).wait(SECOND).on({ kind: "end" });
    rig.since();
    rig.wait(100).on({ kind: "answer", beat: 3, answer: { result: "ended" } });
    rig.on({ kind: "answer", beat: 2, answer: STANDS });
    expect(rig.wait(149).since()).toEqual([]);
    expect(rig.wait(1).since()).toEqual(["1.25 end"]);
    rig.wait(50).on({ kind: "down" }).on({ kind: "up" });
    expect(rig.since()).toEqual(["1.3 end"]);
  });

  test("E1: an answer to any end counts, also a late one", () => {
    for (const result of ["ended", "refused"] as const) {
      const rig = new Rig().answering(STANDS).on({ kind: "up" }).wait(SECOND).answering(undefined);
      rig.on({ kind: "end" }).wait(300);
      const answer = result === "ended" ? { result } : { result, code: "no_session" };
      rig.on({ kind: "answer", beat: 2, answer });
      expect(rig.since()).toEqual(["0 beat regular", "1 end", "1.25 end"]);
      expect(rig.wait(MINUTE).since()).toEqual([]);
    }
  });

  test("E1: an end that is answered unavailable goes again as soon as one without an answer", () => {
    const rig = new Rig().answering(STANDS).on({ kind: "up" }).wait(SECOND);
    rig.since();
    rig.answering({ result: "unavailable", retry_after_ms: 60 * SECOND }).on({ kind: "end" });
    expect(rig.wait(SECOND / 2).since()).toEqual(["1 end", "1.25 end", "1.5 end"]);
  });
});

test("rule 14: a heartbeat that is refused or does not fit has its answer, so the host hears no silence", () => {
  for (const [answer, notice] of [
    [{ result: "refused", code: "bad_request" }, "presence-refused"],
    [{ result: "unfit", field: "directory" }, "presence-unfit"],
  ] as const) {
    const rig = new Rig()
      .answering(answer)
      .on({ kind: "up" })
      .wait(10 * MINUTE);
    expect(rig.since().filter((what) => what.startsWith("presence"))).toEqual([notice]);
  }
});

for (const first of ["stands", "unavailable"] as const) {
  test(`rule 14: the first heartbeat answer wins, ${first} first`, () => {
    let state = heartbeatStep(newHeartbeat(), { kind: "up" }, 0, () => 0).heartbeat;
    if (first === "unavailable") state = { ...state, silent: true };
    const answers = {
      stands: { result: "stands" },
      unavailable: { result: "unavailable", retry_after_ms: 20000 },
    } as const;
    state = heartbeatStep(
      state,
      { kind: "answer", beat: 1, answer: answers[first] },
      10,
      () => 0
    ).heartbeat;
    const second = first === "stands" ? "unavailable" : "stands";
    const late = heartbeatStep(
      state,
      { kind: "answer", beat: 1, answer: answers[second] },
      20,
      () => 0
    );
    expect(late.tell).toEqual([]);
    expect(late.heartbeat.againAt).toBe(first === "stands" ? undefined : 20010);
    expect(late.heartbeat.since).toBe(first === "stands" ? undefined : 0);
    expect(heartbeatStep(late.heartbeat, { kind: "time" }, 2009, () => 0).send).toBeUndefined();
    const due = first === "stands" ? 90000 : 20010;
    expect(heartbeatStep(late.heartbeat, { kind: "time" }, due - 1, () => 0).send).toBeUndefined();
    expect(heartbeatStep(late.heartbeat, { kind: "time" }, due, () => 0).send).toEqual({
      beat: 2,
      end: false,
    });
  });
}
