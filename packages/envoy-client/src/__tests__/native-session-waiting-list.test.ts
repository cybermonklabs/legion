import { expect, test } from "bun:test";
import {
  copy,
  list,
  messages,
  page,
  Rig,
  saveAll,
  withOptions,
} from "../../test/native/session-bench";
import {
  changed,
  hear,
  other,
  own,
  running,
  signedIn,
  signIns,
  stored,
} from "../../test/native/session-rights-bench";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const grown = { ...own, context_id: other };

function grownRights(): Rig {
  const rig = running();
  rig.event({ kind: "rights", under: grown }).event({ kind: "up", under: grown }).run();
  rig.answer("list", stored(2n)).answer("mail", page());
  saveAll(rig);
  return rig;
}

test("a restored list of the program's old rights is still one of other rights once the host has named its topics", () => {
  const rig = hear(grownRights().advance(HOUR), 1n).answer("list", changed(1n, own.context_id));
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
  expect(signIns(rig)).toBe(0);
  const lists = rig.calls("list").length;
  rig.event({ kind: "whole", words: [] }).run();
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 1n }, add: [], remove: [] },
  });
  rig.answer("list", stored(3n));
  saveAll(rig);
  hear(rig.advance(2 * HOUR), 3n);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(signIns(rig)).toBe(1);
});

test("such a list waits for the rest of the ten minutes since our own was stored over the same two rights", () => {
  const rig = hear(grownRights().advance(MINUTE), 1n).answer("list", changed(1n, own.context_id));
  rig.event({ kind: "whole", words: [] }).run();
  const lists = rig.calls("list").length;
  rig.advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(0);
  rig.advance(10 * MINUTE);
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("a list that stood under our rights as it was heard needs no second token when they change before the host has named its topics", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", stored(9n));
  rig.answer("mail", page());
  saveAll(rig);
  hear(rig, 3n).answer("list", changed(3n, own.context_id));
  const lists = rig.calls("list").length;
  const reads = rig.calls("mail").length;
  rig.event({ kind: "rights", under: grown }).event({ kind: "up", under: grown }).run();
  expect(rig.calls("list")).toHaveLength(lists);
  rig.event({ kind: "whole", words: [] }).run();
  expect(signIns(rig)).toBe(0);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 3n }, add: [] },
  });
  expect(rig.calls("mail")).toHaveLength(reads);
});

test("a start whose mark asks the host compares the rights of the list that waited", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [] };
  const rig = withOptions({ changes: [], isNew: false, savedList, listWasAsked: true });
  const theirs = changed(4n);
  rig.event({ kind: "up", under: own }).run();
  rig.answer("list", { ...theirs, list: { ...theirs.list, log_id: "l2" } });
  expect(signIns(rig)).toBe(0);
  rig.event({ kind: "whole", words: [] }).run();
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(1);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { log_id: "l2", list_seq: 4n }, add: [] },
  });
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual([]);
});
