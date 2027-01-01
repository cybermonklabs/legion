import { describe, expect, test } from "bun:test";
import * as fs from "node:fs";
import * as promises from "node:fs/promises";
import { join } from "node:path";
import * as timersPromises from "node:timers/promises";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createEnvoyClient, type SubscribeInput } from "../src/transport";
import {
  createScheduler,
  currentProcess,
  type Scheduler,
  scheduledFileSystem,
  scheduledFileWatch,
  scheduledTimers,
  seededDraw,
} from "./harness-scheduler";
import { createListenerModel, UNFOLLOW_APPLIED_WITHIN_MS } from "./listener-model";

const RealDate = Date;

const BASE = "http://listener.test";
const SESSION = "ses_scheduled";

const scratch = temporaryDirectories("harness-scheduler");

const native = { ...promises };

const subscription = (topic: string): SubscribeInput => ({
  sessionID: SESSION,
  directory: "/work",
  topics: [topic],
  port: 0,
  title: "scheduled",
  driving: true,
  delivery: { consumer: true, epoch: "epoch-1" },
  plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
  transcriptSources: { kind: "none" },
});

const SUBSCRIBE_REQUEST: RequestInit = {
  method: "POST",
  body: JSON.stringify({ session_id: SESSION, topics: [] }),
};

const idsOf = (scheduler: Scheduler, kind: string): string[] =>
  scheduler
    .choices()
    .filter((choice) => choice.kind === kind)
    .map(({ id }) => id);

