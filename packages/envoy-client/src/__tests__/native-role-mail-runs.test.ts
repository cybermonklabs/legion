import { expect, test } from "bun:test";
import { startRoleMail } from "../../test/native/role-mail-runs/client";
import {
  asTheyStand,
  everyRun,
  mixedRuns,
  nameOf,
  type Run,
  readRuns,
  singleRuns,
  stuckRuns,
  wordsRuns,
} from "../../test/native/role-mail-runs/data";
import { type Outcome, play } from "../../test/native/role-mail-runs/world";
import { END_MS } from "../native/role";

const runs = readRuns();
const isEvery = process.env.LEGION_TEST_EVERY_CALL === "1";
const singles = isEvery ? everyRun : singleRuns;

async function plainOf(name: string): Promise<Outcome> {
  const [run] = asTheyStand(runs).filter(({ script }) => script.name === name);
  if (run === undefined) throw new Error(`the file has no script ${name}`);
  return play(runs, run, END_MS, startRoleMail);
}

const eventsOf = ({ log }: Outcome) => log.filter((line) => !line.includes(" fault: ")).join("\n");

async function faultsOf(list: readonly Run[], plain?: Outcome): Promise<string[]> {
  const faults: string[] = [];
  const events = plain && eventsOf(plain);
  for (const run of list) {
    const outcome = await play(runs, run, END_MS, startRoleMail);
    const [first] = outcome.broken;
    if (first !== undefined) faults.push(`${nameOf(run)}: ${first}`);
    const isTwice = run.faults.some(({ fault }) => fault.name === "request_twice");
    if (events !== undefined && !isTwice && eventsOf(outcome) === events) {
      faults.push(`${nameOf(run)}: the fault changes nothing in this run`);
    }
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
    const { broken, host } = await play(runs, run, END_MS, startRoleMail);
    expect(broken).toEqual([]);
    for (const l of ["a", "b"] as const) {
      const said = run.script.host?.[l];
      if (said !== undefined) expect(host[l]).toEqual(answersIn(said));
    }
  });
}

for (const { name } of runs.scripts) {
  test(`${name}: each fault at each call`, async () => {
    const plain = await plainOf(name);
    const calls = new Map([[name, plain.calls]]);
    const list = singles(runs, calls).filter(({ script }) => script.name === name);
    expect(list.length).toBeGreaterThan(0);
    expect(await faultsOf(list, plain)).toEqual([]);
  });
}

test("a kind of call that is never answered", async () => {
  expect(await faultsOf(stuckRuns(runs))).toEqual([]);
});

const { starts, plays, every } = runs.words;
for (const start of starts) {
  for (const one of isEvery ? [...plays, ...every] : plays) {
    test(`${start.name}: ${one.words} words and ${one.events} events in every order`, async () => {
      const list = await wordsRuns(runs, one, start, async (script) => {
        const { calls } = await play(runs, { script, faults: [] }, END_MS, startRoleMail);
        return calls;
      });
      expect(list.length).toBeGreaterThan(0);
      expect(await faultsOf(list)).toEqual([]);
    });
  }
}

const MIXED_IN_A_TEST = 100;
for (let from = 0; from < runs.mixed.runs; from += MIXED_IN_A_TEST) {
  test(`several faults in one run, from run ${from}`, async () => {
    expect(await faultsOf(mixedRuns(runs).slice(from, from + MIXED_IN_A_TEST))).toEqual([]);
  });
}
