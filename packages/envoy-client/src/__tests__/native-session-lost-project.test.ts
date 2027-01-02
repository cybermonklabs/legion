import { expect, test } from "bun:test";
import type { SessionGivenCopy, SessionMailCopy } from "@legion/contracts/envoy-native";
import { A, after, mailOf, pageOf } from "../../test/native/replaced-bench";
import {
  ack,
  comes,
  copy,
  currentReceipt,
  messages,
  page,
  type Rig,
  session,
} from "../../test/native/session-bench";
import {
  both,
  Disk,
  gone,
  HOUR,
  ofOps,
  onlyOps,
  ready,
  removal,
} from "../../test/native/session-lost-bench";
import { signIns, wish } from "../../test/native/session-rights-bench";
import { finishedGiven } from "../native/given-again";

const isReceiptOut = (rig: Rig) => rig.state.attempts.some(({ kind }) => kind === "receipt");
function confirmed(rig: Rig): bigint | undefined {
  while (isReceiptOut(rig)) ack(rig);
  return rig.state.mailbox.answered?.seq;
}
const listOf = (rig: Rig) => rig.last("list").request.request;
const numbered = (from: number, to: number, of: (seq: number) => ReturnType<typeof copy>) =>
  Array.from({ length: to - from + 1 }, (_, at) => of(from + at));
const alone = { start: false, whole: false, add: [], remove: [], saved: [] };

const sixteenOpen = [copy(1), copy(2), ...numbered(3, 16, ofOps)];
const behind = [...numbered(17, 19, (seq) => copy(seq)), ofOps(20)];

function isFull(disk: Disk): Rig {
  const rig = ready(disk.start(both, 10 * HOUR), [...sixteenOpen, ...behind]);
  expect(messages(rig)).toHaveLength(16);
  return rig;
}

function othersGoOn(rig: Rig): void {
  rig.word("m1", "handled");
  for (let seq = 3; seq <= 16; seq++) rig.word(`m${seq}`, "handled");
  rig.advance(rig.now + 6_000);
  expect(messages(rig).slice(16)).toEqual(["m20"]);
  rig.word("m20", "handled");
}

test("RI3: a live word while 16 are open takes the project away at once, and all other mail goes on", () => {
  const disk = new Disk();
  const rig = isFull(disk);
  comes(rig, removal(21, { first_at: 9 * HOUR }));
  expect(gone(rig)).toEqual(["ACME"]);
  othersGoOn(rig.word("m2", "not-now"));
  expect(confirmed(rig)).toBe(1n);
  disk.save(rig);
  expect(disk.lines).toEqual([{ kind: "project-lost", project: "ACME", since: 9 * HOUR }]);
  expect(signIns(rig)).toBe(1);
  disk.signsIn(rig, onlyOps);
  ready(rig, [ofOps(20), removal(21, { before: 20n })]);
  expect(confirmed(rig)).toBe(21n);
  expect([gone(rig), disk.lines.length, signIns(rig)]).toEqual([["ACME"], 1, 1]);
});

test("RI3: without the word, a sign-in that lacks the project does the same", () => {
  const disk = new Disk();
  const rig = isFull(disk);
  rig.now = 11 * HOUR;
  rig.event({ kind: "rights", under: onlyOps }).event({ kind: "up", under: onlyOps }).run();
  expect(gone(rig)).toEqual(["ACME"]);
  disk.stores(rig.word("m2", "not-now"));
  ready(rig, [...numbered(3, 16, ofOps), ofOps(20)]);
  othersGoOn(rig);
  expect(confirmed(rig)).toBe(20n);
  expect(disk.lines).toEqual([{ kind: "project-lost", project: "ACME", since: 11 * HOUR }]);
  expect(gone(rig)).toEqual(["ACME"]);
});

test("RI4: a closed word behind an open message does nothing, also after a restart", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 10 * HOUR));
  comes(rig, removal(2));
  disk.save(rig);
  disk.signsIn(rig);
  expect(signIns(rig)).toBe(1);
  ready(reconnectAs(rig), [copy(1), removal(2)]);
  const next = ready(disk.start(both, 11 * HOUR), [copy(1), removal(2)]);
  for (const one of [rig, next]) {
    expect(messages(one)).toEqual(["m1"]);
    one.word("m1", "handled");
    expect(confirmed(one)).toBe(2n);
  }
  expect([signIns(rig), signIns(next), gone(next), disk.lines.length]).toEqual([1, 0, [], 2]);
});

