import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { z } from "zod";
import type { AskResult } from "../../../../shared/ask";
import {
  accessMessage,
  accessUnverified,
  type Receipt,
  receiptSchema,
  type Selection,
  transcriptWithheldCode,
  withheldWords,
} from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { readActivity } from "../../api";
import { activityQueryClient } from "../../query-client";
import type { AskRequest } from "./drawer";

const { act, fireEvent, render, waitFor, within } = await registerDom("http://activity.test/");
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
  const drawer = (current: AskRequest, open = true) => (
    <QueryClientProvider client={client}>
      <AskDrawer request={current} open={open} onOpenChange={() => undefined} />
    </QueryClientProvider>
  );
  const { rerender } = render(drawer(request));
  return {
    ...within(document.body),
    request: (next: AskRequest, open = true) => rerender(drawer(next, open)),
  };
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
  const clock = holdTimers();
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  // Each wait runs the next held timer only while its phase is not shown yet, so no phase passes
  // unseen.
  const shown = (what: string, present: () => boolean) =>
    until(what, () => {
      if (present()) return true;
      clock.next();
      return false;
    });
  await shown("the planning phase", () => page.queryAllByText("Planning the query…").length > 0);
  await shown("the reading phase", () => page.queryAllByText("Reading sources…").length > 0);
  await shown("the answer", () => page.queryByText("3 issues are in the selection.") !== null);
  expect(clock.ran).toEqual([250, 250]);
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
      if (path === "/api/ask/status") return json({ error: { code, message } }, 409);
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

test.each([
  { status: 403, code: "access_denied", message: accessMessage },
  { status: 409, code: "stale_generation", message: "Access for this saved answer has changed." },
])("reopened Ask revalidates all saved turns before rendering ($code)", async (refusal) => {
  const otherSelection: Selection = {
    ...selection,
    scope: { kind: "roots", roots: ["OTHER-1"] },
  };
  const otherWindow: Selection = { ...selection, window: { hours: 24 } };
  const otherScopeJob = "0194224e-0000-7000-8000-000000000003";
  const otherWindowJob = "0194224e-0000-7000-8000-000000000004";
  const firstText = "First saved count";
  const secondText = "Second saved count";
  const otherScopeText = "Other scope count";
  const otherWindowText = "Other window count";
  const response = (id: string, text: string) =>
    json({ id, status: "complete", elapsedMs: 900, answer: { ...answer, text } });
  const firstCheck = Promise.withResolvers<Response>();
  const secondCheck = Promise.withResolvers<Response>();
  const otherCheck = Promise.withResolvers<Response>();
  const sent = replaceFetch(({ path, query, body }) => {
    if (path === "/api/ask/status") {
      if (query.id === firstJob) return firstCheck.promise;
      if (query.id === secondJob) return secondCheck.promise;
      if (query.id === otherScopeJob) return otherCheck.promise;
      return response(otherWindowJob, otherWindowText);
    }
    if (query.root === "OTHER-1") return response(otherScopeJob, otherScopeText);
    if (query.hours === "24") return response(otherWindowJob, otherWindowText);
    return body && typeof body === "object" && "previous" in body
      ? response(secondJob, secondText)
      : response(firstJob, firstText);
  });
  const page = renderDrawer({ selection: otherSelection });
  ask("Count issues in the other selection.");
  await page.findByText(otherScopeText);
  page.request({ selection: otherWindow });
  ask("Count issues in this window.");
  await page.findByText(otherWindowText);
  page.request({ selection });
  ask("How many issues are in scope?");
  await page.findByText(firstText);
  ask("Count the issues again.", "Send follow-up");
  await page.findByText(secondText);

  page.request({ selection }, false);
  page.request({ selection });
  expect(page.queryByText(firstText) === null && page.queryByText(secondText) === null).toBe(true);
  await waitFor(() =>
    expect(
      sent.filter(({ path }) => path === "/api/ask/status").map(({ query }) => query.id)
    ).toEqual([firstJob, secondJob])
  );
  secondCheck.resolve(
    json({ error: { code: refusal.code, message: refusal.message } }, refusal.status)
  );
  expect((await page.findByRole("alert")).textContent).toBe(refusal.message);
  firstCheck.resolve(response(firstJob, firstText));

  page.request({ selection: otherWindow });
  await page.findByRole("heading", { name: "Try a question" });
  expect(page.queryByText(otherWindowText)).toBeNull();
  page.request({ selection: otherSelection });
  expect(page.queryByText(otherScopeText)).toBeNull();
  await waitFor(() => expect(sent.at(-1)?.query.id).toBe(otherScopeJob));
  otherCheck.resolve(response(otherScopeJob, otherScopeText));
  await page.findByText(otherScopeText);
  page.request({ selection });
  await page.findByRole("heading", { name: "Try a question" });
  expect(page.queryByText(firstText)).toBeNull();
  expect(page.queryByText(secondText)).toBeNull();
  expect(sent.some(({ query }) => query.id === otherWindowJob)).toBe(false);
});

