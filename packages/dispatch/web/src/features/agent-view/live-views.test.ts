import { afterEach, expect, jest, test } from "bun:test";
import { AGENT_STREAM_WATCH_TTL_MS } from "@legion/contracts/agent-stream";
import { QueryClient } from "@tanstack/react-query";

import { realClock } from "../../__tests__/fake-clock";
import { LiveViews, liveViewsOf, liveViewsSignedIn } from "./live-views";

const PLANNER = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const REVIEWER = "01a0e090-4848-7473-acc5-fc96e6a646d4";
const TESTER = "01a0e090-4848-7473-acc5-fc96e6a646d5";

afterEach(() => {
  realClock();
  window.__dispatchNoViewSleep = undefined;
  window.__dispatchLiveViews = undefined;
});

/** A store on a clock the test drives, as every view-state rule is a rule about time. The rows
 *  below move that clock by hand rather than through `fake-clock`'s `tick`: this store is no
 *  React component, so a move of the clock has nothing to render and needs no `act`. */
function storeOnFakeClock(): LiveViews {
  jest.useFakeTimers();
  return new LiveViews();
}

test("the view in front is live and the view left last lingers", () => {
  const views = storeOnFakeClock();

  views.show(PLANNER);
  expect(views.state(PLANNER)).toBe("live");
  expect(views.mounted()).toEqual([PLANNER]);

  views.show(REVIEWER);
  expect(views.state(REVIEWER)).toBe("live");
  expect(views.state(PLANNER)).toBe("live 30s");
  expect(views.mounted()).toEqual([PLANNER, REVIEWER]);
});

// The linger is the window a session keeps publishing for after its last watch, so a view that
// comes back inside it finds the session still on the wire. A linger of one second would pass
// every browser check there is: this is the row that holds it to thirty.
test("the lingering view is still mounted at 29 seconds and asleep at 31", () => {
  const views = storeOnFakeClock();
  views.setPinned([PLANNER]);
  views.show(PLANNER);
  views.show(REVIEWER);

  jest.advanceTimersByTime(29_000);
  expect(views.state(PLANNER)).toBe("live 30s");
  expect(views.mounted()).toEqual([PLANNER, REVIEWER]);

  jest.advanceTimersByTime(2_000);
  expect(views.state(PLANNER)).toBe("asleep");
  expect(views.mounted()).toEqual([REVIEWER]);
  expect(AGENT_STREAM_WATCH_TTL_MS).toBe(30_000);
});

test("opening a third view puts the first to sleep at once", () => {
  const views = storeOnFakeClock();
  views.setPinned([PLANNER, REVIEWER, TESTER]);
  views.show(PLANNER);
  views.show(REVIEWER);
  jest.advanceTimersByTime(1_000);

  views.show(TESTER);

  // No clock moves here: the first view is asleep in the same task that opened the third.
  expect(views.state(PLANNER)).toBe("asleep");
  expect(views.state(REVIEWER)).toBe("live 30s");
  expect(views.state(TESTER)).toBe("live");
  expect(views.mounted()).toEqual([REVIEWER, TESTER]);
});

test("leaving every live view lets the last one linger and then sleep", () => {
  const views = storeOnFakeClock();
  views.setPinned([PLANNER]);
  views.show(PLANNER);

  views.show(null);
  expect(views.state(PLANNER)).toBe("live 30s");

  jest.advanceTimersByTime(AGENT_STREAM_WATCH_TTL_MS);
  expect(views.state(PLANNER)).toBe("asleep");
  expect(views.mounted()).toEqual([]);
});

test("a sleeping view keeps its draft and its place", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER);
  views.setDraft(PLANNER, "half a question");
  views.setPlace(PLANNER, { id: "dispatch:m-4", top: -120 });

  views.show(REVIEWER);
  views.show(TESTER);
  expect(views.state(PLANNER)).toBe("asleep");

  expect(views.draft(PLANNER)).toBe("half a question");
  expect(views.place(PLANNER)).toEqual({ id: "dispatch:m-4", top: -120 });
});

