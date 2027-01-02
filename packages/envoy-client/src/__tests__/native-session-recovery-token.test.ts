import { expect, test } from "bun:test";
import { list, STORED, saveAll } from "../../test/native/session-bench";
import { changed, contended, signedIn, signIns } from "../../test/native/session-rights-bench";

test("FO27.3: a recovery that needs a fresh token keeps its base and its topics through it, and asks the host nothing", () => {
  const theirs = changed(5n);
  const rig = signedIn(contended().advance(600_000)).answer("list", {
    ...theirs,
    list: { ...theirs.list, topics: ["T", "U"] },
  });
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(rig.now + 5_000).answer("list", { status: "no_list", last_write: null });
  const lists = rig.calls("list").length;
  expect(signIns(rig)).toBe(signs);
  saveAll(rig);
  expect(signIns(rig)).toBe(signs + 1);
  expect(rig.calls("list")).toHaveLength(lists);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  const { request } = rig.last("list");
  expect(request).toMatchObject({
    request: { start: true, whole: true, base: { log_id: "l1", list_seq: 5n }, add: ["T", "U"] },
  });
  rig.advance(rig.now + 10_000);
  expect(rig.calls("list")).toHaveLength(lists + 2);
  expect(rig.last("list").request).toEqual(request);
  expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  expect(signIns(rig)).toBe(signs + 1);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 6n, topics: ["T", "U"] } });
  saveAll(rig);
  expect(rig.state.follows.savedList?.topics).toEqual(["T", "U"]);
  expect(rig.state.follows.changes.size).toBe(0);
});
