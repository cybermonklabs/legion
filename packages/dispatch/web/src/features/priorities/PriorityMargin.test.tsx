import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type { PriorityAct } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { priorityHistoryQuery } from "../../api/queries";
import * as activityModel from "../activity/activity-model";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PriorityMargin } from "./PriorityMargin";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const alice = { id: "alice", kind: "user" };
const bob = { id: "bob", kind: "user" };

const HISTORY: PriorityAct[] = [
  {
    actor: bob,
    asserted: false,
    at: "2026-11-12T12:00:00Z",
    field: "advances",
    issue: "CORE-4",
    value: "",
  },
  {
    actor: alice,
    asserted: true,
    at: "2026-11-12T11:00:00Z",
    field: "advances",
    issue: "CORE-4",
    value: "",
  },
  {
    actor: alice,
    asserted: true,
    at: "2026-11-12T10:00:00Z",
    field: "rank",
    issue: "",
    value: "0|hzzzzz:",
  },
  {
    actor: bob,
    asserted: true,
    at: "2026-11-11T09:00:00Z",
    field: "owner",
    issue: "",
    value: "INFRA controller",
  },
  {
    actor: bob,
    asserted: true,
    at: "2026-11-11T08:00:00Z",
    field: "title",
    issue: "",
    value: "Rocq and Lean speed work restarted",
  },
  {
    actor: alice,
    asserted: true,
    at: "2026-11-10T09:00:00Z",
    field: "description",
    issue: "",
    value: "# Why\n\nSpeedruns run again.",
  },
  {
    actor: alice,
    asserted: true,
    at: "2026-11-10T09:00:00Z",
    field: "state",
    issue: "",
    value: "live",
  },
];

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function PriorityWithWork({ work }: { work: readonly string[] }) {
  return (
    <>
      <section aria-label="Work advancing this priority">
        {work.map((key) => (
          <p key={key}>{key}</p>
        ))}
      </section>
      <PriorityMargin id="rocq-lean" />
    </>
  );
}

function historyPage(acts: readonly PriorityAct[]) {
  return { items: [...acts].reverse(), limit: 200, offset: 0, total: acts.length };
}

function margin(acts: PriorityAct[] = HISTORY) {
  const history = spyOn(api, "listPriorityActs").mockResolvedValue(historyPage(acts));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = (work: readonly string[]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PriorityWithWork work={work} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(["CORE-4"]));
  restores.push(() => {
    view.unmount();
    client.clear();
    history.mockRestore();
  });
  return {
    client,
    history,
    rereadWork: (work: readonly string[]) => view.rerender(page(work)),
    view,
  };
}

function entries(): { at: string; who: string; words: string }[] {
  const list = screen.getByRole("complementary", { name: "Margin" });
  return within(list)
    .getAllByRole("listitem")
    .map((item) => {
      const lines = [...item.querySelectorAll("p")];
      return {
        at: item.querySelector("time")?.getAttribute("datetime") ?? "",
        who: (lines.at(-2)?.textContent ?? "").split(" ·")[0] ?? "",
        words: lines.at(-1)?.textContent ?? "",
      };
    });
}

function relativeDayHeadings(): { at: string; heading: string }[] {
  const list = screen.getByRole("complementary", { name: "Margin" });
  return within(list)
    .getAllByText(/^(Today|Yesterday)$/)
    .map((heading) => ({
      at: heading.closest("li")?.querySelector("time")?.getAttribute("datetime") ?? "",
      heading: heading.textContent ?? "",
    }));
}

function startInLosAngeles() {
  const previousZone = process.env.TZ;
  restores.push(() => {
    setSystemTime();
    if (previousZone === undefined) delete process.env.TZ;
    else process.env.TZ = previousZone;
  });
  process.env.TZ = "America/Los_Angeles";
  setSystemTime(new Date("2026-11-12T18:00:00Z"));
}

test("the margin lists the priority's own history, newest first, with each actor and time", async () => {
  const { history } = margin();
  await screen.findByText("retracted the relation to the issue CORE-4");
  expect(history).toHaveBeenCalledWith("rocq-lean", { limit: 200, offset: 0, sort: "at" });
  expect(entries()).toEqual([
    { at: "2026-11-12T12:00:00Z", who: "bob", words: "retracted the relation to the issue CORE-4" },
    { at: "2026-11-12T11:00:00Z", who: "alice", words: "related the issue CORE-4" },
    { at: "2026-11-12T10:00:00Z", who: "alice", words: "moved the order" },
    { at: "2026-11-11T09:00:00Z", who: "bob", words: "wrote the owner “INFRA controller”" },
    {
      at: "2026-11-11T08:00:00Z",
      who: "bob",
      words: "wrote the title “Rocq and Lean speed work restarted”",
    },
    { at: "2026-11-10T09:00:00Z", who: "alice", words: "wrote the description" },
    { at: "2026-11-10T09:00:00Z", who: "alice", words: "wrote this priority" },
  ]);
});

