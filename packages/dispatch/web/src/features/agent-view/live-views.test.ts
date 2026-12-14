import { afterEach, expect, jest, test } from "bun:test";
import { AGENT_STREAM_WATCH_TTL_MS } from "@legion/contracts/agent-stream";

import { realClock } from "../../__tests__/fake-clock";
import { DispatchQueryClient } from "../../api/query-client";
import { LiveViews, liveViewsOf, liveViewsSignedIn } from "./live-views";
import { DEFAULT_PANE_SHARE } from "./workspace-width";

const PLANNER = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const REVIEWER = "01a0e090-4848-7473-acc5-fc96e6a646d4";
const TESTER = "01a0e090-4848-7473-acc5-fc96e6a646d5";
const LOGIN = "live-view-test";
const STORAGE_KEY = `dispatch.agents.open:${LOGIN}`;
const ASSIGNMENT_KEY = `dispatch.agents.last-live:${LOGIN}`;
const SHARE_KEY = `dispatch.agents.pane-share:${LOGIN}`;

afterEach(() => {
  realClock();
  window.__dispatchNoViewSleep = undefined;
  window.__dispatchLiveViews = undefined;
  window.sessionStorage.removeItem(STORAGE_KEY);
  window.sessionStorage.removeItem(ASSIGNMENT_KEY);
  window.sessionStorage.removeItem(SHARE_KEY);
});

/** A store on a clock the test drives, as every view-state rule is a rule about time. The rows
 *  below move that clock by hand rather than through `fake-clock`'s `tick`: this store is no
 *  React component, so a move of the clock has nothing to render and needs no `act`. */
function storeOnFakeClock(): LiveViews {
  jest.useFakeTimers();
  const views = new LiveViews();
  views.restore(LOGIN);
  return views;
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

test("an open sleeping view keeps its reading place without a draft or a pin", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER);
  views.setPlace(PLANNER, { id: "dispatch:m-4", top: -120 });
  views.show(REVIEWER);

  views.show(TESTER);
  jest.advanceTimersByTime(AGENT_STREAM_WATCH_TTL_MS);

  expect(views.place(PLANNER)).toEqual({ id: "dispatch:m-4", top: -120 });
  expect(views.opened(LOGIN)).toEqual([PLANNER, REVIEWER, TESTER]);
  expect(window.__dispatchLiveViews?.views?.[PLANNER]).toEqual({ draftChars: 0, state: "asleep" });
});

test("closing drops the draft and place even when the unmount tries to save them again", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER);
  const place = { id: "dispatch:m-4", top: -120 };
  views.setDraft(PLANNER, "unsent");
  views.setPlace(PLANNER, place);

  views.close(PLANNER);
  views.setDraft(PLANNER, "unsent");
  views.setPlace(PLANNER, place);
  expect(views.mounted()).toEqual([]);
  expect(views.opened(LOGIN)).toEqual([]);
  expect(views.draft(PLANNER)).toBe("");
  expect(views.place(PLANNER)).toBeNull();
  expect(window.__dispatchLiveViews?.views?.[PLANNER]).toBeUndefined();
});

// A person's Close drops the view's draft in the tab as well as the page, and an upload pressed
// before the Close finishes into no draft, also not into the one its next opening is writing.
test("a Close drops the draft for a reload, and an upload from before it adds nothing once the view reopens", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER);
  const before = views.attachmentTarget(PLANNER);
  views.setDraft(PLANNER, "unsent");
  views.startAttachments(PLANNER, 1, before);

  views.close(PLANNER);
  expect(views.pendingAttachments(PLANNER)).toBe(0);
  const reloaded = new LiveViews(LOGIN);
  expect(reloaded.draft(PLANNER)).toBe("");
  expect(reloaded.hasInterruptedAttachment(PLANNER)).toBe(false);

  views.show(null);
  views.show(PLANNER);
  const after = views.attachmentTarget(PLANNER);
  expect(after).not.toBe(before);
  views.startAttachments(PLANNER, 1, after);
  views.finishAttachment(PLANNER, before, (text) => `${text}old.pdf`);
  expect(views.draft(PLANNER)).toBe("");
  expect(views.pendingAttachments(PLANNER)).toBe(1);
  views.finishAttachment(PLANNER, after, (text) => `${text}new.pdf`);
  expect(views.draft(PLANNER)).toBe("new.pdf");
  expect(views.pendingAttachments(PLANNER)).toBe(0);
});

