import { expect, test } from "bun:test";
import { list, page, STORED, saveAll, withOptions } from "../../test/native/session-bench";
import { changed, hear, own, signedIn, signIns } from "../../test/native/session-rights-bench";

test("FO27.3: fresh-token completion preserves a nonempty recovery base and payload through retry", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n }, topics: ["T", "U"] };
  const rig = withOptions({ changes: [], isNew: false, savedList });
  rig.event({ kind: "up", under: own }).run();
  rig.answer("list", { ...STORED, list: { ...list, topics: ["T", "U"] } }).answer("mail", page());
  saveAll(rig);
  const first = hear(rig, 2n).last("list");
  rig.advance(5_000);
  const answer = { request_id: "first", result: changed(2n) };
  rig.event({ kind: "answer", call: first.call, answer }).run();
  rig.answer("list", { status: "no_list" });
  saveAll(rig);
  const lists = rig.calls("list").length;
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  const { request } = rig.last("list");
  expect(request).toMatchObject({
    request: { start: true, whole: true, base: { log_id: "l1", list_seq: 1n }, add: ["T", "U"] },
  });
  rig.advance(rig.now + 5_000);
  expect(rig.calls("list")).toHaveLength(lists + 2);
  expect(rig.last("list").request).toEqual(request);
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  expect(signIns(rig)).toBe(1);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n, topics: ["T", "U"] } });
  saveAll(rig);
  expect(rig.state.follows.savedList?.topics).toEqual(["T", "U"]);
  expect(rig.state.follows.changes.size).toBe(0);
});
