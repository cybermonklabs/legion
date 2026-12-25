import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { AskResult } from "../../../../shared/ask";
import type { Receipt, Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import type { AskRequest } from "./drawer";

const { act, cleanup, fireEvent, render, waitFor, within } =
  await registerDom("http://activity.test/");
// The drawer imports React DOM, which must load after the DOM registration above.
const { AskDrawer } = await import("./drawer");
const { Answer } = await import("./answer");

const selection: Selection = {
  scope: { kind: "roots", roots: ["DEMO-3", "DEMO-11"] },
  window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" },
};
const selectionQuery = {
  root: "DEMO-3",
  related: "DEMO-11",
  from: "2025-01-01T00:00:00.000Z",
  to: "2025-01-02T00:00:00.000Z",
};
const receipt: Receipt = {
  scope: selection.scope,
  window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-01T18:00:00.000Z" },
  label: "DEMO-3 + DEMO-11",
  generation: "generation-1",
  publishedAt: "2025-01-01T18:00:00.000Z",
  coverage: [{ source: "read model", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const answer: AskResult = {
  kind: "verified",
  text: "3 issues are in the selection.",
  receipt,
  focus: null,
  queries: [
    {
      source: "read model",
      sql: "SELECT count(*) AS issues FROM selected_issues",
      params: {},
      rows: [{ issues: 3 }],
      truncated: false,
    },
  ],
  links: [],
};
const firstJob = "0194224e-0000-7000-8000-000000000001";
const secondJob = "0194224e-0000-7000-8000-000000000002";

type Sent = { path: string; method: string; query: Record<string, string>; body: unknown };

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function replaceFetch(reply: (sent: Sent, index: number) => Response | Promise<Response>) {
  const sent: Sent[] = [];
  const read = async (...[input, init]: Parameters<typeof fetch>) => {
    const url = new URL(String(input), "http://activity.test");
    const request: Sent = {
      path: url.pathname,
      method: init?.method ?? "GET",
      query: Object.fromEntries(url.searchParams),
      body: typeof init?.body === "string" ? JSON.parse(init.body) : null,
    };
    sent.push(request);
    return reply(request, sent.length - 1);
  };
  spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(read, { preconnect: globalThis.fetch.preconnect })
  );
  return sent;
}

afterEach(() => mock.restore());

function renderDrawer(request: AskRequest) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const drawer = (current: AskRequest) => (
    <QueryClientProvider client={client}>
      <AskDrawer request={current} open onOpenChange={() => undefined} />
    </QueryClientProvider>
  );
  const { rerender } = render(drawer(request));
  return { ...within(document.body), request: (next: AskRequest) => rerender(drawer(next)) };
}

function renderAnswer(result: AskResult) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <Answer answer={result} elapsedMs={1_200} />
    </QueryClientProvider>
  );
  return within(document.body);
}

function ask(question: string, button = "Ask") {
  const page = within(document.body);
  fireEvent.change(page.getByRole("textbox"), { target: { value: question } });
  fireEvent.click(page.getByRole("button", { name: button }));
}

/** Renders at one viewport width, as the drawer is read on a phone (390 px) or a desktop. */
function atWidth<T>(width: number, run: () => T): T {
  const { happyDOM } = globalThis as unknown as {
    happyDOM: { setViewport(size: { width: number; height: number }): void };
  };
  const { innerWidth, innerHeight } = window;
  happyDOM.setViewport({ width, height: 844 });
  try {
    return run();
  } finally {
    happyDOM.setViewport({ width: innerWidth, height: innerHeight });
  }
}

const ranking: AskResult["queries"][number] = {
  source: "SQL",
  sql: "SELECT rows",
  params: {},
  truncated: false,
  rows: [
    { host: "host-a", session_id: "session-1", duration_ms: 172_800_000 },
    { host: "host-b", session_id: "session-2", duration_ms: 5_400_000 },
  ],
};
const sessionLinks: AskResult["links"] = ranking.rows.map((row, index) => ({
  kind: "session",
  label: `DEMO-16 · session-${index + 1}`,
  href: `/timeline?root=DEMO-16&group=DEMO-16&host=${row.host}&session=${row.session_id}`,
  target: {
    group: "DEMO-16",
    role: null,
    host: String(row.host),
    session: String(row.session_id),
  },
}));

