import { expect, test } from "bun:test";
import { decodeHeartbeatAnswer, decodeSessionReceiptRequest } from "@legion/contracts/envoy-native";
import { BROKEN_CLIENTS } from "../../test/native/session-mail-runs/broken-clients";
import type { StartSessionRunClient } from "../../test/native/session-mail-runs/client";
import { BEGIN_MS } from "../../test/native/session-mail-runs/clock";
import type { Script } from "../../test/native/session-mail-runs/data";
import { faultPlays, nameOf, readRuns, scriptOf } from "../../test/native/session-mail-runs/data";
import { judgeOf } from "../../test/native/session-mail-runs/judge";
import { SESSION } from "../../test/native/session-mail-runs/messages";
import { playRun } from "../../test/native/session-mail-runs/play";
import { startRightClient } from "../../test/native/session-mail-runs/right-client";
import { FLAWS, MORE_FLAWS } from "../../test/native/session-mail-runs/right-client/flaws";

const FAULT_STEP = 977;

const runs = readRuns();

for (const [index, script] of runs.scripts.entries()) {
  test(`${script.name}: as it stands`, async () => {
    const plain = await playRun(runs, { script, draw: "shortest" }, startRightClient, judgeOf());
    expect(plain.findings).toEqual([]);
    const other = await playRun(runs, { script, draw: "longest" }, startRightClient, judgeOf());
    expect(other.findings).toEqual([]);
  });

  if (index % 12 !== 0) continue;
  test(`${script.name}: with one of its faults`, async () => {
    const { reached } = await playRun(
      runs,
      { script, draw: "shortest" },
      startRightClient,
      judgeOf()
    );
    const plays = faultPlays(runs, script, "shortest", reached);
    const play = plays[(index * FAULT_STEP) % plays.length];
    if (play === undefined) throw new Error(`${script.name} reaches no fault`);
    const { findings } = await playRun(runs, play, startRightClient, judgeOf());
    expect({ play: nameOf(play), findings }).toEqual({ play: nameOf(play), findings: [] });
  });
}

test("each statement of the file has its broken clients, and a play in which it alone finds one", () => {
  const statements = Object.keys(runs.statements);
  expect(Object.keys(FLAWS)).toEqual(statements);
  const alone = BROKEN_CLIENTS.filter(({ isAlone }) => isAlone);
  expect(new Set<string>(alone.map(({ statement }) => statement))).toEqual(new Set(statements));
  const namesOf = (all: Readonly<Record<string, readonly string[]>>) =>
    Object.entries(all).flatMap(([statement, flaws]) =>
      flaws.map((flaw) => `${statement}: ${flaw}`)
    );
  const named = [...namesOf(FLAWS), ...namesOf(MORE_FLAWS)];
  const played = BROKEN_CLIENTS.map(({ statement, flaw }) => `${statement}: ${flaw}`);
  expect(new Set(played)).toEqual(new Set(named));
});

test("each half of a statement finds a broken client", () => {
  const found = new Set(BROKEN_CLIENTS.map(({ statement, half }) => `${statement}, ${half}`));
  const halves = Object.keys(runs.statements).flatMap((one) => [
    `${one}, must not`,
    `${one}, has to`,
  ]);
  expect(halves.filter((half) => !found.has(half))).toEqual(["one at a time, has to"]);
});

for (const { statement, half, flaw, script, fault, isAlone } of BROKEN_CLIENTS) {
  test(`${statement}, ${half}: a client that ${flaw}`, async () => {
    const play = { script: scriptOf(runs, script), draw: "shortest", fault } as const;
    const start: StartSessionRunClient = (outside, from) => startRightClient(outside, from, flaw);
    const { findings } = await playRun(runs, play, start, judgeOf());
    expect(findings).toContainEqual(expect.objectContaining({ statement, half }));
    const without = await playRun(runs, play, start, judgeOf(statement));
    expect(without.findings.map((one) => one.statement)).not.toContain(statement);
    if (isAlone) expect(without.findings).toEqual([]);
  });
}

