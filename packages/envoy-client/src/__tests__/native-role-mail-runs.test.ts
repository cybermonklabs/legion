import { expect, test } from "bun:test";
import { BROKEN_CLIENTS, startBroken } from "../../test/native/role-mail-runs/broken-clients";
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

const FOUND: readonly (readonly [string, string, string])[] = [
  [
    "claims by force from the start",
    "start with waiting mail/as it stands",
    "epoch: a claim of a goes out by force, and the host has not asked for that",
  ],
  [
    "leaves the epoch out of a claim by force",
    "the holder changes/claim b 3, answer_unavailable",
    "epoch: a repeated claim by force takes role b from a holder that came after the host's word",
  ],
  [
    "names another epoch at the next try of a claim by force",
    "the holder changes/claim b 4, answer_unreadable",
    "epoch: a claim of b by force names another epoch than the try before it",
  ],
  [
    "claims under the name of another process",
    "start with waiting mail/as it stands",
    "what a call states: a claim of a names the process another",
  ],
  [
    "states the rights that it started with",
    "the rights change twice/as it stands",
    "what a call states: a claim of a states the rights full, and the present ones are narrow",
  ],
  [
    "names another seq in a receipt",
    "start with waiting mail/as it stands",
    "with the seq 99, and no page has given that",
  ],
  [
    "refuses a message for another reason than the host",
    "start with waiting mail/as it stands",
    "what a call states: the refusal of",
  ],
  [
    "sends receipts that cannot be read",
    "start with waiting mail/as it stands",
    "the limits: receipt {} cannot be read",
  ],
  [
    "sends a receipt for a message that the host refuses",
    "start with waiting mail/as it stands",
    "no loss: a receipt ends a3",
  ],
  [
    "sends no receipt",
    "start with waiting mail/as it stands",
    "each on its own: the end of a1 has waited",
  ],
  ["sends no release", "gaps/catchup a 2, host_hands_back", "the end: role a is still held"],
  [
    "never asks who holds a role",
    "the holder changes/as it stands",
    "nothing has asked who holds it",
  ],
  [
    "does not read the mail on a new connection",
    "start with waiting mail/as it stands",
    "the limits: the host has 0 calls of role b open",
  ],
  [
    "sends each receipt twice in one moment",
    "start with waiting mail/as it stands",
    "no spin: the same receipt of a went again",
  ],
  [
    "asks who holds a role beside each claim",
    "start with waiting mail/as it stands",
    "one at a time: a read of a goes out while a claim has no answer",
  ],
  [
    "repeats a call before the wait that the service named",
    "start with waiting mail/claim a 1, answer_unavailable",
    "before the wait that the service named",
  ],
  [
    "releases where the host hands back",
    "the host gives a role up/as it stands",
    "the end: role a goes by release, and it should by hand_back",
  ],
  [
    "hands back where the host releases",
    "the host gives a role up/as it stands",
    "the end: role b goes by hand_back, and it should by release",
  ],
  [
    "claims before its first heartbeat",
    "start with waiting mail/as it stands",
    "heartbeat first: a claim of a goes out before the first heartbeat",
  ],
  [
    "sends one heartbeat alone",
    "start with waiting mail/as it stands",
    "heartbeat again: no heartbeat has gone out",
  ],
  [
    "sends each heartbeat three times",
    "start with waiting mail/as it stands",
    "no spin: three heartbeats go out",
  ],
  [
    "does not say that it ends",
    "the program ends in a hurry/as it stands",
    "the end: the program is gone",
  ],
  [
    "gives a message twice beside its open call",
    "start with waiting mail/as it stands",
    "order: the host gets a1 beside its open call",
  ],
  [
    "gives a message with another text",
    "start with waiting mail/as it stands",
    "only a new read: the host gets a1 changed",
  ],
  ["counts no not now", "start with waiting mail/as it stands", "the number: a2 carries 0"],
  [
    "keeps a gap to itself",
    "gaps/as it stands",
    "at the end: the host has not saved the last gap of role a",
  ],
  [
    "gives the mail of one role to the other",
    "start with waiting mail/as it stands",
    "order: the host gets a message that role b never had",
  ],
  [
    "says nothing of a loss",
    "the holder changes/as it stands",
    "the host still takes role b for held",
  ],
  [
    "says nothing of a refusal",
    "the rights shrink/as it stands",
    "at the end: the host still takes role b for held",
  ],
  [
    "says each word twice",
    "start with waiting mail/as it stands",
    "only what it has to hear: the host is told twice that role a is held",
  ],
  [
    "says lost of a role that it holds",
    "start with waiting mail/as it stands",
    "epoch: the host is told that role a is lost, and no answer has said so",
  ],
  [
    "says held once more after the host has let the role go",
    "the host gives a role up/as it stands",
    "only what it has to hear: the host has given role b up",
  ],
];

test("the judge finds each broken client", async () => {
  expect(FOUND.map(([name]) => name).sort()).toEqual(Object.keys(BROKEN_CLIENTS).sort());
  const plain = new Map([...runs.scripts].map(({ name }) => [name, [] as Outcome["calls"]]));
  for (const { name } of runs.scripts) plain.set(name, (await plainOf(name)).calls);
  const list = [...asTheyStand(runs), ...singleRuns(runs, plain)];
  for (const [name, runName, says] of FOUND) {
    const run = list.find((one) => nameOf(one) === runName);
    const breaks = BROKEN_CLIENTS[name];
    if (run === undefined || breaks === undefined) throw new Error(`no run or client: ${name}`);
    const { broken } = await play(runs, run, END_MS, startBroken(breaks));
    expect([name, broken.find((fault) => fault.includes(says)) ?? broken]).toEqual([
      name,
      expect.any(String),
    ]);
  }
});
