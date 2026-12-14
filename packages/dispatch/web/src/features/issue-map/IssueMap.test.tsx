import { afterEach, beforeEach, expect, type Mock, setSystemTime, spyOn, test } from "bun:test";
import {
  type IssueMapCard,
  type IssueMapHead,
  type IssueMapResponse,
  WrittenIssueEventPayloadSchema,
} from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { appQueryClient } from "../../__tests__/app-query-client";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { issue } from "../../__tests__/issue-picks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../__tests__/shared-api";
import { ApiError, createApiClient, type ReadAdmission } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { openPageLoadScope } from "../../api/read-purpose";
import { IssueMap } from "./IssueMap";
import * as arrowRouter from "./issue-map-arrows";

afterEach(cleanup);

// Every card says when its subtree last changed, and a bright card changed since 00:00 carries a
// mark of work today, so each row runs at one fixed midday of the reader's own day: a row started
// just after midnight would read yesterday's card as today's. `setSystemTime` holds `Date` alone,
// so React Query's timers and `waitFor`'s run on the real clock. The day is the reader's, built
// from local parts, so no row depends on the machine's time zone.
const NOON = new Date(2026, 10, 19, 12, 0, 0, 0);
const DAY_MS = 24 * 60 * 60 * 1000;
const TODAY = NOON.toISOString();
const YESTERDAY = new Date(NOON.getTime() - DAY_MS).toISOString();

let getIssueMap: Mock<typeof api.getIssueMap>;

beforeEach(() => {
  setSystemTime(NOON);
  getIssueMap = spyOn(api, "getIssueMap");
});

afterEach(() => {
  getIssueMap.mockRestore();
  setSystemTime();
});

/** A lane head has the shared facts, with no dependency column of its own. */
function head(over: Partial<IssueMapHead> & { key: string }): IssueMapHead {
  return {
    active_at: YESTERDAY,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    status: "todo",
    subtree_done: 0,
    subtree_total: 1,
    title: `The ${over.key} issue`,
    ...over,
  };
}

function card(over: Partial<IssueMapCard> & { key: string }): IssueMapCard {
  return { ...head(over), column: 0, ...over };
}

/**
 * The verification seed, as the route answers it for R: A
 * with no children of its own in the first lane, B's lane with B1 before B2, C's lane with C1,
 * the two lifted arrows, and X, the issue outside the tree that A waits on.
 */
function seed(): IssueMapResponse {
  return {
    arrows: [
      { from: "B1", links: 1, to: "B2" },
      { from: "B2", links: 1, to: "C1" },
    ],
    lanes: [
      { cards: [card({ column: 0, key: "A" })], head: null },
      {
        cards: [
          card({ column: 0, key: "B1", status: "done", subtree_done: 1 }),
          card({ column: 1, key: "B2", status: "in_progress", subtree_total: 2 }),
        ],
        head: head({ key: "B", status: "in_progress", subtree_done: 1, subtree_total: 4 }),
      },
      {
        cards: [card({ column: 0, key: "C1" })],
        head: head({ key: "C", status: "backlog", subtree_total: 2 }),
      },
    ],
    outside: [{ key: "X", status: "todo", title: "The outside issue", waited_on_by: ["A"] }],
  };
}

/** The loop seed: L's lane holds P, Q and S in one column, each naming the other two. */
function loopSeed(): IssueMapResponse {
  const member = (key: string, group: string[]): IssueMapCard =>
    card({ column: 0, group, key, status: "in_progress" });
  return {
    arrows: [
      { from: "P", links: 1, to: "Q" },
      { from: "Q", links: 1, to: "P" },
      { from: "P", links: 1, to: "S" },
      { from: "S", links: 1, to: "Q" },
    ],
    lanes: [
      {
        cards: [member("P", ["Q", "S"]), member("Q", ["P", "S"]), member("S", ["P", "Q"])],
        head: head({ key: "L", status: "in_progress", subtree_total: 7 }),
      },
    ],
    outside: [],
  };
}