const reconnectAs = (rig: Rig): Rig =>
  rig.event({ kind: "down" }).event({ kind: "up", under: both }).run();

test("RI4: a closed word that waits for the save of the record is read once", () => {
  const disk = new Disk();
  const before = ready(disk.start(both, 10 * HOUR));
  comes(before, removal(2));
  disk.save(before);
  disk.signsIn(before);
  disk.canSave = false;
  const rig = ready(disk.start(onlyOps, 11 * HOUR), [removal(2)]);
  expect([rig.calls("mail").length, confirmed(rig)]).toEqual([1, undefined]);
  disk.canSave = true;
  disk.save(rig);
  expect([rig.calls("mail").length, confirmed(rig)]).toEqual([1, 2n]);
});

test("RI6: with the same rights the list goes once more, and what was dropped is read again", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 10 * HOUR), [copy(1), copy(2)]);
  comes(rig, removal(3, { first_at: 9 * HOUR }));
  rig.word("m1", "handled").word("m2", "not-now");
  confirmed(rig);
  disk.save(rig);
  rig.now = 11 * HOUR;
  rig.event({ kind: "signed-in-again" }).run();
  expect(listOf(rig)).toMatchObject({ ...alone, base: { list_seq: 1n } });
  const reads = rig.calls("mail").length;
  disk.stores(rig);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  const read = rig.last("mail").request;
  expect(read.verb === "mail" && read.request.after).toEqual(new Map());
  ready(rig, [copy(2), removal(3), copy(4)]);
  expect(messages(rig)).toEqual(["m1", "m2", "m2", "m4"]);
  expect(disk.lines).toEqual([
    { kind: "project-lost", project: "ACME", since: 9 * HOUR },
    { kind: "project-back", project: "ACME", since: 9 * HOUR, until: 11 * HOUR },
  ]);
});

test("RI7: a word in the mailbox of a replaced session is confirmed, and takes nothing from its reader", () => {
  const rig = after({ [A]: { status: "taken" } });
  const word = { kind: "project_removed" } as const;
  rig.answer("mail", pageOf({ [A]: 1, [session]: 1 }, [mailOf(A, 1, word), copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
  rig.word("m1", "handled");
  expect(currentReceipt(rig).places.get(A)?.seq).toBe(1n);
  expect([gone(rig), signIns(rig)]).toEqual([[], 0]);
});

test("RI10: a word after rights that lack the project signs in once more, and tells nothing again", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 10 * HOUR));
  rig.event({ kind: "rights", under: onlyOps }).event({ kind: "up", under: onlyOps }).run();
  ready(disk.stores(rig), [removal(1)]);
  disk.save(rig);
  disk.signsIn(rig);
  ready(rig.event({ kind: "down" }).event({ kind: "up", under: onlyOps }).run(), [removal(1)]);
  disk.save(rig);
  rig.advance(11 * HOUR);
  expect([signIns(rig), gone(rig), disk.lines.length]).toEqual([1, ["ACME"], 1]);
});

test("RI11: a loss that is saved before a crash ends with the sign-in two hours later", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 10 * HOUR));
  comes(rig, removal(1, { first_at: 10 * HOUR }));
  disk.save(rig);
  disk.signsIn(rig, onlyOps);
  disk.start(both, 12 * HOUR);
  expect(disk.lines.slice(1)).toEqual([
    { kind: "project-back", project: "ACME", since: 10 * HOUR, until: 12 * HOUR },
  ]);
});

const low = (seq: number, hour: number) => removal(seq, { first_at: hour * HOUR });

test("RI12: an unseen word below the first list takes nothing, and ends at its own fresh sign-in", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 12 * HOUR, 900n), [copy(1), low(2, 10), copy(3)]);
  expect([messages(rig), gone(rig), signIns(rig)]).toEqual([["m1", "m3"], [], 0]);
  disk.save(rig);
  expect(signIns(rig)).toBe(1);
  rig.now = 12 * HOUR + 1;
  disk.signsIn(rig);
  expect(disk.lines).toEqual([
    { kind: "project-back", project: "ACME", since: 10 * HOUR, until: 12 * HOUR + 1 },
  ]);
  expect(gone(rig)).toEqual([]);
});