// Fails if a phone keeps the table, whose duration column then stands outside the drawer: the
// column the question asks about is invisible without sideways scrolling.
test("on a phone each result row is one block whose figure stands beside its name", () => {
  const page = atWidth(390, () =>
    renderAnswer({
      ...answer,
      text: "Two sessions by span.",
      queries: [ranking],
      links: sessionLinks,
    })
  );
  expect(page.queryByRole("table")).toBeNull();
  const rows = within(page.getByRole("list", { name: "Query result" })).getAllByRole("listitem");
  expect(rows).toHaveLength(2);
  for (const [index, label] of [
    [0, "2.0 days"],
    [1, "1.5 hours"],
  ] as const) {
    const row = rows[index];
    const figure = within(row as HTMLElement).getByText(label);
    expect(figure.closest("td")).toBeNull();
    const line = figure.parentElement;
    expect(line?.textContent).toContain(`session-${index + 1}`);
    expect(line?.textContent).toContain(label);
    expect(figure.getAttribute("title")).toBe(`${ranking.rows[index]?.duration_ms} ms`);
    expect(
      within(row as HTMLElement).getByRole("link", { name: `session-${index + 1}` })
    ).toBeDefined();
  }
});

// Fails if the wide drawer loses the table that fits it.
test("on a wide screen the same rows stay a table with their columns", () => {
  const page = atWidth(1280, () =>
    renderAnswer({ ...answer, text: "Two sessions by span.", queries: [ranking] })
  );
  const table = within(page.getByRole("table"));
  expect(table.getAllByRole("row")).toHaveLength(3);
  for (const column of ["host", "session_id", "duration_ms"])
    expect(table.getByRole("columnheader", { name: column })).toBeDefined();
  expect(page.queryByRole("list", { name: "Query result" })).toBeNull();
});

// Fails if a row with no session link loses its name, or a row whose only number is not a
// duration loses the number that answers the question.
test("on a phone a row names its first text column and shows its only number", () => {
  const page = atWidth(390, () =>
    renderAnswer({
      ...answer,
      text: "Two issues by session count.",
      queries: [
        {
          source: "SQL",
          sql: "SELECT rows",
          params: {},
          truncated: false,
          rows: [
            { issue_key: "DEMO-16", host: "host-a", sessions: 7 },
            { issue_key: "DEMO-17", host: "host-b", sessions: 3 },
          ],
        },
      ],
    })
  );
  const rows = within(page.getByRole("list", { name: "Query result" })).getAllByRole("listitem");
  const first = within(rows[0] as HTMLElement);
  const figure = first.getByText("7");
  expect(figure.parentElement?.textContent).toContain("DEMO-16");
  expect(rows[0]?.textContent).toContain("host-a");
  expect(within(rows[1] as HTMLElement).getByText("3")).toBeDefined();
});

// Fails if a block takes the first number it finds, so a count stands where the question's
// duration belongs, or if a row with no issue, experiment or host loses its name.
test("on a phone the figure is the duration, and any text column can name a row", () => {
  const page = atWidth(390, () =>
    renderAnswer({
      ...answer,
      text: "Two roles by waiting time.",
      queries: [
        {
          source: "SQL",
          sql: "SELECT rows",
          params: {},
          truncated: false,
          rows: [
            { role: "tester", events: 12, waiting_ms: 172_800_000 },
            { role: "builder", events: 4, waiting_ms: 5_400_000 },
          ],
        },
      ],
    })
  );
  const rows = within(page.getByRole("list", { name: "Query result" })).getAllByRole("listitem");
  const figure = within(rows[0] as HTMLElement).getByText("2.0 days");
  expect(figure.parentElement?.textContent).toBe("tester2.0 days");
  const events = within(rows[0] as HTMLElement).getByText("12");
  expect(events.previousElementSibling?.textContent).toBe("events:");
  expect(within(rows[1] as HTMLElement).getByText("1.5 hours")).toBeDefined();
});

const titles = (rows: Record<string, unknown>[]): AskResult => ({
  ...answer,
  text: "Two sessions.",
  queries: [{ source: "SQL", sql: "SELECT rows", params: {}, truncated: false, rows }],
});

// Fails if a column whose every cell is empty fills the table with "Unknown" instead of one line,
// or if the line is repeated per row.
test("a column with no value anywhere is left out and named once", () => {
  const page = atWidth(1280, () =>
    renderAnswer(
      titles([
        { host: "host-a", title: null, events: 2 },
        { host: "host-b", title: null, events: 5 },
      ])
    )
  );
  const table = within(page.getByRole("table"));
  expect(table.queryByRole("columnheader", { name: "title" })).toBeNull();
  expect(table.queryAllByText("Unknown")).toHaveLength(0);
  expect(page.getAllByText("No title is recorded for these rows.")).toHaveLength(1);
});

// Fails if one recorded value is dropped with its column, or its empty cells lose "Unknown".
test("a column with one value stays, with Unknown in its empty cells", () => {
  const page = atWidth(1280, () =>
    renderAnswer(
      titles([
        { host: "host-a", title: "Known session", events: 2 },
        { host: "host-b", title: null, events: 5 },
      ])
    )
  );
  const table = within(page.getByRole("table"));
  expect(table.getByRole("columnheader", { name: "title" })).toBeDefined();
  expect(table.getAllByRole("cell", { name: "Unknown" })).toHaveLength(1);
  expect(page.queryByText("No title is recorded for these rows.")).toBeNull();
});

