import { describe, expect, test } from "bun:test";

import {
  expectedDocumentLoads,
  judgeDocumentLoads,
  layoutRowTimeoutMs,
  loadRetryingNetworkChange,
  type ReadingStep,
  refuseMisplacedContinuation,
  requiredGroupsOf,
} from "../layout-check";
import { type LayoutState, layoutRoutes } from "../layout-routes";

/** A load that fails with each of `failures` in turn, then succeeds, and counts its calls. */
function scriptedLoad(failures: readonly string[]): {
  load: () => Promise<void>;
  calls: () => number;
} {
  let calls = 0;
  return {
    calls: () => calls,
    load: async () => {
      const failure = failures[calls];
      calls += 1;
      if (failure !== undefined)
        throw new Error(`page.goto: ${failure} at http://127.0.0.1:4377/agents`);
    },
  };
}

// The layout rows load each page through this loop: Chromium cancels a load in flight when it
// sees the host's network addresses change (`net::ERR_NETWORK_CHANGED`), and nothing was drawn
// then, so that load alone is issued again, at most twice.
describe("the layout rows' load retry", () => {
  test("loads again after one and after two network changes", async () => {
    for (const changes of [1, 2]) {
      const scripted = scriptedLoad(
        Array.from({ length: changes }, () => "net::ERR_NETWORK_CHANGED")
      );
      await loadRetryingNetworkChange(scripted.load);
      expect(scripted.calls()).toBe(changes + 1);
    }
  });

  test("throws a third network change, after three loads", async () => {
    const scripted = scriptedLoad(Array.from({ length: 3 }, () => "net::ERR_NETWORK_CHANGED"));
    await expect(loadRetryingNetworkChange(scripted.load)).rejects.toThrow(
      "net::ERR_NETWORK_CHANGED"
    );
    expect(scripted.calls()).toBe(3);
  });

  test("throws any other failure at the first load", async () => {
    for (const failure of [
      "net::ERR_CONNECTION_REFUSED",
      "net::ERR_INTERNET_DISCONNECTED",
      "Timeout 30000ms exceeded.",
    ]) {
      const scripted = scriptedLoad([failure]);
      await expect(loadRetryingNetworkChange(scripted.load)).rejects.toThrow(failure);
      expect(scripted.calls()).toBe(1);
    }
  });

  // Playwright reports some loads a network change cancelled only as a navigation to Chromium's
  // error page that interrupted them; the document request's own failure then says why.
  const interrupted =
    'Navigation to "http://127.0.0.1:4377/agents" is interrupted by another navigation to "chrome-error://chromewebdata/"';
  test("loads again after an interrupted load whose document request a network change failed", async () => {
    const scripted = scriptedLoad([interrupted]);
    await loadRetryingNetworkChange(scripted.load, async () => "net::ERR_NETWORK_CHANGED");
    expect(scripted.calls()).toBe(2);
  });

  test("throws an interrupted load whose document request failed for another reason, or none", async () => {
    for (const documentFailure of ["net::ERR_CONNECTION_REFUSED", undefined]) {
      const scripted = scriptedLoad([interrupted]);
      await expect(
        loadRetryingNetworkChange(scripted.load, async () => documentFailure)
      ).rejects.toThrow("chrome-error://chromewebdata/");
      expect(scripted.calls()).toBe(1);
    }
  });
});

describe("the layout rows' budget and required groups", () => {
  test("gives a route row a budget that follows its readings, 6 s each, and never under 60 s", () => {
    const state = { act: async () => undefined, name: "a state" };
    // Five widths and three states: 20 readings, 120 s.
    expect(layoutRowTimeoutMs({ states: [state, state, state] })).toBe(120_000);
    // Five widths and no state: 5 readings, which keep Playwright's 60 s.
    expect(layoutRowTimeoutMs({})).toBe(60_000);
  });

  // A state draws on the page its route loads, so a state reading requires the route's groups as
  // well as its own: a rule where the state's list replaced the route's would let the Agents rows
  // go unmarked in both states. The issues table's Labels cell is required where the table is
  // searched for the stress issue, whose row the plain load's window does not draw.
  test("requires a route's groups in each of its states, and the state's own beside them", () => {
    expect(
      requiredGroupsOf({ requiredGroups: ["labels"] }, { requiredGroups: ["chosen"] })
    ).toEqual(["labels", "chosen"]);
    expect(requiredGroupsOf({ requiredGroups: ["labels"] }, {})).toEqual(["labels"]);
    expect(requiredGroupsOf({})).toEqual([]);
    const groupsIn = (routeName: string, stateName: string) => {
      const route = layoutRoutes.find((candidate) => candidate.name === routeName);
      const state = route?.states?.find((candidate) => candidate.name === stateName);
      if (route === undefined || state === undefined) throw new Error(`${routeName}#${stateName}`);
      return requiredGroupsOf(route, state);
    };
    expect(groupsIn("agents", "peek-drawer")).toEqual(["roles"]);
    expect(groupsIn("agents", "all-agents-selected")).toEqual(["roles", "chosen-agents"]);
    expect(groupsIn("project-issues", "two-rows-selected")).toEqual([]);
    expect(groupsIn("project-issues", "stress-row-searched")).toEqual(["labels"]);
  });
});