describe("the harness scheduler", () => {
  test("a process's timer fires only once virtual time is advanced past it and the timer is taken, and a lagged process's timer reads that process's lagged clock", async () => {
    const scheduler = createScheduler({ seed: 7 });
    try {
      const start = scheduler.now();
      const ontime = scheduler.start("ontime");
      const lagging = scheduler.start("lagging", { offset: -400 });
      const fired: (readonly [string, number])[] = [];
      for (const process of [ontime, lagging]) {
        process.run(() => {
          setTimeout(() => fired.push([process.name, Date.now() - start]), 1_000);
        });
      }
      await scheduler.settle();
      const unadvanced = { fired: [...fired], timers: idsOf(scheduler, "timer") };
      await scheduler.advance(999);
      const shortOfDue = { fired: [...fired], timers: idsOf(scheduler, "timer") };
      await scheduler.advance(1);
      const due = idsOf(scheduler, "timer");
      for (const id of due) await scheduler.take(id);

      expect({
        unadvanced,
        shortOfDue,
        due,
        fired,
        clocks: [scheduler.now() - start, ontime.now() - start, lagging.now() - start],
      }).toEqual({
        unadvanced: { fired: [], timers: [] },
        shortOfDue: { fired: [], timers: [] },
        due: ["timer:ontime:1", "timer:lagging:1"],
        fired: [
          ["ontime", 1_000],
          ["lagging", 600],
        ],
        clocks: [1_000, 1_000, 600],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("node:timers/promises in a process waits on that process's virtual time, settle waits for an immediate of its, an abort ends one, and outside every process they stay real", async () => {
    const scheduler = createScheduler({ seed: 7 });
    const timers = scheduledTimers({ ...timersPromises });
    try {
      const start = scheduler.now();
      const process = scheduler.start("p");
      const done: (readonly [string, number])[] = [];
      const aborted = new AbortController();
      let abortedWith: unknown;
      process.run(() => {
        void timers
          .setTimeout(1_000, "delay")
          .then((value) => done.push([value, Date.now() - start]));
        void timers.setImmediate("turn").then((value) => done.push([value, Date.now() - start]));
        void timers.setTimeout(500, "never", { signal: aborted.signal }).catch((error: unknown) => {
          abortedWith = error instanceof Error ? [error.name, error.cause] : error;
        });
      });
      await scheduler.settle();
      const settled = [...done];
      aborted.abort("stopped");
      await scheduler.settle();
      const pending = idsOf(scheduler, "timer");
      await scheduler.advance(1_000);
      for (const id of idsOf(scheduler, "timer")) await scheduler.take(id);
      const outside = await timers.setImmediate("immediate");

      expect({ settled, abortedWith, pending, done, outside }).toEqual({
        settled: [["turn", 0]],
        abortedWith: ["AbortError", "stopped"],
        pending: [],
        done: [
          ["turn", 0],
          ["delay", 1_000],
        ],
        outside: "immediate",
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("an interval and an attempt deadline of one process come due one at a time, in due order, as virtual time is advanced to each", async () => {
    const scheduler = createScheduler({ seed: 7 });
    try {
      const start = scheduler.now();
      const process = scheduler.start("p");
      const ran: string[] = [];
      process.run(() => {
        setInterval(() => ran.push(`interval ${Date.now() - start}`), 300);
        AbortSignal.timeout(500).addEventListener("abort", (event) => {
          const signal = event.target as AbortSignal;
          ran.push(`timeout ${Date.now() - start} ${(signal.reason as DOMException).name}`);
        });
      });
      await scheduler.settle();
      const taken: string[] = [];
      while (ran.length < 3) {
        const next = scheduler.choices().find(({ kind }) => kind === "timer" || kind === "advance");
        if (next === undefined) break;
        taken.push(next.id);
        await scheduler.take(next.id);
      }

      expect({ taken, ran }).toEqual({
        taken: ["advance:300", "timer:p:1", "advance:200", "timer:p:2", "advance:100", "timer:p:1"],
        ran: ["interval 300", "timeout 500 TimeoutError", "interval 600"],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("a drain ends once its virtual time has passed, with a rare timer behind a frequent one taken each time it was due, and says so when a limit of steps ended it first", async () => {
    const drained = async (everyMs: number) => {
      const scheduler = createScheduler({ seed: 7 });
      try {
        const start = scheduler.now();
        const process = scheduler.start("p");
        const beats: number[] = [];
        process.run(() => {
          setInterval(() => undefined, everyMs);
          setInterval(() => beats.push(Date.now() - start), 60_000);
        });
        const ended = await scheduler.drain(120_001);
        return { ended, beats, passed: scheduler.now() - start };
      } finally {
        scheduler.uninstall();
      }
    };

    expect(await drained(250)).toEqual({ ended: true, beats: [60_000, 120_000], passed: 120_001 });
    expect(await drained(1)).toMatchObject({ ended: false, beats: [] });
  });

  test("settle returns while a process's listener call is held, and only after the process's chains of microtasks, immediates and file reads have run to their ends", async () => {
    const listener = createListenerModel();
    const scheduler = createScheduler({ seed: 1, listener });
    try {
      const file = join(scratch(), "read.txt");
      await native.writeFile(file, "read through the scheduler");
      const files = scheduledFileSystem(native);
      const process = scheduler.start("p");
      scheduler.hold(({ op }) => op === "subscribe", "before-apply");
      const ended: string[] = [];
      let answered = false;
      void process
        .run(() => scheduler.fetchFor(process)(`${BASE}/v1/interests/subscribe`, SUBSCRIBE_REQUEST))
        .then(() => {
          answered = true;
        });
      void process.run(async () => {
        for (let step = 0; step < 10_000; step += 1) await Promise.resolve();
        ended.push("microtasks");
      });
      void process.run(async () => {
        for (let step = 0; step < 3; step += 1) {
          const turned = Promise.withResolvers<void>();
          setImmediate(turned.resolve);
          await turned.promise;
        }
        ended.push("immediates");
      });
      void process.run(async () => {
        ended.push(await files.readFile(file, "utf8"));
      });

      await scheduler.settle();

      expect({
        ended: [...ended].sort(),
        answered,
        calls: idsOf(scheduler, "call"),
        held: listener.log().map(({ held, holdEnd }) => [held, holdEnd]),
      }).toEqual({
        ended: ["immediates", "microtasks", "read through the scheduler"],
        answered: false,
        calls: ["call:p:0:release", "call:p:0:fail", "call:p:0:drop"],
        held: [["before-apply", undefined]],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("a file write the scheduler gates waits for its choice, which settle does not take", async () => {
    const scheduler = createScheduler({ seed: 1 });
    try {
      const directory = scratch();
      const files = scheduledFileSystem(native, (name, args) =>
        name === "rename" ? `commit ${String(args[1]).slice(directory.length + 1)}` : undefined
      );
      const process = scheduler.start("p");
      const done: string[] = [];
      void process.run(async () => {
        await files.writeFile(join(directory, "state.tmp"), "state");
        await files.rename(join(directory, "state.tmp"), join(directory, "state.json"));
        done.push("committed");
      });
      await scheduler.settle();
      const parked = {
        done: [...done],
        writes: scheduler.choices().filter(({ kind }) => kind === "write"),
        files: (await native.readdir(directory)).sort(),
      };
      await scheduler.take("write:p:1");

      expect({
        parked,
        done,
        files: (await native.readdir(directory)).sort(),
      }).toEqual({
        parked: {
          done: [],
          writes: [{ id: "write:p:1", kind: "write", process: "p", what: "commit state.json" }],
          files: ["state.tmp"],
        },
        done: ["committed"],
        files: ["state.json"],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("the same schedule replayed on a fresh scheduler gives the same arrival log, row, sends, clock reads and random draws, byte for byte", async () => {
    const play = async (seed: number, replay?: readonly string[]) => {
      const listener = createListenerModel();
      const scheduler = createScheduler({ seed, listener });
      try {
        const reads: unknown[] = [];
        const ends: string[] = [];
        scheduler.hold(() => true, "before-apply");
        for (const [name, offset] of [
          ["p1", 1_000],
          ["p2", 2_000],
        ] as const) {
          const process = scheduler.start(name, { offset });
          const client = createEnvoyClient({
            baseUrl: BASE,
            fetch: scheduler.fetchFor(process),
            retryDraw: process.random,
            retryDelayMs: 100,
            timeoutMs: 1_000,
          });
          const topic = `notifications.team.${name}`;
          const ending =
            (what: string) =>
            (outcome: unknown): void => {
              ends.push(`${name} ${what} ${outcome instanceof Error ? outcome.name : "answered"}`);
            };
          scheduler.event(`${name}:follow`, () =>
            process.run(() =>
              client.subscribe(subscription(topic)).then(ending("follow"), ending("follow"))
            )
          );
          scheduler.event(`${name}:unfollow`, () =>
            process.run(() =>
              client
                .unsubscribe({ sessionID: SESSION, topics: [topic] })
                .then(ending("unfollow"), ending("unfollow"))
            )
          );
          scheduler.event(`${name}:read`, () =>
            process.run(() => {
              reads.push([name, Date.now(), crypto.randomUUID(), Math.random()]);
            })
          );
        }
        if (replay === undefined) {
          const draw = seededDraw(seed, "choices");
          for (let step = 0; step < 40; step += 1) {
            const enabled = scheduler.choices().filter(({ kind }) => kind !== "kill");
            const choice = enabled[Math.floor(draw() * enabled.length)];
            if (choice === undefined) break;
            await scheduler.take(choice.id);
          }
        } else {
          for (const id of replay) await scheduler.take(id);
        }
        return {
          schedule: scheduler.schedule(),
          log: JSON.stringify(listener.log()),
          row: JSON.stringify(listener.row(SESSION)),
          sends: JSON.stringify(scheduler.sends()),
          reads: JSON.stringify(reads),
          ends: JSON.stringify(ends),
        };
      } finally {
        scheduler.uninstall();
      }
    };

    const first = await play(12);
    const second = await play(12, first.schedule.taken);
    const third = await play(12, first.schedule.taken);

    expect({ second, third }).toEqual({ second: first, third: first });
    expect({
      seed: first.schedule.seed,
      steps: first.schedule.taken.length,
      kinds: [...new Set(first.schedule.taken.map((id) => id.split(":")[0]))].sort(),
    }).toEqual({
      seed: 12,
      steps: 40,
      kinds: ["advance", "call", "p1", "p2", "timer"],
    });
  });

  test("a kill outside quiescence is refused, and a kill at quiescence freezes the process: its timers, frames and held call never reach it, while the listener still applies that call", async () => {
    const listener = createListenerModel();
    const scheduler = createScheduler({ seed: 3, listener });
    try {
      const doomed = scheduler.start("doomed");
      const living = scheduler.start("living");
      scheduler.hold(({ process }) => process === "doomed", "before-apply");
      const ran: string[] = [];
      for (const process of [doomed, living]) {
        process.run(() => {
          setTimeout(() => ran.push(`${process.name} timer`), 100);
        });
      }
      void doomed
        .run(() => scheduler.fetchFor(doomed)(`${BASE}/v1/interests/subscribe`, SUBSCRIBE_REQUEST))
        .then(() => ran.push("doomed answer"));
      const refusedBeforeSettle = (() => {
        try {
          scheduler.kill(doomed);
          return "killed";
        } catch (error) {
          return String(error);
        }
      })();
      await scheduler.settle();
      scheduler.kill(doomed);
      await scheduler.take("call:doomed:0:release");
      for (const process of [doomed, living]) {
        process.frame("notifications.envoy.deliver.ses_kill", "a frame", () =>
          ran.push(`${process.name} frame`)
        );
      }
      await scheduler.advance(100);
      const enabled = scheduler
        .choices()
        .filter(({ kind }) => kind === "frame" || kind === "timer");
      for (const { id } of enabled) await scheduler.take(id);

      expect({
        refusedBeforeSettle,
        enabled: enabled.map(({ id }) => id),
        ran,
        alive: [doomed.alive(), living.alive()],
        applied: listener.log().map(({ appliedAt, end }) => [appliedAt, end]),
      }).toEqual({
        refusedBeforeSettle:
          "Error: the scheduler refuses to kill doomed: it is not quiescent, since doomed ran after the last settle",
        enabled: ["frame:living:1", "timer:living:1"],
        ran: ["living frame", "living timer"],
        alive: [false, true],
        applied: [[1, "killed"]],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("a call held before the apply, released, and held again after the apply counts as held at each hold, so settle returns with the second hold's choices enabled", async () => {
    const listener = createListenerModel();
    const scheduler = createScheduler({ seed: 1, listener });
    try {
      const process = scheduler.start("p");
      scheduler.hold(({ op }) => op === "subscribe", "before-apply");
      scheduler.hold(({ op }) => op === "subscribe", "after-apply");
      let answered = false;
      void process
        .run(() => scheduler.fetchFor(process)(`${BASE}/v1/interests/subscribe`, SUBSCRIBE_REQUEST))
        .then(() => {
          answered = true;
        });
      await scheduler.settle();
      const atFirstHold = idsOf(scheduler, "call");
      await scheduler.take("call:p:0:release");
      const atSecondHold = {
        calls: idsOf(scheduler, "call"),
        held: listener.log().map(({ held, holdEnd, appliedAt }) => [held, holdEnd, appliedAt]),
        answered,
      };
      await scheduler.take("call:p:0:release");

      expect({
        atFirstHold,
        atSecondHold,
        answered,
        ends: listener.log().map(({ held, holdEnd, end }) => [held, holdEnd, end]),
      }).toEqual({
        atFirstHold: ["call:p:0:release", "call:p:0:fail", "call:p:0:drop"],
        atSecondHold: {
          calls: ["call:p:0:release", "call:p:0:fail", "call:p:0:drop"],
          held: [["after-apply", undefined, 1]],
          answered: false,
        },
        answered: true,
        ends: [["after-apply", "released", "answered"]],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("an unfollow that its client gave up can still be released, which applies it, until the listener's bound after it arrived and not later", async () => {
    const at = async (sinceArrival: number) => {
      const listener = createListenerModel({ age: "older" });
      const scheduler = createScheduler({ seed: 1, listener });
      try {
        const topic = "notifications.team.late";
        listener.seedRow(SESSION, [topic]);
        const process = scheduler.start("p");
        scheduler.hold(({ op }) => op === "unsubscribe", "before-apply");
        let ended: unknown;
        void process.run(() =>
          scheduler
            .fetchFor(process)(`${BASE}/v1/interests/unsubscribe`, {
              method: "POST",
              body: JSON.stringify({ session_id: SESSION, topics: [topic] }),
              signal: AbortSignal.timeout(5_000),
            })
            .catch((error: Error) => {
              ended = error.name;
            })
        );
        await scheduler.advance(5_000);
        await scheduler.take("timer:p:1");
        await scheduler.advance(sinceArrival - 5_000);
        const calls = idsOf(scheduler, "call");
        for (const id of calls) await scheduler.take(id);
        return { ended, calls, row: listener.row(SESSION) };
      } finally {
        scheduler.uninstall();
      }
    };

    expect({
      atTheBound: await at(UNFOLLOW_APPLIED_WITHIN_MS.older),
      after: await at(UNFOLLOW_APPLIED_WITHIN_MS.older + 1),
    }).toEqual({
      atTheBound: { ended: "TimeoutError", calls: ["call:p:0:release"], row: { topics: [] } },
      after: {
        ended: "TimeoutError",
        calls: [],
        row: { topics: ["notifications.team.late"] },
      },
    });
  });

  test("an action that is not enabled, a negative advance and a second scheduler are refused, each naming what it needs", async () => {
    const scheduler = createScheduler({ seed: 5 });
    try {
      scheduler.start("p");
      const refusal = async (act: () => unknown): Promise<string> => {
        try {
          await act();
          return "accepted";
        } catch (error) {
          return String(error);
        }
      };

      expect({
        unknown: await refusal(() => scheduler.take("timer:p:9")),
        negative: await refusal(() => scheduler.advance(-1)),
        second: await refusal(() => createScheduler({ seed: 6 })),
        twice: await refusal(() => scheduler.start("p")),
      }).toEqual({
        unknown: "Error: timer:p:9 is not an enabled action; enabled: kill:p",
        negative: "RangeError: virtual time moves forward by whole milliseconds, not -1",
        second: "Error: a scheduler is already installed: uninstall it before creating another",
        twice: "Error: the scheduler already has a process named p",
      });
    } finally {
      scheduler.uninstall();
    }
  });
});

describe("the harness scheduler's clock and file polls", () => {
  test("new Date() in a process reads that process's virtual clock and outside every process the base virtual clock, while a date built from a time, a runtime-made date's instanceof and the constructor after uninstall are unchanged", async () => {
    const scheduler = createScheduler({ seed: 7 });
    let inside: unknown;
    let outside: unknown;
    try {
      const start = scheduler.now();
      const lagging = scheduler.start("lagging", { offset: -400 });
      await scheduler.advance(1_000);
      inside = lagging.run(() => ({
        constructed: new Date().toISOString(),
        called: Date() === new RealDate(start + 600).toString(),
        fromTime: new Date(5).getTime(),
        fromParts: new Date(2026, 0, 1).getTime() === new RealDate(2026, 0, 1).getTime(),
        runtimeMade: fs.statSync(".").mtime instanceof Date,
        ownMade: new Date() instanceof RealDate,
      }));
      outside = new Date().toISOString();
    } finally {
      scheduler.uninstall();
    }

    expect({ inside, outside, restored: Date === RealDate }).toEqual({
      inside: {
        constructed: "2026-01-01T00:00:00.600Z",
        called: true,
        fromTime: 5,
        fromParts: true,
        runtimeMade: true,
        ownMade: true,
      },
      outside: "2026-01-01T00:00:01.000Z",
      restored: true,
    });
  });

  test("a process's watchFile poll is a timer choice of that process: it comes due at its interval, calls the listener in the process only when the file's stat changed, stops at unwatchFile, and dies with a killed process", async () => {
    const scheduler = createScheduler({ seed: 7 });
    try {
      const directory = scratch();
      const polled = scheduledFileWatch(fs);
      const watcher = scheduler.start("watcher");
      const other = scheduler.start("other");
      const watched = join(directory, "watched");
      const otherFile = join(directory, "other");
      const seen: string[] = [];
      const heard = (current: fs.Stats, previous: fs.Stats): void => {
        seen.push(
          `${currentProcess()?.name} heard ino ${previous.ino === 0 ? 0 : "set"} -> ${current.ino === 0 ? 0 : "set"}`
        );
      };
      watcher.run(() => polled.watchFile(watched, { interval: 250 }, heard));
      other.run(() => polled.watchFile(otherFile, { interval: 250 }, heard));
      await scheduler.settle();
      const armed = idsOf(scheduler, "timer");
      fs.writeFileSync(watched, "ses_b\n");
      await scheduler.advance(250);
      const due = scheduler
        .choices()
        .filter(({ kind }) => kind === "timer")
        .map(({ id, what }) => [id, what.replace(directory, "<dir>")]);
      await scheduler.take("timer:other:1");
      const afterOther = [...seen];
      await scheduler.take("timer:watcher:1");
      const afterWatcher = [...seen];
      await scheduler.advance(250);
      await scheduler.take(
        idsOf(scheduler, "timer").find((id) => id.startsWith("timer:watcher:")) ?? "no poll"
      );
      const unchanged = [...seen];
      watcher.run(() => polled.unwatchFile(watched, heard));
      await scheduler.settle();
      scheduler.kill(other);
      fs.writeFileSync(otherFile, "ses_c\n");

      expect({
        armed,
        due,
        afterOther,
        afterWatcher,
        unchanged,
        left: scheduler.choices().filter(({ kind }) => kind === "timer" || kind === "advance"),
      }).toEqual({
        armed: [],
        due: [
          ["timer:watcher:1", "watchFile <dir>/watched due at 250"],
          ["timer:other:1", "watchFile <dir>/other due at 250"],
        ],
        afterOther: [],
        afterWatcher: ["watcher heard ino 0 -> set"],
        unchanged: ["watcher heard ino 0 -> set"],
        left: [],
      });
    } finally {
      scheduler.uninstall();
    }
  });

  test("a process's role claims and role reads reach the listener model beside its interest calls, and its other routes reach the process's own answer", async () => {
    const listener = createListenerModel();
    const scheduler = createScheduler({ seed: 7, listener });
    try {
      listener.seedRow(SESSION, []);
      const process = scheduler.start("p");
      const fetch = scheduler.fetchFor(process, async () => Response.json({ answered: "own" }));
      const answers = await scheduler.settled(
        "the calls",
        process.run(async () => {
          const claimed = await fetch(`${BASE}/v1/roles/set`, {
            method: "POST",
            body: JSON.stringify({ session_id: SESSION, role: "_.reviewer" }),
          });
          const read = await fetch(`${BASE}/v1/roles/reviewer`);
          const deleted = await fetch(`${BASE}/v1/sessions/${SESSION}`, { method: "DELETE" });
          return [claimed.status, read.status, await deleted.json()];
        })
      );

      expect({
        answers,
        ops: listener.log().map(({ op, route }) => [op, route]),
        holder: listener.roleClaim("reviewer")?.holder,
      }).toEqual({
        answers: [200, 200, { answered: "own" }],
        ops: [
          ["claim", "POST /v1/roles/set"],
          ["role", "GET /v1/roles/reviewer"],
        ],
        holder: SESSION,
      });
    } finally {
      scheduler.uninstall();
    }
  });
});