test("an empty draft reloads with an upload warning only for the same login", () => {
  jest.useFakeTimers();
  const typedDraft = "a private draft";
  const client = new QueryClient();
  liveViewsSignedIn(client, "alice");
  const views = liveViewsOf(client);
  views.startAttachments(PLANNER, 1);
  expect(views.pendingAttachments(PLANNER)).toBeGreaterThan(0);
  views.setDraft(REVIEWER, typedDraft);

  const reloadClient = new QueryClient();
  liveViewsSignedIn(reloadClient, "alice");
  const restored = liveViewsOf(reloadClient);
  expect(restored.draft(PLANNER)).toBe("");
  expect(restored.hasInterruptedAttachment(PLANNER)).toBe(true);
  // Only a pending upload blocks Send; the restored warning does not.
  expect(restored.pendingAttachments(PLANNER)).toBe(0);
  expect(restored.draft(REVIEWER)).toBe(typedDraft);

  // Load as another login without signing out first, so storage still holds Alice's drafts.
  const nextClient = new QueryClient();
  liveViewsSignedIn(nextClient, "bob");
  const nextViews = liveViewsOf(nextClient);
  expect(nextViews.hasInterruptedAttachment(PLANNER)).toBe(false);
  expect(nextViews.draft(REVIEWER)).toBe("");
});

// D8: every link into a live view makes an entry, pinned or not, and an unpinned one that falls
// out of the front and lingering pair is discarded - unless it holds an unsent draft, which is
// never thrown away.
test("an unpinned sleeping view is discarded, and one holding a draft is kept", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER);
  views.setPlace(PLANNER, { id: "dispatch:m-4", top: -120 });
  views.show(REVIEWER);
  views.setDraft(REVIEWER, "the half-written message");

  views.show(TESTER);
  jest.advanceTimersByTime(AGENT_STREAM_WATCH_TTL_MS);

  // The unpinned view with nothing written is gone; opening its link makes it again from the
  // session's replay.
  expect(views.place(PLANNER)).toBeNull();
  expect(window.__dispatchLiveViews?.views?.[PLANNER]).toBeUndefined();

  expect(views.draft(REVIEWER)).toBe("the half-written message");
  expect(views.state(REVIEWER)).toBe("asleep");
});

test("a pinned sleeping view is kept, and unpinning one that holds nothing discards it", () => {
  const views = storeOnFakeClock();
  views.setPinned([PLANNER]);
  views.show(PLANNER);
  views.show(REVIEWER);
  views.show(TESTER);

  expect(views.state(PLANNER)).toBe("asleep");
  expect(window.__dispatchLiveViews?.views?.[PLANNER]).toEqual({
    draftChars: 0,
    state: "asleep",
  });

  views.setPinned([]);
  expect(window.__dispatchLiveViews?.views?.[PLANNER]).toBeUndefined();
});

test("the snapshot names each view's state and draft length", () => {
  const views = storeOnFakeClock();
  // Another owner's reading on the same handle - the live socket's open subscriptions - is left
  // where it is.
  window.__dispatchLiveViews = { agentSubscriptions: 2 };
  views.show(PLANNER);
  views.setDraft(PLANNER, "four");
  views.show(REVIEWER);

  expect(window.__dispatchLiveViews).toEqual({
    agentSubscriptions: 2,
    views: {
      [PLANNER]: { draftChars: 4, state: "live 30s" },
      [REVIEWER]: { draftChars: 0, state: "live" },
    },
  });
});

// The negative control of the browser check that counts what a sleeping view holds (D15).
test("the no-sleep switch leaves every opened view mounted", () => {
  window.__dispatchNoViewSleep = true;
  const views = storeOnFakeClock();

  views.show(PLANNER);
  views.show(REVIEWER);
  views.show(TESTER);
  jest.advanceTimersByTime(10 * AGENT_STREAM_WATCH_TTL_MS);

  expect(views.mounted()).toEqual([PLANNER, REVIEWER, TESTER]);
  expect(views.state(PLANNER)).toBe("live 30s");
  expect(views.state(TESTER)).toBe("live");
});

test("every change tells the subscribers, and letting go stops them", () => {
  const views = storeOnFakeClock();
  let told = 0;
  const unsubscribe = views.subscribe(() => {
    told += 1;
  });

  views.show(PLANNER);
  views.show(REVIEWER);
  expect(told).toBe(2);

  jest.advanceTimersByTime(AGENT_STREAM_WATCH_TTL_MS);
  expect(told).toBe(3);

  unsubscribe();
  views.show(TESTER);
  expect(told).toBe(3);
});
