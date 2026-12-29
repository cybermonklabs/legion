import { expect, test } from "bun:test";
import { FIRST_TOPIC, play } from "../../test/native/session-orders/events";
import { startAt } from "../../test/native/session-orders/starts";

test("another program stores the saved list without ending this program's owed start", () => {
  const world = startAt("a sign-in beside all else");
  expect(play(world, "another program has stored a list")).toBe(true);
  expect(world.service.list("01a2a80a-e8ad-7241-9081-1218b905fe00")?.topics).toContain(FIRST_TOPIC);
  expect(world.own.frames).toBe(world.ways.length);
  expect(world.judge.faults).toEqual([]);
});

test("a remembered list that hears changed still owes its sign-in on the answered base", () => {
  const world = startAt("a remembered list on its way");
  const lists: unknown[] = [];
  world.outward = lists;
  const open = world.ways.flatMap((way) =>
    way.kind === "request" && way.verb === "list" ? [way.request.request] : []
  );
  expect(open).toEqual([
    expect.objectContaining({ whole: true, base: { log_id: "log-1", list_seq: 3n } }),
  ]);
  expect(play(world, "another program has stored a list")).toBe(true);
  expect(play(world, "list is answered")).toBe(true);
  expect(lists).toContainEqual({
    verb: "list",
    request: expect.objectContaining({
      start: true,
      whole: false,
      base: { log_id: "log-1", list_seq: 5n },
    }),
  });
});
