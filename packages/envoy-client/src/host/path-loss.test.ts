import { expect, test } from "bun:test";
import { createRelayLosses, type RelayLosses } from "./path-loss";
import { T0 } from "./records-test-fixtures";
import { NEXT, NextWorld, SESSION, World } from "./session-mail-host-test-fixtures";

const WAS_NATIVE = { kind: "native-session", payload: { connectedAt: T0 } } as const;

type Opening = Parameters<RelayLosses["open"]>[1];

function open(losses: RelayLosses, world: World, opening: Partial<Opening> = {}): void {
  const process = world.launch();
  losses.open(world.binding.sessionId, {
    mail: async () => ({ ...world.openRecord(), hold: process.setup().hold }),
    harness: process.harness,
    clock: world.timeline,
    view: () => world.view(),
    save: async (payload) => world.seed({ kind: "native-session", payload }),
    log: (line) => world.logged.push(line),
    ...opening,
  });
}

async function stateOf(world: World) {
  await world.settle();
  const { notices, pathAnswer } = (await world.view()).native;
  return { place: pathAnswer?.place, owed: notices.size, read: world.read.length };
}

test("an answer waits for the records of its own session, whichever session is open", async () => {
  const first = new World(WAS_NATIVE);
  const second = new NextWorld(WAS_NATIVE);
  const losses = createRelayLosses();
  losses.onPath(NEXT, "relay", 0);
  open(losses, first);
  losses.onPath(SESSION, "relay", 4);
  expect(await stateOf(first)).toEqual({ place: 4, owed: 0, read: 0 });
  expect(await stateOf(second)).toEqual({ place: undefined, owed: 0, read: 0 });
  open(losses, second);
  losses.onPath(SESSION, "relay", 5);
  expect(await stateOf(second)).toEqual({ place: 0, owed: 0, read: 1 });
  expect(await stateOf(first)).toEqual({ place: 4, owed: 0, read: 0 });
  open(losses, first);
  expect(await stateOf(first)).toEqual({ place: 5, owed: 0, read: 0 });
  losses.close();
});

test("the notice stays owed until the agent reads it, and then no start repeats it", async () => {
  const world = new World(WAS_NATIVE);
  world.isBusy = true;
  const losses = createRelayLosses();
  open(losses, world);
  losses.onPath(SESSION, "relay", null);
  expect(await stateOf(world)).toEqual({ place: undefined, owed: 0, read: 0 });
  losses.onPath(SESSION, "relay", 0);
  expect(await stateOf(world)).toEqual({ place: 0, owed: 1, read: 0 });
  losses.close();
  const next = createRelayLosses();
  world.isBusy = false;
  open(next, world);
  expect(await stateOf(world)).toEqual({ place: 0, owed: 0, read: 1 });
  expect(world.read[0]).toContain("Messages to this session since");
  next.close();
  const last = createRelayLosses();
  open(last, world);
  last.onPath(SESSION, "relay", 0);
  expect(await stateOf(world)).toEqual({ place: 0, owed: 0, read: 1 });
  last.close();
});

test("a record that refuses the number is reported", async () => {
  const world = new World(WAS_NATIVE);
  const losses = createRelayLosses();
  open(losses, world, { save: () => Promise.reject(new Error("it is only read")) });
  losses.onPath(SESSION, "relay", 0);
  await world.settle();
  expect(world.logged).toEqual([
    "envoy: the sign-in's number was not saved: it is only read",
  ]);
  losses.close();
});
