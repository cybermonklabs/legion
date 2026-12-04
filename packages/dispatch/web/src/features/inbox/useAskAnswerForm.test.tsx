import { beforeAll, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { keptWriteOf, reloadWith } from "../../__tests__/reloaded-write";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, NetworkError } from "../../api/client";
import type { Ask, Comment } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import {
  answeredAsk,
  firstAnswer,
  installAskCardApiMocks,
  renderCard,
  thread,
} from "./ask-card-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

const dropped = () =>
  new NetworkError("/api/v1/asks/ask-1/answer", new TypeError("Failed to fetch"));

const S2_ANSWER =
  "Still sending — Dispatch has not confirmed it yet. It keeps trying, and the answer is saved once.";
const S3_ANSWER =
  "Dispatch has not confirmed your answer: it may have been saved. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice.";
const S4_ANSWER =
  "Not sent: this page was closed before your answer went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice.";

/** Creates a QueryClient signed in as `alice`, matching what the app holds while the card runs. */
function signedInClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** Past SEND_DEADLINE_MS, the card shows S2 with Stop trying and no Retry, and leaves that state
 *  once the answer lands. */
test("unknown outcome: past SEND_DEADLINE_MS the answer card shows Still sending with Stop trying and no Retry, and shows the answer when it lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  let answer: ReturnType<typeof Promise.withResolvers<Ask>> | undefined;
  const answerAsk = answerAskAnswers().mockImplementation(() => {
    if (answer === undefined) return Promise.reject(dropped());
    return answer.promise;
  });
  const { queryClient, view } = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(saved)}
      initialThread={thread(open, [])}
    />,
    signedInClient()
  );
  const card = within(view.container);

  try {
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    await user.click(card.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    // Before SEND_DEADLINE_MS the card shows neither S2 nor Stop trying nor Retry.
    await tick(SEND_DEADLINE_MS - 1_000);
    expect(card.queryByText(S2_ANSWER)).not.toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Past SEND_DEADLINE_MS: S2 in a status region with Stop trying and no Retry.
    await tick(1_000);
    const status = card.getByRole("status");
    expect(status.textContent).toBe(S2_ANSWER);
    expect(card.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Once the answer lands, the card leaves the unknown state and shows the recorded answer.
    answer = Promise.withResolvers<Ask>();
    await tick(30_000);
    await act(async () => {
      answer?.resolve(saved);
    });
    await waitFor(() => expect(card.getByText(/Answered by/)).toBeInTheDocument());
    expect(card.queryByText(S2_ANSWER)).not.toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

/** After Stop trying on the card, the card shows S3, and Retry sends under the original
 *  Idempotency-Key and shows the answer once answered. */
test("unknown outcome: after Stop trying the answer card shows S3 and Retry keeps the original Idempotency-Key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  const firstAttempt = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => firstAttempt.promise);
  const { queryClient, view } = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(saved)}
      initialThread={thread(open, [])}
    />,
    signedInClient()
  );
  const card = within(view.container);

  try {
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    await user.click(card.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const originalKey = answerAsk.mock.calls[0]?.[2].key;
    expect(originalKey).toBeTruthy();

    await tick(SEND_DEADLINE_MS);
    await user.click(card.getByRole("button", { name: "Stop trying" }));
    expect(card.getByRole("button", { name: "Stopping…" })).toBeInTheDocument();
    await act(async () => {
      firstAttempt.reject(dropped());
    });
    await tick(0);

    const alert = await card.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_ANSWER);
    expect(card.queryByText(S2_ANSWER)).not.toBeInTheDocument();

    const callsBeforeRetry = answerAsk.mock.calls.length;
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk.mock.calls.length).toBe(callsBeforeRetry + 1));
    expect(answerAsk.mock.calls.at(-1)?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(saved);
    });
    await waitFor(() => expect(card.getByText(/Answered by/)).toBeInTheDocument());
    expect(card.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

/** After a reload that interrupted a sent answer pressed more than KEPT_SEND_RESUME_MS before,
 *  the card claims it (hiding it from Pending changes while mounted, returning it on unmount),
 *  shows S3, and Retry sends under the original key and lands the answer. */
test("unknown outcome: after a reload interrupted a sent answer, its card shows S3, claims it from Pending changes while mounted, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  const pending = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => pending.promise);

  // Page 1: press Answer so the real request goes out and is kept in sessionStorage.
  const beforeClient = signedInClient();
  const before = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, beforeClient);
  let originalKey = "";
  let storedEntry = "";
  try {
    await user.click(await within(before.view.container).findByRole("radio", { name: "Ship" }));
    await user.click(within(before.view.container).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    expect(originalKey).toBeTruthy();

    const raw = window.sessionStorage.getItem(`dispatch.write:${originalKey}`);
    expect(raw).not.toBeNull();
    const parsed = JSON.parse(raw ?? "{}") as Record<string, unknown>;
    expect(parsed.subject).toBe(`answer:${open.id}`);
    expect(parsed.carried).toBe("POST");
    storedEntry = JSON.stringify({
      ...parsed,
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
    });
  } finally {
    writesOf(beforeClient).clear();
    before.view.unmount();
  }

  // Page 2 (after reload): restore the kept entry into sessionStorage and resume.
  window.sessionStorage.setItem(`dispatch.write:${originalKey}`, storedEntry);
  const afterClient = signedInClient();
  const afterWrites = writesOf(afterClient);
  afterWrites.resume("alice");

  const renderPage = (showCard: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={afterClient}>
        <PendingWritesIndicator />
        {showCard ? (
          <AskCard
            ask={open}
            getAskThread={async () => thread(saved)}
            initialThread={thread(open, [])}
          />
        ) : null}
      </QueryClientProvider>
    </MemoryRouter>
  );

  const page = render(renderPage(true));
  try {
    // Card claims the kept write and shows S3; Pending changes does not show it a second time.
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_ANSWER);
    expect(screen.getByRole("button", { name: "Discard" })).toBeInTheDocument();
    expect(screen.queryByTestId("pending-writes")).toBeNull();

    // Unmounting the card hands the write back so Pending changes names it again.
    page.rerender(renderPage(false));
    await waitFor(() => expect(screen.getByTestId("pending-writes")).toBeInTheDocument());
    await user.click(screen.getByTestId("pending-writes"));
    expect(await screen.findByText(/Not confirmed: Answer to/)).toBeInTheDocument();

    // Mounting the card again re-claims it and Retry sends under the original key.
    page.rerender(renderPage(true));
    const reclaimed = await screen.findByRole("alert");
    expect(reclaimed.querySelector("p")?.textContent).toBe(S3_ANSWER);
    expect(screen.queryByTestId("pending-writes")).toBeNull();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(reclaimed).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(saved);
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(afterWrites.rows()).toEqual([]);
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

/** When Dispatch refuses a retried kept answer with a verdict, the card leaves the unknown state
 *  and shows Dispatch's refusal while keeping the draft. */
test("unknown outcome: a kept answer whose Retry Dispatch refuses shows the refusal and keeps the draft", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const pending = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => pending.promise);

  const beforeClient = signedInClient();
  const before = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, beforeClient);
  let originalKey = "";
  let storedEntry = "";
  try {
    await user.click(await within(before.view.container).findByRole("radio", { name: "Ship" }));
    await user.click(within(before.view.container).getByLabelText("Your answer"));
    await user.paste("Keep this draft.");
    await user.click(within(before.view.container).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    const parsed = JSON.parse(
      window.sessionStorage.getItem(`dispatch.write:${originalKey}`) ?? "{}"
    ) as Record<string, unknown>;
    storedEntry = JSON.stringify({
      ...parsed,
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
    });
  } finally {
    writesOf(beforeClient).clear();
    before.view.unmount();
  }

  window.sessionStorage.setItem(`dispatch.write:${originalKey}`, storedEntry);
  const afterClient = signedInClient();
  const afterWrites = writesOf(afterClient);
  afterWrites.resume("alice");
  const after = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(open, [])}
      initialThread={thread(open, [])}
    />,
    afterClient
  );
  try {
    const alert = await within(after.view.container).findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_ANSWER);
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementationOnce(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await act(async () => {
      retried.reject(new ApiError(409, { code: "ASK_CLOSED", error: "ask is already answered" }));
    });
    await tick(0);
    await waitFor(() =>
      expect(within(after.view.container).getByRole("alert").textContent).toContain(
        "This ask was already answered, so your answer was not saved."
      )
    );
    expect(
      (within(after.view.container).getByLabelText("Your answer") as HTMLTextAreaElement).value
    ).toBe("Keep this draft.");
  } finally {
    afterWrites.clear();
    after.view.unmount();
    realClock();
  }
});

