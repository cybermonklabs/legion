import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/session-judge/context";
import { play } from "../../test/native/session-orders/events";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";
import { startAt } from "../../test/native/session-orders/starts";
import { FIRST_TOPIC } from "../../test/native/session-orders/topic-events";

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
    expect.objectContaining({
      whole: true,
      base: expect.objectContaining({ log_id: "log-1", list_seq: 3n }),
    }),
  ]);
  expect(play(world, "another program has stored a list")).toBe(true);
  expect(play(world, "list is answered")).toBe(true);
  expect(lists).toContainEqual({
    verb: "list",
    request: expect.objectContaining({
      start: true,
      whole: false,
      base: expect.objectContaining({ log_id: "log-1", list_seq: 5n }),
    }),
  });
});

test("another program can confirm an open copy without settling this host's call", () => {
  const world = startAt("a full row");
  const first = world.host.open[0];
  if (first?.item.kind !== "message") throw new Error("no message at the host");
  expect(play(world, "another program has handled a copy")).toBe(true);
  expect(world.service.place(SESSION).seq).toBe(first.item.mail.seq);
  expect(world.host.open[0]?.call).toBe(first.call);
  expect(world.own.frames).toBe(world.ways.length);
});

test("a handled message can get a second number while the host row is full", () => {
  const world = startAt("a full row");
  const before = world.last;
  expect(play(world, "a handled message gets a second number")).toBe(true);
  expect(world.last).toBe(before + 1n);
  expect(world.host.handled.has(world.copies.at(-1)?.id ?? "")).toBe(true);
  expect(world.own.frames).toBe(world.ways.length);
});

test("another program cannot confirm a copy when this host has none open", () => {
  expect(play(startAt("idle"), "another program has handled a copy")).toBe(false);
});

test("a peer's handled record permits the local copy to answer handled-before after a put-off", () => {
  expect(
    faultsOfOrder(
      "a sign-in beside all else",
      "another program has handled a copy → the host puts off the oldest"
    )
  ).toEqual([]);
});
