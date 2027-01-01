import { afterEach, expect, jest, mock, spyOn, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { AskResult } from "../../../../shared/ask";
import type { Receipt, Selection } from "../../../../shared/contract";
import { apiRoutes, coverageClass } from "../../../../shared/page-markers";
import { registerDom } from "../../../test/dom";
import type { AskRequest } from "./drawer";

const { fireEvent, render, waitFor, within } = await registerDom("http://activity.test/");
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
    const panel = toggle.closest(`.${coverageClass}`)?.querySelector(".coverage-detail") ?? null;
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
    { path: apiRoutes.ask, method: "POST", query: selectionQuery },
    { path: apiRoutes.askStatus, method: "GET", query: { id: firstJob } },
    { path: apiRoutes.askStatus, method: "GET", query: { id: firstJob } },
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
    { path: apiRoutes.ask, method: "POST", query: selectionQuery },
    { path: apiRoutes.askStatus, method: "GET", query: { id: firstJob } },
    { path: apiRoutes.ask, method: "POST", query: selectionQuery },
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
      status: path === apiRoutes.askCancel ? "cancelled" : "planning",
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
        .filter(({ path }) => path === apiRoutes.askCancel)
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

test.each([
  {
    code: "answer_visibility_unverified",
    message: "Visibility for this saved answer is unknown. Start a new conversation and ask again.",
  },
  {
    code: "answer_scope_unverified",
    message: "The scope of this saved answer is unknown. Start a new conversation and ask again.",
  },
])(
  "a saved Ask replay refused with $code lets the reader start over",
  async ({ code, message }) => {
    const sent = replaceFetch(({ path }, index) => {
      if (path === apiRoutes.askStatus) return json({ error: { code, message } }, 409);
      if (index === 0) return json({ id: firstJob, status: "reading", elapsedMs: 100 });
      return json({ id: secondJob, status: "complete", elapsedMs: 900, answer });
    });
    const page = renderDrawer({ selection });
    ask("Which issue events were recorded?");
    expect((await page.findByRole("alert")).textContent).toBe(message);
    fireEvent.click(page.getByRole("button", { name: "New conversation" }));
    await page.findByRole("heading", { name: "Try a question" });
    ask("How many issues are in scope?");
    await page.findByText("3 issues are in the selection.");
    expect(sent.at(-1)?.body).toEqual({
      question: "How many issues are in scope?",
      mode: "scoped",
    });
  }
);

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
    "The selected scope (DEMO-3 + DEMO-11) holds no FIXTURE issues. Change the scope or edit the question.";
  replaceFetch(({ path }) =>
    path === apiRoutes.ask
      ? json({ id: firstJob, status: "planning", elapsedMs: 0 })
      : json({
          id: firstJob,
          status: "failed",
          elapsedMs: 300,
          error: { code: "scope_conflict", message },
        })
  );
  const page = renderDrawer({ selection });
  ask("How many FIXTURE issues are in scope?");
  expect((await page.findByRole("alert")).textContent).toBe(message);
  page.getByDisplayValue("How many FIXTURE issues are in scope?");
});

// Fails if a cancelled question leaves the composer empty.
test("a cancelled question goes back to the composer", async () => {
  const sent = replaceFetch(({ path }) =>
    json({
      id: firstJob,
      status:
        { [apiRoutes.ask]: "planning", [apiRoutes.askCancel]: "cancelled" }[path] ?? "reading",
      elapsedMs: 300,
    })
  );
  const page = renderDrawer({ selection });
  ask("Which roles have the most session links?");
  fireEvent.click(await page.findByRole("button", { name: "Cancel question" }));
  await page.findAllByText("Question cancelled.");
  expect(sent.filter(({ path }) => path === apiRoutes.askCancel)).toHaveLength(1);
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

// Fails if an exploratory answer loses its badge or the note that a model wrote its SQL.
test("an exploratory answer is marked as model-written SQL that is not verified", () => {
  const page = renderAnswer({ ...answer, kind: "exploratory" });
  page.getByText("Exploratory · not verified");
  page.getByText(
    "A model wrote the SQL for this answer over the selected rows. Check the query and rows before you rely on it."
  );
  expect(page.queryByText("Verified scoped answer")).toBeNull();
});

const transcriptHref = `${apiRoutes.askTranscript}?root=DEMO-3&from=2025-01-01T00%3A00%3A00.000Z&to=2025-01-02T00%3A00%3A00.000Z&host=host-a&session=session-1`;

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
      path: apiRoutes.askTranscript,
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
    if (path === apiRoutes.ask)
      return index === 0 ? busy() : json({ id: firstJob, status: "planning", elapsedMs: 0 });
    return json({ id: firstJob, status: "complete", elapsedMs: 300, answer });
  });
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findAllByText(/busy/i);
  expect(page.queryByText("Ask could not start this question.")).toBeNull();
  fireEvent.click(await page.findByRole("button", { name: "Try again" }));
  await page.findByText("3 issues are in the selection.");
  expect(sent.filter(({ path }) => path === apiRoutes.ask).map(({ body }) => body)).toEqual([
    { question: "How many issues are in scope?", mode: "scoped" },
    { question: "How many issues are in scope?", mode: "scoped" },
  ]);
});

// Fails if a 503 busy answer while the drawer checks a running question stops the question: the
// status stays busy longer than the shared retries last, and the drawer must keep checking. The
// shared retries wait at least a second before each try, so the row moves Bun's fake clock rather
// than wait for the wall clock.
test("a busy status read keeps checking the question", async () => {
  replaceFetch(({ path }, index) => {
    if (path === apiRoutes.ask) return json({ id: firstJob, status: "planning", elapsedMs: 0 });
    return index <= 4 ? busy() : json({ id: firstJob, status: "complete", elapsedMs: 300, answer });
  });
  jest.useFakeTimers();
  try {
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    await turnsUntil(
      "the answer after four busy status reads",
      () => page.queryByText("3 issues are in the selection.") !== null,
      { each: () => jest.advanceTimersByTime(250) }
    );
    expect(page.queryByRole("alert")).toBeNull();
  } finally {
    jest.useRealTimers();
  }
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
