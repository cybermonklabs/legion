import { expect, test } from "bun:test";
import { startRoleMail } from "../../test/native/role-mail-runs/client";
import {
  asTheyStand,
  mixedRuns,
  nameOf,
  type Run,
  readRuns,
  singleRuns,
  stuckRuns,
} from "../../test/native/role-mail-runs/data";
import { play } from "../../test/native/role-mail-runs/world";
import { LET_GO_MS } from "../native/role";

const runs = readRuns();

async function faultsOf(list: readonly Run[]): Promise<string[]> {
  const faults: string[] = [];
  for (const run of list) {
    const { broken } = await play(runs, run, LET_GO_MS, startRoleMail);
    if (broken[0] !== undefined) faults.push(`${nameOf(run)}: ${broken[0]}`);
  }
  return faults;
}

function answersIn(text: string): string[] {
  return text.split(", ").flatMap((part) => {
    const space = part.indexOf(" ");
    const [first = "", last = first] = part.slice(0, space).split("-");
    const word = part.slice(space);
    if (first === "gap") return [`gap${word}`];
    const [from, to] = [Number(first.slice(1)), Number(last.slice(1))];
    return Array.from({ length: to - from + 1 }, (_, i) => `${first[0]}${from + i}${word}`);
  });
}

for (const run of asTheyStand(runs)) {
  test(`${run.script.name}: as it stands`, async () => {
    const { broken, host } = await play(runs, run, LET_GO_MS, startRoleMail);
    expect(broken).toEqual([]);
    for (const l of ["a", "b"] as const) {
      const said = run.script.host?.[l];
      if (said !== undefined) expect(host[l]).toEqual(answersIn(said));
    }
  });
}

for (const { name } of runs.scripts) {
  test(`${name}: each fault at each call`, async () => {
    const list = singleRuns(runs).filter(({ script }) => script.name === name);
    expect(list.length).toBeGreaterThan(0);
    expect(await faultsOf(list)).toEqual([]);
  });
}

test("a kind of call that is never answered", async () => {
  expect(await faultsOf(stuckRuns(runs))).toEqual([]);
});

const MIXED_IN_A_TEST = 100;
for (let from = 0; from < runs.mixed.runs; from += MIXED_IN_A_TEST) {
  test(`several faults in one run, from run ${from}`, async () => {
    expect(await faultsOf(mixedRuns(runs).slice(from, from + MIXED_IN_A_TEST))).toEqual([]);
  });
}
