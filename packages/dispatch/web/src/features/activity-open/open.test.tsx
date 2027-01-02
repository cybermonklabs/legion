import { expect, test } from "bun:test";
import { DISPATCH_WEB_READ_HEADER } from "@legion/contracts/dispatch-api-limits";
import type {
  IssueRow,
  OpenBlocker,
  OpenPage,
  PageOfIssueRow,
} from "@legion/contracts/dispatch-api-v2";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { ACTIVITY_WINDOW_MS, NO_EXPERIMENT_SCOPE } from "../activity-shell/activity-address";
import { ActivityOpenPage } from "./ActivityOpenPage";
import {
  BACKLOG_ROW,
  OPEN_PAGE,
  OPEN_ROWS,
  openAnswer,
  QUIET_PAGE,
  QUIET_ROWS,
} from "./open-fixture";
import { OPEN_LIMIT, readOpenPage } from "./open-read";
import { shortTitle } from "./open-words";

const ADDRESS =
  "/activity?project=ACT&root=ACT-10&from=2026-12-26T05%3A42%3A00.000Z&to=2027-01-02T05%3A42%3A00.000Z";

const SCOPE = {
  experiment: NO_EXPERIMENT_SCOPE,
  project: "ACT",
  root: "ACT-10",
  window: { from: "2026-12-26T05:42:00Z", to: "2027-01-02T05:42:00Z" },
};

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
    "ACT-18Trim the nightly jobcheck failed on #39811 +1 · 10 h",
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

test("exactly three blocked issues still show all their blockers", async () => {
  const blocked = OPEN_ROWS.find((row) => row.key === "ACT-14");
  if (blocked?.open === undefined) throw new Error("the fixture has no blocked row");
  const open = blocked.open;
  const blockers: OpenBlocker[] = [
    ...open.blockers,
    { key: "ACT-25", status: "todo", title: "Review the schema" },
    { key: "ACT-26", status: "todo", title: "Update the client" },
  ];
  answerOpen(() =>
    openAnswer(
      ["ACT-31", "ACT-32", "ACT-33"].map((key) => ({
        ...blocked,
        key,
        open: { ...open, blockers },
      }))
    )
  );
  mount();
  await screen.findByText("Blocked by other work");
  const group = within(section("Blocked by other work"));
  expect(group.getAllByRole("listitem")).toHaveLength(15);
  expect(group.getAllByRole("link", { name: "ACT-26" })).toHaveLength(3);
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

const MANY_PAGE: OpenPage = {
  ...QUIET_PAGE,
  counts: { ...QUIET_PAGE.counts, moving: 0, not_started: 250, open: 250 },
  not_started: [{ count: 250, status: "backlog" }],
};

test("the page reads every page of the open issues, by issue with state=open, 200 rows at a time", async () => {
  const many = Array.from({ length: 250 }, (_, index) => ({
    ...BACKLOG_ROW,
    key: `ACT-${1000 + index}`,
    parent: null,
    state: "backlog" as const,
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
    ...BACKLOG_ROW,
    key: `ACT-${2000 + index}`,
    title: `Issue ${index}`,
  }));
  const page: OpenPage = {
    ...MANY_PAGE,
    counts: { ...MANY_PAGE.counts, not_started: 450, open: 450 },
    not_started: [{ count: 450, status: "backlog" }],
  };
  const asked = answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    return openAnswer(rows.slice(offset, offset + OPEN_LIMIT), page, { offset, total: null });
  });
  mount();
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: "450 not started · 450 backlog" }));
  expect(screen.getByRole("link", { name: "ACT-2449" })).toBeTruthy();
  expect(asked.map((url) => url.searchParams.get("offset"))).toEqual(["0", "199", "398"]);
});

function listedRows(count: number): IssueRow[] {
  return Array.from({ length: count }, (_, index) => ({
    ...BACKLOG_ROW,
    key: `ACT-${1000 + index}`,
    title: `Issue ${index}`,
  }));
}

test("an issue removed before page two does not hide an unchanged issue", async () => {
  const rows = listedRows(250);
  let requests = 0;
  answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    const current = requests++ === 0 ? rows : rows.slice(1);
    return openAnswer(current.slice(offset, offset + OPEN_LIMIT), MANY_PAGE, {
      offset,
      total: current.length,
    });
  });
  await expect(readOpenPage(SCOPE)).rejects.toThrow("The list changed while it loaded.");
});

test("an issue added before page two cannot duplicate a row when the total is null", async () => {
  const rows = listedRows(250);
  const newIssue = { ...BACKLOG_ROW, key: "ACT-999", title: "New issue" };
  let requests = 0;
  answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    const current = requests++ === 0 ? rows : [newIssue, ...rows];
    return openAnswer(current.slice(offset, offset + OPEN_LIMIT), MANY_PAGE, {
      offset,
      total: null,
    });
  });
  await expect(readOpenPage(SCOPE)).rejects.toThrow("The list changed while it loaded.");
});