test.each([
  { path: "/api/ask", status: 403, code: "access_denied", message: accessMessage },
  { path: "/api/ask/status", status: 503, code: accessUnverified, message: accessMessage },
  // The code alone marks the refusal: other words still discard the saved answers.
  {
    path: "/api/ask",
    status: 503,
    code: accessUnverified,
    message: "Activity could not check access to this scope.",
  },
  {
    path: "/api/ask/cancel",
    status: 409,
    code: "stale_generation",
    message: "Access for this saved answer has changed. Ask a new question.",
  },
])(
  "Ask discards the saved answers in the scope refused by $path with $status $code",
  async ({ path, status, code, message }) => {
    const otherSelection: Selection = {
      ...selection,
      scope: { kind: "roots", roots: ["OTHER-1"] },
    };
    const otherWindow: Selection = {
      scope: { kind: "roots", roots: ["DEMO-11", "DEMO-3"] },
      window: { hours: 24 },
    };
    const otherText = "One issue belongs to the other selection.";
    const otherWindowText = "Five issues belong to the same scope in another window.";
    const otherId = "0194224e-0000-7000-8000-000000000004";
    let following = false;
    const sent = replaceFetch((request) => {
      if (request.query.root === "OTHER-1" || request.query.id === otherId)
        return json({
          id: otherId,
          status: "complete",
          elapsedMs: 900,
          answer: { ...answer, text: otherText },
        });
      if (request.query.hours === "24")
        return json({
          id: "0194224e-0000-7000-8000-000000000003",
          status: "complete",
          elapsedMs: 900,
          answer: { ...answer, text: otherWindowText },
        });
      if (following && request.path === path) return json({ error: { code, message } }, status);
      if (following) return json({ id: secondJob, status: "reading", elapsedMs: 100 });
      return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
    });
    const page = renderDrawer({ selection: otherSelection });
    ask("How many issues are in this other selection?");
    await page.findByText(otherText);
    page.request({ selection: otherWindow });
    ask("How many issues are there in this window?");
    await page.findByText(otherWindowText);
    page.request({ selection });
    ask("How many issues are in scope?");
    await page.findByText(answer.text);

    following = true;
    ask("Which of those issues merged?", "Send follow-up");
    if (path === "/api/ask/cancel")
      fireEvent.click(await page.findByRole("button", { name: "Cancel question" }));
    expect((await page.findByRole("alert")).textContent).toBe(message);
    expect(page.queryByText(answer.text) !== null).toBe(false);
    page.getByRole("button", { name: "Ask" });
    page.request({ selection: otherSelection });
    await page.findByText(otherText);
    page.request({ selection: otherWindow });
    expect(page.queryByText(otherWindowText) !== null).toBe(false);
    page.request({ selection });
    expect(page.queryByText(answer.text) !== null).toBe(false);

    following = false;
    ask("How many issues are in scope?");
    await page.findByText(answer.text);
    expect(sent.at(-1)?.body).toEqual({
      question: "How many issues are in scope?",
      mode: "scoped",
    });
  }
);

// Fails if a question that a withdrawal ended leaves the earlier answers of its scope on screen.
test.each([
  { code: "access_denied", discards: true },
  { code: accessUnverified, discards: true },
  // Control: another failure keeps them.
  { code: "source_unavailable", discards: false },
])(
  "a follow-up that ends with $code discards the saved answers: $discards",
  async ({ code, discards }) => {
    let following = false;
    replaceFetch(({ path }) => {
      if (!following) return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
      return path === "/api/ask"
        ? json({ id: secondJob, status: "reading", elapsedMs: 100 })
        : json({
            id: secondJob,
            status: "failed",
            elapsedMs: 300,
            error: { code, message: accessMessage },
          });
    });
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    await page.findByText(answer.text);
    following = true;
    ask("Which of those issues merged?", "Send follow-up");
    expect((await page.findByRole("alert")).textContent).toBe(accessMessage);
    expect(page.queryByText(answer.text) !== null).toBe(!discards);
  }
);