// Fails if a result whose every column is empty renders no column at all.
test("a result with no value anywhere keeps one column and says so", () => {
  const page = atWidth(1280, () => renderAnswer(titles([{ title: null }, { title: null }])));
  const table = within(page.getByRole("table"));
  expect(table.getAllByRole("columnheader")).toHaveLength(1);
  expect(table.getAllByRole("cell", { name: "Unknown" })).toHaveLength(2);
  expect(page.getAllByText("No title is recorded for these rows.")).toHaveLength(1);
});

// Fails if the duration the question asks for disappears when no session is measured: the
// server's sentence says why it is unknown, so the column stays. A column that is not a
// duration is still left out when it holds nothing.
test("a duration column stays when every cell is empty, and a text column does not", () => {
  const rows = [
    { host: "host-a", title: null, work_ms: null },
    { host: "host-b", title: null, work_ms: null },
  ];
  const wide = within(atWidth(1280, () => renderAnswer(titles(rows))).getByRole("table"));
  expect(wide.getByRole("columnheader", { name: "work_ms" })).toBeDefined();
  expect(wide.queryByRole("columnheader", { name: "title" })).toBeNull();
  expect(wide.getAllByRole("cell", { name: "Unknown" })).toHaveLength(2);
  cleanup();
  const phone = atWidth(390, () => renderAnswer(titles(rows)));
  const blocks = within(phone.getByRole("list", { name: "Query result" })).getAllByRole("listitem");
  const figure = within(blocks[0] as HTMLElement).getByText("Unknown");
  expect(figure.parentElement?.textContent).toBe("host-aUnknown");
  expect(phone.getAllByText("No title is recorded for these rows.")).toHaveLength(1);
  expect(phone.queryByText("No work_ms is recorded for these rows.")).toBeNull();
});

// Fails if the coverage panel is placed against an element outside the conversation:
// on a phone the panel then opens below the drawer, where nobody can see or scroll to it.
test("on a phone, the receipt's coverage panel opens inside the conversation", async () => {
  const { happyDOM } = globalThis as unknown as {
    happyDOM: { setViewport(size: { width: number; height: number }): void };
  };
  const { innerWidth: width, innerHeight: height } = window;
  const style = document.createElement("style");
  // The Tailwind directives need the Vite build; the app's own rules do not.
  style.textContent = (await Bun.file(new URL("../../styles.css", import.meta.url)).text()).replace(
    /^@(import|source) .*$/gm,
    ""
  );
  document.head.append(style);
  happyDOM.setViewport({ width: 390, height: 844 });
  try {
    replaceFetch(() => json({ id: firstJob, status: "complete", elapsedMs: 900, answer }));
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    const toggle = await page.findByText("Unknown coverage");
    const panel = toggle.closest(".coverage")?.querySelector(".coverage-detail") ?? null;
    expect(panel).not.toBeNull();
    // happy-dom reports an unset position as "", where a browser reports "static".
    const inFlow = (element: Element) =>
      ["", "static"].includes(getComputedStyle(element).position);
    let anchor = panel?.parentElement ?? null;
    if (panel && !inFlow(panel)) {
      while (anchor && inFlow(anchor)) anchor = anchor.parentElement;
    }
    expect(page.getByRole("list", { name: "Conversation" }).contains(anchor)).toBe(true);
  } finally {
    happyDOM.setViewport({ width, height });
    style.remove();
  }
});

// Fails if the drawer stops reading a running question's status, or does not show its phase.
test("a running question shows each phase that its status reads return", async () => {
  const replies = [
    () => json({ id: firstJob, status: "planning", elapsedMs: 0 }),
    () => json({ id: firstJob, status: "reading", elapsedMs: 300 }),
    () => json({ id: firstJob, status: "complete", elapsedMs: 900, answer }),
  ];
  const sent = replaceFetch((_, index) => replies[index]?.() ?? json({}, 500));
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findAllByText("Planning the query…");
  await page.findAllByText("Reading sources…");
  await page.findByText("3 issues are in the selection.");
  expect(sent.map(({ path, method, query }) => ({ path, method, query }))).toEqual([
    { path: "/api/ask", method: "POST", query: selectionQuery },
    { path: "/api/ask/status", method: "GET", query: { id: firstJob } },
    { path: "/api/ask/status", method: "GET", query: { id: firstJob } },
  ]);
});