/** The map of R, drawn over the answer the route gives for it. */
async function drawMap(answer: IssueMapResponse): Promise<void> {
  getIssueMap.mockResolvedValue(answer);
  render(
    <MemoryRouter>
      <IssueMap issueKey="R" />
    </MemoryRouter>
  );
  await screen.findByTestId("issue-map");
}

function cardOf(key: string): HTMLElement {
  const drawn = document.querySelector<HTMLElement>(`[data-map-card="${key}"]`);
  if (drawn === null) throw new Error(`the map drew no card for ${key}`);
  return drawn;
}

/** Each lane in the order the map drew it, by the key of its head, `-` for the lane with none. */
function laneHeads(): string[] {
  return [...document.querySelectorAll("[data-map-lane]")].map(
    (lane) => lane.querySelector("[data-map-head]")?.getAttribute("data-map-card") ?? "-"
  );
}

/** The keys the map marked, in the order it drew them. */
function markedCards(): string[] {
  return [...document.querySelectorAll("[data-map-card][data-map-marked]")].map(
    (marked) => marked.getAttribute("data-map-card") ?? ""
  );
}

test("the map draws the seed's lanes in order, with each card in its own column", async () => {
  await drawMap(seed());

  expect(laneHeads()).toEqual(["-", "B", "C"]);
  expect([...document.querySelectorAll("[data-map-card]")].length).toBe(6);
  expect(cardOf("B1").getAttribute("data-map-column")).toBe("0");
  expect(cardOf("B2").getAttribute("data-map-column")).toBe("1");
  expect(cardOf("C1").getAttribute("data-map-column")).toBe("0");
  // A lane's head stands before the first column and takes none.
  expect(cardOf("B").hasAttribute("data-map-column")).toBe(false);
});

test.each([false, true])(
  "an empty head slot is drawn only when another lane has a head (%s)",
  async (hasHead) => {
    const media = window.matchMedia("(min-width: 64rem)");
    Object.defineProperty(media, "matches", { value: true });
    const matchMedia = spyOn(window, "matchMedia").mockReturnValue(media);
    try {
      await drawMap(
        hasHead
          ? seed()
          : {
              arrows: [],
              lanes: [
                {
                  cards: [card({ column: 0, key: "A" }), card({ column: 1, key: "B" })],
                  head: null,
                },
              ],
              outside: [],
            }
      );
      expect(document.querySelectorAll("[data-map-head-slot]").length).toBe(hasHead ? 1 : 0);
      if (hasHead) {
        expect(
          document.querySelector("[data-map-lane]")?.querySelector("[data-map-head-slot]")
        ).not.toBeNull();
      }
    } finally {
      cleanup();
      matchMedia.mockRestore();
    }
  }
);

test("a card's look follows its status: bright, struck through, or dim", async () => {
  await drawMap(seed());

  const states = ["A", "B", "B1", "B2", "C", "C1"].map(
    (key) => `${key}=${cardOf(key).getAttribute("data-map-state")}`
  );
  expect(states).toEqual(["A=dim", "B=bright", "B1=done", "B2=bright", "C=dim", "C1=dim"]);
});

test("each card names the cards it waits on and the cards that wait on it", async () => {
  await drawMap(seed());

  within(cardOf("B2")).getByText("After B1");
  within(cardOf("B2")).getByText("Unblocks C1");
  within(cardOf("C1")).getByText("After B2");
  expect(within(cardOf("A")).queryByText(/^After /)).toBeNull();
});

test("a card that waits on an issue outside the tree names it with its title and status", async () => {
  await drawMap(seed());

  within(cardOf("A")).getByText("Waits on X The outside issue · Todo");
});

test("each card of a loop names the other two", async () => {
  await drawMap(loopSeed());

  within(cardOf("P")).getByText("In a loop with Q, S");
  within(cardOf("Q")).getByText("In a loop with P, S");
  within(cardOf("S")).getByText("In a loop with P, Q");
});

test("a card draws its resolved priority, and none where it has none", async () => {
  const answer = seed();
  answer.lanes = (answer.lanes ?? []).map((lane) => ({
    ...lane,
    cards: (lane.cards ?? []).map((drawn) =>
      drawn.key === "B2" ? { ...drawn, resolved_priority: 1 } : drawn
    ),
  }));
  await drawMap(answer);

  within(cardOf("B2")).getByText("P1");
  expect(within(cardOf("B1")).queryByText(/^P[0-3]$/)).toBeNull();
});

