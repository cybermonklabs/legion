import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import {
  type IssueMapCard,
  type IssueMapHead,
  type IssueMapResponse,
  WrittenIssueEventPayloadSchema,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import ELK from "elkjs/lib/elk.bundled.js";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { issue } from "../../__tests__/issue-picks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import { IssueMap } from "./IssueMap";
import * as jobs from "./issue-map-jobs";
import { arrangeIssueMap } from "./issue-map-layout";

const AT = "2026-11-19T12:00:00Z";
const root = { key: "R", title: "Release the build", status: "todo" };
const elk = new ELK();
let getIssueMap: Mock<typeof api.getIssueMap>;
let layoutJobs: Mock<typeof jobs.requestMapLayout>;

const layOutForTest: typeof jobs.requestMapLayout = (answer, profile, receive) => {
  let cancelled = false;
  void arrangeIssueMap(answer, profile, (graph) => elk.layout(graph)).then((layout) => {
    if (!cancelled) act(() => receive(layout));
  });
  return () => {
    cancelled = true;
  };
};

beforeEach(() => {
  getIssueMap = spyOn(api, "getIssueMap");
  layoutJobs = spyOn(jobs, "requestMapLayout").mockImplementation(layOutForTest);
});

afterEach(() => {
  cleanup();
  getIssueMap.mockRestore();
  layoutJobs.mockRestore();
});

function head(over: Partial<IssueMapHead> & { key: string }): IssueMapHead {
  return {
    active_at: AT,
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

function seed(): IssueMapResponse {
  return {
    arrows: [
      { from: "B1", links: 1, to: "B2" },
      { from: "B2", links: 1, to: "C1" },
    ],
    lanes: [
      { cards: [card({ key: "A" })], head: null },
      {
        cards: [
          card({ key: "B1", status: "done", subtree_done: 1 }),
          card({ key: "B2", status: "in_progress", subtree_total: 2, resolved_priority: 2 }),
        ],
        head: head({ key: "B", status: "in_progress", subtree_done: 1, subtree_total: 4 }),
      },
      { cards: [card({ key: "C1" })], head: head({ key: "C", status: "backlog" }) },
    ],
    outside: [{ key: "X", status: "todo", title: "The outside issue", waited_on_by: ["A"] }],
  };
}

function mountedMap(client: QueryClient) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssueMap issue={root} />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

async function drawMap(answer: IssueMapResponse): Promise<void> {
  getIssueMap.mockResolvedValue(answer);
  render(
    <MemoryRouter>
      <IssueMap issue={root} />
    </MemoryRouter>
  );
  await screen.findByTestId("issue-map");
  if ((answer.lanes ?? []).length > 0) {
    await screen.findByRole("region", { name: "Pan issue map" });
  }
}

function cardOf(key: string): HTMLElement {
  const drawn = document.querySelector<HTMLElement>(`[data-map-card="${key}"]`);
  if (drawn === null) throw new Error(`the map drew no issue card for ${key}`);
  return drawn;
}

function markedCards(): string[] {
  return [...document.querySelectorAll("[data-map-card][data-map-marked]")]
    .map((marked) => marked.getAttribute("data-map-card") ?? "")
    .sort();
}

function dependencies(): string[] {
  return [...document.querySelectorAll("polyline[data-map-dependency]")]
    .map((edge) => edge.getAttribute("data-map-dependency") ?? "")
    .sort();
}

function refreshMap(client: QueryClient) {
  refreshQueries(
    client,
    eventRefreshTargets({
      actor: { id: "alice", kind: "user" },
      created_at: AT,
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
}

test("the compact map shows the parent and every visible issue with its dependency links", async () => {
  await drawMap(seed());
  expect(cardOf("R").textContent).toContain("Release the build");
  expect(
    [...document.querySelectorAll("[data-map-child]")]
      .map((tile) => tile.getAttribute("data-map-child"))
      .sort()
  ).toEqual(["A", "B", "B1", "B2", "C", "C1"]);
  expect(dependencies()).toEqual(["B1:B2", "B2:C1"]);
  expect(cardOf("B2").getAttribute("href")).toBe("/issues/B2");
  expect(within(cardOf("B1")).getByRole("img", { name: "Done" })).toBeDefined();
  expect(within(cardOf("B2")).getByRole("img", { name: "In progress" })).toBeDefined();
  expect(cardOf("A").getAttribute("aria-description")).toContain("Waits on X The outside issue");
  expect(cardOf("B2").getAttribute("aria-description")).toContain(
    "P2. 0/2 done. After B1. Unblocks C1"
  );
});

test("both directions in a dependency loop remain drawn and named", async () => {
  await drawMap({
    arrows: [
      { from: "A", to: "B", links: 1 },
      { from: "B", to: "A", links: 1 },
    ],
    lanes: [
      { head: null, cards: [card({ key: "A", group: ["B"] }), card({ key: "B", group: ["A"] })] },
    ],
    outside: [],
  });
  expect(dependencies()).toEqual(["A:B", "B:A"]);
  expect(cardOf("A").getAttribute("aria-description")).toContain("In a loop with B");
  expect(cardOf("B").getAttribute("aria-description")).toContain("In a loop with A");
});

test("pointing at a card marks its neighbors and leaving it restores the keyboard mark", async () => {
  const user = userEvent.setup();
  await drawMap(seed());
  act(() => cardOf("B2").focus());
  expect(markedCards()).toEqual(["B1", "B2", "C1"]);
  await user.hover(cardOf("A"));
  expect(markedCards()).toEqual(["A"]);
  await user.unhover(cardOf("A"));
  expect(document.activeElement).toBe(cardOf("B2"));
  expect(markedCards()).toEqual(["B1", "B2", "C1"]);
});

test("the map keeps the drawn graph until its refreshed layout is ready", async () => {
  const initial = seed();
  const refreshed: IssueMapResponse = {
    ...initial,
    arrows: [...(initial.arrows ?? []), { from: "C1", links: 1, to: "D" }],
    lanes: [...(initial.lanes ?? []), { cards: [card({ key: "D" })], head: null }],
  };
  const held = Promise.withResolvers<void>();
  layoutJobs.mockImplementation((answer, profile, receive) => {
    if (!(answer.arrows ?? []).some(({ to }) => to === "D"))
      return layOutForTest(answer, profile, receive);
    let cancelled = false;
    void held.promise.then(async () => {
      const layout = await arrangeIssueMap(answer, profile, (graph) => elk.layout(graph));
      if (!cancelled) act(() => receive(layout));
    });
    return () => {
      cancelled = true;
    };
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  getIssueMap.mockResolvedValue(initial);
  const view = mountedMap(client);
  try {
    const viewport = await screen.findByRole("region", { name: "Pan issue map" });
    expect(dependencies()).toEqual(["B1:B2", "B2:C1"]);
    act(() => {
      client.setQueryData(["issue-map", "R"], refreshed);
    });
    await waitFor(() => expect(viewport.getAttribute("aria-busy")).toBe("true"));
    expect(screen.queryByText("The D issue")).toBeNull();
    expect(dependencies()).toEqual(["B1:B2", "B2:C1"]);
    await act(async () => {
      held.resolve();
    });
    await screen.findByText("The D issue");
    expect(dependencies()).toEqual(["B1:B2", "B2:C1", "C1:D"]);
    expect(viewport.getAttribute("aria-busy")).toBe("false");
  } finally {
    view.unmount();
    client.clear();
  }
});

test("a tree of more cards than the map draws says so and draws none", async () => {
  await drawMap({ arrows: [], lanes: [], outside: [], too_many: { cards: 201 } });
  screen.getByText("201 issues in two levels: too many to draw.");
  expect(document.querySelector("[data-map-card]")).toBeNull();
  expect(layoutJobs).not.toHaveBeenCalled();
});

test("production retries a 503 twice but never repeats the bounded map refusal", async () => {
  await onFakeClock(async () => {
    const client = appQueryClient();
    getIssueMap.mockImplementation(async (key) => {
      if (key === "TOO-LARGE")
        throw new ApiError(422, { code: "MAP_TOO_LARGE", error: "too large", limit: 10_000 });
      throw new ApiError(503, { code: "UNAVAILABLE", error: "try again" });
    });
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <IssueMap issue={{ ...root, key: "TOO-LARGE" }} />
          <IssueMap issue={{ ...root, key: "TRANSIENT" }} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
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
      expect(layoutJobs).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      client.clear();
    }
  });
});

test("a refused map reports a failed event reread and Retry recovers a valid map", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();
  getIssueMap
    .mockRejectedValueOnce(
      new ApiError(422, { code: "MAP_TOO_LARGE", error: "too large", limit: 10_000 })
    )
    .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "unavailable" }))
    .mockResolvedValue(seed());
  const view = mountedMap(client);
  try {
    const refusal = await screen.findByText(
      "The tree holds more than 10000 issues: too many to read."
    );
    expect(document.querySelector("[data-map-card]")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    act(() => refreshMap(client));
    const warning = await screen.findByRole("alert");
    expect(warning.textContent).toContain(
      "Could not refresh the map. Showing the last loaded map."
    );
    expect(refusal.isConnected).toBe(true);
    await user.click(within(warning).getByRole("button", { name: "Retry" }));
    await screen.findByText("The B2 issue");
    expect(dependencies()).toEqual(["B1:B2", "B2:C1"]);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(refusal.isConnected).toBe(false);
    expect(getIssueMap.mock.calls).toEqual([["R"], ["R"], ["R"]]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test.each([false, true])(
  "a failed map read keeps a cached answer or names the failure (cached=%j)",
  async (cached) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const user = userEvent.setup();
    getIssueMap.mockRejectedValue(new ApiError(503, { code: "UNAVAILABLE", error: "unavailable" }));
    if (cached) getIssueMap.mockResolvedValueOnce(seed());
    const view = mountedMap(client);
    try {
      if (cached) await screen.findByText("The B2 issue");
      await act(async () => {
        await client.refetchQueries({ queryKey: ["issue-map", "R"] });
      });
      const warning = await screen.findByRole("alert");
      expect(warning.textContent).toContain(
        cached
          ? "Could not refresh the map. Showing the last loaded map."
          : "Could not load the map."
      );
      if (cached) {
        expect(cardOf("B2").textContent).toContain("The B2 issue");
        expect(dependencies()).toEqual(["B1:B2", "B2:C1"]);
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
      view.unmount();
      client.clear();
    }
  }
);

test("a later event can recover the map after a layout worker failure", async () => {
  layoutJobs.mockImplementationOnce((_answer, _profile, receive) => {
    receive(null);
    return () => undefined;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const answer = seed();
  getIssueMap.mockResolvedValue(answer);
  const view = mountedMap(client);
  try {
    await screen.findByText("Could not draw the map.");
    expect(dependencies()).toEqual([]);
    getIssueMap.mockResolvedValue({ ...answer, arrows: [{ from: "B2", links: 1, to: "B1" }] });
    act(() => refreshMap(client));
    await screen.findByText("The B2 issue");
    expect(dependencies()).toEqual(["B2:B1"]);
  } finally {
    view.unmount();
    client.clear();
  }
});