/** After a reload interrupted an answer before any request went out (carried === null), its card
 *  says S4 ("Not sent: this page was closed before your answer went out.") with the same-key
 *  sentence, and Retry sends it. */
test("nothing went out: a kept answer interrupted before any request went out says Not sent and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  const answerAsk = answerAskAnswers().mockResolvedValue(saved);

  // Page 1: another tab's sign-out holds alice's writes so pressing Answer keeps the request with
  // nothing sent (`carried: null`).
  const beforeClient = signedInClient();
  const beforeWrites = writesOf(beforeClient);
  beforeWrites.holdFor("alice");
  const before = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, beforeClient);
  let originalKey = "";
  let storedEntry = "";
  try {
    await user.click(await within(before.view.container).findByRole("radio", { name: "Ship" }));
    await user.click(within(before.view.container).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(answerAsk).not.toHaveBeenCalled();

    originalKey = beforeWrites.rows()[0]?.key ?? "";
    const raw = window.sessionStorage.getItem(`dispatch.write:${originalKey}`);
    expect(raw).not.toBeNull();
    const parsed = JSON.parse(raw ?? "{}") as Record<string, unknown>;
    expect(parsed.carried).toBeNull();
    expect(parsed.sent).toBe(false);
    expect(parsed.subject).toBe(`answer:${open.id}`);
    storedEntry = JSON.stringify({
      ...parsed,
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
    });
  } finally {
    beforeWrites.clear();
    before.view.unmount();
  }

  // Page 2 (after reload): resume the unsent kept write and draw the ask's card.
  window.sessionStorage.setItem(`dispatch.write:${originalKey}`, storedEntry);
  const afterClient = signedInClient();
  const afterWrites = writesOf(afterClient);
  afterWrites.resume("alice");

  const after = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(saved)}
      initialThread={thread(open, [])}
    />,
    afterClient
  );
  const card = within(after.view.container);
  try {
    const alert = await card.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S4_ANSWER);
    expect(card.getByRole("button", { name: "Discard" })).toBeInTheDocument();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[0]).toBe(open.id);
    expect(answerAsk.mock.calls[0]?.[1]).toEqual({ expected_edited_at: null, selected: ["Ship"] });
    expect(answerAsk.mock.calls[0]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(saved);
    });
    await waitFor(() => expect(card.getByText(/Answered by/)).toBeInTheDocument());
  } finally {
    afterWrites.clear();
    after.view.unmount();
    realClock();
  }
});

