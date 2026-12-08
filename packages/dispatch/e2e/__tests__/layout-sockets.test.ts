/** What a new `/ws/live` subscription of a stubbed layout row receives from its recording
 *  (`e2e/layout-sockets.ts`). The recording run keeps every subscription it made to a view in one
 *  list, and these rows hold what the replay makes of it: a run of consecutive openings alike but
 *  for the subscription id reaches the page once, an opening that changed is kept at each change
 *  and in order, the same opening after another frame is kept again, every other frame is kept
 *  however often it repeats, and each frame reaches the page whole under the id the page
 *  subscribed with. The frames are the server's own (`packages/contracts/fixtures/live`, which
 *  the Go server's diff test writes).
 */
import { expect, test } from "bun:test";

import after from "../../../contracts/fixtures/live/after.json";
import agent from "../../../contracts/fixtures/live/agent.json";
import delta from "../../../contracts/fixtures/live/delta.json";
import ended from "../../../contracts/fixtures/live/ended.json";
import error from "../../../contracts/fixtures/live/error.json";
import event from "../../../contracts/fixtures/live/event.json";
import eventsStart from "../../../contracts/fixtures/live/events_start.json";
import legionDelta from "../../../contracts/fixtures/live/legion_delta.json";
import legionSnapshot from "../../../contracts/fixtures/live/legion_snapshot.json";
import snapshot from "../../../contracts/fixtures/live/snapshot.json";
import { asSubscribed, subscriptionFrames } from "../layout-sockets";

/** A frame as the server sends it to subscription `sub`: the text the recording keeps, and the
 *  text a page subscribed as `sub` must receive. */
function sent(frame: object, sub: string): string {
  return JSON.stringify({ ...frame, sub });
}

/** `count` copies of `frame` as the recording run's loads received it, each load under the id it
 *  picked, which is not always the same one. */
function loads(frame: object, count: number): string[] {
  return Array.from({ length: count }, (_, load) => sent(frame, `s${(load % 3) + 1}`));
}

/** Every frame a new subscription `sub` receives, in order, from what the recording kept for its
 *  view: what the replay sends it. */
function answered(recorded: readonly string[], sub: string): string[] {
  return subscriptionFrames(recorded).map((frame) => asSubscribed(frame, sub));
}

test("an opening every load of the run received reaches a new subscription once, under its own id", () => {
  expect(answered(loads(eventsStart, 61), "s9")).toEqual([sent(eventsStart, "s9")]);
  expect(answered(loads(legionSnapshot, 28), "s9")).toEqual([sent(legionSnapshot, "s9")]);
});

test("an opening that changed between loads is kept at each change, in the order received", () => {
  const later = { ...eventsStart, since: event.id };
  const recorded = [...loads(eventsStart, 4), sent(event, "s1"), ...loads(later, 24)];
  const expected = [sent(eventsStart, "s9"), sent(event, "s9"), sent(later, "s9")];
  expect(answered(recorded, "s9")).toEqual(expected);
});

test("a snapshot the view went back to is kept again, and so is an opening after another frame", () => {
  const snapshots = [...loads(snapshot, 3), ...loads(after, 2), ...loads(snapshot, 2)];
  const backAgain = [sent(snapshot, "s9"), sent(after, "s9"), sent(snapshot, "s9")];
  expect(answered(snapshots, "s9")).toEqual(backAgain);
  const starts = [sent(eventsStart, "s1"), sent(event, "s1"), sent(eventsStart, "s2")];
  const afterAnEvent = [sent(eventsStart, "s9"), sent(event, "s9"), sent(eventsStart, "s9")];
  expect(answered(starts, "s9")).toEqual(afterAnEvent);
});

test("every frame but an opening reaches the page as often as the server sent it", () => {
  const unnamed = { type: "a_type_the_replay_does_not_name", sub: "s1", carried: [1, 2] };
  const others = [event, delta, legionDelta, error, ended, agent, unnamed];
  const recorded = others.flatMap((frame) => [sent(frame, "s1"), sent(frame, "s2")]);
  const expected = others.flatMap((frame) => [sent(frame, "s9"), sent(frame, "s9")]);
  expect(answered(recorded, "s9")).toEqual(expected);
});

test("openings that differ in any field but the subscription id are each kept", () => {
  // Each changed opening comes right after the one it changes, so it differs from the opening
  // before it in that one field alone.
  const changes = [
    { seq: after.seq },
    { changed_at: after.changed_at },
    { revs: after.revs },
    { body: after.body },
    { a_field_the_page_does_not_read: true },
  ];
  const openings = [
    ...changes.flatMap((change) => [snapshot, { ...snapshot, ...change }]),
    eventsStart,
    { ...eventsStart, replay_complete: false },
  ];
  const recorded = openings.map((frame) => sent(frame, "s1"));
  const expected = openings.map((frame) => sent(frame, "s9"));
  expect(answered(recorded, "s9")).toEqual(expected);
});
