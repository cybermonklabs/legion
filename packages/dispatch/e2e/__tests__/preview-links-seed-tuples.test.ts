import { describe, expect, test } from "bun:test";
import { settled, timeLeft } from "@legion/test-fixtures/wait";

import {
  churnUntil,
  parseTimedTuplesLine,
  parseTuplesLine,
  TuplesLog,
} from "../preview-links-seed/tuples";

/**
 * `preview-links-seed/tuples.ts` is what the seeder waits on the preview Job for. This file holds
 * its read of the Job's `PREVIEW-TUPLES` lines, its stop once they reach a target, and its read of
 * those lines by kubectl's time on each, from a stand-in log command of this file's own.
 */

describe("the seeder's tuple writes", () => {
  test("reads the preview Job's PREVIEW-TUPLES lines, and no other", () => {
    expect(parseTuplesLine("PREVIEW-TUPLES ACME-12 4890")).toEqual({
      key: "ACME-12",
      tuples: 4890,
    });
    expect(parseTuplesLine("PREVIEW-TUPLES ACME-12 many")).toBeUndefined();
    expect(parseTuplesLine('time=2026-12-18T12:00:00Z msg="dispatch: request"')).toBeUndefined();
  });

  test("writes rounds until a PREVIEW-TUPLES line reaches the target, stops there, and records what each round wrote", async () => {
    const lines = [
      "PREVIEW-TUPLES ACME-12 1200",
      "PREVIEW-TUPLES ACME-12 3100",
      "PREVIEW-TUPLES ACME-12 5050",
    ];
    const rounds: number[] = [];
    const reached = await churnUntil({
      changeOnce: false,
      nextTuples: async () => parseTuplesLine(lines.shift() ?? "")?.tuples ?? 0,
      rounds: 200,
      target: 4890,
      write: async (round) => {
        rounds.push(round);
        return { removed: round * 50, retargeted: round * 50, written: 200 };
      },
    });
    expect(reached).toEqual({
      before: 1200,
      last: 5050,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 3100, written: 200 },
        { removed: 50, retargeted: 50, tuples: 5050, written: 200 },
      ],
    });
    expect(rounds).toEqual([0, 1]);
    expect(lines).toEqual([]);
  });

  test("stops at its last round where the count never reaches the target", async () => {
    let writes = 0;
    const reached = await churnUntil({
      changeOnce: false,
      nextTuples: async () => 10,
      rounds: 3,
      target: 4890,
      write: async () => {
        writes += 1;
        return { removed: 0, retargeted: 0, written: 200 };
      },
    });
    expect(reached.last).toBe(10);
    expect(reached.rounds).toHaveLength(3);
    expect(writes).toBe(3);
  });

  test("writes no round where the first count read already meets the target and no change is asked", async () => {
    let reads = 0;
    let writes = 0;
    const reached = await churnUntil({
      changeOnce: false,
      nextTuples: async () => {
        reads += 1;
        return 5050;
      },
      rounds: 200,
      target: 4890,
      write: async () => {
        writes += 1;
        return { removed: 0, retargeted: 0, written: 200 };
      },
    });
    expect(reached).toEqual({ before: 5050, last: 5050, rounds: [] });
    expect([reads, writes]).toEqual([1, 0]);
  });

  test("where a change is asked, writes rounds past the target until one removes and retargets links", async () => {
    const writes: number[] = [];
    const reached = await churnUntil({
      changeOnce: true,
      nextTuples: async () => 5050 + writes.length * 150,
      rounds: 200,
      target: 4890,
      write: async (round) => {
        writes.push(round);
        return { removed: round * 50, retargeted: round * 50, written: 200 };
      },
    });
    expect(reached).toEqual({
      before: 5050,
      last: 5350,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 5200, written: 200 },
        { removed: 50, retargeted: 50, tuples: 5350, written: 200 },
      ],
    });
    expect(writes).toEqual([0, 1]);
  });
});

/** A line of the preview's log as `kubectl logs --timestamps` prints it, at second `second` of one
 *  minute. */
function logLine(second: number, tuples: number): string {
  return `2026-12-19T02:03:${String(second).padStart(2, "0")}.352277354Z PREVIEW-TUPLES ACME-170 ${tuples}`;
}

/** One run of the stand-in log command: what it prints, as the test hands it out, and when it
 *  began. */
interface ScriptedRun {
  readonly began: ReturnType<typeof Promise.withResolvers<void>>;
  readonly stream: ReadableStream<Uint8Array>;
  readonly print: ReadableStreamDefaultController<Uint8Array>;
}