/** What a question back a reload ended says after its request went out (S3), and before any did
 *  (S4), each with what its Retry does under its own key. */
const S3_CLARIFICATION =
  "Dispatch has not confirmed your clarification: it may have been sent. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be sent twice.";
const S4_CLARIFICATION =
  "Not sent: this page was closed before your clarification went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be sent twice.";

/** The open question's card beside the shell's Pending changes, as a page draws them over
 *  `client`. */
function clarificationPage(client: QueryClient, open: Ask) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <AskCard
          ask={open}
          getAskThread={async () => thread(open, [])}
          initialThread={thread(open, [])}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Writes `text` in the card's answer box and presses Ask back. */
async function askBack(text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(await screen.findByLabelText("Your answer"));
  await user.paste(text);
  await user.click(screen.getByRole("button", { name: "Ask back" }));
}

// A question back a reload interrupted before any request of it went out reached nothing: the
// card drawn for its ask after the reload says it was not sent, and its Retry sends it.
test("nothing went out: a question back a reload interrupted before its request went out says Not sent, and its Retry sends it", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments();
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  // Another tab's sign-out holds alice's writes: Ask back keeps its request and sends nothing.
  beforeWrites.holdFor("alice");
  const first = render(clarificationPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBack("Ship what, exactly?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(posted).not.toHaveBeenCalled();
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBeNull();
    expect(kept.subject).toBe(`clarification:${open.id}`);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(clarificationPage(client, open));
  try {
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S4_CLARIFICATION);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[0]).toBe("CORE-1");
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: "Ship what, exactly?" });
    expect(posted.mock.calls[0]?.[2].key).toBe(key);
    await act(async () => landed.resolve({} as Comment));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A question back a reload interrupted after its request went out may have been sent: the card
// says Dispatch has not confirmed it, Pending changes does not name it while the card is drawn,
// and its Retry goes under the question back's own key.
test("unknown outcome: a question back a reload interrupted after its request went out says Dispatch has not confirmed it, and its Retry keeps its key", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(clarificationPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBack("Ship what, exactly?");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBe("POST");
    expect(kept.subject).toBe(`clarification:${open.id}`);
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(clarificationPage(client, open));
  try {
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_CLARIFICATION);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);
    await act(async () => landed.resolve({} as Comment));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  } finally {
    second.unmount();
    writes.clear();
  }
});
