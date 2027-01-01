import { expect, test } from "bun:test";
import type { SessionCallRefusal } from "@legion/contracts/envoy-native";
import {
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  type Rig,
  STORED,
} from "../../test/native/session-bench";
import { hasEnded } from "../native/session";

const told = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "call-unfit" ? [act.notice.call] : []
  );

const out = {
  list: () =>
    idle()
      .event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] })
      .run(),
  mail: () => beat(idle(), known(9n)),
  receipt: () => comes(idle(), copy(1)).word("m1", "handled"),
  refuse: () => comes(idle(), copy(1)).word("m1", "never"),
  end: () => idle().event({ kind: "end", withinMs: 200_000 }).run(),
};

const other = { code: "other_mailbox", mailbox_id: "m9" } as const;
for (const [name, refusal] of [
  ["end", other],
  ["end", { code: "bad_request" }],
  ["list", other],
  ["list", { code: "bad_request" }],
  ["mail", { code: "list_too_large" }],
  ["receipt", { code: "no_list" }],
  ["refuse", { code: "no_list" }],
] as const satisfies readonly (readonly [keyof typeof out, SessionCallRefusal])[])
  test(`RD8: ${refusal.code} to ${name === "end" ? "the end of a list is told once, and answers it" : `a ${name} call is told once, and that call rests until the regular beat`}`, () => {
    const rig = out[name]();
    const verb = name === "end" ? "list" : name;
    const { store } = rig.state.mailbox;
    const { request } = rig.last(verb);
    const lists = rig.calls("list").length;
    const count = rig.calls(verb).length;
    answerTo(rig, rig.last(verb), { refusal }).advance(90_000);
    expect(told(rig)).toEqual([verb]);
    expect(rig.calls("list")).toHaveLength(lists);
    expect(rig.calls(verb)).toHaveLength(count);
    expect(rig.state.mailbox.store).toBe(store);
    rig.event({ kind: "beat" }).run();
    if (name === "end") {
      expect(rig.calls(verb)).toHaveLength(count);
      expect(hasEnded(rig.event({ kind: "presence-ended" }).run().state, rig.now)).toBe(true);
      return;
    }
    expect(rig.calls(verb)).toHaveLength(count + 1);
    expect(rig.last(verb).request).toEqual(request);
    answerTo(rig, rig.last(verb), { refusal });
    expect(told(rig)).toEqual([verb]);
  });

test("EN3: an answer to the end of a list that does not say ended ends nothing, and the end goes again", () => {
  const rig = idle().event({ kind: "end", withinMs: 5_000 }).run();
  const { request } = rig.last("list");
  const count = rig.calls("list").length;
  rig.answer("list", STORED).event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.advance(250);
  expect(rig.calls("list")).toHaveLength(count + 1);
  expect(rig.last("list").request).toEqual(request);
  rig.answer("list", { status: "ended" });
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});