/** A stand-in for the command that prints the preview pod's log: each run of it is a `bun` process
 *  that prints what the test hands out as that run, in the order of the runs, and ends when the
 *  test ends that run. TuplesLog starts a run only after the one before it ended and was read, so
 *  a run that began says the run before it was read whole. */
function scriptedLog() {
  const runs: ScriptedRun[] = [];
  const run = (index: number): ScriptedRun => {
    const held = runs[index];
    if (held !== undefined) return held;
    let print: ReadableStreamDefaultController<Uint8Array> | undefined;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        print = controller;
      },
    });
    if (print === undefined) throw new Error("the stream gave no controller");
    const made = { began: Promise.withResolvers<void>(), print, stream };
    runs[index] = made;
    return made;
  };
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      const answered = run(requests);
      requests += 1;
      answered.began.resolve();
      return new Response(answered.stream);
    },
  });
  const encoder = new TextEncoder();
  return {
    command: [
      process.execPath,
      "-e",
      `const answer = await fetch(${JSON.stringify(server.url.href)}); for await (const chunk of answer.body) process.stdout.write(chunk);`,
    ],
    /** Run `index`, counted from 1, prints `lines`, and ends unless it is a follow. */
    print(index: number, lines: readonly string[], { follow = false } = {}): void {
      const { print } = run(index - 1);
      print.enqueue(encoder.encode(lines.map((line) => `${line}\n`).join("")));
      if (!follow) print.close();
    },
    began: (index: number): Promise<void> =>
      settled(`run ${index} of the log command`, run(index - 1).began.promise),
    stop: (): void => {
      server.stop(true);
    },
  };
}

describe("the seeder's read of the preview's log", () => {
  test("reads the time kubectl prints before each line, and refuses a PREVIEW-TUPLES line with none", () => {
    expect(
      parseTimedTuplesLine("2026-12-19T02:03:43.352277354Z PREVIEW-TUPLES ACME-138 0")
    ).toEqual({ at: "2026-12-19T02:03:43.352277354Z", key: "ACME-138", tuples: 0 });
    expect(
      parseTimedTuplesLine(
        '2026-12-19T02:03:43.352277354Z time=2026-12-19T02:03:43Z msg="dispatch: request"'
      )
    ).toBeUndefined();
    expect(parseTimedTuplesLine("")).toBeUndefined();
    expect(() => parseTimedTuplesLine("PREVIEW-TUPLES ACME-138 0")).toThrow("--timestamps");
  });

  test("a run that prints fewer copies of a line than an earlier run printed, as after the kubelet rotated the log, still reads the later line after them", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1910), logLine(44, 1910), logLine(45, 1910)]);
      expect(await log.next("ACME-170", timeLeft())).toBe(1910);
      await scripted.began(2);
      const next = log.next("ACME-170", timeLeft());
      scripted.print(2, [logLine(45, 1910), logLine(46, 1910)]);
      expect(await next).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("a run that prints the whole log again reads none of its earlier lines again", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1900)]);
      expect(await log.next("ACME-170", timeLeft())).toBe(1900);
      const next = log.next("ACME-170", timeLeft());
      scripted.print(2, [logLine(43, 1900)]);
      await scripted.began(3);
      scripted.print(3, [logLine(43, 1900), logLine(44, 1910)]);
      // Had the second run's copy counted, the read would have answered its 1900.
      expect(await next).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("a run that prints only the lines after a time, as --since does, reads a count that did not move", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1910)]);
      expect(await log.next("ACME-170", timeLeft())).toBe(1910);
      const next = log.next("ACME-170", timeLeft());
      scripted.print(2, [logLine(50, 1910)]);
      expect(await next).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("one long run, as a follow is, reads each line as it comes", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1900)], { follow: true });
      expect(await log.next("ACME-170", timeLeft())).toBe(1900);
      const second = log.next("ACME-170", timeLeft());
      scripted.print(1, [logLine(50, 1910)], { follow: true });
      expect(await second).toBe(1910);
      const third = log.next("ACME-170", timeLeft());
      scripted.print(1, [logLine(57, 1910)]);
      expect(await third).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("a log printed without kubectl's times is refused, naming --timestamps", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, ["PREVIEW-TUPLES ACME-170 1910"]);
      await expect(log.next("ACME-170", timeLeft())).rejects.toThrow("--timestamps");
    } finally {
      log.stop();
      scripted.stop();
    }
  });
});
