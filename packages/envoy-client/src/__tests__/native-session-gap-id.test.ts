import { expect, test } from "bun:test";
import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { gapIdOf, hexId } from "../../test/native/hex-id";
import {
  ack,
  beat,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  page,
  type Rig,
  reconnect,
} from "../../test/native/session-bench";

const first = gap();
const again = { ...first, gap_id: hexId("another loss") };

const told = (rig: Rig): readonly SessionMailPageGap[] =>
  rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.gap] : []));
const asksForGaps = (rig: Rig): Rig => beat(rig, { ...known(1n), gaps: true });
const shows = (rig: Rig, ...gaps: readonly SessionMailPageGap[]): Rig =>
  rig.answer("mail", page([], 2n, { gaps }));

/** The host has handled one message and saved this gap, and the receipt that names both is out. */
function saved(loss: SessionMailPageGap = first): Rig {
  const rig = asksForGaps(idle()).answer("mail", page([copy(1)], 1n, { gaps: [loss] }));
  giveGap(rig, "handled");
  ack(rig);
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(loss)]);
  return rig;
}

test("GP3.1: a second loss with the words of a confirmed one is told, and its receipt names its own id alone", () => {
  const rig = shows(asksForGaps(ack(saved())), again);
  expect(told(rig)).toEqual([first, again]);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(again)]);
});

test("GP3.2 and GP3.3: the answer to a receipt that was out when the second loss came ends the first alone", () => {
  const rig = ack(shows(beat(saved(), known(2n)), again));
  expect(told(rig)).toEqual([first, again]);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(again)]);
});

test("GP3.4: a page that brings a saved id again tells nothing", () => {
  const rig = shows(reconnect(saved()), { ...first, since: first.since + 5 });
  expect(told(rig)).toEqual([first]);
});

const joinedOf = (...from: readonly SessionMailPageGap[]): SessionMailPageGap => ({
  ...first,
  gap_id: hexId("joined"),
  since: Math.min(...from.map(({ since }) => since)),
  last_lost: 20n,
  ...(from.some(({ open_start }) => open_start) ? { open_start: true } : {}),
});

test("GP5.1 and GP5.4: a gap that takes a saved one in is told, and the receipt for the saved one confirms nothing of it", () => {
  const joined = joinedOf(first, gap(30));
  const rig = ack(shows(beat(saved(), known(2n)), joined));
  expect(told(rig)).toEqual([first, joined]);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(joined)]);
});

test("GP5.3: a break before the receipt for the joined gap leaves it saved, and it is confirmed after the next page", () => {
  const joined = joinedOf(first);
  const rig = shows(asksForGaps(ack(saved())), joined);
  giveGap(rig, "handled");
  shows(reconnect(rig), joined);
  expect(told(rig)).toEqual([first, joined]);
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(joined)]);
});

test("GP5.5: neither source of a joined gap confirms it, and the host hears it once", () => {
  const other = gap(30);
  const rig = shows(asksForGaps(ack(saved())), other);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(other)]);
  const joined = joinedOf(first, other);
  shows(reconnect(rig), joined);
  expect(told(rig)).toEqual([first, other, joined]);
  giveGap(rig, "handled");
  ack(rig);
  expect(currentReceipt(rig).gaps).toContainEqual(gapIdOf(joined));
});

test("GP5.7: losses that have nothing to do with each other are told and confirmed each by its own id", () => {
  const rig = shows(asksForGaps(idle()), first, again);
  expect(told(rig)).toEqual([first, again]);
  for (const { call } of rig.given()) rig.event({ kind: "word", call, word: "handled" }).run();
  expect(currentReceipt(ack(rig)).gaps).toEqual([gapIdOf(first), gapIdOf(again)]);
});

test("GP8.8: a joined gap keeps the start that the service gave it and the mark of an open one", () => {
  const joined = joinedOf(first, { ...gap(5), open_start: true });
  const rig = shows(asksForGaps(ack(saved())), joined);
  expect(told(rig).at(-1)).toEqual(joined);
  expect(joined).toMatchObject({ since: 5, open_start: true });
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(joined)]);
});