// Fails if a follow-up sends the answer's receipt, whose window ends at the generation's end.
test("a follow-up sends the requested selection, not the previous answer's receipt", async () => {
  const replies = [
    () => json({ id: firstJob, status: "planning", elapsedMs: 0 }),
    () => json({ id: firstJob, status: "complete", elapsedMs: 900, answer }),
    () => json({ id: secondJob, status: "complete", elapsedMs: 900, answer }),
  ];
  const sent = replaceFetch((_, index) => replies[index]?.() ?? json({}, 500));
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText("3 issues are in the selection.");
  ask("Which of them merged a pull request?", "Send follow-up");
  await waitFor(() => expect(sent).toHaveLength(3));
  expect(sent.map(({ path, method, query }) => ({ path, method, query }))).toEqual([
    { path: "/api/ask", method: "POST", query: selectionQuery },
    { path: "/api/ask/status", method: "GET", query: { id: firstJob } },
    { path: "/api/ask", method: "POST", query: selectionQuery },
  ]);
  expect(sent[2]?.body).toEqual({
    question: "Which of them merged a pull request?",
    mode: "scoped",
    previous: firstJob,
  });
});

// Fails if a row's question joins the open conversation as a follow-up.
test("a requested question starts a new conversation when one is open", async () => {
  const sent = replaceFetch((_, index) =>
    json({ id: index === 0 ? firstJob : secondJob, status: "complete", elapsedMs: 900, answer })
  );
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText("3 issues are in the selection.");
  const question = "What did session session-1 on host-a do?";
  page.request({ selection, question });
  await page.findByDisplayValue(question);
  expect(page.queryAllByText("3 issues are in the selection.")).toHaveLength(0);
  fireEvent.click(page.getByRole("button", { name: "Ask" }));
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]?.body).toEqual({ question, mode: "scoped" });
});

// Fails if a row's question drops a running question without cancelling it on the server.
test("a requested question cancels the running question of the conversation it replaces", async () => {
  const sent = replaceFetch(({ path }) =>
    json({
      id: firstJob,
      status: path === "/api/ask/cancel" ? "cancelled" : "planning",
      elapsedMs: 0,
    })
  );
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByRole("button", { name: "Cancel question" });
  const question = "What did session session-1 on host-a do?";
  page.request({ selection, question });
  await page.findByDisplayValue(question);
  expect(page.queryAllByRole("button", { name: "Cancel question" })).toHaveLength(0);
  await waitFor(() =>
    expect(
      sent
        .filter(({ path }) => path === "/api/ask/cancel")
        .map(({ method, query }) => ({ method, query }))
    ).toEqual([{ method: "POST", query: { id: firstJob } }])
  );
});

// Fails if a follow-up keeps sending an answer that the server no longer has.
test("a follow-up to an expired answer is sent again as a new conversation", async () => {
  const thirdJob = "0194224e-0000-7000-8000-000000000003";
  const replies = [
    () => json({ id: firstJob, status: "complete", elapsedMs: 900, answer }),
    () =>
      json(
        { error: { code: "ask_not_found", message: "This question is no longer available." } },
        404
      ),
    () => json({ id: secondJob, status: "complete", elapsedMs: 900, answer }),
    () => json({ id: thirdJob, status: "complete", elapsedMs: 900, answer }),
  ];
  const sent = replaceFetch((_, index) => replies[index]?.() ?? json({}, 500));
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText("3 issues are in the selection.");
  ask("Which of them merged a pull request?", "Send follow-up");
  await waitFor(() => expect(sent).toHaveLength(3));
  expect(sent.map(({ body }) => body)).toEqual([
    { question: "How many issues are in scope?", mode: "scoped" },
    { question: "Which of them merged a pull request?", mode: "scoped", previous: firstJob },
    { question: "Which of them merged a pull request?", mode: "scoped" },
  ]);
  await page.findByText("The earlier answer expired, so this question starts a new conversation.");
  await waitFor(() => expect(page.getAllByText("3 issues are in the selection.")).toHaveLength(2));
  expect(page.queryByRole("alert")).toBeNull();
  ask("Which merged first?", "Send follow-up");
  await waitFor(() => expect(sent).toHaveLength(4));
  expect(sent[3]?.body).toEqual({
    question: "Which merged first?",
    mode: "scoped",
    previous: secondJob,
  });
});

// Fails if a refusal with a response is reported as an unconfirmed submission.
test("a refused question shows the server's message", async () => {
  const message = "The question asks about the last 7 days. The selected window is 24 hours.";
  replaceFetch(() => json({ error: { code: "window_conflict", message } }, 409));
  const page = renderDrawer({ selection });
  ask("What happened in the last 7 days?");
  expect((await page.findByRole("alert")).textContent).toBe(message);
  expect(page.getAllByText("Ask could not start this question.").length).toBeGreaterThan(0);
  expect(page.queryByText("Could not confirm submission.")).toBeNull();
});

