import { expect, test } from "bun:test";
import { rightsTo } from "../../test/native/hub-bench";
import {
  copy,
  known,
  list,
  messages,
  page,
  STORED,
  saveAll,
} from "../../test/native/session-bench";
import {
  changed,
  hear,
  running,
  signedIn,
  signIns,
  stored,
  third,
  wish,
} from "../../test/native/session-rights-bench";

test("FO23.3: a new token that lacks a project is asked for once, and what was put off of that project stays away", () => {
  const rig = hear(running(), 1n, { newest: known(2n).newest });
  rig.answer("mail", page([copy(1), copy(2)])).word("m2", "not-now");
  rig.event(wish).run().answer("list", changed(2n));
  saveAll(rig);
  const narrower = { context_id: third, rights: rightsTo("OPS") };
  rig.event({ kind: "rights", under: narrower }).event({ kind: "up", under: narrower }).run();
  signedIn(rig);
  expect(signIns(rig)).toBe(1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, base: { list_seq: 2n }, add: [], remove: [] },
  });
  rig.answer("list", stored(3n)).answer("mail", page([], 2n));
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 4n, topics: ["T"] } });
  saveAll(rig);
  rig.advance(3_600_000);
  expect(messages(rig)).toEqual(["m1", "m2"]);
  expect(signIns(rig)).toBe(1);
});