test.each(["user", "session"] as const)(
  "a card draws its %s holder with today's timestamp tooltip",
  async (kind) => {
    const holder = "a".repeat(51);
    const answer = seed();
    const head = answer.lanes?.[1]?.head;
    if (head == null) throw new Error("the seed has no B lane");
    head.claim = { actor: { id: holder, kind }, at: TODAY };
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["agents"], []);
    getIssueMap.mockResolvedValue(answer);
    try {
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <IssueMap issueKey="R" />
          </MemoryRouter>
        </QueryClientProvider>
      );
      await screen.findByTestId("issue-map");
      const drawn = cardOf("B");
      if (kind === "session") {
        expect(drawn.querySelector(`[data-agent-name="${holder}"]`)).not.toBeNull();
      } else {
        within(drawn).getByText(holder, { exact: true });
      }
      expect(drawn.querySelector("time")?.getAttribute("title")).toBeTruthy();
    } finally {
      cleanup();
      client.clear();
    }
  }
);

test("a card says how its issue stands, how much of its subtree is done, and when it changed", async () => {
  await drawMap(seed());

  within(cardOf("B")).getByText("In progress");
  within(cardOf("B")).getByText("1 of 4 done");
  within(cardOf("C")).getByText("Backlog");
  expect(cardOf("B").querySelector("time")?.getAttribute("datetime")).toBe(YESTERDAY);
});

test("a card is a link to its issue's page", async () => {
  await drawMap(seed());

  expect(cardOf("B2").getAttribute("href")).toBe("/issues/B2");
  within(cardOf("B2")).getByText("B2");
  within(cardOf("B2")).getByText("The B2 issue");
});

test("a bright card changed today is marked, a card changed yesterday and a dim one are not", async () => {
  const answer = seed();
  answer.lanes = (answer.lanes ?? []).map((lane) => ({
    head: lane.head,
    cards: (lane.cards ?? []).map((drawn) =>
      drawn.key === "B2" || drawn.key === "A" ? { ...drawn, active_at: TODAY } : drawn
    ),
  }));
  await drawMap(answer);

  // B2 is bright and changed today; B is bright and changed yesterday; A changed today and is dim.
  expect(cardOf("B2").hasAttribute("data-map-today")).toBe(true);
  expect(cardOf("B").hasAttribute("data-map-today")).toBe(false);
  expect(cardOf("A").hasAttribute("data-map-today")).toBe(false);
});

test.each([
  ["in_progress", "bright", true, false],
  ["testing", "bright", true, false],
  ["needs_review", "bright", true, false],
  ["retro", "dim", false, false],
  ["todo", "dim", false, false],
  ["done", "done", false, true],
] as const)(
  "a %s card has its visible state and Today mark",
  async (status, state, today, struck) => {
    await drawMap({
      arrows: [],
      lanes: [{ cards: [card({ active_at: TODAY, column: 0, key: "A", status })], head: null }],
      outside: [],
    });
    const drawn = cardOf("A");
    expect(drawn.getAttribute("data-map-state")).toBe(state);
    expect(drawn.hasAttribute("data-map-today")).toBe(today);
    expect(within(drawn).queryByText("Today", { exact: true }) !== null).toBe(today);
    expect(within(drawn).getByText("The A issue").classList.contains("line-through")).toBe(struck);
  }
);