// A state that continues another (`after`) is read on the page the state just before it in its
// route's list has just read, by its `rest` alone, so its `after` has to name that state: one
// that names any other would read a page its earlier state's act never drew. `checkLayout`
// refuses such a route before its first load, naming the route and the state.
describe("the layout rows' continuing states", () => {
  const act = async () => undefined;
  const opened = { act, name: "opened" };
  const left = { act, after: "opened", name: "left", rest: act };
  const other = { act, name: "other" };

  test("accepts a state that continues the state just before it, on every route of the list", () => {
    expect(() =>
      refuseMisplacedContinuation({ name: "control", states: [opened, left] })
    ).not.toThrow();
    for (const route of layoutRoutes) {
      expect(() => refuseMisplacedContinuation(route)).not.toThrow();
    }
  });

  test("refuses a state whose after names any state but the one just before it, naming the route and the state", () => {
    expect(() => refuseMisplacedContinuation({ name: "control", states: [left, opened] })).toThrow(
      "control's state left continues opened, and it is the route's first state"
    );
    for (const states of [
      // One further back.
      [opened, other, left],
      // One later in the list.
      [other, left, opened],
      // One the route does not hold.
      [other, left],
    ]) {
      expect(() => refuseMisplacedContinuation({ name: "control", states })).toThrow(
        "control's state left continues opened, and the state before it in the route's list is other"
      );
    }
  });

  // Each continues the state its act begins with; every other state, `issue-dashboard`'s tiles
  // and the Inbox's approval among them, loads fresh. `issue-children` copies today's issue
  // states with a group of its own, and the copies keep their continuation.
  test("continues three states, each the state just before it", () => {
    const continuing = new Set(
      layoutRoutes.flatMap((route) =>
        (route.states ?? []).flatMap((state) =>
          state.after === undefined ? [] : [`${state.name} after ${state.after}`]
        )
      )
    );
    expect([...continuing].sort()).toEqual([
      "back-to-list after item-opened",
      "groups-expanded after details-open",
      "session-groups-opened after session-groups",
    ]);
    const children = layoutRoutes.find((route) => route.name === "issue-children");
    expect(children?.states?.map((state) => state.after)).toEqual([undefined, "details-open"]);
  });
});

// Each reading of a layout row is held to the documents the page loaded before it, which
// Chromium counts as it commits them whatever branch of `checkLayout` read the page, against what
// the reading's place in the row's order makes: a fresh load, one document or more, or none. That
// count is what holds, in every layout row, where each state is read: a continuing state read on
// a page loaded fresh, or a later state read on a page an earlier state changed, fails its row.
describe("the layout rows' document loads", () => {
  const act = async () => undefined;
  const opened: LayoutState = { act, name: "opened" };
  const left: LayoutState = { act, after: "opened", name: "left", rest: act };
  const other: LayoutState = { act, name: "other" };
  const failsAfter = (step: ReadingStep, seen: number) =>
    judgeDocumentLoads({ route: "inbox", state: "a-state", width: 900 }, step, seen).length > 0;

  test("a width's plain reading and a state that does not continue the state before it take a fresh load, one document or more, and fail after none", () => {
    for (const step of [
      { resized: false },
      { index: 1, state: other },
      { index: 2, state: other },
    ]) {
      expect(expectedDocumentLoads(step).fresh).toBe(true);
      expect([0, 1, 2].map((seen) => failsAfter(step, seen))).toEqual([true, false, false]);
    }
  });

  test("a width read by resizing, a route's first state and a state that continues the state before it take no load, and fail after one", () => {
    for (const step of [
      { resized: true },
      { index: 0, state: opened },
      { index: 1, state: left },
    ]) {
      expect(expectedDocumentLoads(step).fresh).toBe(false);
      expect([0, 1, 2].map((seen) => failsAfter(step, seen))).toEqual([false, true, true]);
    }
  });

  // The Inbox's item is opened on the page its plain reading read and left on the page that
  // state's reading read; its approval is opened on the page loaded fresh again.
  test("the Inbox's states take no load, no load and a fresh one", () => {
    const inbox = layoutRoutes.find((route) => route.name === "inbox");
    expect(
      inbox?.states?.map((state, index) => expectedDocumentLoads({ index, state }).fresh)
    ).toEqual([false, false, true]);
  });

  test("a failure names the route, the state or the plain reading, the width and the count seen, and counts the first reading from the check's start", () => {
    const [continued] = judgeDocumentLoads(
      { route: "inbox", state: "back-to-list", width: 900 },
      { index: 1, state: left },
      1
    );
    expect(continued?.message).toContain("inbox at 900 px, state back-to-list: 1 document load");
    expect(continued?.message).toContain("since the reading before");
    const [first] = judgeDocumentLoads({ route: "agents", width: 360 }, { resized: false }, 0);
    expect(first?.message).toContain("agents at 360 px, the plain reading: 0 document loads");
    expect(first?.message).toContain("since the check began");
  });
});