test("RI12: an unseen word that comes after the return extends the interval that was told", () => {
  const disk = new Disk();
  disk.start(both, 9 * HOUR, 900n);
  disk.start(onlyOps, 12 * HOUR);
  const rig = ready(disk.start(both, 15 * HOUR), [low(1, 10)]);
  disk.save(rig);
  rig.now = 16 * HOUR;
  disk.signsIn(rig);
  expect(disk.lines).toEqual([
    { kind: "project-lost", project: "ACME", since: 12 * HOUR },
    { kind: "project-back", project: "ACME", since: 12 * HOUR, until: 15 * HOUR },
    { kind: "project-back", project: "ACME", since: 10 * HOUR, until: 16 * HOUR },
  ]);
});

test("RI12: a closed interval that covers an unseen word does not settle it", () => {
  const disk = new Disk();
  disk.start(both, 9 * HOUR, 900n);
  disk.start(onlyOps, 12 * HOUR);
  const rig = ready(disk.start(both, 15 * HOUR), [low(1, 14)]);
  disk.save(rig);
  disk.signsIn(rig, onlyOps);
  expect(disk.lines.at(-1)).toMatchObject({ kind: "project-lost", project: "ACME" });
  expect(gone(rig)).toEqual(["ACME"]);
});

test("RI13: a fresh token that lacks the project reports the loss of a low word once", () => {
  const disk = new Disk();
  const mail = [copy(1), low(2, 10), ...numbered(3, 20, (seq) => copy(seq))];
  const rig = ready(disk.start(both, 12 * HOUR, 900n), mail);
  const given = messages(rig).length;
  rig.event({ kind: "down" }).event({ kind: "up", under: both }).run();
  ready(rig, mail);
  disk.save(rig);
  expect([gone(rig), signIns(rig)]).toEqual([[], 1]);
  disk.signsIn(rig, onlyOps);
  ready(rig, [low(2, 10)]);
  for (const id of messages(rig)) rig.word(id, "not-now");
  ready(rig, [low(2, 10)]);
  expect(confirmed(rig)).toBe(2n);
  rig.advance(13 * HOUR);
  expect(messages(rig)).toHaveLength(given);
  expect([gone(rig), signIns(rig)]).toEqual([["ACME"], 1]);
  expect(disk.lines).toEqual([{ kind: "project-lost", project: "ACME", since: 10 * HOUR }]);
});

test("RI15: a crash while the loss, the return or a longer interval is saved hides none of them", () => {
  const disk = new Disk();
  const crashes = (run: () => void) => {
    disk.canSave = false;
    run();
    disk.canSave = true;
  };
  disk.start(both, 9 * HOUR, 900n);
  crashes(() => disk.start(onlyOps, 10 * HOUR));
  disk.start(onlyOps, 11 * HOUR);
  crashes(() => disk.start(both, 12 * HOUR));
  const rig = ready(disk.start(both, 13 * HOUR), [low(1, 8)]);
  disk.save(rig);
  crashes(() => disk.signsIn(rig));
  disk.start(both, 14 * HOUR);
  expect(disk.lines).toEqual([
    { kind: "project-lost", project: "ACME", since: 11 * HOUR },
    { kind: "project-back", project: "ACME", since: 11 * HOUR, until: 13 * HOUR },
    { kind: "project-back", project: "ACME", since: 8 * HOUR, until: 14 * HOUR },
  ]);
});

test("RI16: two low words of a page share one sign-in, and one that went out before their save settles neither", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 12 * HOUR, 900n), [low(1, 10), low(2, 13)]);
  rig.event(wish).run();
  disk.stores(rig);
  expect([signIns(rig), disk.lines]).toEqual([1, []]);
  disk.signsIn(rig);
  rig.advance(13 * HOUR);
  expect(signIns(rig)).toBe(1);
  expect(disk.lines).toEqual([
    { kind: "project-back", project: "ACME", since: 10 * HOUR, until: 12 * HOUR },
  ]);
});