test("a later page with no total does not draw an issue that already appeared", async () => {
  const rows = listedRows(250);
  answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    const current = rows.slice(offset, offset + OPEN_LIMIT);
    if (offset > 0) current.push(...rows.slice(0, 1));
    return openAnswer(current, MANY_PAGE, { offset, total: null });
  });
  expect((await readOpenPage(SCOPE)).items).toEqual(rows);
});

test("later pages read at the cut from the first answer without changing the start", async () => {
  const rows = listedRows(450);
  const cut = "2027-01-01T23:10:00.123456Z";
  const asked = answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    return openAnswer(
      rows.slice(offset, offset + OPEN_LIMIT),
      { ...MANY_PAGE, as_of: cut },
      {
        offset,
        total: rows.length,
      }
    );
  });
  expect((await readOpenPage(SCOPE)).items).toEqual(rows);
  expect(asked.map((url) => url.searchParams.get("from"))).toEqual([
    SCOPE.window.from,
    SCOPE.window.from,
    SCOPE.window.from,
  ]);
  expect(asked.map((url) => url.searchParams.get("to"))).toEqual([SCOPE.window.to, cut, cut]);
});

test.each([
  ["another answer", { digest: "changed" }],
  ["another cut", { as_of: "2027-01-01T23:11:00Z" }],
])("a later page from %s fails the read", async (_name, change) => {
  const rows = listedRows(450);
  answerOpen((url) => {
    const offset = Number(url.searchParams.get("offset"));
    const page = offset === 400 ? { ...MANY_PAGE, ...change } : MANY_PAGE;
    return openAnswer(rows.slice(offset, offset + OPEN_LIMIT), page, {
      offset,
      total: rows.length,
    });
  });
  await expect(readOpenPage(SCOPE)).rejects.toThrow("The list changed while it loaded.");
});

test("a window that starts after the read asks for the 7 days before it reads", async () => {
  const asked = answerOpen(() => openAnswer());
  const before = Date.now();
  const later = new Date(before + ACTIVITY_WINDOW_MS).toISOString();
  await readOpenPage({ ...SCOPE, window: { from: later, to: later } });
  const to = Date.parse(asked[0]?.searchParams.get("to") ?? "");
  const from = Date.parse(asked[0]?.searchParams.get("from") ?? "");
  expect(to).toBeGreaterThanOrEqual(before);
  expect(to).toBeLessThan(Date.parse(later));
  expect(to - from).toBe(ACTIVITY_WINDOW_MS);
});

test("an answer without the open issues fails the read", async () => {
  answerOpen(() => ({ ...openAnswer(), open: undefined }));
  await expect(readOpenPage(SCOPE)).rejects.toThrow("The answer has no open issues.");
});

test("with no window in the address the read asks for the 7 days before it reads", async () => {
  const asked = answerOpen(() => openAnswer());
  const before = Date.now();
  await readOpenPage({ ...SCOPE, window: null });
  const to = Date.parse(asked[0]?.searchParams.get("to") ?? "");
  const from = Date.parse(asked[0]?.searchParams.get("from") ?? "");
  expect(to).toBeGreaterThanOrEqual(before);
  expect(to - from).toBe(ACTIVITY_WINDOW_MS);
});

for (const total of [200, null]) {
  test(`a full last page completes with total ${total}`, async () => {
    const rows = listedRows(200);
    const asked = answerOpen((url) => {
      const offset = Number(url.searchParams.get("offset"));
      return openAnswer(rows.slice(offset, offset + OPEN_LIMIT), MANY_PAGE, { offset, total });
    });
    expect((await readOpenPage(SCOPE)).items).toEqual(rows);
    expect(asked.map((url) => url.searchParams.get("offset"))).toEqual(
      total === null ? ["0", "199"] : ["0"]
    );
  });
}

test("every page of a background Activity read stays in the background budget", async () => {
  const rows = listedRows(250);
  const purposes: (string | null)[] = [];
  answerRequests(
    http.get("/api/v2/activity", ({ request }) => {
      purposes.push(request.headers.get(DISPATCH_WEB_READ_HEADER));
      const offset = Number(new URL(request.url).searchParams.get("offset"));
      return Response.json(
        openAnswer(rows.slice(offset, offset + OPEN_LIMIT), MANY_PAGE, {
          offset,
          total: rows.length,
        })
      );
    })
  );
  await readingAs(backgroundRead(), () => readOpenPage(SCOPE));
  expect(purposes).toEqual(["background", "background"]);
});