test("a split cannot keep a lingering view when opened, replaced, or reduced to one pane", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER);
  views.show(REVIEWER);
  expect(views.state(PLANNER)).toBe("live 30s");

  views.show(REVIEWER, TESTER);
  expect(views.mounted()).toEqual([REVIEWER, TESTER]);
  expect(views.state(PLANNER)).toBe("asleep");
  expect(views.state(TESTER)).toBe("live");
  views.show(PLANNER, TESTER);
  expect(views.mounted()).toEqual([PLANNER, TESTER]);
  expect(views.state(REVIEWER)).toBe("asleep");
  views.show(PLANNER);
  expect(views.mounted()).toEqual([PLANNER]);
  expect(views.state(TESTER)).toBe("asleep");
});

test("leaving a split lingers both views and a third keeps only the last focused one", () => {
  for (const focused of [PLANNER, REVIEWER]) {
    const views = storeOnFakeClock();
    const other = focused === PLANNER ? REVIEWER : PLANNER;
    views.show(PLANNER, REVIEWER);
    views.show(null, null, focused);
    expect(views.mounted()).toEqual([PLANNER, REVIEWER]);
    expect(views.state(PLANNER)).toBe("live 30s");
    expect(views.state(REVIEWER)).toBe("live 30s");

    jest.advanceTimersByTime(20_000);
    views.show(TESTER);
    expect(views.mounted()).toEqual([focused, TESTER]);
    expect(views.state(other)).toBe("asleep");
    jest.advanceTimersByTime(9_999);
    expect(views.state(focused)).toBe("live 30s");
    jest.advanceTimersByTime(1);
    expect(views.mounted()).toEqual([TESTER]);
  }
});

test("reopening either pane keeps the other's original deadline", () => {
  for (const reopened of [PLANNER, REVIEWER]) {
    const views = storeOnFakeClock();
    const lingering = reopened === PLANNER ? REVIEWER : PLANNER;
    views.show(PLANNER, REVIEWER);
    views.show(null, null, REVIEWER);
    jest.advanceTimersByTime(29_000);
    views.show(reopened);
    expect(views.state(reopened)).toBe("live");
    expect(views.state(lingering)).toBe("live 30s");
    jest.advanceTimersByTime(1_000);
    expect(views.mounted()).toEqual([reopened]);
  }
});

test("a reload restores the order, the last assignment and the drafts for that login, but not mounts", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER, REVIEWER);
  views.reorder(REVIEWER, 0);
  views.setDraft(PLANNER, "kept for a reload");

  const reloaded = new LiveViews();
  reloaded.restore(LOGIN);
  expect(reloaded.opened(LOGIN)).toEqual([REVIEWER, PLANNER]);
  expect(reloaded.lastAssignment(LOGIN)).toEqual({ left: PLANNER, right: REVIEWER });
  expect(reloaded.mounted()).toEqual([]);
  expect(reloaded.draft(PLANNER)).toBe("kept for a reload");
  reloaded.restore(`${LOGIN}-different`);
  expect(reloaded.opened(LOGIN)).toEqual([]);
  expect(reloaded.opened(`${LOGIN}-different`)).toEqual([]);
  expect(reloaded.lastAssignment(`${LOGIN}-different`)).toBeNull();
  expect(reloaded.draft(PLANNER)).toBe("");
});