test("a run gives the same events each time", async () => {
  for (const [script, draw] of [
    ["put off", 7],
    ["topics", 8],
    ["the service is away", 9],
  ] as const) {
    const play = { script: scriptOf(runs, script), draw };
    const logOf = async () => {
      const { log } = await playRun(runs, play, startRightClient, judgeOf(), { keepsLog: true });
      return log;
    };
    const log = await logOf();
    expect(log.length).toBeGreaterThan(0);
    expect(await logOf()).toEqual(log);
  }
});

test("a place receipt leaves an unsaved gap pending across a crash", async () => {
  const script: Script = {
    name: "a copy is receipted before the gap is saved",
    why: "the gap stays in the service record until a receipt names it",
    steps: [
      { at: 0, do: "start" },
      { at: 1, do: "live", works: false },
      { at: 2, do: "store", kinds: ["gap", "plain"] },
      { at: 3, do: "live", works: true },
      { at: 4, do: "store", kinds: ["plain"] },
      { at: 5, do: "crash" },
    ],
  };
  const gapTimes: number[] = [];
  const receipts: { at: number; seq: bigint | undefined; gaps: number }[] = [];
  const start: StartSessionRunClient = (outside, from) =>
    startRightClient(
      {
        ...outside,
        give: (given) => {
          if (given.item.kind === "gap") gapTimes.push(outside.clock.now() - BEGIN_MS);
          return outside.give(given);
        },
        call: (call, answer) => {
          if (call.verb === "receipt") {
            const request = decodeSessionReceiptRequest(call.body);
            receipts.push({
              at: outside.clock.now() - BEGIN_MS,
              seq: request.places.get(SESSION)?.seq,
              gaps: request.gaps.length,
            });
          }
          outside.call(call, answer);
        },
      },
      from
    );
  const result = await playRun(
    runs,
    { script, draw: "shortest", fault: { fault: "host_waits", target: "give", nth: 1 } },
    start,
    judgeOf()
  );
  expect(result.findings).toEqual([]);
  expect(gapTimes).toHaveLength(2);
  expect(gapTimes[0]).toBeLessThan(5_000);
  expect(gapTimes[1]).toBeGreaterThanOrEqual(8_000);
  expect(receipts.filter(({ at }) => at < 5_000)).toContainEqual({
    at: expect.any(Number),
    seq: 43n,
    gaps: 0,
  });
  expect(receipts.some(({ at, gaps }) => at >= 8_000 && gaps > 0)).toBe(true);
});

test("a heartbeat removal may be told before the first list, once", async () => {
  const script: Script = {
    name: "an early heartbeat names a removal",
    why: "the first list must not repeat a removal that the host has already saved",
    steps: [
      { at: -0.2, do: "other_program", follow: ["T1"] },
      { at: -0.1, do: "taken_off", topic: "T1" },
      { at: -0.05, do: "host_has", no_list: true },
      { at: 0, do: "start" },
    ],
  };
  const told = new Set<string>();
  const notices: string[] = [];
  const start: StartSessionRunClient = (outside, from) =>
    startRightClient(
      {
        ...outside,
        call: (call, answer) =>
          outside.call(call, (body) => {
            if (call.verb === "heartbeat") {
              const response = decodeHeartbeatAnswer(body);
              const mail = "result" in response ? response.result.mail : undefined;
              if (mail?.state === "known") {
                const takenOff = [...mail.taken_off].flatMap(([reason, topics]) =>
                  topics.filter((topic) => !told.has(topic)).map((topic) => ({ topic, reason }))
                );
                for (const { topic } of takenOff) {
                  told.add(topic);
                  notices.push(topic);
                }
                if (takenOff.length > 0)
                  outside.save({ answered: [], refused: [], takenOff, takenOn: [] }, () => {});
              }
            }
            answer(body);
          }),
        save: (news, done) =>
          outside.save(
            { ...news, takenOff: news.takenOff.filter(({ topic }) => !told.has(topic)) },
            done
          ),
      },
      from
    );
  const result = await playRun(
    runs,
    { script, draw: "shortest", fault: { fault: "answer_late", target: "list", nth: 1 } },
    start,
    judgeOf()
  );
  expect(result.findings).toEqual([]);
  expect(notices).toEqual(["notifications.dispatch.issue.ACME.ACME-1.>"]);
});
