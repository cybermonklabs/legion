import { expect, test } from "bun:test";
import type { IssueRow, PageOfIssueRow } from "@legion/contracts/dispatch-api-v2";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ActivityOpenPage } from "./ActivityOpenPage";
import { OPEN_PAGE, OPEN_ROWS, openAnswer, QUIET_PAGE, QUIET_ROWS } from "./open-fixture";
import { OPEN_LIMIT } from "./open-read";
import { shortTitle } from "./open-words";

const ADDRESS =
  "/activity?project=ACT&root=ACT-10&from=2026-12-26T05%3A42%3A00.000Z&to=2027-01-02T05%3A42%3A00.000Z";

const WORDS_THAT_MUST_NOT_APPEAR = [
  "lower bound",
  "recorded",
  "read model",
  "credited to",
  "could not verify",
  "selection",
  "coverage",
  "unknown",
  "active effort",
  "classified waiting",
  "min old",
  "next actor",
  "wait started",
];

function answerOpen(answer: (url: URL) => PageOfIssueRow, asked: URL[] = []): URL[] {
  answerRequests(
    http.get("/api/v2/activity", ({ request }) => {
      const url = new URL(request.url);
      asked.push(url);
      return Response.json(answer(url));
    })
  );
  return asked;
}

function mount(address = ADDRESS) {
  return renderWithQueries(
    <MemoryRouter initialEntries={[address]}>
      <ActivityOpenPage />
    </MemoryRouter>
  );
}

function section(name: string): HTMLElement {
  return screen.getByRole("region", { name });
}

test("the first line names the scope, how much of its tree is done and the cut of the data", async () => {
  answerOpen(() => openAnswer());
  mount();
  expect(
    (await screen.findByRole("heading", { level: 1, name: "Export the account data" })).textContent
  ).toBe("Export the account data");
  expect(screen.getByText("7 of 17 issues below done")).toBeTruthy();
  expect(screen.getByText("Data to", { exact: false }).textContent).toBe("Data to 2 Jan 05:42");
});

test("the counts stand on one line, and only the counts above zero of the optional ones", async () => {
  answerOpen(() => openAnswer());
  const view = mount();
  await screen.findByText("Waits for a person");
  const counts = view.container.querySelector("p");
  expect(counts?.textContent).toBe(
    "10 open · 1 late · 3 questions for a person · 1 blocked · 1 moving now · 4 agents at work · 2 standing still · 1 finished since 26 Dec"
  );

  view.unmount();
  answerOpen(() => openAnswer(QUIET_ROWS, QUIET_PAGE));
  const quiet = mount();
  await screen.findByText("Moving now");
  expect(quiet.container.querySelector("p")?.textContent).toBe(
    "2 open · no due dates · 1 moving now · 1 agent at work · 0 finished since 26 Dec"
  );
});

test("the six groups stand in their order, each header with its count and its order", async () => {
  answerOpen(() => openAnswer());
  mount();
  await screen.findByText("Waits for a person");
  const heads = screen.getAllByRole("heading", { level: 2 }).map((head) => head.textContent);
  expect(heads).toEqual([
    "Late1",
    "Waits for a person2 · oldest first",
    "Blocked by other work1",
    "Moving now1",
    "Close to done1",
    "Standing still2 · longest first",
  ]);
  expect(
    within(section("Standing still"))
      .getAllByRole("listitem")
      .map((row) => row.textContent)
  ).toEqual([
    "ACT-17Rebuild the search indexagent stopped · 40 h",
    "ACT-18Trim the nightly jobcheck failed on #398 +1 · 10 h",
  ]);
});

test("a run of empty groups is one grey line where the first of them stands", async () => {
  answerOpen(() => openAnswer(QUIET_ROWS, QUIET_PAGE));
  mount();
  await screen.findByText("Moving now");
  expect(
    screen.getByText("None late (no due dates) · none waits for a person · none blocked")
  ).toBeTruthy();
  expect(screen.getByText("None close to done · none standing still")).toBeTruthy();
  expect(screen.getAllByRole("heading", { level: 2 }).map((head) => head.textContent)).toEqual([
    "Moving now1",
  ]);
});

test("with three blocked rows or fewer, each blocker stands under its issue with its status", async () => {
  answerOpen(() => openAnswer());
  mount();
  await screen.findByText("Blocked by other work");
  const rows = within(section("Blocked by other work"))
    .getAllByRole("listitem")
    .map((row) => row.textContent);
  expect(rows).toEqual([
    "ACT-14Move the reader to the new tablewaits for ACT-20 (in progress) +1",
    "ACT-20Create the new tablein progress",
    "ACT-21Backfill the new tablebacklog",
  ]);
});

test("with more than three blocked rows, no blocker stands under them", async () => {
  const blocked = OPEN_ROWS.find((row) => row.key === "ACT-14");
  if (blocked?.open === undefined) throw new Error("the fixture has no blocked row");
  const rows = ["ACT-31", "ACT-32", "ACT-33", "ACT-34"].map((key) => ({ ...blocked, key }));
  answerOpen(() => openAnswer(rows, { ...OPEN_PAGE, counts: { ...OPEN_PAGE.counts, blocked: 4 } }));
  mount();
  await screen.findByText("Blocked by other work");
  expect(within(section("Blocked by other work")).getAllByRole("listitem")).toHaveLength(4);
});

