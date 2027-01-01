import { expect, test } from "bun:test";
import { Bench, list, NOW } from "../../test/native/session-judge/cases";
import { atOf, type SessionRequest } from "../../test/native/session-judge/types";

const early = "follows: a follow of a topic that has to wait goes out before its time";
const held = "follows: the end of a topic that has to wait does not go at once";
const again = "follows: a call that was too long goes out again with all that it had";
const beside = "follows: a follow of a call that was too long does not go alone";
const unsaid = "follows: the host hears a refusal that the service did not say to it";
const never = "follows: the host never hears of a refusal";

type Kind = "follow" | "unfollow";

function change(
  names: Partial<Record<"add" | "remove" | "saved", readonly string[]>>
): SessionRequest {
  return {
    verb: "list",
    request: {
      start: false,
      whole: false,
      new_session: false,
      base: { log_id: "log-1", list_seq: 1n, write: list.write },
      add: [],
      remove: [],
      saved: [],
      ...names,
    },
  };
}

function says(b: Bench, ...words: readonly (readonly [Kind, string])[]): void {
  const changes = words.map(([kind, topic], at) => ({
    id: `c${b.host.changes.length + at + 1}`,
    topic,
    kind,
  }));
  b.host = {
    ...b.host,
    at: atOf(list),
    changes: [...b.host.changes, ...changes],
  };
}

const stored = (later?: readonly string[]) => ({
  status: "stored" as const,
  list,
  added: [],
  refused: [],
  ...(later === undefined ? {} : { later: { topics: later, retry_after_ms: 30_000 } }),
});

function waiting(): Bench {
  const b = new Bench();
  b.signed();
  says(b, ["follow", "T"]);
  b.answer(b.send(change({ add: ["T"] })), stored(["T"]));
  return b;
}

test("a newer follow of a topic that waits goes out when the time of the topic is over", () => {
  const b = waiting();
  says(b, ["follow", "T"], ["follow", "U"]);
  b.now = NOW + 29_000;
  b.answer(b.send(change({ add: ["U"] })), stored());
  expect(b.judge.faults).toEqual([]);
  b.send(change({ add: ["T"] }));
  expect(b.judge.faults).toEqual([early]);
  const later = waiting();
  later.now = NOW + 30_000;
  later.send(change({ add: ["T"] }));
  expect(later.judge.faults).toEqual([]);
});

test("the end of a topic that waits goes out at once and ends that wait", () => {
  const b = waiting();
  says(b, ["unfollow", "T"]);
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(held);
  const ended = waiting();
  says(ended, ["unfollow", "T"]);
  ended.answer(ended.send(change({ remove: ["T"] })), stored());
  ended.host = { ...ended.host, changes: [] };
  says(ended, ["follow", "T"]);
  ended.send(change({ add: ["T"] }));
  ended.judge.rests(ended.seen);
  expect(ended.judge.faults).not.toContain(held);
  expect(ended.judge.faults).not.toContain(early);
});

test("several ends that were too long together go out in several calls", () => {
  const b = new Bench();
  b.signed();
  says(b, ["unfollow", "A"], ["unfollow", "B"], ["unfollow", "C"]);
  b.refuse(b.send(change({ remove: ["A", "B", "C"] })), "list_too_large");
  b.answer(b.send(change({ remove: ["A", "B"] })), stored());
  b.answer(b.send(change({ remove: ["C"] })), stored());
  expect(b.judge.faults).toEqual([]);
  const same = new Bench();
  same.signed();
  says(same, ["unfollow", "A"], ["unfollow", "B"]);
  same.refuse(same.send(change({ remove: ["A", "B"] })), "list_too_large");
  same.send(change({ remove: ["A", "B"] }));
  expect(same.judge.faults).toEqual([again]);
});

test("after a call that was too long the ends go first, and then each follow alone", () => {
  const b = new Bench();
  b.signed();
  says(b, ["follow", "A"], ["unfollow", "B"], ["follow", "C"]);
  b.refuse(b.send(change({ add: ["A", "C"], remove: ["B"] })), "list_too_large");
  b.answer(b.send(change({ remove: ["B"] })), stored());
  b.answer(b.send(change({ add: ["A"] })), stored());
  b.answer(b.send(change({ add: ["C"] })), stored());
  expect(b.judge.faults).toEqual([]);
  const both = new Bench();
  both.signed();
  says(both, ["follow", "A"], ["unfollow", "B"], ["follow", "C"]);
  both.refuse(both.send(change({ add: ["A", "C"], remove: ["B"] })), "list_too_large");
  both.send(change({ add: ["A", "C"] }));
  expect(both.judge.faults).toEqual([beside]);
});

test("a follow is told as too long only when it was refused alone, with no saved notice beside it", () => {
  const told = {
    answered: ["c1"],
    refused: [{ topic: "A", reason: "list_too_large" }],
    takenOff: [],
    takenOn: [],
  };
  const beside = new Bench();
  beside.signed();
  says(beside, ["follow", "A"]);
  beside.refuse(beside.send(change({ add: ["A"], saved: ["S"] })), "list_too_large");
  beside.judge.saved(told, beside.host, { ...beside.host, changes: [] });
  expect(beside.judge.faults).toContain(unsaid);
  const alone = new Bench();
  alone.signed();
  says(alone, ["follow", "A"]);
  alone.refuse(alone.send(change({ add: ["A"] })), "list_too_large");
  expect(alone.judge.untold()).toContain(never);
  alone.judge.saved(told, alone.host, { ...alone.host, changes: [] });
  expect(alone.judge.faults).not.toContain(unsaid);
  expect(alone.judge.untold()).not.toContain(never);
});