test("RI16: a word that a crash left open is settled by the next start, also with a clock behind it", () => {
  const disk = new Disk();
  disk.save(ready(disk.start(both, 12 * HOUR, 900n), [low(1, 13)]));
  const rig = ready(disk.start(both, 12 * HOUR + 5), [low(1, 13)]);
  disk.save(rig);
  expect(signIns(rig)).toBe(0);
  expect(disk.lines).toEqual([
    { kind: "project-back", project: "ACME", since: 13 * HOUR, until: 12 * HOUR + 5 },
  ]);
});

test("RI16: a fresh list with a lower number does not lower the number from which a word acts", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 12 * HOUR, 900n), [low(1, 10)]);
  disk.save(rig);
  disk.listSeq = 10n;
  disk.signsIn(rig);
  ready(reconnectAs(rig), [copy(2), removal(3, { first_at: 11 * HOUR })]);
  expect(gone(rig)).toEqual([]);
});

test("RI16: an open whole list stays as it is under the fresh token, and asks the host nothing again", () => {
  const disk = new Disk();
  const rig = ready(disk.start(both, 12 * HOUR, 900n), [low(1, 10)]);
  disk.save(rig);
  rig.event(wish).run().answer("list", { status: "no_list", last_write: null });
  disk.save(rig);
  const whole = listOf(rig);
  const { call } = rig.last("list");
  expect(whole).toMatchObject({ whole: true, start: true });
  rig.event({ kind: "signed-in-again" }).run();
  expect(rig.advance(rig.now + 12_000).last("list").call).toBeGreaterThan(call);
  expect(listOf(rig)).toEqual(whole);
  disk.stores(rig);
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  expect(disk.lines).toMatchObject([{ kind: "project-back", since: 10 * HOUR }]);
});

test("RI18: a word in a page that a recovery drops acts at once, and the rest waits for the first page", () => {
  const disk = new Disk();
  const held = [ofOps(1), copy(2), copy(3), copy(4), ofOps(5)];
  const rig = disk.start(both, 10 * HOUR).answer("mail", page(held, 5n, { more: true }));
  for (const { message_id } of held) rig.word(message_id, "not-now");
  const { record } = disk;
  disk.canSave = false;
  rig.event(wish).run().answer("list", { status: "no_list", last_write: null });
  ready(rig, [removal(6, { first_at: 9 * HOUR })]);
  expect(gone(rig)).toEqual(["ACME"]);
  rig.advance(rig.now + 6_000);
  expect(messages(rig).slice(5)).toEqual(["m1", "m5"]);
  rig.word("m1", "handled").word("m5", "handled");
  expect([confirmed(rig), signIns(rig), disk.record]).toEqual([1n, 0, record]);
  disk.canSave = true;
  disk.save(rig);
  ready(disk.stores(rig), [...held.slice(1, 4), removal(6, { first_at: 9 * HOUR, before: 4n })]);
  disk.save(rig);
  expect(disk.lines).toEqual([{ kind: "project-lost", project: "ACME", since: 9 * HOUR }]);
  expect(signIns(rig)).toBe(1);
  ready(disk.signsIn(rig, onlyOps), [removal(6, { before: 5n })]);
  expect(confirmed(rig)).toBe(6n);
  expect([messages(rig).length, gone(rig)]).toEqual([7, ["ACME"]]);
});

test("RI18: where the first page does not bring the word again, it counts all the same", () => {
  const disk = new Disk();
  const rig = disk.start(both, 10 * HOUR).answer("mail", page([copy(1)], 1n, { more: true }));
  rig.event(wish).run().answer("list", { status: "no_list", last_write: null });
  ready(rig, [removal(2, { first_at: 9 * HOUR })]);
  disk.save(rig);
  disk.stores(rig).answer("mail", page([copy(1)], 2n));
  disk.save(rig);
  expect(signIns(rig)).toBe(1);
  disk.stores(rig);
  disk.signsIn(rig);
  expect(disk.lines).toMatchObject([
    { kind: "project-lost", project: "ACME", since: 9 * HOUR },
    { kind: "project-back", project: "ACME", since: 9 * HOUR },
  ]);
  comes(rig, copy(3, { before: 2n, list_seq: disk.listSeq }));
  expect(messages(rig).at(-1)).toBe("m3");
});

