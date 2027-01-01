import { expect, test } from "bun:test";
import {
  beat,
  comes,
  copy,
  gap,
  known,
  list,
  messages,
  page,
  type Rig,
  type RigOptions,
  STORED,
  saves,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";

const listOf = (list_seq: bigint) => ({ ...list, log_id: "l1", list_seq, topics: ["T"] });
const changedTo = (list_seq: bigint, rest: object = {}) => ({
  status: "changed",
  context_id: "c",
  list: listOf(list_seq),
  ...rest,
});
const noList = (last_write: string | null) => ({ status: "no_list", last_write });
const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
const first = { changes: [], isNew: false };
const fresh = { changes: [], isNew: true };

const words = ({ saved }: SessionRecord) =>
  saved.flatMap(({ knewList }) => (knewList === undefined ? [] : [knewList]));
const fails = (rig: Rig): Rig =>
  rig.event({ kind: "save-failed", id: rig.state.saving?.id ?? 0 }).run();

interface Row {
  readonly name: string;
  readonly start: RigOptions;
  readonly answer: object;
  readonly word?: boolean;
  readonly beside?: object;
}

const rows: readonly Row[] = [
  {
    name: "a list that Envoy knew",
    start: first,
    answer: changedTo(11n),
    word: true,
    beside: { list: { at: { listSeq: 11n } } },
  },
  {
    name: "a list that Envoy knew, with its gap",
    start: first,
    answer: changedTo(11n, { gap: gap() }),
    word: true,
    beside: { list: { at: { listSeq: 11n } }, gap: gap() },
  },
  {
    name: "a list that Envoy knew of a session that the host calls new",
    start: fresh,
    answer: changedTo(11n),
    word: true,
    beside: { list: { at: { listSeq: 11n } } },
  },
  {
    name: "the end of a list",
    start: first,
    answer: noList("w9"),
    word: true,
    beside: { listWasAsked: true },
  },
  {
    name: "the end of a list of a session that the host calls new",
    start: fresh,
    answer: noList("w9"),
    word: true,
  },
  {
    name: "no list and no end",
    start: first,
    answer: noList(null),
    word: false,
    beside: { listWasAsked: true },
  },
  { name: "no list and no end of a new session", start: fresh, answer: noList(null) },
  {
    name: "a changed list where the host has one",
    start: { ...first, savedList },
    answer: changedTo(11n),
  },
  {
    name: "the end of a list where the host has one",
    start: { ...first, savedList },
    answer: noList("w9"),
  },
  {
    name: "a changed list after a run that had the word",
    start: { ...first, listWasAsked: true },
    answer: changedTo(11n),
  },
  {
    name: "the end of a list after a run that had the word",
    start: { ...first, listWasAsked: true },
    answer: noList("w9"),
  },
];

for (const { name, start, answer, word, beside = {} } of rows) {
  test(`the first answer to the list is ${name}: ${word === undefined ? "no word" : `knewList is ${word}`}, and none later`, () => {
    const host = new SessionRecord(start);
    const rig = host.start().answer("list", answer);
    if (word !== undefined) {
      expect(saves(rig)).toHaveLength(1);
      expect(host.save(rig)).toMatchObject({ knewList: word, ...beside });
    }
    host.saveAll(rig);
    if (rig.state.whole !== undefined) host.whole(rig, []);
    host.saveAll(rig);
    rig.answer("list", changedTo(12n));
    host.saveAll(rig);
    rig.answer("list", { ...STORED, list: listOf(13n) });
    host.saveAll(rig);
    beat(rig, { ...known(), list_seq: null, list_write: null }).answer("list", noList("w13"));
    host.saveAll(rig);
    expect(words(host)).toEqual(word === undefined ? [] : [word]);
  });
}

test("a new session that Envoy does not know asks for its first list without a save before it", () => {
  const rig = new SessionRecord(fresh).start().answer("list", noList(null));
  expect(saves(rig)).toEqual([]);
  expect(rig.state.whole).toBeDefined();
});

test("a program that stops once its whole list is stored has the word of the run before, and gets no other", () => {
  const host = new SessionRecord(first);
  const rig = host.start().answer("list", noList(null));
  expect(rig.calls("list")).toHaveLength(1);
  host.save(rig);
  host.whole(rig, []);
  expect(rig.last("list").request).toMatchObject({ request: { whole: true } });
  const next = host.start().answer("list", changedTo(11n));
  host.saveAll(next);
  expect(words(host)).toEqual([false]);
});

for (const isFailed of [false, true]) {
  test(`nothing of the first page and no live copy reaches the host while the save of the word ${isFailed ? "has failed" : "is slow"}, and the mail comes after it`, () => {
    const host = new SessionRecord(first);
    const rig = host.start().answer("list", changedTo(11n));
    if (isFailed) fails(rig);
    comes(rig, copy(2));
    rig.advance(4999);
    expect(rig.calls("list")).toHaveLength(1);
    expect(rig.calls("mail")).toEqual([]);
    expect(rig.given()).toEqual([]);
    host.save(rig.advance(20_000));
    expect(words(host)).toEqual([true]);
    rig
      .answer("list", { ...STORED, list: listOf(12n) })
      .answer("mail", page([copy(1), copy(2)], 2n, { gaps: [gap(20)] }));
    expect(rig.given()[0]).toMatchObject({ item: { kind: "gap" } });
    expect(messages(rig)).toEqual(["m1", "m2"]);
  });
}