test("a work-list change does not recompute unchanged priority history", async () => {
  const labels = spyOn(activityModel, "dayLabel");
  restores.push(() => labels.mockRestore());
  const { rereadWork } = margin();
  await screen.findByText("retracted the relation to the issue CORE-4");
  expect(labels).toHaveBeenCalled();
  const calls = labels.mock.calls.length;
  const before = entries();

  rereadWork(["CORE-4", "CORE-5"]);

  expect(
    within(screen.getByRole("region", { name: "Work advancing this priority" })).getByText("CORE-5")
  ).toBeVisible();
  expect(labels).toHaveBeenCalledTimes(calls);
  expect(entries()).toEqual(before);
});

test.each([
  {
    name: "midnight",
    at: "2026-11-13T08:00:00Z",
    now: "2026-11-13T08:01:00Z",
    zone: "America/Los_Angeles",
    headings: [
      { at: "2026-11-13T08:00:00Z", heading: "Today" },
      { at: "2026-11-12T12:00:00Z", heading: "Yesterday" },
    ],
  },
  {
    name: "a zone change to the next calendar day",
    at: "2026-11-12T19:00:00Z",
    now: "2026-11-12T20:00:00Z",
    zone: "Pacific/Auckland",
    headings: [
      { at: "2026-11-12T19:00:00Z", heading: "Today" },
      { at: "2026-11-12T10:00:00Z", heading: "Yesterday" },
    ],
  },
])(
  "a new history act appears under current headings without a parent work-list change after $name",
  async ({ at, now, zone, headings }) => {
    startInLosAngeles();
    const { client } = margin();
    await screen.findByText("retracted the relation to the issue CORE-4");
    const before = entries();
    expect(relativeDayHeadings()).toEqual([
      { at: "2026-11-12T12:00:00Z", heading: "Today" },
      { at: "2026-11-11T09:00:00Z", heading: "Yesterday" },
    ]);
    const newest: PriorityAct = {
      actor: alice,
      asserted: true,
      at,
      field: "title",
      issue: "",
      value: "Speed work completed",
    };

    process.env.TZ = zone;
    setSystemTime(new Date(now));
    await act(async () => {
      client.setQueryData(priorityHistoryQuery("rocq-lean").queryKey, [newest, ...HISTORY]);
    });

    await screen.findByText("wrote the title “Speed work completed”");
    expect(entries()).toEqual([
      { at, who: "alice", words: "wrote the title “Speed work completed”" },
      ...before,
    ]);
    expect(relativeDayHeadings()).toEqual([...headings]);
  }
);

test("a zone that changes and changes back between two work-list changes leaves current headings", async () => {
  startInLosAngeles();
  const { client, rereadWork } = margin();
  await screen.findByText("retracted the relation to the issue CORE-4");
  const at = "2026-11-12T10:00:00Z";
  const newest: PriorityAct = {
    actor: alice,
    asserted: true,
    at,
    field: "title",
    issue: "",
    value: "Speed work completed",
  };

  process.env.TZ = "Pacific/Auckland";
  await act(async () => {
    client.setQueryData(priorityHistoryQuery("rocq-lean").queryKey, [newest]);
  });
  await screen.findByText("wrote the title “Speed work completed”");
  expect(relativeDayHeadings()).toEqual([{ at, heading: "Yesterday" }]);

  process.env.TZ = "America/Los_Angeles";
  rereadWork(["CORE-4", "CORE-5"]);

  expect(relativeDayHeadings()).toEqual([{ at, heading: "Today" }]);
});

test("the visibility a priority is written with is no entry of the margin", async () => {
  const visibility: PriorityAct = {
    actor: alice,
    asserted: true,
    at: "2026-11-10T09:00:00Z",
    field: "visibility",
    issue: "",
    value: "everyone",
  };
  margin([...HISTORY, visibility]);
  await screen.findByText("wrote this priority");
  expect(entries().map(({ words }) => words)).toEqual([
    "retracted the relation to the issue CORE-4",
    "related the issue CORE-4",
    "moved the order",
    "wrote the owner “INFRA controller”",
    "wrote the title “Rocq and Lean speed work restarted”",
    "wrote the description",
    "wrote this priority",
  ]);
});