// Fails if a cancel that answers with a question a withdrawal already ended keeps the earlier
// answers of its scope on screen.
test.each([
  { code: "access_denied", discards: true },
  { code: accessUnverified, discards: true },
  // Control: another failure keeps them.
  { code: "source_unavailable", discards: false },
])(
  "a cancelled follow-up that had ended with $code discards the saved answers: $discards",
  async ({ code, discards }) => {
    let following = false;
    replaceFetch(({ path }) => {
      if (!following) return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
      return path === "/api/ask/cancel"
        ? json({
            id: secondJob,
            status: "failed",
            elapsedMs: 300,
            error: { code, message: accessMessage },
          })
        : json({ id: secondJob, status: "reading", elapsedMs: 100 });
    });
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    await page.findByText(answer.text);
    following = true;
    ask("Which of those issues merged?", "Send follow-up");
    fireEvent.click(await page.findByRole("button", { name: "Cancel question" }));
    expect((await page.findByRole("alert")).textContent).toBe(accessMessage);
    expect(page.queryByText(answer.text) !== null).toBe(!discards);
  }
);

// Fails if the refusal of the saved answers' check stays on screen above the next question's own.
test("a question asked after the saved answers are refused shows the refusal once", async () => {
  let held = false;
  replaceFetch(() =>
    held
      ? json({ error: { code: "access_denied", message: accessMessage } }, 403)
      : json({ id: firstJob, status: "complete", elapsedMs: 900, answer })
  );
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText(answer.text);
  held = true;
  page.request({ selection }, false);
  page.request({ selection });
  expect((await page.findByRole("alert")).textContent).toBe(accessMessage);
  ask("How many issues are in scope?");
  await waitFor(() =>
    expect(page.getByRole("status").textContent).toBe("Ask could not start this question.")
  );
  expect(page.getAllByText(accessMessage)).toHaveLength(1);
});