test("Today leaves a bright card after local midnight without another map read", async () => {
  const zone = process.env.TZ;
  process.env.TZ = "America/Los_Angeles";
  try {
    await onFakeClock(async () => {
      const before = new Date(2026, 10, 19, 23, 59, 50);
      expect(before.getTimezoneOffset()).toBe(480);
      setSystemTime(before);
      getIssueMap.mockResolvedValue({
        arrows: [],
        lanes: [
          {
            cards: [
              card({ active_at: before.toISOString(), column: 0, key: "A", status: "testing" }),
            ],
            head: null,
          },
        ],
        outside: [],
      });
      render(
        <MemoryRouter>
          <IssueMap issueKey="R" />
        </MemoryRouter>
      );
      await tick(10);
      expect(cardOf("A").hasAttribute("data-map-today")).toBe(true);
      within(cardOf("A")).getByText("Today", { exact: true });
      await tick(30_000);
      expect(new Date().getDate()).toBe(20);
      expect(cardOf("A").hasAttribute("data-map-today")).toBe(false);
      expect(within(cardOf("A")).queryByText("Today", { exact: true })).toBeNull();
      expect(getIssueMap.mock.calls).toEqual([["R"]]);
      cleanup();
    });
  } finally {
    if (zone === undefined) delete process.env.TZ;
    else process.env.TZ = zone;
  }
});

test("production retries a 503 twice but never repeats the bounded map refusal", async () => {
  await onFakeClock(async () => {
    const client = appQueryClient();
    getIssueMap.mockImplementation(async (key) => {
      if (key === "TOO-LARGE") {
        throw new ApiError(422, {
          code: "MAP_TOO_LARGE",
          error: "too large",
          limit: 10_000,
        });
      }
      throw new ApiError(503, { code: "UNAVAILABLE", error: "try again" });
    });
    try {
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <IssueMap issueKey="TOO-LARGE" />
            <IssueMap issueKey="TRANSIENT" />
          </MemoryRouter>
        </QueryClientProvider>
      );
      await tick(10);
      expect(getIssueMap.mock.calls).toEqual([["TOO-LARGE"], ["TRANSIENT"]]);
      await tick(500);
      expect(getIssueMap.mock.calls.filter(([key]) => key === "TRANSIENT")).toHaveLength(2);
      await tick(500);
      expect(getIssueMap.mock.calls.filter(([key]) => key === "TRANSIENT")).toHaveLength(3);
      await tick(2_000);
      expect(getIssueMap.mock.calls.filter(([key]) => key === "TOO-LARGE")).toHaveLength(1);
      expect(getIssueMap.mock.calls.filter(([key]) => key === "TRANSIENT")).toHaveLength(3);
      screen.getByText("The tree holds more than 10000 issues: too many to read.");
    } finally {
      cleanup();
      client.clear();
    }
  });
});

test("pointing at a card marks it and the cards its arrows join, and so does focusing it", async () => {
  const user = userEvent.setup();
  await drawMap(seed());

  await user.hover(cardOf("B2"));
  expect(markedCards().sort()).toEqual(["B1", "B2", "C1"]);

  await user.unhover(cardOf("B2"));
  expect(markedCards()).toEqual([]);

  act(() => cardOf("C1").focus());
  expect(markedCards().sort()).toEqual(["B2", "C1"]);
});

test("leaving a hovered card restores the mark of the card that still has keyboard focus", async () => {
  const user = userEvent.setup();
  await drawMap(seed());

  act(() => cardOf("B2").focus());
  expect(markedCards().sort()).toEqual(["B1", "B2", "C1"]);

  await user.hover(cardOf("A"));
  expect(markedCards()).toEqual(["A"]);

  await user.unhover(cardOf("A"));
  expect(document.activeElement).toBe(cardOf("B2"));
  expect(markedCards().sort()).toEqual(["B1", "B2", "C1"]);
});