test("an empty draft reloads with an upload warning only for the same login", () => {
  jest.useFakeTimers();
  const typedDraft = "a private draft";
  const client = new DispatchQueryClient();
  liveViewsSignedIn(client, LOGIN);
  const views = liveViewsOf(client);
  views.show(PLANNER, REVIEWER);
  views.startAttachments(PLANNER, 1);
  expect(views.pendingAttachments(PLANNER)).toBeGreaterThan(0);
  views.setDraft(REVIEWER, typedDraft);

  const reloadClient = new DispatchQueryClient();
  liveViewsSignedIn(reloadClient, LOGIN);
  const restored = liveViewsOf(reloadClient);
  // The registry a sign-in makes restores its login's workspace with its drafts.
  expect(restored.opened(LOGIN)).toEqual([PLANNER, REVIEWER]);
  expect(restored.draft(PLANNER)).toBe("");
  expect(restored.hasInterruptedAttachment(PLANNER)).toBe(true);
  // Only a pending upload blocks Send; the restored warning does not.
  expect(restored.pendingAttachments(PLANNER)).toBe(0);
  expect(restored.draft(REVIEWER)).toBe(typedDraft);

  // Load as another login without signing out first, so storage still holds the first login's
  // drafts.
  const nextClient = new DispatchQueryClient();
  liveViewsSignedIn(nextClient, `${LOGIN}-next`);
  const nextViews = liveViewsOf(nextClient);
  expect(nextViews.hasInterruptedAttachment(PLANNER)).toBe(false);
  expect(nextViews.draft(REVIEWER)).toBe("");
});

test("a sign-out ends the registry: it drops the drafts, and an old callback writes nothing", () => {
  jest.useFakeTimers();
  const client = new DispatchQueryClient();
  liveViewsSignedIn(client, LOGIN);
  const views = liveViewsOf(client);
  views.show(PLANNER);
  views.setDraft(PLANNER, "before the sign-out");

  views.signOut(LOGIN);
  views.setDraft(PLANNER, "after the sign-out");
  views.restore(LOGIN);
  expect(views.opened(LOGIN)).toEqual([]);
  expect(views.draft(PLANNER)).toBe("");

  liveViewsSignedIn(client, LOGIN);
  const next = liveViewsOf(client);
  expect(next).not.toBe(views);
  expect(next.draft(PLANNER)).toBe("");
});

test("an invalid live address sleeps the views without replacing the last open assignment", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER, REVIEWER);
  views.sleepAll();
  views.keepOpen("bad/id");
  views.show("bad id");
  expect(views.mounted()).toEqual([]);
  expect(views.opened(LOGIN)).toEqual([PLANNER, REVIEWER]);
  expect(views.lastAssignment(LOGIN)).toEqual({ left: PLANNER, right: REVIEWER });

  views.close(PLANNER);
  const reloaded = new LiveViews();
  reloaded.restore(LOGIN);
  expect(reloaded.opened(LOGIN)).toEqual([REVIEWER]);
  expect(reloaded.lastAssignment(LOGIN)).toEqual({ left: REVIEWER, right: null });
});

test("an invalid address also ends an existing linger window", () => {
  const views = storeOnFakeClock();
  views.show(PLANNER, REVIEWER);
  views.show(null, null, REVIEWER);
  views.sleepAll();
  expect(views.mounted()).toEqual([]);
  expect(views.lastAssignment(LOGIN)).toEqual({ left: PLANNER, right: REVIEWER });

  views.show(TESTER);
  expect(views.mounted()).toEqual([TESTER]);
});

test("restore keeps only valid open IDs and rejects an out-of-range divider share", () => {
  window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify([PLANNER, 7, "bad/id", PLANNER]));
  window.sessionStorage.setItem(ASSIGNMENT_KEY, JSON.stringify([TESTER, PLANNER, null]));
  window.sessionStorage.setItem(SHARE_KEY, "1");

  const views = storeOnFakeClock();
  expect(views.opened(LOGIN)).toEqual([PLANNER]);
  expect(views.lastAssignment(LOGIN)).toEqual({ left: PLANNER, right: null });
  expect(views.paneShare(LOGIN)).toBe(DEFAULT_PANE_SHARE);
});

test("unreadable assignment and share entries do not hide the saved rows", () => {
  window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify([PLANNER, REVIEWER]));
  window.sessionStorage.setItem(ASSIGNMENT_KEY, "{");
  window.sessionStorage.setItem(SHARE_KEY, "not JSON");

  const views = storeOnFakeClock();
  expect(views.opened(LOGIN)).toEqual([PLANNER, REVIEWER]);
  expect(views.lastAssignment(LOGIN)).toBeNull();
  expect(views.paneShare(LOGIN)).toBe(DEFAULT_PANE_SHARE);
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

  views.sleepAll();
  expect(views.mounted()).toEqual([PLANNER, REVIEWER, TESTER]);
  expect(views.state(TESTER)).toBe("live 30s");
  expect(views.lastAssignment(LOGIN)).toEqual({ left: TESTER, right: null });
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