for (const total of [250, null]) {
  test(`cancelling page two stops an Activity read with total ${total}`, async () => {
    const rows = listedRows(250);
    const abort = new AbortController();
    const inFlight = Promise.withResolvers<void>();
    const reply = Promise.withResolvers<Response>();
    const offsets: number[] = [];
    answerRequests(
      http.get("/api/v2/activity", ({ request }) => {
        const offset = Number(new URL(request.url).searchParams.get("offset"));
        offsets.push(offset);
        if (offset === 0) {
          return Response.json(openAnswer(rows.slice(0, OPEN_LIMIT), MANY_PAGE, { total }));
        }
        inFlight.resolve();
        return reply.promise;
      })
    );
    const result = readOpenPage(SCOPE, abort.signal);
    try {
      await inFlight.promise;
      abort.abort();
      await expect(result).rejects.toHaveProperty("name", "AbortError");
      expect(offsets).toHaveLength(2);
    } finally {
      reply.resolve(Response.json(openAnswer()));
    }
  });
}

test("without a project the page prompts for a scope and sends no Activity request", async () => {
  const asked = answerOpen(() => openAnswer());
  mount("/activity");
  await screen.findByText("Choose a project");
  expect(screen.getByRole("alert").textContent).toBe("Choose a project.");
  expect(asked).toEqual([]);
});

test("a project with no issues shows zero open and no folds", async () => {
  answerOpen(() =>
    openAnswer([], {
      ...QUIET_PAGE,
      below: { done: 0, total: 0 },
      counts: { ...QUIET_PAGE.counts, agents_at_work: 0, moving: 0, not_started: 0, open: 0 },
      not_started: [],
      notes: [],
    })
  );
  mount("/activity?project=ACT");
  await screen.findByText(/none standing still/);
  expect(screen.queryByRole("button", { name: /not started|finished since/ })).toBeNull();
  expect(screen.getByText("open", { exact: false, selector: "p span span" }).textContent).toBe(
    "0 open"
  );
});

test("an open root with no children has a row and no progress count for descendants", async () => {
  const root = { ...BACKLOG_ROW, key: "ACT-10", parent: null };
  answerOpen(() =>
    openAnswer([root], {
      ...QUIET_PAGE,
      below: { done: 0, total: 0 },
      counts: { ...QUIET_PAGE.counts, agents_at_work: 0, moving: 0, open: 1 },
      notes: [],
      root: OPEN_PAGE.root,
    })
  );
  mount();
  await screen.findByRole("heading", { level: 1, name: "Export the account data" });
  expect(screen.queryByText(/issues below done/)).toBeNull();
  await userEvent.setup().click(screen.getByRole("button", { name: "1 not started · 1 backlog" }));
  expect(screen.getByRole("link", { name: "ACT-10" })).toBeTruthy();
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

test("the issue tree picker lists the issues finished since the start the page read", async () => {
  const asked: URLSearchParams[] = [];
  const answer = openAnswer();
  answerRequests(
    http.get("/api/v2/activity", () => Response.json(answer)),
    http.get("/api/v1/projects", () =>
      Response.json([{ key: "ACT", name: "Accounts", status: "active" }])
    ),
    http.get("/api/v1/issues", ({ request }) => {
      asked.push(new URL(request.url).searchParams);
      return Response.json([]);
    })
  );
  mount("/activity?project=ACT&from=2099-01-01T00%3A00%3A00.000Z&to=2099-01-02T00%3A00%3A00.000Z");
  await screen.findByText("Waits for a person");
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: /^Choose an issue tree/ }));
  await waitFor(() => expect(asked.some((query) => query.has("closed_since"))).toBe(true));
  expect(asked.find((query) => query.has("closed_since"))?.get("closed_since")).toBe(
    new Date(answer.window.from).toISOString()
  );
});

test("the picker keeps the choices it read when the page answers with the same start", async () => {
  const asked: URLSearchParams[] = [];
  const { promise: answered, resolve: answerPage } = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/activity", async () => {
      await answered;
      return Response.json(openAnswer());
    }),
    http.get("/api/v1/projects", () =>
      Response.json([{ key: "ACT", name: "Accounts", status: "active" }])
    ),
    http.get("/api/v1/issues", ({ request }) => {
      asked.push(new URL(request.url).searchParams);
      return Response.json([{ key: "ACT-21", project: "ACT", status: "done", title: "Ship it" }]);
    })
  );
  mount(
    `/activity?project=ACT&from=${encodeURIComponent(openAnswer().window.from)}&to=${encodeURIComponent(openAnswer().window.to)}`
  );
  await userEvent
    .setup()
    .click(await screen.findByRole("button", { name: /^Choose an issue tree/ }));
  expect(await screen.findByRole("option", { name: "ACT-21 · Ship it" })).toBeTruthy();
  answerPage();
  await screen.findByText("Waits for a person");
  expect(screen.getByRole("option", { name: "ACT-21 · Ship it" })).toBeTruthy();
  expect(asked.filter((query) => query.has("closed_since"))).toHaveLength(1);
});