// Fails if a question refused at the start is not put back in the composer.
test.each([
  { status: 409, code: "scope_conflict" },
  { status: 409, code: "window_conflict" },
  { status: 400, code: "invalid_question" },
  { status: 415, code: "invalid_content_type" },
])("a question refused with $status $code goes back to the composer", async ({ status, code }) => {
  replaceFetch(() => json({ error: { code, message: "Ask refused the question." } }, status));
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByRole("alert");
  page.getByDisplayValue("How many issues are in scope?");
});

// Fails if a question that ends without an answer leaves the composer empty.
test("a question that fails before an answer goes back to the composer", async () => {
  const message =
    "The selected scope (DEMO-3 + DEMO-11) holds no LINUX issues. Change the scope or edit the question.";
  replaceFetch(({ path }) =>
    path === "/api/ask"
      ? json({ id: firstJob, status: "planning", elapsedMs: 0 })
      : json({
          id: firstJob,
          status: "failed",
          elapsedMs: 300,
          error: { code: "scope_conflict", message },
        })
  );
  const page = renderDrawer({ selection });
  ask("How many LINUX issues are in scope?");
  expect((await page.findByRole("alert")).textContent).toBe(message);
  page.getByDisplayValue("How many LINUX issues are in scope?");
});

// Fails if a cancelled question leaves the composer empty.
test("a cancelled question goes back to the composer", async () => {
  const sent = replaceFetch(({ path }) =>
    json({
      id: firstJob,
      status: { "/api/ask": "planning", "/api/ask/cancel": "cancelled" }[path] ?? "reading",
      elapsedMs: 300,
    })
  );
  const page = renderDrawer({ selection });
  ask("Which roles have the most session links?");
  fireEvent.click(await page.findByRole("button", { name: "Cancel question" }));
  await page.findAllByText("Question cancelled.");
  expect(sent.filter(({ path }) => path === "/api/ask/cancel")).toHaveLength(1);
  page.getByDisplayValue("Which roles have the most session links?");
});

// Fails if a network failure without a response is reported as a refusal.
test("a network failure says the submission is not confirmed and keeps the question", async () => {
  replaceFetch(() => Promise.reject(new TypeError("Failed to fetch")));
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  expect((await page.findAllByText("Could not confirm submission.")).length).toBeGreaterThan(0);
  page.getByDisplayValue("How many issues are in scope?");
});