test("a late Ask cancel response cannot restore an answer after the same scope is refused", async () => {
  const cancelling = Promise.withResolvers<void>();
  const cancelResponse = Promise.withResolvers<Response>();
  replaceFetch(({ path, query }) => {
    if (path === "/api/ask/cancel") {
      cancelling.resolve();
      return cancelResponse.promise;
    }
    if (query.hours === "24" || path === "/api/ask/status")
      return json({ error: { code: "access_denied", message: accessMessage } }, 403);
    return json({ id: firstJob, status: "reading", elapsedMs: 100 });
  });
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  fireEvent.click(await page.findByRole("button", { name: "Cancel question" }));
  await cancelling.promise;

  page.request({ selection: { ...selection, window: { hours: 24 } } });
  ask("How many issues are in this window?");
  expect((await page.findByRole("alert")).textContent).toBe(accessMessage);
  page.request({ selection });
  expect(page.getByRole("status").textContent).toBe("Cancelling…");
  cancelResponse.resolve(json({ id: firstJob, status: "complete", elapsedMs: 900, answer }));
  await waitFor(() => expect(page.getByRole("status").textContent).not.toBe("Cancelling…"));
  expect(page.queryByText(answer.text) !== null).toBe(false);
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
    "The selected scope (DEMO-3 + DEMO-11) holds no FIXTURE issues. Change the scope or edit the question.";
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
  ask("How many FIXTURE issues are in scope?");
  expect((await page.findByRole("alert")).textContent).toBe(message);
  page.getByDisplayValue("How many FIXTURE issues are in scope?");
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

// Fails if an exploratory answer loses its badge or the note that a model wrote its SQL.
test("an exploratory answer is marked as model-written SQL that is not verified", () => {
  const page = renderAnswer({ ...answer, kind: "exploratory" });
  page.getByText("Exploratory · not verified");
  page.getByText(
    "A model wrote the SQL for this answer over the selected rows. Check the query and rows before you rely on it."
  );
  expect(page.queryByText("Verified scoped answer")).toBeNull();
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

// Fails if a transcript refused for access leaves another transcript's entries on screen.
test("a transcript refused for access leaves no entries of an earlier transcript", async () => {
  const secondHref = transcriptHref.replace("session-1", "session-2");
  let refused = false;
  replaceFetch(() =>
    refused
      ? json({ error: { code: "access_denied", message: accessMessage } }, 403)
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
  render(
    <QueryClientProvider client={activityQueryClient()}>
      <Answer
        answer={{
          ...answer,
          links: [
            { kind: "transcript", label: "host-a · session-1", href: transcriptHref },
            { kind: "transcript", label: "host-a · session-2", href: secondHref },
          ],
        }}
        elapsedMs={1_200}
      />
    </QueryClientProvider>
  );
  const page = within(document.body);
  fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-1" }));
  await page.findByText("Fix the parser.");
  // Access to the scope ends before the second transcript is read.
  refused = true;
  fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-2" }));
  // Both transcripts end refused: the second by its own read, the first by its read again.
  await waitFor(() =>
    expect({
      entries: page.queryAllByText("Fix the parser.").length,
      refusals: page.queryAllByText(accessMessage).length,
    }).toEqual({ entries: 0, refusals: 2 })
  );
});

// Fails if a transcript refused because its session is withheld shows a load error with a retry in
// place of the withheld note: a read again would be refused too.
test("a transcript refused as withheld says that it is withheld and offers no retry", async () => {
  const note = `This session's title and transcript are withheld because ${withheldWords}.`;
  const sent = replaceFetch(() =>
    json({ error: { code: transcriptWithheldCode, message: note } }, 403)
  );
  const page = renderAnswer({
    ...answer,
    links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
  });
  fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-1" }));
  await waitFor(() => expect(page.queryAllByText(note).length).toBeGreaterThan(0));
  expect({
    reads: sent.length,
    notes: page.queryAllByText(note).length,
    alerts: page.queryAllByRole("alert").length,
    retry: page.queryAllByRole("button", { name: "Retry" }).length,
  }).toEqual({ reads: 1, notes: 1, alerts: 0, retry: 0 });
});

const readTranscriptBody = {
  receipt: { ...receipt, scope: { kind: "roots", roots: ["DEMO-3"] } },
  issue: "DEMO-3",
  host: "host-a",
  session: "session-1",
  entries: [{ id: "e1", at: "2025-01-01T03:00:00.000Z", kind: "user", text: "Fix the parser." }],
  truncated: false,
};
const withheldNote = `This session's title and transcript are withheld because ${withheldWords}.`;

// Fails if a transcript read again after a hold shows the entries of its read before the hold under
// the withheld note: a refused read keeps the earlier data in the cache.
test("a transcript withheld after it was read shows none of the entries read before", async () => {
  let held = false;
  replaceFetch(() =>
    held
      ? json({ error: { code: transcriptWithheldCode, message: withheldNote } }, 403)
      : json(readTranscriptBody)
  );
  const page = renderAnswer({
    ...answer,
    links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
  });
  const toggle = page.getByRole("button", { name: "Transcript: host-a · session-1" });
  fireEvent.click(toggle);
  await page.findByText("Fix the parser.");
  fireEvent.click(toggle);
  held = true;
  fireEvent.click(toggle);
  await waitFor(() => expect(page.queryAllByText(withheldNote).length).toBe(1));
  expect(page.queryAllByText("Fix the parser.").length).toBe(0);
});

// Fails if a saved answer whose transcript link finds the session withheld stays on screen
// without a check: the server refuses that answer on its next read. Control: a check that the
// server answers keeps the answer, and the drawer does not check it again by itself.
test.each([
  { status: 409, kept: false },
  { status: 200, kept: true },
])(
  "a transcript link withheld after a hold checks its saved answer (status $status)",
  async ({ status, kept }) => {
    const stale = "Access for this saved answer has changed. Ask a new question.";
    const linked: AskResult = {
      ...answer,
      text: "Session session-1 fixed the parser.",
      links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
    };
    let held = false;
    const sent = replaceFetch(({ path }) => {
      if (path === "/api/ask/transcript")
        return held
          ? json({ error: { code: transcriptWithheldCode, message: withheldNote } }, 403)
          : json(readTranscriptBody);
      if (path === "/api/ask/status" && status === 409)
        return json({ error: { code: "stale_generation", message: stale } }, 409);
      return json({ id: firstJob, status: "complete", elapsedMs: 900, answer: linked });
    });
    const statusReads = () =>
      sent.filter(({ path }) => path === "/api/ask/status").map(({ query }) => query.id);
    const page = renderDrawer({ selection });
    ask("What did session-1 do?");
    await page.findByText(linked.text);
    const toggle = () => page.getByRole("button", { name: "Transcript: host-a · session-1" });
    fireEvent.click(toggle());
    await page.findByText("Fix the parser.");
    fireEvent.click(toggle());
    held = true;
    fireEvent.click(toggle());
    await waitFor(() => expect(statusReads()).toEqual([firstJob]));
    if (kept) {
      // The checked answer is back with its link closed. A drawer that checked again by itself
      // would read the status a second time as soon as the answer shows.
      await page.findByText(linked.text);
      expect(toggle().getAttribute("aria-expanded")).toBe("false");
    } else {
      expect((await page.findByRole("alert")).textContent).toBe(stale);
    }
    expect({
      answers: page.queryAllByText(linked.text).length,
      entries: page.queryAllByText("Fix the parser.").length,
      alerts: page.queryAllByRole("alert").length,
      statusReads: statusReads(),
    }).toEqual({
      answers: kept ? 1 : 0,
      entries: 0,
      alerts: kept ? 0 : 1,
      statusReads: [firstJob],
    });
  }
);

// Fails if an open transcript link that is refused for access does not tell its owner, which then
// keeps showing a saved answer that the server refuses too. Control: another failure of the read
// is not reported.
test.each([
  { status: 403, code: "access_denied", message: accessMessage, reports: 1 },
  { status: 503, code: accessUnverified, message: accessMessage, reports: 1 },
  { status: 502, code: "source_unavailable", message: "The store refused the read.", reports: 0 },
])(
  "an open transcript link refused with $code reports it $reports times",
  async ({ status, code, message, reports }) => {
    replaceFetch(() => json({ error: { code, message } }, status));
    const refused = mock(() => undefined);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <Answer
          answer={{
            ...answer,
            links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
          }}
          elapsedMs={1_200}
          onRefused={refused}
        />
      </QueryClientProvider>
    );
    const page = within(document.body);
    fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-1" }));
    expect((await page.findByRole("alert")).textContent).toStartWith(message);
    await waitFor(() => expect(refused).toHaveBeenCalledTimes(reports));
    expect(refused).toHaveBeenCalledTimes(reports);
  }
);

// Fails if a saved answer stays on screen after the read of its open transcript link is refused
// for access: the server refuses the answer too, so the drawer checks it and drops it.
test.each([
  { status: 403, code: "access_denied" },
  { status: 503, code: accessUnverified },
])(
  "a transcript link refused with $code after a hold drops its saved answer",
  async ({ status, code }) => {
    const linked: AskResult = {
      ...answer,
      text: "Session session-1 fixed the parser.",
      links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
    };
    let held = false;
    const sent = replaceFetch(({ path }) => {
      if (held) return json({ error: { code, message: accessMessage } }, status);
      if (path === "/api/ask/transcript") return json(readTranscriptBody);
      return json({ id: firstJob, status: "complete", elapsedMs: 900, answer: linked });
    });
    const page = renderDrawer({ selection });
    ask("What did session-1 do?");
    await page.findByText(linked.text);
    const toggle = () => page.getByRole("button", { name: "Transcript: host-a · session-1" });
    fireEvent.click(toggle());
    await page.findByText("Fix the parser.");
    fireEvent.click(toggle());
    held = true;
    fireEvent.click(toggle());
    await waitFor(() => expect(page.queryAllByText(linked.text).length).toBe(0));
    await waitFor(() => expect(page.queryByText("Checking saved answers…") === null).toBe(true));
    expect({
      answers: page.queryAllByText(linked.text).length,
      entries: page.queryAllByText("Fix the parser.").length,
      alerts: page.queryAllByRole("alert").map(({ textContent }) => textContent),
      statusReads: sent
        .filter(({ path }) => path === "/api/ask/status")
        .map(({ query }) => query.id),
    }).toEqual({ answers: 0, entries: 0, alerts: [accessMessage], statusReads: [firstJob] });
  }
);

// Fails if the open drawer keeps its saved answers when another Activity read, such as the page
// behind it, is refused for access: a hold may have withdrawn their scope. Also fails if a later
// refusal, with no saved answer left to check, takes the drawer's refusal off the screen. Control:
// the drawer keeps an answer that the server still serves, after one check.
test.each([
  { status: 403, code: "access_denied", check: 403, kept: false },
  { status: 503, code: accessUnverified, check: 503, kept: false },
  { status: 403, code: "access_denied", check: 200, kept: true },
])(
  "a page read refused with $code while the drawer is open checks its saved answers (status $check)",
  async ({ status, code, check, kept }) => {
    let held = false;
    const sent = replaceFetch(({ path }) => {
      if (path === "/api/overview")
        return json({ error: { code, message: accessMessage } }, status);
      if (held && path === "/api/ask/status" && check !== 200)
        return json({ error: { code, message: accessMessage } }, check);
      return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
    });
    const statusReads = () =>
      sent.filter(({ path }) => path === "/api/ask/status").map(({ query }) => query.id);
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    await page.findByText(answer.text);
    held = true;
    const overview = z.strictObject({ receipt: receiptSchema });
    const refusePage = () =>
      expect(
        readActivity("/api/overview", overview, selection, new AbortController().signal)
      ).rejects.toThrow(accessMessage);
    await refusePage();
    await waitFor(() => expect(statusReads()).toEqual([firstJob]));
    await waitFor(() => expect(page.queryByText("Checking saved answers…") === null).toBe(true));
    if (kept) await page.findByText(answer.text);
    expect({
      answers: page.queryAllByText(answer.text).length,
      alerts: page.queryAllByRole("alert").map(({ textContent }) => textContent),
      statusReads: statusReads(),
    }).toEqual({
      answers: kept ? 1 : 0,
      alerts: kept ? [] : [accessMessage],
      statusReads: [firstJob],
    });
    if (kept) return;
    await act(refusePage);
    expect({
      alerts: page.queryAllByRole("alert").map(({ textContent }) => textContent),
      statusReads: statusReads(),
    }).toEqual({ alerts: [accessMessage], statusReads: [firstJob] });
  }
);

// Fails if a read refused for access while the open drawer checks its saved answers is dropped:
// the check's status read, answered before the hold, then brings the held answer back. The drawer
// checks once more after that check, and that status read is refused. Also fails if the drawer
// keeps checking when that further check is served. Control: with no refusal during the check,
// one status read keeps the answer.
test.each([
  { refused: true, served: false, statusReads: 2 },
  { refused: true, served: true, statusReads: 2 },
  { refused: false, served: true, statusReads: 1 },
])(
  "a page read refused while the drawer checks its saved answers starts one more check (refused: $refused, next check served: $served)",
  async ({ refused, served, statusReads: reads }) => {
    const kept = !refused || served;
    let held = false;
    const lagged = Promise.withResolvers<Response>();
    let checks = 0;
    const sent = replaceFetch(({ path }) => {
      if (path === "/api/overview")
        return json({ error: { code: "access_denied", message: accessMessage } }, 403);
      if (held && path === "/api/ask/status")
        return ++checks === 1
          ? lagged.promise
          : served
            ? json({ id: firstJob, status: "complete", elapsedMs: 900, answer })
            : json({ error: { code: "access_denied", message: accessMessage } }, 403);
      return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
    });
    const statusReads = () =>
      sent.filter(({ path }) => path === "/api/ask/status").map(({ query }) => query.id);
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    await page.findByText(answer.text);
    held = true;
    page.request({ selection }, false);
    page.request({ selection });
    await waitFor(() => expect(statusReads()).toEqual([firstJob]));
    const overview = z.strictObject({ receipt: receiptSchema });
    const refusePage = () =>
      expect(
        readActivity("/api/overview", overview, selection, new AbortController().signal)
      ).rejects.toThrow(accessMessage);
    if (refused) await act(refusePage);
    await act(async () => {
      lagged.resolve(json({ id: firstJob, status: "complete", elapsedMs: 900, answer }));
      await lagged.promise;
    });
    await waitFor(() => expect(statusReads()).toHaveLength(reads));
    await waitFor(() => expect(page.queryByText("Checking saved answers…") === null).toBe(true));
    if (kept) await page.findByText(answer.text);
    await act(async () => {});
    expect({
      answers: page.queryAllByText(answer.text).length,
      alerts: page.queryAllByRole("alert").map(({ textContent }) => textContent),
      statusReads: statusReads().length,
    }).toEqual({
      answers: kept ? 1 : 0,
      alerts: kept ? [] : [accessMessage],
      statusReads: reads,
    });
    if (kept) return;
    await act(refusePage);
    expect(statusReads()).toHaveLength(reads);
  }
);

// Fails if a complete answer whose reply arrives after a read refused for access is shown without
// a check: the server may have made that reply before the hold, and with no saved answer yet no
// check was running to note the refusal. This holds for the reply to a status read, to the question
// and to a cancel. The drawer checks the answer, and the server refuses it. Control: with no
// refusal, the complete reply is shown with no further status read.
test.each([
  { via: "status", refused: true, statusReads: 2 },
  { via: "status", refused: false, statusReads: 1 },
  { via: "question", refused: true, statusReads: 1 },
  { via: "question", refused: false, statusReads: 0 },
  { via: "cancel", refused: true, statusReads: 1 },
  { via: "cancel", refused: false, statusReads: 0 },
])(
  "a complete $via reply that arrives after a refused read is checked (refused: $refused)",
  async ({ via, refused, statusReads: reads }) => {
    const lagged = Promise.withResolvers<Response>();
    const complete = { id: firstJob, status: "complete", elapsedMs: 900, answer };
    const denied = () => json({ error: { code: "access_denied", message: accessMessage } }, 403);
    let laggedSent = false;
    const sent = replaceFetch(({ path, method }) => {
      if (path === "/api/overview") return denied();
      if (path === "/api/ask" && method === "POST") {
        if (via !== "question") return json({ id: firstJob, status: "reading", elapsedMs: 100 });
        laggedSent = true;
        return lagged.promise;
      }
      if (path === "/api/ask/cancel") {
        laggedSent = true;
        return lagged.promise;
      }
      if (path === "/api/ask/status") {
        if (via === "status" && !laggedSent) {
          laggedSent = true;
          return lagged.promise;
        }
        // The running question's status before the cancel is sent, answered before the hold.
        return laggedSent ? denied() : json({ id: firstJob, status: "reading", elapsedMs: 300 });
      }
      return json(complete);
    });
    const statusReads = () => sent.filter(({ path }) => path === "/api/ask/status").length;
    const page = renderDrawer({ selection });
    ask("How many issues are in scope?");
    if (via === "cancel")
      fireEvent.click(await page.findByRole("button", { name: "Cancel question" }));
    await waitFor(() => expect(laggedSent).toBe(true));
    // Only the status reads from the lagged one on count: a cancel row may read the running
    // question's status before it cancels.
    const before = statusReads() - (via === "status" ? 1 : 0);
    const overview = z.strictObject({ receipt: receiptSchema });
    if (refused)
      await act(() =>
        expect(
          readActivity("/api/overview", overview, selection, new AbortController().signal)
        ).rejects.toThrow(accessMessage)
      );
    await act(async () => {
      lagged.resolve(json(complete));
      await lagged.promise;
    });
    await waitFor(() => expect(statusReads() - before).toBe(reads));
    if (refused) await page.findByRole("alert");
    else await page.findByText(answer.text);
    await act(async () => {});
    expect({
      answers: page.queryAllByText(answer.text).length,
      alerts: page.queryAllByRole("alert").map(({ textContent }) => textContent),
      statusReads: statusReads() - before,
    }).toEqual({
      answers: refused ? 0 : 1,
      alerts: refused ? [accessMessage] : [],
      statusReads: reads,
    });
  }
);

// Fails if a refusal noted by a check that then fails makes a later check run twice: each check
// counts only the refusals that come after its own reads are sent. Control: the failed check
// leaves its error, and the check on reopening reads the status once and keeps the answer.
test("a refusal during a check that fails does not make the next check run again", async () => {
  let held = false;
  const lagged = Promise.withResolvers<Response>();
  let checks = 0;
  const sent = replaceFetch(({ path }) => {
    if (path === "/api/overview")
      return json({ error: { code: "access_denied", message: accessMessage } }, 403);
    if (held && path === "/api/ask/status" && ++checks === 1) return lagged.promise;
    return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
  });
  const statusReads = () => sent.filter(({ path }) => path === "/api/ask/status").length;
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText(answer.text);
  held = true;
  page.request({ selection }, false);
  page.request({ selection });
  await waitFor(() => expect(statusReads()).toBe(1));
  const overview = z.strictObject({ receipt: receiptSchema });
  await act(() =>
    expect(
      readActivity("/api/overview", overview, selection, new AbortController().signal)
    ).rejects.toThrow(accessMessage)
  );
  await act(async () => {
    lagged.resolve(
      json({ error: { code: "source_unavailable", message: "The store refused the read." } }, 503)
    );
    await lagged.promise;
  });
  await page.findByText("The store refused the read.", { exact: false });
  page.request({ selection }, false);
  page.request({ selection });
  await page.findByText(answer.text);
  await waitFor(() => expect(page.queryByText("Checking saved answers…") === null).toBe(true));
  await act(async () => {});
  expect({ statusReads: statusReads(), answers: page.queryAllByText(answer.text).length }).toEqual({
    statusReads: 2,
    answers: 1,
  });
});

// Fails if the refusal of a check's own status read makes a later check run twice: the check
// that runs again after a refusal is refused, and that refusal drops the answer, but each later
// check counts only the refusals that come after its own reads are sent. Control: the reopen check
// of a later answer that the server serves reads its status once.
test("a check that the server refuses does not make a later check run again", async () => {
  let mode: "ask" | "lag" | "refuse" | "serve" = "ask";
  const lagged = Promise.withResolvers<Response>();
  const sent = replaceFetch(({ path }) => {
    if (path === "/api/overview")
      return json({ error: { code: "access_denied", message: accessMessage } }, 403);
    if (path === "/api/ask/status" && mode === "lag") {
      mode = "refuse";
      return lagged.promise;
    }
    if (path === "/api/ask/status" && mode === "refuse")
      return json({ error: { code: "access_denied", message: accessMessage } }, 403);
    return json({ id: firstJob, status: "complete", elapsedMs: 900, answer });
  });
  const statusReads = () => sent.filter(({ path }) => path === "/api/ask/status").length;
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await page.findByText(answer.text);
  mode = "lag";
  page.request({ selection }, false);
  page.request({ selection });
  await waitFor(() => expect(statusReads()).toBe(1));
  const overview = z.strictObject({ receipt: receiptSchema });
  await act(() =>
    expect(
      readActivity("/api/overview", overview, selection, new AbortController().signal)
    ).rejects.toThrow(accessMessage)
  );
  await act(async () => {
    lagged.resolve(json({ id: firstJob, status: "complete", elapsedMs: 900, answer }));
    await lagged.promise;
  });
  await waitFor(() => expect(statusReads()).toBe(2));
  await waitFor(() => expect(page.queryAllByText(answer.text).length).toBe(0));
  mode = "serve";
  ask("How many issues are in scope?");
  await page.findByText(answer.text);
  const before = statusReads();
  page.request({ selection }, false);
  page.request({ selection });
  await page.findByText(answer.text);
  await waitFor(() => expect(page.queryByText("Checking saved answers…") === null).toBe(true));
  await act(async () => {});
  expect({ reopenStatusReads: statusReads() - before }).toEqual({ reopenStatusReads: 1 });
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

/**
 * Holds each timer of a positive delay on a clock that moves only when `next` runs the earliest
 * one, so a test passes the drawer's check delays and the waits that a Retry-After asks for
 * without waiting for them. `ran` lists the delays of the timers that `next` ran. A timer of no
 * delay runs as before, and React DOM keeps Bun's own timers (see registerDom).
 */
function holdTimers() {
  const arm = globalThis.setTimeout;
  const disarm = globalThis.clearTimeout;
  const held = new Map<object, { due: number; ms: number; run: () => void }>();
  const ran: number[] = [];
  let now = 0;
  spyOn(globalThis, "setTimeout").mockImplementation(((
    run: (...args: unknown[]) => void,
    ms = 0,
    ...args: unknown[]
  ) => {
    if (!(ms > 0)) return arm(run, ms, ...args);
    const timer = {};
    held.set(timer, { due: now + ms, ms, run: () => run(...args) });
    return timer;
  }) as unknown as typeof setTimeout);
  spyOn(globalThis, "clearTimeout").mockImplementation(((timer: unknown) => {
    if (!held.delete(timer as object)) disarm(timer as Parameters<typeof clearTimeout>[0]);
  }) as typeof clearTimeout);
  return {
    ran,
    next() {
      let earliest: [object, { due: number; ms: number; run: () => void }] | undefined;
      for (const entry of held) if (!earliest || entry[1].due < earliest[1].due) earliest = entry;
      if (!earliest) return;
      const [timer, { due, ms, run }] = earliest;
      held.delete(timer);
      now = due;
      ran.push(ms);
      run();
    },
  };
}

// Fails if a 503 busy answer while the drawer checks a running question stops the question: the
// status stays busy longer than the shared retries last, and the drawer must keep checking. The
// held clock passes each delay, so the row takes no real time for them.
test("a busy status read keeps checking the question", async () => {
  const sent = replaceFetch(({ path }, index) => {
    if (path === "/api/ask") return json({ id: firstJob, status: "planning", elapsedMs: 0 });
    return index <= 4 ? busy() : json({ id: firstJob, status: "complete", elapsedMs: 300, answer });
  });
  const clock = holdTimers();
  const page = renderDrawer({ selection });
  ask("How many issues are in scope?");
  await until("the answer or an alert", () => {
    if (page.queryByText("3 issues are in the selection.") || page.queryByRole("alert"))
      return true;
    clock.next();
    return false;
  });
  page.getByText("3 issues are in the selection.");
  expect(page.queryByRole("alert")).toBeNull();
  // The first check, the three waits that the busy answers name before the shared retries end,
  // and the check that the drawer starts again after them.
  expect(clock.ran).toEqual([250, 1_000, 1_000, 1_000, 250]);
  expect(sent.filter(({ path }) => path === "/api/ask/status")).toHaveLength(5);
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
  const clock = holdTimers();
  const page = renderAnswer({
    ...answer,
    links: [{ kind: "transcript", label: "host-a · session-1", href: transcriptHref }],
  });
  fireEvent.click(page.getByRole("button", { name: "Transcript: host-a · session-1" }));
  await until("the transcript or an alert", () => {
    if (page.queryByText("Fix the parser.") || page.queryByRole("alert")) return true;
    clock.next();
    return false;
  });
  page.getByText("Fix the parser.");
  expect(clock.ran).toEqual([1_000]);
  expect(sent).toHaveLength(2);
  expect(page.queryByRole("alert")).toBeNull();
});