test("not started and finished fold into one closed line each, count first, with their rows inside", async () => {
  answerOpen(() => openAnswer());
  mount();
  await screen.findByText("Waits for a person");
  const folds = [
    screen.getByRole("button", { name: "2 not started · 1 todo, 1 backlog" }),
    screen.getByRole("button", { name: "1 finished since 26 Dec · 6 earlier" }),
  ];
  expect(folds.map((fold) => fold.getAttribute("aria-expanded"))).toEqual(["false", "false"]);
  expect(within(section("2 not started")).queryAllByRole("listitem")).toHaveLength(0);
  const user = userEvent.setup();
  for (const fold of folds) await user.click(fold);
  expect(
    within(section("2 not started"))
      .getAllByRole("listitem")
      .map((row) => row.textContent)
  ).toEqual(["ACT-19Plan the second exporttodo", "ACT-22Drop the old tablebacklog · quiet 5 d"]);
  expect(
    within(section("1 finished since 26 Dec"))
      .getAllByRole("listitem")
      .map((row) => row.textContent)
  ).toEqual(["ACT-23Add the export buttondone 1 Jan 15:04"]);
});

test("a row shows the short title and links its key, and its tooltip holds the full title and each question", async () => {
  answerOpen(() => openAnswer());
  mount();
  await screen.findByText("Waits for a person");
  const row = within(section("Waits for a person")).getAllByRole("listitem")[0];
  expect(row?.textContent).toBe("ACT-12Pick the retention window2 questions for dana · 5 h");
  expect(row?.getAttribute("title")).toBe(
    "Pick the retention window: thirty or ninety days\n? Which window do we keep?\n? Who signs off on the change?"
  );
  expect(
    within(row as HTMLElement)
      .getByRole("link", { name: "ACT-12" })
      .getAttribute("href")
  ).toBe("/issues/ACT-12");
});

test("the short title drops brackets and cuts at the first colon, semicolon or dash past 14 characters", () => {
  expect(shortTitle("Ship the quarterly export (phase two)")).toBe("Ship the quarterly export");
  expect(shortTitle("Pick the retention window: thirty or ninety days")).toBe(
    "Pick the retention window"
  );
  expect(shortTitle("Create the new table - with its indexes")).toBe("Create the new table");
  expect(shortTitle("Fix it: now")).toBe("Fix it: now");
  expect(shortTitle("Rebuild the search index — all shards")).toBe("Rebuild the search index");
});

const MANY_PAGE = {
  ...QUIET_PAGE,
  counts: { ...QUIET_PAGE.counts, moving: 0, not_started: 250, open: 250 },
  not_started: [{ count: 250, status: "backlog" }],
};

test("the page reads every page of the open issues, by issue with state=open, 200 rows at a time", async () => {
  const many = Array.from({ length: 250 }, (_, index) => ({
    ...QUIET_ROWS[1],
    key: `ACT-${1000 + index}`,
    open: QUIET_ROWS[1]?.open,
    parent: null,
    state: "open",
    title: `Issue ${index}`,
  }));
  const asked = answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    return openAnswer(many.slice(offset, offset + OPEN_LIMIT), MANY_PAGE, {
      offset,
      total: many.length,
    });
  });
  mount();
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "250 not started · 250 backlog" }));
  expect(asked.map((url) => url.searchParams.get("offset"))).toEqual(["0", "200"]);
  const first = asked[0];
  expect(first?.searchParams.get("by")).toBe("issue");
  expect(first?.searchParams.get("state")).toBe("open");
  expect(first?.searchParams.get("limit")).toBe(String(OPEN_LIMIT));
  expect(first?.searchParams.get("root")).toBe("ACT-10");
  expect(within(section("250 not started")).getAllByRole("listitem")).toHaveLength(250);
  expect(screen.getByText("ACT-1249")).toBeTruthy();
});

test("with no total, the page reads the next page until one comes back short", async () => {
  const rows = Array.from({ length: 450 }, (_, index) => ({
    ...(QUIET_ROWS[1] as IssueRow),
    key: `ACT-${2000 + index}`,
    title: `Issue ${index}`,
  }));
  const asked = answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    return openAnswer(rows.slice(offset, offset + OPEN_LIMIT), MANY_PAGE, { offset, total: null });
  });
  mount();
  await screen.findByRole("button", { name: "250 not started · 250 backlog" });
  expect(asked.map((url) => url.searchParams.get("offset"))).toEqual(["0", "200", "400"]);
});

test("facts the records lack stand in one grey line at the foot of the card", async () => {
  answerOpen(() => openAnswer(QUIET_ROWS, QUIET_PAGE));
  mount();
  expect(
    await screen.findByText("pull requests not read from GitHub · 1 issue with no Dispatch record")
  ).toBeTruthy();
});

test("no word the page must not use stands anywhere on it", async () => {
  answerOpen(() => openAnswer());
  const view = mount();
  await screen.findByText("Waits for a person");
  const text = (view.container.textContent ?? "").toLowerCase();
  for (const word of WORDS_THAT_MUST_NOT_APPEAR) expect(text).not.toContain(word);
});

test("a read that fails shows the failure with a way to read again", async () => {
  answerRequests(
    http.get("/api/v2/activity", () =>
      Response.json({ code: "INTERNAL", message: "boom" }, { status: 500 })
    )
  );
  mount();
  expect(await screen.findByText("Could not load the open issues.", { exact: false })).toBeTruthy();
  expect(screen.getByRole("button", { name: /again|retry/i })).toBeTruthy();
});