test("a new card and arrow wait for their measurement without reporting a routing error", async () => {
  const errors = quietConsoleError();
  const rootFontSize = document.documentElement.style.fontSize;
  document.documentElement.style.fontSize = "16px";
  const media = window.matchMedia("(min-width: 64rem)");
  Object.defineProperty(media, "matches", { value: true });
  const matchMedia = spyOn(window, "matchMedia").mockReturnValue(media);
  let newCardLaidOut = false;
  // happy-dom has no layout. Supply only the browser boxes, not a router or an arrow layer.
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const key = this.getAttribute("data-map-card");
    if (key === "A") return new DOMRect(48, 16, 256, 120);
    if (key === "B") return new DOMRect(352, 16, 256, 120);
    if (key === "C" && newCardLaidOut) return new DOMRect(656, 16, 256, 120);
    if (this.querySelector("[data-map-lane]")) return new DOMRect(0, 0, 960, 152);
    return new DOMRect();
  });
  const initial: IssueMapResponse = {
    arrows: [{ from: "A", links: 1, to: "B" }],
    lanes: [{ cards: [card({ column: 0, key: "A" }), card({ column: 1, key: "B" })], head: null }],
    outside: [],
  };
  const refreshed: IssueMapResponse = {
    ...initial,
    arrows: [...(initial.arrows ?? []), { from: "B", links: 1, to: "C" }],
    lanes: [
      {
        cards: [...(initial.lanes?.[0]?.cards ?? []), card({ column: 2, key: "C" })],
        head: null,
      },
    ],
  };
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-map", "R"], initial);
  getIssueMap.mockResolvedValue(initial);
  try {
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <IssueMap issueKey="R" />
        </MemoryRouter>
      </QueryClientProvider>
    );
    await waitFor(() => expect(document.querySelectorAll("[data-map-arrow]").length).toBe(1));

    await act(async () => {
      client.setQueryData(["issue-map", "R"], refreshed);
    });
    await screen.findByText("The C issue");
    expect(errors).not.toHaveBeenCalled();
    expect(document.querySelector("[data-map-arrow]")).toBeNull();

    newCardLaidOut = true;
    act(() => window.dispatchEvent(new Event("resize")));
    await waitFor(() => expect(document.querySelectorAll("[data-map-arrow]").length).toBe(2));
    expect(document.querySelector('[data-map-arrow][data-from="B"][data-to="C"]')).not.toBeNull();
    expect(errors).not.toHaveBeenCalled();
  } finally {
    cleanup();
    client.clear();
    boxes.mockRestore();
    matchMedia.mockRestore();
    document.documentElement.style.fontSize = rootFontSize;
    expect(Object.hasOwn(HTMLElement.prototype, "getBoundingClientRect")).toBe(false);
  }
});

test.each(["medium", "0px"])(
  "arrows wait for a finite positive root font size (%s)",
  async (fontSize) => {
    const errors = quietConsoleError();
    const rootFontSize = document.documentElement.style.fontSize;
    document.documentElement.style.fontSize = fontSize;
    const media = window.matchMedia("(min-width: 64rem)");
    Object.defineProperty(media, "matches", { value: true });
    const matchMedia = spyOn(window, "matchMedia").mockReturnValue(media);
    const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.getAttribute("data-map-card") === "A") return new DOMRect(48, 16, 256, 120);
      if (this.getAttribute("data-map-card") === "B") return new DOMRect(352, 16, 256, 120);
      if (this.querySelector("[data-map-lane]")) return new DOMRect(0, 0, 656, 152);
      return new DOMRect();
    });
    try {
      expect(getComputedStyle(document.documentElement).fontSize).toBe(fontSize);
      await drawMap({
        arrows: [{ from: "A", links: 1, to: "B" }],
        lanes: [
          { cards: [card({ column: 0, key: "A" }), card({ column: 1, key: "B" })], head: null },
        ],
        outside: [],
      });
      expect(errors).not.toHaveBeenCalled();
      expect(document.querySelector("[data-map-arrow]")).toBeNull();

      document.documentElement.style.fontSize = "16px";
      act(() => window.dispatchEvent(new Event("resize")));
      await waitFor(() =>
        expect(
          document.querySelector('[data-map-arrow][data-from="A"][data-to="B"]')
        ).not.toBeNull()
      );
      expect(errors).not.toHaveBeenCalled();
    } finally {
      cleanup();
      boxes.mockRestore();
      matchMedia.mockRestore();
      document.documentElement.style.fontSize = rootFontSize;
      expect(Object.hasOwn(HTMLElement.prototype, "getBoundingClientRect")).toBe(false);
    }
  }
);

test("a tree of more cards than the map draws says so and draws none", async () => {
  await drawMap({ arrows: [], lanes: [], outside: [], too_many: { cards: 201 } });

  screen.getByText("201 issues in two levels: too many to draw.");
  expect(document.querySelector("[data-map-card]")).toBeNull();
});