test("mail given again of a lost project does not show, and comes once the project is back", () => {
  const givenAgain = (one: SessionMailCopy) => ({ ...one, given_at: 1_000 }) as SessionGivenCopy;
  const given_again = [givenAgain(copy(1)), givenAgain(ofOps(2))];
  const shown = (rig: Rig) =>
    rig.given().flatMap(({ item }) => (item.kind === "message" ? [item.mail.message_id] : []));
  const disk = new Disk();
  const rig = disk.start(both, 10 * HOUR);
  rig.answer("mail", page([], 2n, { given_again }));
  expect(shown(rig)).toEqual(["m1", "m2"]);
  rig.word("m1", "not-now").word("m2", "handled");
  comes(rig, removal(3, { before: 2n }));
  rig.advance(rig.now + 10_000);
  disk.save(rig);
  expect([gone(rig), shown(rig)]).toEqual([["ACME"], ["m1", "m2"]]);
  reconnectAs(rig).answer("mail", page([], 3n, { given_again }));
  rig.advance(rig.now + 10_000);
  expect(shown(rig)).toEqual(["m1", "m2"]);
  disk.signsIn(rig, both);
  rig.answer("mail", page([], 3n, { given_again }));
  expect(shown(rig)).toEqual(["m1", "m2", "m1"]);
  expect(finishedGiven(rig.state.again)).toEqual([]);
  rig.word("m1", "handled");
  expect(finishedGiven(rig.state.again)).toMatchObject([{ seq: 2n }]);
});

test("a host that gives no record of projects hears the loss at once, and the return without times", () => {
  const disk = new Disk();
  disk.record = undefined;
  const rig = ready(disk.start(both, 10 * HOUR), [copy(1), ofOps(2)]);
  rig.event({ kind: "rights", under: onlyOps }).event({ kind: "up", under: onlyOps }).run();
  expect(gone(rig)).toEqual(["ACME"]);
  rig.word("m1", "not-now");
  ready(disk.stores(rig), [ofOps(2)]);
  rig.event({ kind: "rights", under: both }).event({ kind: "up", under: both }).run();
  disk.stores(rig);
  expect(disk.lines).toEqual([{ kind: "mail-may-be-missing" }]);
});

test("RI18: a word in a dropped page keeps a loss open that an older word told", () => {
  const disk = new Disk();
  const rig = disk.start(both, 10 * HOUR).answer("mail", page([copy(1)], 1n, { more: true }));
  comes(rig, removal(2, { first_at: 8 * HOUR }));
  disk.save(rig);
  rig.event({ kind: "signed-in-again" }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  disk.save(rig);
  ready(rig, [removal(6, { first_at: 9 * HOUR })]);
  ready(disk.stores(rig), [copy(7)]);
  disk.save(rig);
  expect(disk.lines).toEqual([{ kind: "project-lost", project: "ACME", since: 8 * HOUR }]);
  expect(messages(rig)).toEqual(["m1"]);
  disk.signsIn(rig);
  ready(rig, [copy(7)]);
  expect(disk.lines.slice(1)).toMatchObject([{ kind: "project-back", since: 8 * HOUR }]);
  expect(messages(rig)).toEqual(["m1", "m7"]);
});

test("RI18: a word in a dropped page keeps a loss open that the service's list told", () => {
  const disk = new Disk();
  const rig = disk.start(both, 10 * HOUR).answer("mail", page([copy(1)], 1n, { more: true }));
  const lacks = { projects: ["ACME"], others: false };
  rig.event(wish).run().answer("list", { status: "no_list", last_write: null, lacks });
  disk.save(rig);
  ready(rig, [removal(6, { first_at: 9 * HOUR })]);
  disk.stores(rig);
  expect(disk.lines).toEqual([]);
});

test("RI18: a page of an earlier connection takes no project away", () => {
  const disk = new Disk();
  const rig = disk.start(both, 10 * HOUR);
  const { call } = rig.last("mail");
  reconnectAs(rig)
    .event({
      kind: "answer",
      call,
      answer: { request_id: `${call}`, result: page([removal(1)]) },
    })
    .run();
  expect([gone(rig), signIns(rig)]).toEqual([[], 0]);
});
