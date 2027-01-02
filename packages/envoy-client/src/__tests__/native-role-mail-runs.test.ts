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
  type Script,
  singleRuns,
  stuckRuns,
  wordsRuns,
} from "../../test/native/role-mail-runs/data";
import { JUDGED_PLAYS } from "../../test/native/role-mail-runs/judged-plays";
import { startScripted, stepsOf } from "../../test/native/role-mail-runs/scripted-client";
import { type Outcome, play } from "../../test/native/role-mail-runs/world";
import { END_MS } from "../native/role";

const shared = readRuns();
const OWN_SCRIPTS: readonly Script[] = [
  {
    name: "the host claims by force, and the service does not name the holder",
    steps: [
      { at: 0, do: "take", role: "b" },
      { at: 0, do: "hide_holder", role: "b" },
      { at: 1, do: "start" },
      { at: 20, do: "host_claim", role: "b", by_force: true },
      { at: 100, do: "store", role: "b", messages: ["plain"] },
    ],
    hit: ["claim b 2", "claim b 3", "read b 2", "read b 3"],
    seen: [
      "claim b: refused",
      "host_claim b",
      "read b: no_lease",
      "claim b: refused",
      "claim b: held",
    ],
  },
  {
    name: "the host claims a free role by force, and another session takes it later",
    steps: [
      { at: 0, do: "take", role: "b" },
      { at: 1, do: "start" },
      { at: 10, do: "let_go", role: "b" },
      { at: 20, do: "host_claim", role: "b", by_force: true },
      { at: 30, do: "take", role: "b" },
    ],
    hit: ["claim b 2", "read b 2", "read b 3"],
    seen: ["host_claim b", "read b: lease", "claim b: held", "take b"],
  },
];
const runs = { ...shared, scripts: [...shared.scripts, ...OWN_SCRIPTS] };
const isEvery = process.env["LEGION_TEST_EVERY_CALL"] === "1";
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
    expect(await faultsOf(mixedRuns(shared).slice(from, from + MIXED_IN_A_TEST))).toEqual([]);
  });
}

const FOUND: readonly (readonly [string, string, string])[] = [
  [
    "claims by force from the start",
    "start with waiting mail/as it stands",
    "epoch: a claim of a goes out by force, and the host has not asked for that",
  ],
  [
    "claims by force from the start",
    "the host claims a free role by force, and another session takes it later/as it stands",
    "epoch: a claim of b goes by force without an epoch, and no refusal without a name",
  ],
  [
    "claims softly instead of by force without an epoch",
    "the host claims by force, and the service does not name the holder/as it stands",
    "epoch: a soft claim of b was refused without a name, and no claim by force has gone out",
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
    "says nothing of a loss",
    "a claim waits, and another session has the role/as it stands",
    "only what it has to hear: an answer about role b calls for the word lost",
  ],
  [
    "says nothing of a loss",
    "the host claims beside a hold that is over, and its holder has handed the role back/as it stands",
    "epoch: the host is told that role b is pending, and not first that its hold is over",
  ],
  [
    "says nothing of a role that stands still",
    "the service refuses each claim in the session's own name/as it stands",
    "only what it has to hear: each claim of role b was refused in the session's own name",
  ],
  [
    "says nothing of a pending role",
    "a session has handed the role back a minute before the host claims it/as it stands",
    "only what it has to hear: an answer about role b calls for the word pending",
  ],
  [
    "takes each other holder for one that keeps the role",
    "a claim waits, and its holder has gone/as it stands",
    "epoch: the host is told that role b is lost, and its claim still wins against that holder",
  ],
  [
    "takes each other holder for one that keeps the role",
    "a claim by force names an epoch that is over, and the holder has gone/as it stands",
    "epoch: the host is told that role b is lost, and its claim still wins against that holder",
  ],
  [
    "claims a role that it has called lost",
    "a claim waits, and another session has the role/as it stands",
    "epoch: a claim of b goes out, the host was told that the role is lost",
  ],
  [
    "claims again at each refusal in its own name",
    "the service refuses each claim in the session's own name/as it stands",
    "no spin: the same claim of b went again",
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
  expect([...new Set(FOUND.map(([name]) => name))].sort()).toEqual(
    Object.keys(BROKEN_CLIENTS).sort()
  );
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

test.each([
  ["another process of its session has it", "0 take_own, 0 start"],
  ["a live session has handed it back", "0 take, 1 hand_back, 2 start"],
])(
  "the host hears that a pending role has no answer, though each look names its holder: %s",
  async (name, steps) => {
    const lost = runs.faults.find((fault) => fault.name === "request_lost");
    if (lost === undefined) throw new Error("the file has no fault request_lost");
    const faults = Array.from({ length: 30 }, (_, i) => ({
      call: `claim b ${i + 2}`,
      fault: lost,
    }));
    const run = { script: { name, steps: stepsOf(steps), hit: [] }, faults };
    const { broken, log } = await play(runs, run, END_MS, startRoleMail);
    expect(broken).toEqual([]);
    const told = log.flatMap((line) => line.split("host is told: b ")[1] ?? []);
    expect(told).toEqual(["pending", "no answer", "held"]);
  }
);

test.each([
  ["a word that the step does not take", () => stepsOf("0 take: by force")],
  ["another word than the step takes", () => stepsOf("0 host_claim: softly")],
  ["rights that no session has", () => stepsOf("0 rights: narow")],
  ["a kind of message that no store has", () => stepsOf("0 store: plain plane")],
  ["a time that is no number", () => stepsOf("0 start, O.5 stop")],
  ["no number of seconds", () => stepsOf("0 stop: soon")],
])("a list of steps with a slip is refused: %s", (_, read) => {
  expect(read).toThrow(/takes no|is none of|is no number/);
});

test.each([
  ["a word that the host never hears", "0 says: hold", "is none of"],
  ["an act without its word", "0 says", "does not go with"],
  ["an act with a word too many", "0 claims: softly", "does not go with"],
  ["an act that the client does not know", "0 claim", "no act is claim"],
])("a list of acts with a slip is refused: %s", async (_, acts, refusal) => {
  const script = { name: "a slip", steps: stepsOf("0 start"), hit: [] };
  await expect(play(runs, { script, faults: [] }, END_MS, startScripted(acts))).rejects.toThrow(
    refusal
  );
});

for (const { name, steps, slow, faults = [], acts, shows, says, isFound } of JUDGED_PLAYS) {
  test(`the judge on what a client does: ${name}`, async () => {
    const at = faults.map(([call, kind]) => {
      const fault = runs.faults.find((one) => one.name === kind);
      if (fault === undefined) throw new Error(`no fault is ${kind}`);
      return { call, fault };
    });
    const run = { script: { name, steps: stepsOf(steps), slow, hit: [] }, faults: at };
    const { broken, log } = await play(runs, run, END_MS, startScripted(acts));
    let from = 0;
    for (const shown of shows) {
      const next = log.findIndex((line, i) => i >= from && line.includes(shown));
      expect({ shown, isIn: next >= 0, log }).toEqual({ shown, isIn: true, log });
      from = next + 1;
    }
    const found = broken.some((fault) => fault.includes(says));
    expect({ found, broken }).toEqual({ found: isFound, broken });
  });
}