test("a tree too large to walk says so, and is read once", async () => {
  getIssueMap.mockRejectedValue(
    new ApiError(422, {
      code: "MAP_TOO_LARGE",
      error: "the issue tree holds more than 10000 issues",
      limit: 10_000,
    })
  );
  render(
    <MemoryRouter>
      <IssueMap issueKey="R" />
    </MemoryRouter>
  );

  await screen.findByText("The tree holds more than 10000 issues: too many to read.");
  expect(document.querySelector("[data-map-card]")).toBeNull();
  await waitFor(() => expect(getIssueMap).toHaveBeenCalledTimes(1));
});

test("a refused map reports a failed event reread and Retry recovers a valid map", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();
  getIssueMap
    .mockRejectedValueOnce(
      new ApiError(422, {
        code: "MAP_TOO_LARGE",
        error: "too large",
        limit: 10_000,
      })
    )
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "unavailable" }))
    .mockResolvedValue(seed());
  try {
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <IssueMap issueKey="R" />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const refusal = await screen.findByText(
      "The tree holds more than 10000 issues: too many to read."
    );
    expect(document.querySelector("[data-map-card]")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    act(() => {
      refreshQueries(
        client,
        eventRefreshTargets({
          actor: { id: "alice", kind: "user" },
          created_at: TODAY,
          id: 1,
          issue_key: "B2",
          notify: true,
          payload: WrittenIssueEventPayloadSchema.parse({
            ...issue,
            ancestors: ["R"],
            changed: ["status"],
            key: "B2",
            parent: "R",
            status: "testing",
          }),
          project: "CORE",
          seq: 1,
          type: "issue.updated",
        })
      );
    });
    await waitFor(() => expect(client.getQueryState(["issue-map", "R"])?.status).toBe("error"));
    const warning = screen.getByRole("alert");
    expect(warning.textContent).toContain(
      "Could not refresh the map. Showing the last loaded map."
    );
    expect(refusal.isConnected).toBe(true);
    expect(document.querySelector("[data-map-card]")).toBeNull();
    await user.click(within(warning).getByRole("button", { name: "Retry" }));
    await screen.findByText("The B2 issue");
    within(cardOf("B2")).getByText("After B1");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(refusal.isConnected).toBe(false);
    expect(getIssueMap.mock.calls).toEqual([["R"], ["R"], ["R"]]);
  } finally {
    cleanup();
    client.clear();
  }
});

test.each([false, true])(
  "a failed map read keeps a cached answer or names the failure (cached=%s)",
  async (cached) => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const user = userEvent.setup();
    getIssueMap.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "unavailable" }));
    if (cached) getIssueMap.mockResolvedValueOnce(seed());
    try {
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <IssueMap issueKey="R" />
          </MemoryRouter>
        </QueryClientProvider>
      );
      if (cached) await waitFor(() => expect(cardOf("B2").textContent).toContain("The B2 issue"));
      await act(async () => {
        await client.refetchQueries({ queryKey: ["issue-map", "R"] });
      });
      await waitFor(() => expect(client.getQueryState(["issue-map", "R"])?.status).toBe("error"));
      const warning = await screen.findByRole("alert");
      expect(warning.textContent).toContain(
        cached
          ? "Could not refresh the map. Showing the last loaded map."
          : "Could not load the map."
      );
      if (cached) {
        expect(cardOf("B2").textContent).toContain("The B2 issue");
        within(cardOf("B2")).getByText("After B1");
        expect(
          warning.compareDocumentPosition(cardOf("B2")) & Node.DOCUMENT_POSITION_FOLLOWING
        ).not.toBe(0);
      }
      const recovered = seed();
      const updated = recovered.lanes?.[1]?.cards?.[1];
      if (updated === undefined) throw new Error("the seed has no B2 card");
      updated.title = "The refreshed B2 issue";
      getIssueMap.mockResolvedValue(recovered);
      await user.click(within(warning).getByRole("button", { name: "Retry" }));
      await screen.findByText("The refreshed B2 issue");
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      cleanup();
      client.clear();
    }
  }
);