// Fails if a requested question is sent before the person presses Ask, or is not shown.
test("a requested question waits in the composer until the person asks it", async () => {
  const sent = replaceFetch(() => json({ id: firstJob, status: "planning", elapsedMs: 0 }));
  const page = renderDrawer({
    selection: { ...selection, scope: { kind: "roots", roots: ["DEMO-7"] } },
    question: "What happened on DEMO-7?",
  });
  await page.findByDisplayValue("What happened on DEMO-7?");
  expect(sent).toEqual([]);
  fireEvent.click(page.getByRole("button", { name: "Ask" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]?.query.root).toBe("DEMO-7");
  expect(sent[0]?.body).toEqual({ question: "What happened on DEMO-7?", mode: "scoped" });
});

// Fails if an experiment starter does not fill the composer.
test("an experiment selection offers a starter that fills the composer", () => {
  const page = renderDrawer({
    selection: { ...selection, scope: { kind: "experiments", ids: ["exp-alpha", "exp-beta"] } },
  });
  const [starter] = within(page.getByRole("region", { name: "Starter questions" })).getAllByRole(
    "button"
  );
  if (!starter) throw new Error("The experiment drawer has no starter.");
  const composer = page.getByRole("textbox");
  expect(composer).toHaveProperty("value", "");
  fireEvent.click(starter);
  expect(composer).toHaveProperty("value", starter.textContent?.trim());
  expect(page.getByText("Scope").nextElementSibling?.textContent).toBe(
    "Experiments: exp-alpha + exp-beta"
  );
});

// Fails if the mode control loses its label or its warning about model-written SQL.
test("the exploratory mode says a model writes SQL over the selected rows", () => {
  const page = renderDrawer({ selection });
  const mode = page.getByRole("checkbox", { name: "Explore with SQL" });
  const note =
    "A model writes SQL over the selected rows. Check the query and rows before you rely on the answer.";
  expect(page.queryByText(note)).toBeNull();
  // happy-dom runs a label's activation for a click on any element inside it, so the checkbox's
  // click on its hidden input would click the checkbox again. A browser skips that activation.
  Object.defineProperty(mode.closest("label"), "control", { value: null });
  fireEvent.click(mode);
  expect(mode.getAttribute("aria-checked")).toBe("true");
  page.getByText(note);
});

// Fails if the answer hides that it read fewer issues than the selected scope.
test("an answer that read part of the scope says which issues it read", () => {
  const page = renderAnswer({ ...answer, focus: { named: ["DEMO-5"], issues: 3 } });
  page.getByText("Read DEMO-5 and its descendants: 3 issues");
});

// Fails if an answer that read the whole selection shows a focus line.
test("an answer that read the whole selection shows no focus line", () => {
  const page = renderAnswer(answer);
  expect(page.queryByText(/descendants/)).toBeNull();
});

// Fails if a query receipt drops the store's query ID.
test("a query receipt shows the store query ID", () => {
  const queryId = `activity-ask-${firstJob}-1`;
  const page = renderAnswer({
    ...answer,
    queries: answer.queries.map((query) => ({ ...query, source: "pull requests", queryId })),
  });
  page.getByText("Store query ID");
  page.getByText(queryId);
});

// Fails if an answer's receipt does not name the generation that the answer read.
test("an answer's receipt names the generation it read", () => {
  const generation = "b1c7f255-81a6-4eb8-86ef-66ba155f1b62";
  const page = renderAnswer({ ...answer, receipt: { ...receipt, generation } });
  expect(page.getByText("Generation b1c7f255").getAttribute("title")).toBe(generation);
});

// Fails if an answer keeps the scope and window it ran on inside the collapsed receipt, or shows
// the requested selection instead of the server's (acceptance hold at e68fd737, item 2).
test("each answer's header shows the scope and window from its own receipt", () => {
  const page = renderAnswer({
    ...answer,
    receipt: {
      ...receipt,
      scope: { kind: "roots", roots: ["DEMO-9"] },
      window: { from: "2025-01-02T00:00:00.000Z", to: "2025-01-03T00:00:00.000Z" },
    },
  });
  const scope = page.getByText("DEMO-9");
  expect(scope.closest("details")).toBeNull();
  const from = page.getByText("2025-01-02 00:00:00.000 UTC");
  expect(from.closest("details")).toBeNull();
  expect(page.queryByText("DEMO-3 + DEMO-11")).toBeNull();
});

// Fails if the experiment receipt label or the bounds read disappear into the collapsed evidence.
test("an experiment answer shows its receipt's label and bounds above the collapsed evidence", () => {
  const page = renderAnswer({
    ...answer,
    receipt: {
      ...receipt,
      scope: { kind: "experiments", ids: ["exp-alpha", "exp-beta"] },
      label: "Experiments: exp-beta + exp-alpha",
    },
  });
  expect(page.getByText("Experiments: exp-beta + exp-alpha").closest("details")).toBeNull();
  expect(page.getByText("2025-01-01 00:00:00.000 UTC").closest("details")).toBeNull();
  expect(page.getByText("2025-01-01 18:00:00.000 UTC").closest("details")).toBeNull();
});

// Fails if a count's Timeline link is hidden in the collapsed evidence.
test("a count shows its Timeline source as an accessible link", () => {
  const href =
    "/timeline?root=DEMO-3&from=2025-01-01T00%3A00%3A00.000Z&to=2025-01-01T18%3A00%3A00.000Z";
  const page = renderAnswer({ ...answer, links: [{ kind: "timeline", label: "DEMO-3", href }] });
  const link = page.queryByRole("link", { name: /Timeline.*DEMO-3/ });
  expect(link?.getAttribute("href")).toBe(href);
  expect(Boolean(link?.closest("details"))).toBe(false);
});

// Fails if an exploratory answer loses its badge or the note that a model wrote its SQL.
test("an exploratory answer is marked as model-written SQL that is not verified", () => {
  const page = renderAnswer({ ...answer, kind: "exploratory" });
  page.getByText("Exploratory · not verified");
  page.getByText(
    "A model wrote the SQL for this answer over the selected rows. Check the query and rows before you rely on it."
  );
  expect(page.queryByText("Verified scoped answer")).toBeNull();
});

// Fails if a single row renders a table or five rows lose their body table, headers, or duration units.
test("five result rows make a body table with exact duration tooltips and one row does not", () => {
  expect(renderAnswer(answer).queryAllByRole("table").length).toBe(0);
  const rows = [230_400_000, 172_800_000, 171_000_000, 5_400_000, 0].map((duration_ms, index) => ({
    host: "host-a",
    session_id: `session-${index}`,
    duration_ms,
  }));
  const page = renderAnswer({
    ...answer,
    text: "Five sessions by recorded span.",
    queries: [{ source: "SQL", sql: "SELECT rows", params: {}, rows, truncated: false }],
  });
  expect(page.queryByRole("table")).not.toBeNull();
  const table = page.getByRole("table");
  expect(table.closest("details")).toBeNull();
  expect(within(table).getAllByRole("row")).toHaveLength(6);
  expect(within(table).getByRole("columnheader", { name: "duration_ms" })).toBeDefined();
  for (const [label, milliseconds] of [
    ["2.7 days", 230_400_000],
    ["2.0 days", 172_800_000],
    ["47.5 hours", 171_000_000],
    ["1.5 hours", 5_400_000],
  ] as const)
    expect(within(table).getByRole("cell", { name: label }).getAttribute("title")).toBe(
      `${milliseconds} ms`
    );
});

// Fails if a duration loses its sign, displays the wrong unit, or hides its exact value.
test("duration cells use signed hours or days and retain their exact milliseconds", () => {
  const durations = [
    { ms: null, label: "Unknown" },
    { ms: 0, label: "0 hours" },
    { ms: 60_000, label: "< 0.1 hours" },
    { ms: -60_000, label: "under 0.1 hours (negative)" },
    { ms: 360_000, label: "0.1 hours" },
    { ms: -5_400_000, label: "-1.5 hours" },
    { ms: 171_000_000, label: "47.5 hours" },
    { ms: 172_800_000, label: "2.0 days" },
    { ms: -172_800_000, label: "-2.0 days" },
  ];
  const page = renderAnswer({
    ...answer,
    queries: [
      {
        source: "SQL",
        sql: "SELECT durations",
        params: {},
        truncated: false,
        rows: durations.map(({ ms }) => ({ work_ms: ms })),
      },
    ],
  });
  const cells = page.queryAllByRole("cell").map((cell) => ({
    label: cell.textContent,
    title: cell.getAttribute("title"),
  }));
  expect(cells).toEqual(
    durations.map(({ ms, label }) => ({
      label,
      title: ms === null ? null : `${ms} ms`,
    }))
  );
});

// Fails if the session ID cell is matched by parsing the address instead of using the typed target.
test("a session cell opens its scoped Timeline deep link", () => {
  const href =
    "/timeline?from=2025-01-01T00%3A00%3A00.000Z&to=2025-01-01T18%3A00%3A00.000Z&experiment=exp-alpha&group=exp-alpha&role=tester&host=host-b&session=session-1";
  const page = renderAnswer({
    ...answer,
    links: [
      {
        kind: "session",
        label: "exp-alpha · session-1",
        href,
        target: { group: "exp-alpha", role: "tester", host: "host-a", session: "session-1" },
      },
    ],
    queries: [
      {
        source: "SQL",
        sql: "SELECT sessions",
        params: {},
        truncated: false,
        rows: [
          { host: "host-b", session_id: "session-1" },
          { host: "host-a", session_id: "session-1" },
        ],
      },
    ],
  });
  expect(page.queryByRole("link", { name: "session-1" })?.getAttribute("href")).toBe(href);
  const table = within(page.getByRole("table"));
  const row = table.getByRole("link", { name: "session-1" }).closest("tr");
  expect(row?.textContent).toContain("host-a");
  expect(table.getAllByRole("link")).toHaveLength(1);
});

// Fails if the button loses its answer ID or clears a question the reader was typing.
test("the working-time button sends a follow-up of the answer that offered it", async () => {
  const question = "Which sessions had the most working time?";
  const sent = replaceFetch((_, index) =>
    json({
      id: index === 0 ? firstJob : secondJob,
      status: "complete",
      elapsedMs: 900,
      answer: index === 0 ? { ...answer, followUps: [question] } : answer,
    })
  );
  const page = renderDrawer({ selection });
  ask("Which sessions lasted the longest?");
  await waitFor(() => expect(page.queryByRole("button", { name: question })).not.toBeNull());
  ask("How many issues are there?", "Send follow-up");
  await page.findByText("How many issues are there?");
  await waitFor(() =>
    expect(page.getByRole("button", { name: question }).getAttribute("aria-disabled")).not.toBe(
      "true"
    )
  );
  const draft = "Which of them ran tests?";
  fireEvent.change(page.getByRole("textbox"), { target: { value: draft } });
  fireEvent.click(page.getByRole("button", { name: question }));
  await waitFor(() => expect(page.getAllByText("3 issues are in the selection.")).toHaveLength(3));
  await act(() => Promise.resolve());
  expect(sent).toHaveLength(3);
  expect(sent[2]?.body).toEqual({ question, mode: "scoped", previous: firstJob });
  expect(sent[2]?.query).toEqual(selectionQuery);
  expect(page.getByRole("textbox")).toHaveProperty("value", draft);
});

const transcriptHref =
  "/api/ask/transcript?root=DEMO-3&from=2025-01-01T00%3A00%3A00.000Z&to=2025-01-02T00%3A00%3A00.000Z&host=host-a&session=session-1";

// Fails if a transcript link opens raw JSON instead of showing the entries in the answer.
test("a transcript link shows the transcript entries in the answer", async () => {
  const sent = replaceFetch(() =>
    json({
      receipt: { ...receipt, scope: { kind: "roots", roots: ["DEMO-3"] } },
      issue: "DEMO-3",
      host: "host-a",
      session: "session-1",
      entries: [
        { id: "e1", at: "2025-01-01T03:00:00.000Z", kind: "user", text: "Fix the parser." },
        { id: "e2", at: "2025-01-01T03:01:00.000Z", kind: "assistant", text: "Parser fixed." },
      ],
      truncated: true,
    })
  );
  const page = renderAnswer({
    ...answer,
    links: [
      { kind: "transcript", label: "host-a · session-1", href: transcriptHref },
      { kind: "dispatch", label: "DEMO-3", href: "https://dispatch.example/DEMO-3" },
    ],
  });
  expect(page.getByRole("link", { name: /Dispatch: DEMO-3/ }).getAttribute("href")).toBe(
    "https://dispatch.example/DEMO-3"
  );
  const toggle = page.getByRole("button", { name: "Transcript: host-a · session-1" });
  expect(sent).toEqual([]);
  fireEvent.click(toggle);
  await page.findByText("Fix the parser.");
  page.getByText("Parser fixed.");
  page.getByText("assistant");
  expect(page.getByText("2025-01-01 03:00:00.000 UTC").getAttribute("dateTime")).toBe(
    "2025-01-01T03:00:00.000Z"
  );
  page.getByText("The transcript has more entries than this page shows.");
  expect(page.getByRole("link", { name: /Transcript JSON/ }).getAttribute("href")).toBe(
    transcriptHref
  );
  expect(sent.map(({ path, query }) => ({ path, query }))).toEqual([
    {
      path: "/api/ask/transcript",
      query: {
        root: "DEMO-3",
        from: "2025-01-01T00:00:00.000Z",
        to: "2025-01-02T00:00:00.000Z",
        host: "host-a",
        session: "session-1",
      },
    },
  ]);
});

// Fails if a transcript response is shown without the contract check.
test("a malformed transcript response shows an error", async () => {
  replaceFetch(() => json({ entries: [] }));
  const page = renderAnswer({
    ...answer,
    links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
  });
  fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-1" }));
  expect((await page.findByRole("alert")).textContent).toContain(
    "The server returned an invalid transcript response."
  );
});

function busy() {
  return new Response(
    JSON.stringify({
      error: {
        code: "busy",
        message: "Activity took too long to answer this read. Try again in a few seconds.",
      },
    }),
    { status: 503, headers: { "Content-Type": "application/json", "Retry-After": "1" } }
  );
}

// Fails if a 503 busy answer to a new question reads as a failed question instead of "busy, try
// again", or if the retry does not send the same question again.
test("a busy server offers to send the question again", async () => {
  const sent = replaceFetch(({ path }, index) => {
    if (path === "/api/ask")
      return index === 0 ? busy() : json({ id: firstJob, status: "planning", elapsedMs: 0 });
    return json({ id: firstJob, status: "complete", elapsedMs: 300, answer });
  });
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findAllByText(/busy/i);
  expect(page.queryByText("Ask could not start this question.")).toBeNull();
  fireEvent.click(await page.findByRole("button", { name: "Try again" }));
  await page.findByText("3 issues are in the selection.");
  expect(sent.filter(({ path }) => path === "/api/ask").map(({ body }) => body)).toEqual([
    { question: "How many issues are in scope?", mode: "scoped" },
    { question: "How many issues are in scope?", mode: "scoped" },
  ]);
});

// Fails if a 503 busy answer while the drawer checks a running question stops the question: the
// status stays busy longer than the shared retries last, and the drawer must keep checking.
test("a busy status read keeps checking the question", async () => {
  replaceFetch(({ path }, index) => {
    if (path === "/api/ask") return json({ id: firstJob, status: "planning", elapsedMs: 0 });
    return index <= 4 ? busy() : json({ id: firstJob, status: "complete", elapsedMs: 300, answer });
  });
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText("3 issues are in the selection.", undefined, { timeout: 4_500 });
  expect(page.queryByRole("alert")).toBeNull();
});

// Fails if a transcript read that the service answers busy once shows an error instead of being
// sent again after the time the server names.
test("a busy transcript read is sent again", async () => {
  const sent = replaceFetch((_, index) =>
    index === 0
      ? busy()
      : json({
          receipt: { ...receipt, scope: { kind: "roots", roots: ["DEMO-3"] } },
          issue: "DEMO-3",
          host: "host-a",
          session: "session-1",
          entries: [
            { id: "e1", at: "2025-01-01T03:00:00.000Z", kind: "user", text: "Fix the parser." },
          ],
          truncated: false,
        })
  );
  const page = renderAnswer({
    ...answer,
    links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
  });
  fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-1" }));
  await page.findByText("Fix the parser.", undefined, { timeout: 3_000 });
  expect(sent).toHaveLength(2);
  expect(page.queryByRole("alert")).toBeNull();
});