test("the day the acts fall on heads them, once each", async () => {
  margin(
    HISTORY.map((act) => {
      const at = new Date(act.at);
      return {
        ...act,
        at: new Date(
          at.getUTCFullYear(),
          at.getUTCMonth(),
          at.getUTCDate(),
          at.getUTCHours(),
          at.getUTCMinutes()
        ).toISOString(),
      };
    })
  );
  await screen.findByText("moved the order");
  const headed = [...document.querySelectorAll("li")].map((item) =>
    [...item.querySelectorAll("p")].length === 3 ? "heads a day" : "under one"
  );
  expect(headed).toEqual([
    "heads a day",
    "under one",
    "under one",
    "heads a day",
    "under one",
    "heads a day",
    "under one",
  ]);
});

test("a history that cannot be read says so, and lists nothing", async () => {
  const history = spyOn(api, "listPriorityActs").mockRejectedValue(new Error("no"));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <PriorityMargin id="rocq-lean" />
    </QueryClientProvider>
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    history.mockRestore();
  });
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "Could not load what happened to this priority."
  );
  expect(screen.queryAllByRole("listitem").length).toBe(0);
});

test("a loaded history stays when a later read gets no answer, and goes when Dispatch refuses it", async () => {
  const history = spyOn(api, "listPriorityActs").mockResolvedValue(historyPage(HISTORY));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PriorityMargin id="rocq-lean" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    history.mockRestore();
  });
  const readAgain = (error: Error) => {
    history.mockRejectedValue(error);
    return act(() =>
      client.invalidateQueries({ queryKey: priorityHistoryQuery("rocq-lean").queryKey })
    );
  };
  await screen.findByText("moved the order");
  await readAgain(noAnswer());
  expect(screen.getByText("moved the order")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();

  await readAgain(refusal());
  expect(screen.queryByText("moved the order")).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent(
    "Could not load what happened to this priority."
  );
});

test("consecutive writes of one field by one person read as one entry, at the newest", async () => {
  const write = (at: string, field: string, actor = alice, value = "") => ({
    actor,
    asserted: true,
    at,
    field,
    issue: "",
    value,
  });
  margin([
    write("2026-11-12T10:00:03Z", "description"),
    write("2026-11-12T10:00:02Z", "description"),
    write("2026-11-12T10:00:01Z", "description"),
    write("2026-11-12T10:00:00Z", "title", alice, "Speedruns"),
    write("2026-11-12T09:59:59Z", "description"),
    write("2026-11-12T09:59:58Z", "description", bob),
    write("2026-11-12T09:59:57Z", "description"),
  ]);
  await screen.findByText("wrote the title “Speedruns”");
  expect(entries()).toEqual([
    { at: "2026-11-12T10:00:03Z", who: "alice", words: "wrote the description" },
    { at: "2026-11-12T10:00:00Z", who: "alice", words: "wrote the title “Speedruns”" },
    { at: "2026-11-12T09:59:59Z", who: "alice", words: "wrote the description" },
    { at: "2026-11-12T09:59:58Z", who: "bob", words: "wrote the description" },
    { at: "2026-11-12T09:59:57Z", who: "alice", words: "wrote the description" },
  ]);
});

test("writes of one field by two sessions of one person do not fold together", async () => {
  const session = (id: string) => ({ id, kind: "session", owner: "alice" });
  const write = (at: string, actor: { id: string; kind: string; owner: string }) => ({
    actor,
    asserted: true,
    at,
    field: "description",
    issue: "",
    value: "",
  });
  margin([
    write("2026-11-12T10:00:03Z", session("session-one")),
    write("2026-11-12T10:00:02Z", session("session-one")),
    write("2026-11-12T10:00:01Z", session("session-two")),
    write("2026-11-12T10:00:00Z", session("session-two")),
  ]);
  await screen.findAllByText("wrote the description");
  expect(entries().map(({ at, words }) => ({ at, words }))).toEqual([
    { at: "2026-11-12T10:00:03Z", words: "wrote the description" },
    { at: "2026-11-12T10:00:01Z", words: "wrote the description" },
  ]);
});