test("a map's failure stays visible behind background admission and Retry promotes the read it joins", async () => {
  const sent: (string | null)[] = [];
  let waited = 0;
  const admission: ReadAdmission = {
    admit: ({ signal }) => {
      waited += 1;
      const { promise, reject } = Promise.withResolvers<never>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };
  const client = new DispatchQueryClient({
    api: createApiClient(
      async (_path, init) => {
        sent.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
        return sent.length === 1
          ? Response.json({ code: "UNAVAILABLE", error: "unavailable" }, { status: 503 })
          : Response.json(seed());
      },
      undefined,
      undefined,
      "refuse",
      admission
    ),
    defaultOptions: { queries: { retry: false } },
  });
  openPageLoadScope(client);
  const user = userEvent.setup();
  try {
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <IssueMap issueKey="R" />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const warning = await screen.findByRole("alert");
    expect(warning.textContent).toContain("Could not load the map.");
    act(() => refreshQueries(client, [{ exact: true, queryKey: ["issue-map", "R"] }]));
    await waitFor(() => expect(waited).toBe(1));
    expect(sent).toEqual(["initial"]);
    expect(screen.getByRole("alert")).toBe(warning);
    expect(within(warning).getByRole("button", { name: "Retry" })).not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await user.click(within(warning).getByRole("button", { name: "Retry" }));
    await screen.findByText("The B2 issue");
    expect(sent).toEqual(["initial", "interactive"]);
    expect(waited).toBe(1);
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    cleanup();
    client.clear();
  }
});

test.each(["arrows", "measurement"] as const)(
  "repaired %s restore arrows after a routing fault with the same card keys",
  async (repair) => {
    const errors = quietConsoleError();
    const rootFontSize = document.documentElement.style.fontSize;
    document.documentElement.style.fontSize = "16px";
    const media = window.matchMedia("(min-width: 64rem)");
    Object.defineProperty(media, "matches", { value: true });
    const matchMedia = spyOn(window, "matchMedia").mockReturnValue(media);
    let shifted = false;
    const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.getAttribute("data-map-card") === "A") return new DOMRect(48, 16, 256, 120);
      if (this.getAttribute("data-map-card") === "B")
        return new DOMRect(shifted ? 656 : 352, 16, 256, 120);
      if (this.querySelector("[data-map-lane]")) return new DOMRect(0, 0, 960, 152);
      return new DOMRect();
    });
    const realRoute = arrowRouter.routeArrows;
    let broken = true;
    const router = spyOn(arrowRouter, "routeArrows").mockImplementation((layout) => {
      if (broken) throw new Error("injected routing fault");
      return realRoute(layout);
    });
    const answer: IssueMapResponse = {
      arrows: [{ from: "A", links: 1, to: "B" }],
      lanes: [
        { cards: [card({ column: 0, key: "A" }), card({ column: 1, key: "B" })], head: null },
      ],
      outside: [],
    };
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    getIssueMap.mockResolvedValue(answer);
    try {
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <IssueMap issueKey="R" />
          </MemoryRouter>
        </QueryClientProvider>
      );
      await waitFor(() => expect(errors).toHaveBeenCalled());
      expect(document.querySelector("[data-map-arrow]")).toBeNull();
      expect(cardOf("A")).not.toBeNull();
      expect(await screen.findAllByText("The map's arrows could not be drawn.")).toHaveLength(1);
      within(cardOf("A")).getByText("Unblocks B");
      within(cardOf("B")).getByText("After A");
      broken = false;
      if (repair === "arrows") {
        act(() =>
          client.setQueryData(["issue-map", "R"], {
            ...answer,
            arrows: [{ from: "B", links: 1, to: "A" }],
          })
        );
      } else {
        shifted = true;
        act(() => window.dispatchEvent(new Event("resize")));
      }
      await waitFor(() => expect(document.querySelectorAll("[data-map-arrow]").length).toBe(1), {
        timeout: 1_000,
      });
      expect(screen.queryByText("The map's arrows could not be drawn.")).toBeNull();
    } finally {
      cleanup();
      client.clear();
      router.mockRestore();
      boxes.mockRestore();
      matchMedia.mockRestore();
      document.documentElement.style.fontSize = rootFontSize;
    }
  }
);
