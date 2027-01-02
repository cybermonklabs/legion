import { expect, test } from "bun:test";
import type { HostRecordPayloads } from "./records";
import { T0 } from "./records-test-fixtures";
import { gap, list, loss, news, World } from "./session-mail-host-test-fixtures";

const follows = {
  kind: "follow-change" as const,
  payload: { operation: "replace", topics: ["deploys"] } as HostRecordPayloads["follow-change"],
};
const OPEN = { since: T0, open_start: true as const };
const pageGap = { ...OPEN, last_lost: 5n };
const joined = { ...OPEN, last_lost: 7n };

const untilTheListIsSaved = async () => {
  const world = new World(follows);
  world.isBusy = true;
  const first = await world.start();
  const page = first.give(gap(pageGap));
  await world.settle();
  await first.mail.host.save(news({ list: list("deploys"), gap: loss(joined) }));
  await world.settle();
  console.log(`PROOF before the end: read ${JSON.stringify(world.read)}, page answered ${first.answerTo(page)}`);
  return world;
};

test("Envoy has dropped the joined loss, since the list's was confirmed: the next start still tells it", async () => {
  const world = await untilTheListIsSaved();
  await world.start();
  await world.becomeFree();
  console.log(`PROOF confirmed: next start read ${JSON.stringify(world.read)}`);
  expect(world.read).toHaveLength(1);
});

test("Envoy brings the joined loss again, since it heard no receipt: the next start still tells it", async () => {
  const world = await untilTheListIsSaved();
  const next = await world.start();
  const again = next.give(gap(joined));
  await world.becomeFree();
  console.log(`PROOF not confirmed: next start read ${JSON.stringify(world.read)}, answered ${next.answerTo(again)}`);
  expect(world.read).toHaveLength(1);
});
