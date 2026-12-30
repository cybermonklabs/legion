import { expect, test } from "bun:test";
import { BROKEN_CLIENTS } from "../../test/native/session-mail-runs/broken-clients";
import type { StartSessionRunClient } from "../../test/native/session-mail-runs/client";
import { faultPlays, nameOf, readRuns, scriptOf } from "../../test/native/session-mail-runs/data";
import { judgeOf } from "../../test/native/session-mail-runs/judge";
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

  if (index % 2 !== 0) continue;
  test(`${script.name}: with one of its faults`, async () => {
    const { reached } = await playRun(runs, { script, draw: "shortest" }, startRightClient, judgeOf());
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
    Object.entries(all).flatMap(([statement, flaws]) => flaws.map((flaw) => `${statement}: ${flaw}`));
  const named = [...namesOf(FLAWS), ...namesOf(MORE_FLAWS)];
  const played = BROKEN_CLIENTS.map(({ statement, flaw }) => `${statement}: ${flaw}`);
  expect(new Set(played)).toEqual(new Set(named));
});

test("each half of a statement finds a broken client", () => {
  const found = new Set(BROKEN_CLIENTS.map(({ statement, half }) => `${statement}, ${half}`));
  const halves = Object.keys(runs.statements).flatMap((one) => [`${one}, must not`, `${one}, has to`]);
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
