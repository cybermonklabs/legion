import { beforeAll, expect, jest, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, NetworkError } from "../../api/client";
import type { Ask, Comment } from "../../api/types";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { KeptWrites } from "../writes/KeptWrites";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import {
  answerDraft,
  answerDraftsSignedIn,
  reloadAnswerDrafts,
  setAnswerDraft,
  setAnswerPick,
} from "./answer-drafts";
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
 *  the card shows S3 as plain text, and Pending changes shows the same write as one row with
 *  no alert of its own, whether the card is drawn or not. The card's Retry sends under the
 *  original key, and once the answer lands both the note and the row go. */
test("unknown outcome: after a reload interrupted a sent answer, its card shows S3 beside one Pending changes row with no alert, and Retry keeps the original key", async () => {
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
  let kept: Record<string, unknown> = {};
  try {
    await user.click(await within(before.view.container).findByRole("radio", { name: "Ship" }));
    await user.click(within(before.view.container).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    expect(originalKey).toBeTruthy();

    kept = keptWriteOf(originalKey);
    expect(kept.subject).toBe(`answer:${open.id}`);
    expect(kept.carried).toBe("POST");
  } finally {
    writesOf(beforeClient).clear();
    before.view.unmount();
  }

  // Page 2 (after reload): restore the kept entry into sessionStorage and resume.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);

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
    // The card shows S3 as plain text (no alert or status role at load); Pending changes shows
    // the same write as one row with no alert.
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(/^Not confirmed: Answer to/)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    // Discard on the card's line and on the row: each drops the one write.
    expect(screen.getAllByRole("button", { name: "Discard" })).toHaveLength(2);
    expect(note).toBeInTheDocument();

    // With the card gone, Pending changes still names it, and nothing on the page is an alert.
    page.rerender(renderPage(false));
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();

    // Drawn again, the card takes it up again as plain text, and Retry sends one request under the
    // original key.
    page.rerender(renderPage(true));
    const again = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(again.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(saved);
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
    expect(screen.queryByText(S3_ANSWER)).toBeNull();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(afterWrites.rows()).toEqual([]);
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

/** After a reload left a kept answer Dispatch has not confirmed, the Discard on the card's own
 *  kept line, not the one in Pending changes, drops it: the store and the tab hold nothing of
 *  it, the line is gone, Pending changes lists it no more, and no request goes out. */
test("unknown outcome: after a reload left a kept answer, the Discard on its card's own line drops it from the store, the tab and Pending changes, and sends nothing", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const user = userEvent.setup();
    const note = await screen.findByText(S3_ANSWER);
    const id = writes.rows().find((row) => row.key === key)?.id;
    expect(id).toBeDefined();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    // The card's kept line holds the note and its Discard; Pending changes holds neither.
    const line = note.parentElement?.parentElement as HTMLElement;
    expect(corner.contains(line)).toBe(false);

    await user.click(within(line).getByRole("button", { name: "Discard" }));
    expect(writes.rows().filter((row) => row.id === id || row.key === key)).toEqual([]);
    expect(window.sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
    expect(line).not.toBeInTheDocument();
    expect(screen.queryByText(S3_ANSWER)).toBeNull();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(answerAsk).not.toHaveBeenCalled();
  } finally {
    writes.clear();
    page.unmount();
  }
});

/** A kept answer that Retry in Pending changes made again, and that Stop trying then ended
 *  stopped again, is the store's newest stopped row of the ask, under a new `SendStoppedError`.
 *  The card draws its note again, and the Discard on the card's own kept line drops it: the
 *  store and the tab hold nothing of it, the line is gone, Pending changes lists it no more, and
 *  no request goes out. */
test("unknown outcome: after a reload, a kept answer whose Retry from Pending changes ended stopped again is dropped by the Discard on its card's own line", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "");
  const answerAsk = answerAskAnswers();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  // The refusal the store holds for the write `id`, while it stands refused.
  const refusalOf = (id: number | undefined) => {
    const row = writes.rows().find((each) => each.id === id);
    return row?.status === "refused" ? row.refusal : undefined;
  };
  try {
    await screen.findByText(S3_ANSWER);
    const id = writes.rows().find((row) => row.key === key)?.id;
    const first = refusalOf(id);
    expect(first).toBeInstanceOf(SendStoppedError);

    // Retry on the write's row in Pending changes goes under its key, and Dispatch never answers
    // that attempt. While it is out, the card draws no kept note.
    const attempt = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => attempt.promise);
    await user.click(
      within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[2].key).toBe(key);
    expect(screen.queryByText(S3_ANSWER)).toBeNull();

    // Past SEND_DEADLINE_MS, Stop trying on that row ends the write stopped again.
    await tick(SEND_DEADLINE_MS);
    await user.click(
      within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Stop trying" })
    );
    await act(async () => {
      attempt.reject(dropped());
    });
    await tick(0);
    const note = await screen.findByText(S3_ANSWER);
    expect(refusalOf(id)).toBeInstanceOf(SendStoppedError);
    expect(refusalOf(id)).not.toBe(first);

    const sent = answerAsk.mock.calls.length;
    const line = note.parentElement?.parentElement as HTMLElement;
    expect(screen.getByTestId("pending-writes").contains(line)).toBe(false);
    await user.click(within(line).getByRole("button", { name: "Discard" }));
    expect(writes.rows().filter((row) => row.id === id || row.key === key)).toEqual([]);
    expect(window.sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
    expect(line).not.toBeInTheDocument();
    expect(screen.queryByText(S3_ANSWER)).toBeNull();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(answerAsk).toHaveBeenCalledTimes(sent);
  } finally {
    writes.clear();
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
  let kept: Record<string, unknown> = {};
  try {
    await user.click(await within(before.view.container).findByRole("radio", { name: "Ship" }));
    await user.click(within(before.view.container).getByLabelText("Your answer"));
    await user.paste("Keep this draft.");
    await user.click(within(before.view.container).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(originalKey);
  } finally {
    writesOf(beforeClient).clear();
    before.view.unmount();
  }

  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const after = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(open, [])}
      initialThread={thread(open, [])}
    />,
    afterClient
  );
  try {
    const note = await within(after.view.container).findByText(S3_ANSWER);
    expect(within(after.view.container).queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementationOnce(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await act(async () => {
      retried.reject(new ApiError(409, { code: "ASK_CLOSED", error: "ask is already answered" }));
    });
    await tick(0);
    await waitFor(() =>
      expect(within(after.view.container).getByRole("alert").textContent).toContain(
        "This ask was already answered, so your answer was not saved."
      )
    );
    // The card keeps the kept answer's pick after the refusal, so the box is still the answer's.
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
  let kept: Record<string, unknown> = {};
  try {
    await user.click(await within(before.view.container).findByRole("radio", { name: "Ship" }));
    await user.click(within(before.view.container).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(answerAsk).not.toHaveBeenCalled();

    originalKey = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(originalKey);
    expect(kept.carried).toBeNull();
    expect(kept.sent).toBe(false);
    expect(kept.subject).toBe(`answer:${open.id}`);
  } finally {
    beforeWrites.clear();
    before.view.unmount();
  }

  // Page 2 (after reload): resume the unsent kept write and draw the ask's card.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);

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
    const note = await card.findByText(S4_ANSWER);
    expect(card.queryByRole("alert")).toBeNull();
    expect(card.queryByRole("status")).toBeNull();
    expect(card.getByRole("button", { name: "Discard" })).toBeInTheDocument();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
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

/** Writes `text` in the card's box and presses Ask back: the ask offers options and none is
 *  picked, so the box is the question back's and the action asks back in one press. */
async function askBack(text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(await screen.findByLabelText("Ask a question back"));
  await user.paste(text);
  await user.click(screen.getByRole("button", { name: "Ask back" }));
}

// A question back a reload interrupted before any request of it went out reached nothing: the
// card drawn for its ask after the reload says it was not sent, as plain text, beside one
// Pending changes row of the same write with no alert of its own, and its Retry sends it, which
// takes both away once it lands.
test("nothing went out: a question back a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry sends it", async () => {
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
    const note = await screen.findByText(S4_CLARIFICATION);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(
        /^Not saved: Question back on .* — this page was closed before it went out\./
      )
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[0]).toBe("CORE-1");
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: "Ship what, exactly?" });
    expect(posted.mock.calls[0]?.[2].key).toBe(key);
    await act(async () => landed.resolve({} as Comment));
    await waitFor(() => expect(screen.queryByText(S4_CLARIFICATION)).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A question back a reload interrupted after its request went out may have been sent: the card
// says Dispatch has not confirmed it, as plain text, beside one Pending changes row of the
// same write with no alert of its own, and its Retry goes under the question back's own key,
// which takes both away once it lands.
test("unknown outcome: a question back a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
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
    const note = await screen.findByText(S3_CLARIFICATION);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(/^Not confirmed: Question back on /)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);
    await act(async () => landed.resolve({} as Comment));
    await waitFor(() => expect(screen.queryByText(S3_CLARIFICATION)).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

/** Page 1 of a reload: on `open`'s card, picks `pick`, writes `text` in the answer box and
 *  presses Answer, which Dispatch never answers; gives back the key the answer went out under
 *  and what the tab keeps of it. The box keeps `text`, the ask's draft until it lands. */
async function sentAnswer(
  open: Ask,
  pick: string,
  text: string
): Promise<{ readonly key: string; readonly kept: Record<string, unknown> }> {
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const client = signedInClient();
  const before = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
  try {
    const card = within(before.view.container);
    const user = userEvent.setup();
    await user.click(await card.findByRole("radio", { name: pick }));
    if (text !== "") {
      await user.click(card.getByLabelText("Your answer"));
      await user.paste(text);
    }
    await user.click(card.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const key = answerAsk.mock.calls[0]?.[2].key ?? "";
    return { key, kept: keptWriteOf(key) };
  } finally {
    writesOf(client).clear();
    before.view.unmount();
  }
}

/** Page 2 of the reload: `open`'s card over `client`, beside the shell's Pending changes, with
 *  the thread `getAskThread` reads. */
function answerPage(client: QueryClient, open: Ask, getAskThread = async () => thread(open, [])) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <AskCard ask={open} getAskThread={getAskThread} initialThread={thread(open, [])} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// A kept answer the card made again is the card's own answer in all but name while it is out:
// Answer says Answering… and takes no press, so no second answer goes under a new key. Its
// landing lets the box's words go only while they are still the ones it sent: words written
// into the ask's draft meanwhile (in another card of the ask, say) stay.
test("a kept answer's Retry holds Answer as Answering… while it is out, and its landing leaves words the draft took meanwhile", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const user = userEvent.setup();
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    // The card shows the kept answer's pick, so the box is the answer's before its Retry too.
    expect(screen.getByLabelText("Your answer")).toHaveValue("Ship it today.");
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[2].key).toBe(key);
    const busy = screen.getByRole("button", { name: ASK_FORM_WORDS.answering });
    expect(busy).toHaveAttribute("aria-disabled", "true");
    await user.click(busy);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    // While the Retry is out the action is the answer's, and the box is named for it.
    expect(screen.getByLabelText("Your answer")).toHaveValue("Ship it today.");

    act(() => setAnswerDraft(open.id, "Hold it for review."));
    await act(async () => {
      retried.resolve({
        ...open,
        answer: { ...firstAnswer, text: "Ship it today." },
        state: "answered",
      });
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
    expect(answerDraft(open.id)).toBe("Hold it for review.");
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    writes.clear();
    page.unmount();
  }
});

// A kept answer whose Retry lands is the ask's answer now: its draft goes whole, words and pick,
// so the tab keeps nothing of the answered ask.
test("a kept answer's landing lets the answered ask's draft go, words and pick", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const note = await screen.findByText(S3_ANSWER);
    expect(window.sessionStorage.getItem(`dispatch.draft:answer:${open.id}`)).not.toBeNull();
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      retried.resolve({
        ...open,
        answer: { ...firstAnswer, text: "Ship it today." },
        state: "answered",
      });
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
    expect(window.sessionStorage.getItem(`dispatch.draft:answer:${open.id}`)).toBeNull();
  } finally {
    writes.clear();
    page.unmount();
  }
});

/** `open`'s card over `client` in a main region that takes the focus, as Dashboard draws it, after
 *  a link outside the card. */
function mainRegionPage(client: QueryClient, open: Ask) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main tabIndex={-1}>
          <a href="#parent">Parent</a>
          <AskCard
            ask={open}
            getAskThread={async () => thread(open, [])}
            initialThread={thread(open, [])}
          />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// A reader who leaves the card while their kept answer's Retry is out has moved on from that
// press, even once they come back. They press Retry by key, move the focus to a link outside the
// card and back into the answer box with no press, and Dispatch then records the answer: the
// record that takes the form's place leaves the focus on the body, not on the main region.
test("guard: a kept answer's Retry pressed by key, whose reader left the card by focus() and came back, leaves the focus on the body when the form closes", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(mainRegionPage(client, open));
  try {
    const note = await screen.findByText(S3_ANSWER);
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    const retry = within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    act(() => screen.getByRole("link", { name: "Parent" }).focus());
    const box = screen.getByLabelText("Your answer");
    act(() => box.focus());
    expect(box).toHaveFocus();
    await act(async () => {
      retried.resolve({
        ...open,
        answer: { ...firstAnswer, text: "Ship it today." },
        state: "answered",
      });
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
    await act(async () => {});
    expect(document.activeElement).toBe(document.body);
  } finally {
    writes.clear();
    page.unmount();
  }
});

// A kept answer that lands with no answer to give is read back from the request it was kept as:
// the box still holds the words it sent, so they go, as a landing's do.
test("a kept answer that lands with no answer to give lets the box's words go while they are the ones it sent", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerDraft(open.id)).toBe("Ship it today.");
    await act(async () => {
      retried.resolve(null as never);
    });
    await waitFor(() => expect(answerDraft(open.id)).toBe(""));
  } finally {
    writes.clear();
    page.unmount();
  }
});

// A question back the card made again is held as its own press is while it is out - the action
// reads Ask back, says Sending… and takes no press - and its landing lets the box's words go only
// while they are still the ones it sent. Once it lands the action asks back again, as it does
// after a question back of the card's own lands: the ask offers options and none is picked
// (`useAskCardMenu`).
test("a kept question back's Retry holds Ask back as Sending… while it is out, and its landing leaves words the draft took meanwhile", async () => {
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
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(clarificationPage(client, open));
  try {
    const user = userEvent.setup();
    const note = await screen.findByText(S3_CLARIFICATION);
    expect(screen.queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));

    const busy = screen.getByRole("button", { name: ASK_FORM_WORDS.sending });
    expect(busy).toHaveAttribute("aria-disabled", "true");
    await user.click(busy);
    expect(posted).toHaveBeenCalledTimes(2);

    act(() => setAnswerDraft(open.id, "Ship it once the tests pass."));
    await act(async () => landed.resolve({ body: "Ship what, exactly?" } as Comment));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeInTheDocument()
    );
    expect(screen.queryByRole("button", { name: ASK_FORM_WORDS.sending })).toBeNull();
    expect(answerDraft(open.id)).toBe("Ship it once the tests pass.");
    expect(screen.getByLabelText("Ask a question back")).toHaveValue(
      "Ship it once the tests pass."
    );
    expect(posted).toHaveBeenCalledTimes(2);
  } finally {
    second.unmount();
    writes.clear();
  }
});

// Dispatch's refusal of a kept answer the card made again is said once, by the card: Pending
// changes, drawn beside it, holds no row of the refused write to say it a second time.
test("a kept answer's Retry that Dispatch refuses is said once, by the card, beside Pending changes", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      retried.reject(new ApiError(409, { code: "ASK_CLOSED", error: "ask is already answered" }));
    });
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toContain(
        "This ask was already answered, so your answer was not saved."
      )
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(writes.rows()).toEqual([]);
    // The card keeps the kept answer's pick after the refusal, so the box is still the answer's.
    expect(screen.getByLabelText("Your answer")).toHaveValue("Ship it today.");
  } finally {
    writes.clear();
    page.unmount();
  }
});

/** The card for `open` under the keymap its keys register with, beside Pending changes, over
 *  `client`: where `b`, the card's key, sends a question back. */
function keyedPage(client: QueryClient, open: Ask) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <PendingWritesIndicator />
          <AskCard
            ask={open}
            getAskThread={async () => thread(open, [])}
            initialThread={thread(open, [])}
          />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Picks `pick`, when given, writes `words` in the box and presses `b` with the card in hand: on
 *  the picked radio, or on the action where nothing is picked. */
async function askBackWithB(pick: string | undefined, words: string): Promise<void> {
  const user = userEvent.setup();
  const card = within(await screen.findByTestId("ask-ask-1"));
  if (pick !== undefined) await user.click(await card.findByRole("radio", { name: pick }));
  await user.click(card.getByLabelText(ASK_FORM_WORDS.your_answer));
  await user.paste(words);
  const hand =
    pick === undefined
      ? card.getByRole("button", { name: ASK_FORM_WORDS.answer })
      : card.getByRole("radio", { name: pick });
  act(() => hand.focus());
  await user.keyboard("b");
}

/** That the card holds Answer, refused, over the words of a question back that did not go out:
 *  the box still holds them and is the answer's, `pick` (when given) is still picked, and neither
 *  a press of Answer nor Ctrl+Enter in the box sends anything. */
async function answerHeldOverQuestionBack(
  answerAsk: ReturnType<typeof answerAskAnswers>,
  pick: string | undefined,
  words: string
): Promise<void> {
  const user = userEvent.setup();
  const card = within(screen.getByTestId("ask-ask-1"));
  const box = card.getByLabelText(ASK_FORM_WORDS.your_answer);
  expect(box).toHaveValue(words);
  if (pick !== undefined) expect(card.getByRole("radio", { name: pick })).toBeChecked();
  const answer = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
  expect(answer).toHaveAttribute("aria-disabled", "true");
  await user.click(answer);
  act(() => box.focus());
  await user.keyboard("{Control>}{Enter}{/Control}");
  expect(answerAsk).not.toHaveBeenCalled();
}

// A question back Dispatch refused leaves its words in the box, where they are still a question:
// Answer refuses them, pick or not, so one press or Ctrl+Enter never sends them as the answer and
// closes the ask. Retry sends the question back again; an edit of the words makes them the
// reader's again, and Answer takes them.
for (const { name, open, pick, words } of [
  {
    name: "over a picked option",
    open: answeredAsk({ answer: null, state: "open" }),
    pick: "Ship",
    words: "Which region?",
  },
  {
    name: "on an ask with no options",
    open: answeredAsk({ answer: null, options: [], state: "open" }),
    pick: undefined,
    words: "Ship it to the EU region first",
  },
]) {
  test(`a question back from b that Dispatch refused, ${name}, holds Answer until Retry lands or the words change`, async () => {
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const posted = answerIssueComments().mockRejectedValueOnce(
      new ApiError(400, { error: "Dispatch refused this comment." })
    );
    const client = signedInClient();
    const page = render(keyedPage(client, open));
    try {
      const user = userEvent.setup();
      await askBackWithB(pick, words);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent(ASK_FORM_WORDS.clarification_failed);
      await answerHeldOverQuestionBack(answerAsk, pick, words);

      // Retry sends the question back again, under its own key.
      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({ ask_id: open.id, body: words });
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() =>
        expect(screen.getByLabelText<HTMLTextAreaElement>(/^(Your answer|Ask a question back)$/))
      );
      expect(answerAsk).not.toHaveBeenCalled();
    } finally {
      act(() => writesOf(client).clear());
      page.unmount();
    }
  });

  test(`an edit of the words of a refused question back from b, ${name}, lets Answer take them`, async () => {
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const posted = answerIssueComments().mockRejectedValueOnce(
      new ApiError(400, { error: "Dispatch refused this comment." })
    );
    const client = signedInClient();
    const page = render(keyedPage(client, open));
    try {
      const user = userEvent.setup();
      await askBackWithB(pick, words);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      await screen.findByRole("alert");
      const card = within(screen.getByTestId("ask-ask-1"));
      const box = card.getByLabelText(ASK_FORM_WORDS.your_answer);
      await user.click(box);
      await user.keyboard(" now");
      const answer = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
      expect(answer).not.toHaveAttribute("aria-disabled");
      // Once the reader edits, returning to the same words is still their new answer, not the
      // refused question back.
      await user.keyboard("{Backspace}{Backspace}{Backspace}{Backspace}");
      expect(box).toHaveValue(words);
      expect(answer).not.toHaveAttribute("aria-disabled");
      await user.keyboard(" now");
      await user.click(answer);
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      expect(answerAsk.mock.calls[0]?.[1]).toEqual(
        expect.objectContaining({ text: `${words} now` })
      );
    } finally {
      act(() => writesOf(client).clear());
      page.unmount();
    }
  });

  // A question back a reload kept from before it went out comes back with its words in the box,
  // and its pick: the card holds Answer over them as over a refused one, until its Retry lands.
  test(`a question back from b a reload kept, ${name}, holds Answer until its Retry lands`, async () => {
    answerDraftsSignedIn("alice");
    const posted = answerIssueComments();
    const before = signedInClient();
    const beforeWrites = writesOf(before);
    // Another tab's sign-out holds alice's writes: the question back keeps its request.
    beforeWrites.holdFor("alice");
    const first = render(keyedPage(before, open));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await askBackWithB(pick, words);
      await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
      expect(posted).not.toHaveBeenCalled();
      key = beforeWrites.rows()[0]?.key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      beforeWrites.clear();
    }
    reloadAnswerDrafts();
    answerDraftsSignedIn("alice");
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { client, writes } = reloadWith(key, kept);
    const second = render(keyedPage(client, open));
    try {
      const note = await screen.findByText(S4_CLARIFICATION);
      await answerHeldOverQuestionBack(answerAsk, pick, words);
      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: words });
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() => expect(screen.queryByText(S4_CLARIFICATION)).toBeNull());
      expect(answerAsk).not.toHaveBeenCalled();
    } finally {
      act(() => writes.clear());
      second.unmount();
    }
  });
}

for (const outcome of ["refused", "stopped"] as const) {
  test(`a ${outcome} question back from b stays held after a reload with no kept write`, async () => {
    answerDraftsSignedIn("alice");
    const open = answeredAsk({ answer: null, state: "open" });
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const attempted = Promise.withResolvers<Comment>();
    const posted = answerIssueComments().mockImplementation(() => attempted.promise);
    const before = signedInClient();
    if (outcome === "stopped") jest.useFakeTimers();
    const user = outcome === "stopped" ? userOnFakeClock() : userEvent.setup();
    const first = render(keyedPage(before, open));
    try {
      const card = within(await screen.findByTestId("ask-ask-1"));
      const ship = await card.findByRole("radio", { name: "Ship" });
      await user.click(ship);
      await user.click(card.getByLabelText("Your answer"));
      await user.paste("Which region?");
      act(() => ship.focus());
      await user.keyboard("b");
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      if (outcome === "stopped") {
        await tick(SEND_DEADLINE_MS);
        await user.click(
          within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Stop trying" })
        );
      }
      await act(async () => {
        attempted.reject(
          outcome === "stopped"
            ? dropped()
            : new ApiError(400, { error: "Dispatch refused this comment." })
        );
      });
      if (outcome === "stopped") await tick(0);
      await screen.findByRole("alert");
    } finally {
      first.unmount();
      act(() => writesOf(before).clear());
      if (outcome === "stopped") realClock();
    }

    reloadAnswerDrafts();
    answerDraftsSignedIn("alice");
    const client = signedInClient();
    const second = render(keyedPage(client, open));
    try {
      const card = within(await screen.findByTestId("ask-ask-1"));
      await answerHeldOverQuestionBack(answerAsk, "Ship", "Which region?");
      expect(card.getByRole("button", { name: "Answer" })).toHaveAccessibleDescription(
        "Your question back may not have been sent. Ask back to send it again, or change the words to send them as your answer."
      );
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      const box = card.getByLabelText("Your answer");
      const reader = userEvent.setup();
      await reader.click(box);
      await reader.keyboard(outcome === "stopped" ? "{Enter}" : " ");
      await answerHeldOverQuestionBack(
        answerAsk,
        "Ship",
        `Which region?${outcome === "stopped" ? "\n" : " "}`
      );
      const resent = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => resent.promise);
      act(() => card.getByRole("radio", { name: "Ship" }).focus());
      await userEvent.setup().keyboard("b");
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({
        ask_id: open.id,
        body: `Which region?${outcome === "stopped" ? "\n" : " "}`,
      });
      await act(async () => resent.reject(new ApiError(400, { error: "Still refused." })));
      await card.findByRole("alert");
      const editedBox = card.getByLabelText("Your answer");
      await userEvent.setup().click(editedBox);
      await userEvent.setup().keyboard(" now");
      expect(card.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
    } finally {
      act(() => writesOf(client).clear());
      second.unmount();
    }
  });
}

// A question back goes as the reader wrote it, so the indented code it opens with stays code; a
// box of whitespace alone sends nothing.
test("a question back from b goes as written, and whitespace alone sends nothing", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const client = signedInClient();
  const page = render(keyedPage(client, open));
  try {
    await askBackWithB("Ship", " \n\t\n ");
    await userEvent.setup().clear(screen.getByLabelText(ASK_FORM_WORDS.your_answer));
    await askBackWithB("Ship", "\n    code\n1) b  \n");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: "\n    code\n1) b  \n" });
  } finally {
    act(() => writesOf(client).clear());
    page.unmount();
  }
});

test("discarding a kept question back from b releases the hold on Answer", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBackWithB("Ship", "Which region?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { client, writes } = reloadWith(key, kept);
  const second = render(keyedPage(client, open));
  try {
    const note = await screen.findByText(S4_CLARIFICATION);
    await answerHeldOverQuestionBack(answerAsk, "Ship", "Which region?");
    await userEvent.setup().click(
      within(note.parentElement?.parentElement as HTMLElement).getByRole("button", {
        name: "Discard",
      })
    );
    await waitFor(() => expect(screen.queryByText(S4_CLARIFICATION)).toBeNull());
    const answer = screen.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(answer).not.toHaveAttribute("aria-disabled");
    await userEvent.setup().click(answer);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship"], text: "Which region?" })
    );
  } finally {
    act(() => writes.clear());
    second.unmount();
  }
});

test("a legacy draft keeps the existing question-back hold through a whitespace-only edit", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBackWithB("Ship", "Which region?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
  const draftKey = `dispatch.draft:answer:${open.id}`;
  const stored = window.sessionStorage.getItem(draftKey);
  if (stored === null) throw new Error("the tab did not keep the answer draft");
  const legacy = JSON.parse(stored);
  delete legacy.questionBack;
  window.sessionStorage.setItem(draftKey, JSON.stringify(legacy));
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { client, writes } = reloadWith(key, kept);
  const page = render(keyedPage(client, open));
  try {
    await screen.findByText(S4_CLARIFICATION);
    await answerHeldOverQuestionBack(answerAsk, "Ship", "Which region?");
    const box = screen.getByLabelText("Your answer");
    const user = userEvent.setup();
    await user.click(box);
    await user.keyboard(" ");
    await answerHeldOverQuestionBack(answerAsk, "Ship", "Which region? ");
  } finally {
    act(() => writes.clear());
    page.unmount();
  }
});

test("discarding a kept question back from Pending changes releases the hold on Answer", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBackWithB("Ship", "Which region?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { client, writes } = reloadWith(key, kept);
  const second = render(keyedPage(client, open));
  try {
    await screen.findByText(S4_CLARIFICATION);
    await answerHeldOverQuestionBack(answerAsk, "Ship", "Which region?");
    // The shell's Discard must also work while the ask has no card on the page.
    second.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const pending = within(screen.getByTestId("pending-writes"));
    await userEvent.setup().click(pending.getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    second.rerender(keyedPage(client, open));
    const answer = screen.getByRole("button", { name: "Answer" });
    expect(answer).not.toHaveAttribute("aria-disabled");
    await userEvent.setup().click(answer);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship"], text: "Which region?" })
    );
  } finally {
    act(() => writes.clear());
    second.unmount();
  }
});

test("a kept question back retried from Pending changes clears its draft without a card", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBackWithB("Ship", "Which region?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const posted = answerIssueComments().mockResolvedValue({} as Comment);
  const { client, writes } = reloadWith(key, kept);
  const page = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const pending = await screen.findByTestId("pending-writes");
    await userEvent.setup().click(within(pending).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    page.rerender(keyedPage(client, open));
    expect(await screen.findByLabelText("Your answer")).toHaveValue("");
    expect(screen.getByRole("radio", { name: "Ship" })).toBeChecked();
    expect(screen.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
  } finally {
    act(() => writes.clear());
    page.unmount();
  }
});

test("discarding a kept question back on the sign-in page releases its draft after signing in", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await askBackWithB("Ship", "Which region?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
  // A reload onto the sign-in page has not yet told the draft store who is signed in.
  reloadAnswerDrafts();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { client, writes } = reloadWith(key, kept);
  act(() => writes.signedIn(undefined));
  const page = render(
    <QueryClientProvider client={client}>
      <KeptWrites />
    </QueryClientProvider>
  );
  try {
    const list = await screen.findByRole("region", { name: "Kept changes" });
    await userEvent.setup().click(within(list).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByRole("region", { name: "Kept changes" })).toBeNull());
    act(() => {
      answerDraftsSignedIn("alice");
      writes.signedIn("alice");
    });
    page.rerender(keyedPage(client, open));
    const answer = await screen.findByRole("button", { name: "Answer" });
    expect(answer).not.toHaveAttribute("aria-disabled");
    await userEvent.setup().click(answer);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship"], text: "Which region?" })
    );
  } finally {
    act(() => writes.clear());
    page.unmount();
  }
});

// A question back from `b` that the reader stopped past SEND_DEADLINE_MS may have been sent:
// while the box still holds its words they are that question back's, and Answer refuses them
// over the pick, until its Retry lands, under the question back's own key.
test("a question back from b the reader stopped past SEND_DEADLINE_MS holds Answer over the pick until its Retry lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const firstAttempt = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockImplementation(() => firstAttempt.promise);
  const client = signedInClient();
  const page = render(keyedPage(client, open));
  let faked = true;
  try {
    const card = within(await screen.findByTestId("ask-ask-1"));
    const ship = await card.findByRole("radio", { name: "Ship" });
    await user.click(ship);
    await user.click(card.getByLabelText(ASK_FORM_WORDS.your_answer));
    await user.paste("Which region?");
    act(() => ship.focus());
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    const key = posted.mock.calls[0]?.[2].key;
    await tick(SEND_DEADLINE_MS);
    // The card draws no Stop trying of a question back: Pending changes holds it.
    await user.click(
      within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Stop trying" })
    );
    await act(async () => firstAttempt.reject(dropped()));
    await tick(0);
    const alert = await card.findByRole("alert");
    expect(alert).toHaveTextContent("Dispatch has not confirmed your clarification");
    realClock();
    faked = false;
    await answerHeldOverQuestionBack(answerAsk, "Ship", "Which region?");

    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);
    await act(async () => landed.resolve({} as Comment));
    await waitFor(() => expect(card.getByLabelText(ASK_FORM_WORDS.your_answer)).toHaveValue(""));
    expect(answerAsk).not.toHaveBeenCalled();
  } finally {
    act(() => writesOf(client).clear());
    page.unmount();
    if (faked) realClock();
  }
});

// A kept answer is the reader's answer, its pick as well as its words: its Retry sends both. The
// card drawn for its ask shows the pick, before the Retry and after Dispatch refuses it, so the
// action reads Answer and the box is the answer's, and one press sends an answer, never the
// answer's words as a question back.
test("a kept answer keeps its pick before its Retry and after Dispatch refuses it, so the action answers", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const posted = answerIssueComments();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const user = userEvent.setup();
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.getByRole("radio", { name: "Ship" })).toBeChecked();
    expect(screen.getByRole("button", { name: ASK_FORM_WORDS.answer })).toBeInTheDocument();
    expect(screen.getByLabelText("Your answer")).toHaveValue("Ship it today.");

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      retried.reject(new ApiError(409, { code: "ASK_CLOSED", error: "ask is already answered" }));
    });
    await waitFor(() => expect(screen.getByRole("alert")).toBeInTheDocument());
    expect(screen.getByRole("radio", { name: "Ship" })).toBeChecked();
    expect(screen.getByLabelText("Your answer")).toHaveValue("Ship it today.");
    const action = screen.getByRole("button", { name: ASK_FORM_WORDS.answer });

    const again = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => again.promise);
    await user.click(action);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[1]).toEqual({
      expected_edited_at: null,
      selected: ["Ship"],
      text: "Ship it today.",
    });
    expect(posted).not.toHaveBeenCalled();
    await act(async () => {
      again.resolve({
        ...open,
        answer: { ...firstAnswer, text: "Ship it today." },
        state: "answered",
      });
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
  } finally {
    writes.clear();
    page.unmount();
  }
});

/** An approval request of spec.md, open, as the card draws it. */
function openApproval(): Ask {
  return answeredAsk({
    answer: null,
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
    state: "open",
  });
}

// The pick is the reader's draft as their words are, and both belong to the ask: a card drawn
// again for it (another row and back in the reading column, which draws its card by the ask's
// id) draws both, so its action answers, and one press sends the answer, never the words as a
// question back.
for (const { name, ask, pick, box, selected } of [
  {
    ask: () => answeredAsk({ answer: null, state: "open" }),
    box: ASK_FORM_WORDS.your_answer,
    name: "a question with Other picked",
    pick: ASK_FORM_WORDS.other,
    selected: [] as string[],
  },
  {
    ask: openApproval,
    box: ASK_FORM_WORDS.reason_required,
    name: "an approval with Request changes picked",
    pick: "Request changes",
    selected: ["Request changes"],
  },
]) {
  test(`a card drawn again draws the reader's pick beside their words: ${name}`, async () => {
    const open = ask();
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const posted = answerIssueComments();
    const client = signedInClient();
    const user = userEvent.setup();
    const first = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
    try {
      const card = within(first.view.container);
      await user.click(await card.findByRole("radio", { name: new RegExp(`^${pick}`) }));
      await user.click(card.getByLabelText(box));
      await user.paste("Split the migration first.");
    } finally {
      first.view.unmount();
    }
    const again = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
    try {
      const card = within(again.view.container);
      expect(await card.findByRole("radio", { name: new RegExp(`^${pick}`) })).toBeChecked();
      expect(card.getByLabelText(box)).toHaveValue("Split the migration first.");
      await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      expect(answerAsk.mock.calls[0]?.[1]).toEqual(
        expect.objectContaining({ selected, text: "Split the migration first." })
      );
      expect(posted).not.toHaveBeenCalled();
    } finally {
      writesOf(client).clear();
      again.view.unmount();
    }
  });
}

// An approval's answer is the ask's answer, which the ask keeps as sent, so the reason of a
// Request changes goes as the reader wrote it: the indented code it opens with stays code.
test("an approval's reason goes as written", async () => {
  const open = openApproval();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const client = signedInClient();
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
  try {
    const user = userEvent.setup();
    const card = within(view.container);
    await user.click(await card.findByRole("radio", { name: /^Request changes/ }));
    await user.click(card.getByLabelText(ASK_FORM_WORDS.reason_required));
    await user.paste("\n    code\n1) b  \n");
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual({
      expected_edited_at: null,
      selected: ["Request changes"],
      text: "\n    code\n1) b  \n",
    });
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

/** Picks `picks` on a card drawn for `open` and writes `words` in its box, then leaves without
 *  sending: the card unmounts and the pick and the words stay the ask's draft. */
async function pickAndLeave(
  open: Ask,
  client: QueryClient,
  picks: readonly string[],
  words: string
): Promise<void> {
  const user = userEvent.setup();
  const first = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
  try {
    const card = within(first.view.container);
    for (const pick of picks) {
      await user.click(await card.findByRole(open.multiple ? "checkbox" : "radio", { name: pick }));
    }
    if (words !== "") {
      await user.click(card.getByLabelText(ASK_FORM_WORDS.your_answer));
      await user.paste(words);
    }
  } finally {
    first.view.unmount();
  }
}

// The reader picks an option and leaves without sending; the agent edits the ask and drops that
// option. A card drawn again for the edited ask trims the draft's pick to the options it offers,
// so no dropped option is sent in one press: with an empty box the action asks back, and Ask back
// over the empty box refuses.
test("a card drawn again for an edit that dropped the picked option picks none, and asks back over an empty box", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const answerAsk = answerAskAnswers();
  const posted = answerIssueComments();
  const client = signedInClient();
  await pickAndLeave(open, client, ["Ship"], "");
  const again = renderCard(<AskCard ask={edited} initialThread={thread(edited, [])} />, client);
  try {
    const card = within(again.view.container);
    expect(await card.findByRole("radio", { name: /^Ship now/ })).not.toBeChecked();
    expect(card.getByRole("radio", { name: "Hold" })).not.toBeChecked();
    expect(card.getByLabelText(ASK_FORM_WORDS.placeholder.ask_back)).toHaveValue("");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.ask_back });
    expect(action).toHaveAttribute("aria-disabled", "true");
    await userEvent.setup().click(action);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    again.view.unmount();
  }
});

// With words in the box beside the dropped option, the card holds the action as after a refused
// edit: Answer, refused, so the words are sent neither as an answer nor as a question back.
test("a card drawn again for an edit that dropped the picked option holds the action over the reader's words", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const answerAsk = answerAskAnswers();
  const posted = answerIssueComments();
  const client = signedInClient();
  await pickAndLeave(open, client, ["Ship"], "Ship it today.");
  const again = renderCard(<AskCard ask={edited} initialThread={thread(edited, [])} />, client);
  try {
    const card = within(again.view.container);
    expect(await card.findByRole("radio", { name: /^Ship now/ })).not.toBeChecked();
    expect(card.getByLabelText(ASK_FORM_WORDS.your_answer)).toHaveValue("Ship it today.");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.queryByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeNull();
    await userEvent.setup().click(action);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    again.view.unmount();
  }
});

// On an ask that takes several options, the options the edit still offers stay picked and the one
// it dropped goes, so the answer names only options the question has.
test("a card drawn again for an edit of a several-option ask keeps the picks it still offers", async () => {
  const open = answeredAsk({
    answer: null,
    multiple: true,
    options: [{ label: "Alpha" }, { label: "Beta" }, { label: "Gamma" }],
    state: "open",
  });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Beta" }, { label: "Gamma" }],
  };
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const posted = answerIssueComments();
  const client = signedInClient();
  await pickAndLeave(open, client, ["Alpha", "Beta"], "");
  const again = renderCard(<AskCard ask={edited} initialThread={thread(edited, [])} />, client);
  try {
    const card = within(again.view.container);
    expect(await card.findByRole("checkbox", { name: "Beta" })).toBeChecked();
    expect(card.getByRole("checkbox", { name: "Gamma" })).not.toBeChecked();
    await userEvent.setup().click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual(expect.objectContaining({ selected: ["Beta"] }));
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    again.view.unmount();
  }
});

// A reload sends a kept answer again, and Dispatch may refuse that send with a refusal that keeps
// the ask open, before any card takes the write up. The page drawn after the reload still draws
// the reader's pick beside their words, from the tab, so its action answers.
test("after a reload whose new send of a kept answer Dispatch refuses, the card draws its pick and its action answers", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  // The shell tells the drafts who is signed in, so the tab keeps them for that person.
  answerDraftsSignedIn("alice");
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  // The reload: the page forgets its drafts, and the sign-in takes up what the tab kept.
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(400, { code: "ASK_REVISION_REQUIRED", error: "expected_edited_at is required" })
  );
  const posted = answerIssueComments();
  const { client, writes } = reloadWith(key, kept);
  const id = writes.rows()[0]?.id ?? 0;
  await act(async () => {
    writes.retry(id);
  });
  await waitFor(() => expect(writes.rows()[0]?.status).toBe("refused"));
  const page = render(answerPage(client, open));
  try {
    const user = userEvent.setup();
    expect(await screen.findByRole("radio", { name: "Ship" })).toBeChecked();
    expect(screen.getByLabelText(ASK_FORM_WORDS.your_answer)).toHaveValue("Ship it today.");
    const landed = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => landed.promise);
    await user.click(screen.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[1]).toEqual({
      expected_edited_at: null,
      selected: ["Ship"],
      text: "Ship it today.",
    });
    expect(posted).not.toHaveBeenCalled();
    await act(async () => {
      landed.resolve({
        ...open,
        answer: { ...firstAnswer, text: "Ship it today." },
        state: "answered",
      });
    });
    await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
  } finally {
    // The reload's refused send is still a row of Pending changes, which the clear takes away.
    act(() => writes.clear());
    page.unmount();
  }
});

/** Answers the ask its card draws in `container` with `pick` and `words`: picks, writes and
 *  presses the action, leaving what the caller's `answerAsk` answers to the caller. */
async function pressAnswer(container: HTMLElement, pick: string, words: string): Promise<void> {
  const user = userEvent.setup();
  const card = within(container);
  await user.click(await card.findByRole("radio", { name: pick }));
  await user.click(card.getByLabelText(ASK_FORM_WORDS.your_answer));
  await user.paste(words);
  await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
}

/** The open ask `open` drawn by a card whose thread reads `edited`, the ask as the edit left it. */
function editedCard(open: Ask, edited: Ask, client: QueryClient) {
  return renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(edited, [])}
      initialThread={thread(open, [])}
    />,
    client
  );
}

// Dispatch refuses an answer because the question changed under it. An edit that still offers the
// option the reader picked keeps it picked, so the action answers with it and the reader's words.
test("an answer refused because the question changed keeps the pick the edit still offers, and the action answers with it", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship" }, { label: "Hold" }, { label: "Later" }],
  };
  const answerAsk = answerAskAnswers().mockRejectedValueOnce(
    new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" })
  );
  const posted = answerIssueComments();
  const client = signedInClient();
  const { view } = editedCard(open, edited, client);
  try {
    const card = within(view.container);
    await pressAnswer(view.container, "Ship", "Ship it today.");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(await card.findByRole("radio", { name: /^Later/ })).not.toBeChecked();
    expect(card.getByRole("radio", { name: "Ship" })).toBeChecked();
    answerAsk.mockImplementation(() => new Promise<never>(() => {}));
    await userEvent.setup().click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship"], text: "Ship it today." })
    );
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// An edit that no longer offers the option the reader picked leaves nothing picked, and the reader
// decides again: until they pick or edit, the action reads Answer and refuses, so neither Answer
// nor Ask back sends their words in one press.
test("an answer refused because the question dropped its pick holds the action until the reader picks again", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const answerAsk = answerAskAnswers().mockRejectedValueOnce(
    new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" })
  );
  const posted = answerIssueComments();
  const client = signedInClient();
  const { view } = editedCard(open, edited, client);
  try {
    const user = userEvent.setup();
    const card = within(view.container);
    await pressAnswer(view.container, "Ship", "Ship it today.");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(await card.findByRole("radio", { name: /^Ship now/ })).not.toBeChecked();
    expect(card.getByRole("radio", { name: ASK_FORM_WORDS.other })).not.toBeChecked();
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.queryByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeNull();
    await user.click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();

    answerAsk.mockImplementation(() => new Promise<never>(() => {}));
    await user.click(card.getByRole("radio", { name: /^Ship now/ }));
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship now"], text: "Ship it today." })
    );
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

/** Draws `open` on a card whose answer of Ship and "Ship it today." Dispatch refuses because the
 *  question was edited to drop Ship, and waits until the card holds the action for it: Answer,
 *  refused. Gives back the card, its answer and comment mocks, and the client to clear. */
async function heldAfterAnEdit() {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const answerAsk = answerAskAnswers().mockRejectedValueOnce(
    new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" })
  );
  const posted = answerIssueComments();
  const client = signedInClient();
  const { view } = editedCard(open, edited, client);
  await pressAnswer(view.container, "Ship", "Ship it today.");
  await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
  const card = within(view.container);
  expect(await card.findByRole("radio", { name: /^Ship now/ })).not.toBeChecked();
  expect(card.getByRole("button", { name: ASK_FORM_WORDS.answer })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  return { answerAsk, card, client, open, posted, view };
}

/** Whitespace does not change the answer being held; a real edit gives the words back to the
 * reader, so the action asks back again. */
async function heldThroughWhitespace(
  card: ReturnType<typeof within>,
  answerAsk: ReturnType<typeof answerAskAnswers>,
  posted: ReturnType<typeof answerIssueComments>,
  priorAnswers: number
): Promise<void> {
  const user = userEvent.setup();
  const box = card.getByLabelText("Your answer");
  await user.click(box);
  for (const key of [" ", "{Enter}"]) {
    await user.keyboard(key);
    const answer = card.getByRole("button", { name: "Answer" });
    expect(answer).toHaveAttribute("aria-disabled", "true");
    expect(card.queryByRole("button", { name: "Ask back" })).toBeNull();
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect(answerAsk).toHaveBeenCalledTimes(priorAnswers);
    expect(posted).not.toHaveBeenCalled();
  }
  await user.keyboard(" changed");
  expect(card.getByRole("button", { name: "Ask back" })).toBeInTheDocument();
}

test("a pick held after an edit stays held over trailing whitespace until the words change", async () => {
  const { answerAsk, card, client, posted, view } = await heldAfterAnEdit();
  try {
    await heldThroughWhitespace(card, answerAsk, posted, 1);
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

test("an old-format answer draft stays held over trailing whitespace until the words change", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const answerAsk = answerAskAnswers();
  const posted = answerIssueComments();
  reloadAnswerDrafts();
  window.sessionStorage.setItem(
    `dispatch.draft:answer:${open.id}`,
    JSON.stringify({ login: "alice", text: "Ship it today.", version: 1 })
  );
  answerDraftsSignedIn("alice");
  const client = signedInClient();
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
  try {
    await heldThroughWhitespace(within(view.container), answerAsk, posted, 0);
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// What lets a held pick go is the reader's own act: a pick, or a change of the words. The same
// words written back - a field that writes its text again, say - are no act, so the action stays
// held and one press still sends nothing.
test("a held pick stays held when the same words are written back, and a press sends nothing", async () => {
  const { answerAsk, card, client, open, posted, view } = await heldAfterAnEdit();
  try {
    act(() => setAnswerDraft(open.id, "Ship it today."));
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.queryByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeNull();
    await userEvent.setup().click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// An edit of the words is the reader's act: the hold goes, and with nothing picked the box is the
// question back's again and the action Ask back, as on any ask with options.
test("an edit of the words lets a held pick go: the box asks a question back", async () => {
  const { card, client, view } = await heldAfterAnEdit();
  try {
    const user = userEvent.setup();
    await user.click(card.getByLabelText(ASK_FORM_WORDS.your_answer));
    await user.keyboard(" Or hold it?");
    expect(card.getByLabelText(ASK_FORM_WORDS.placeholder.ask_back)).toHaveValue(
      "Ship it today. Or hold it?"
    );
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeInTheDocument();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// Clearing the box lets the hold go too: no words are left to hold, and Ask back over the empty
// box refuses, as it does on any card.
test("clearing the box lets a held pick go, and Ask back over the empty box is refused", async () => {
  const { answerAsk, card, client, posted, view } = await heldAfterAnEdit();
  try {
    const user = userEvent.setup();
    await user.clear(card.getByLabelText(ASK_FORM_WORDS.your_answer));
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.ask_back });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(action).toHaveAccessibleDescription("Write something first.");
    await user.click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// An edit that gives a question with no options its first options refuses the answer the reader
// wrote in words. Their words are an answer, never a question back, so the action holds at Answer,
// refused, until they pick one of the new options or change their words: one press sends nothing.
test("an answer in words refused because the question gained options holds the action, and sends nothing", async () => {
  const open = answeredAsk({ answer: null, options: [], state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship" }, { label: "Hold" }],
  };
  const answerAsk = answerAskAnswers().mockRejectedValueOnce(
    new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" })
  );
  const posted = answerIssueComments();
  const client = signedInClient();
  const { view } = editedCard(open, edited, client);
  try {
    const user = userEvent.setup();
    const card = within(view.container);
    await user.click(await card.findByLabelText(ASK_FORM_WORDS.your_answer));
    await user.paste("Ship it today.");
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(await card.findByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(card.getByLabelText(ASK_FORM_WORDS.your_answer)).toHaveValue("Ship it today.");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.queryByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeNull();
    await user.click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();

    answerAsk.mockImplementation(() => new Promise<never>(() => {}));
    await user.click(card.getByRole("radio", { name: "Ship" }));
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship"], text: "Ship it today." })
    );
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// A refused edit that leaves no option and an empty box is no held answer: there are no words to
// hold, so the card is as any ask with options and nothing picked, the same as a card drawn again
// for that edit: Ask back, refused over the empty box, and nothing is sent.
test("an answer refused because the question dropped its pick, over an empty box, asks back and is refused", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const answerAsk = answerAskAnswers().mockRejectedValueOnce(
    new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" })
  );
  const posted = answerIssueComments();
  const client = signedInClient();
  const { view } = editedCard(open, edited, client);
  try {
    const user = userEvent.setup();
    const card = within(view.container);
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(await card.findByRole("radio", { name: /^Ship now/ })).not.toBeChecked();
    expect(card.getByLabelText(ASK_FORM_WORDS.placeholder.ask_back)).toHaveValue("");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.ask_back });
    expect(action).toHaveAttribute("aria-disabled", "true");
    await user.click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// An answer that lands once a host has drawn its form for another ask is no unsent draft: the
// answered ask's draft goes, its words and its pick, so the tab keeps nothing of it.
test("an answer that lands after its form moved to another ask lets the answered ask's draft go, words and pick", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const next = answeredAsk({
    answer: null,
    id: "ask-2",
    question: "Which ledger moves first?",
    state: "open",
  });
  const landed = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => landed.promise);
  const client = signedInClient();
  const { rerender, view } = renderCard(
    <AskCard ask={open} initialThread={thread(open, [])} />,
    client
  );
  const kept = () => window.sessionStorage.getItem(`dispatch.draft:answer:${open.id}`);
  try {
    await pressAnswer(view.container, "Ship", "Ship it today.");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(kept()).not.toBeNull();
    rerender(<AskCard ask={next} initialThread={thread(next, [])} />);
    await act(async () => {
      landed.resolve({
        ...open,
        answer: { ...firstAnswer, text: "Ship it today." },
        state: "answered",
      });
    });
    await waitFor(() => expect(kept()).toBeNull());
    expect(answerDraft(open.id)).toBe("");
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// A kept answer seeds the draft's pick only with options the question as drawn still offers. Where
// an edit dropped the kept answer's option and the draft is held for it, a card drawn again seeds
// nothing: the action stays held, refused, rather than reading Answer over no radio and sending an
// option the question no longer has.
test("a kept answer seeds no option the edited question dropped, and the held action stays refused", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  // What a refused Retry of it leaves once the edit dropped Ship: the words, no pick, held.
  act(() => setAnswerPick(open.id, { held: true, other: false, selected: [] }));
  const answerAsk = answerAskAnswers();
  const posted = answerIssueComments();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, edited, async () => thread(edited, [])));
  try {
    await screen.findByText(S3_ANSWER);
    expect(screen.getByRole("radio", { name: /^Ship now/ })).not.toBeChecked();
    expect(screen.getByRole("radio", { name: "Hold" })).not.toBeChecked();
    const action = screen.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    await userEvent.setup().click(action);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(posted).not.toHaveBeenCalled();
  } finally {
    act(() => writes.clear());
    page.unmount();
  }
});

// A draft the build before this one kept holds the reader's words and no pick, since that build
// kept none. After a reload into this build the card cannot know what the reader had picked, so it
// holds the action as after an edit: Answer, refused, until they pick or edit, and the words are
// never sent as a question back in one press.
test("an answer draft an older build kept, with words and no pick, holds the action until the reader picks", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const posted = answerIssueComments();
  reloadAnswerDrafts();
  window.sessionStorage.setItem(
    `dispatch.draft:answer:${open.id}`,
    JSON.stringify({ login: "alice", text: "Ship it today.", version: 1 })
  );
  answerDraftsSignedIn("alice");
  const client = signedInClient();
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
  try {
    const user = userEvent.setup();
    const card = within(view.container);
    expect(await card.findByLabelText(ASK_FORM_WORDS.your_answer)).toHaveValue("Ship it today.");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.queryByRole("button", { name: ASK_FORM_WORDS.ask_back })).toBeNull();
    await user.click(action);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(posted).not.toHaveBeenCalled();

    await user.click(card.getByRole("radio", { name: "Ship" }));
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual(
      expect.objectContaining({ selected: ["Ship"], text: "Ship it today." })
    );
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

// A Retry pressed on the card's own kept answer is a press in the page: Dispatch's refusal of it
// is the card's one alert, in Dispatch's words, inside the card and not in Pending changes, which
// holds no row of the refused write (b-c-refused-retry).
test("a kept answer's refused own Retry is the card's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const card = await screen.findByTestId(`ask-${open.id}`);
    const note = await within(card).findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<never>();
    answerAsk.mockImplementation(() => retried.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const words = "the answer's document would be too large to load";
    await act(async () => {
      retried.reject(new ApiError(400, { code: "CAP_EXCEEDED", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(card).toContainElement(alert);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    writes.clear();
    page.unmount();
  }
});

// A kept answer the card made again is refused as a press of the card is: a question that changed
// under it (`ASK_EDITED`) says so over the form and reads the thread again.
test("a kept answer's Retry refused because the question changed says so and reads the thread again", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
  const answerAsk = answerAskAnswers();
  const getAskThread = jest.fn(async () => thread(open, []));
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open, getAskThread));
  try {
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    const reads = getAskThread.mock.calls.length;
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      retried.reject(new ApiError(409, { code: "ASK_EDITED", error: "the question changed" }));
    });
    expect(await screen.findByText(ASK_FORM_WORDS.changed)).toBeInTheDocument();
    await waitFor(() => expect(getAskThread.mock.calls.length).toBeGreaterThan(reads));
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  } finally {
    writes.clear();
    page.unmount();
  }
});

// A kept approval the card made again that Dispatch refuses for the form of The Spec picks
// Request changes with Dispatch's reason in the box, as a press of the card refused so does, and
// says the refusal once.
test("a kept approval's Retry refused for the form of The Spec picks Request changes with Dispatch's reason", async () => {
  const open = answeredAsk({
    answer: null,
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    state: "open",
  });
  const { key, kept } = await sentAnswer(open, "Approve", "");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  try {
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      retried.reject(specFormRefusal());
    });
    await waitFor(() =>
      expect(
        (screen.getByRole("radio", { name: "Request changes" }) as HTMLInputElement).checked
      ).toBe(true)
    );
    expect(screen.getByLabelText("Reason (required)")).toHaveValue(
      specFormRefusalBody.changes_reason
    );
    const refusals = screen.getAllByRole("alert");
    expect(refusals).toHaveLength(1);
    expect(refusals[0]?.textContent).toContain(specFormRefusalBody.refusal);
  } finally {
    writes.clear();
    page.unmount();
  }
});

// The issue page draws an open ask twice on a desktop: its turn in the Conversation and its card
// in the review margin. After a reload, both cards show the kept answer's not-confirmed note with
// Retry as plain text (no `alert` or `status` role), and Pending changes names it once with no
// alert. While the Retry of it is out, both cards are busy and neither sends the answer again
// under a new key; once it lands, both cards show the recorded answer and the store is empty.
test("unknown outcome: a kept answer on both cards the issue page draws for its ask is shown as text with no alert, and while its Retry is out neither card sends it again", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  const { key, kept } = await sentAnswer(open, "Ship", "");
  const answerAsk = answerAskAnswers();
  const { client, writes } = reloadWith(key, kept);
  const page = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <section aria-label="Conversation">
          <AskCard
            ask={open}
            getAskThread={async () => thread(saved)}
            initialThread={thread(open, [])}
          />
        </section>
        <aside aria-label="Review margin">
          <AskCard
            ask={open}
            getAskThread={async () => thread(saved)}
            initialThread={thread(open, [])}
          />
        </aside>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const user = userEvent.setup();
    const conversation = screen.getByRole("region", { name: "Conversation" });
    const margin = screen.getByRole("complementary", { name: "Review margin" });
    await within(conversation).findByRole("radio", { name: "Ship" });
    await within(margin).findByRole("radio", { name: "Ship" });
    await waitFor(() =>
      expect(screen.getByTestId("pending-writes")).toHaveTextContent(/^Not confirmed: Answer to/)
    );
    const conversationNote = await within(conversation).findByText(S3_ANSWER);
    const marginNote = await within(margin).findByText(S3_ANSWER);
    expect(
      within(conversationNote.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    ).toBeInTheDocument();
    expect(
      within(marginNote.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    ).toBeInTheDocument();
    expect(screen.queryAllByRole("alert")).toEqual([]);
    expect(screen.queryAllByRole("status")).toEqual([]);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(conversationNote.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[2].key).toBe(key);

    // Both cards are busy while the Retry is out; pressing Answer on either sends nothing.
    for (const card of [conversation, margin]) {
      const busy = within(card).getByRole("button", { name: ASK_FORM_WORDS.answering });
      expect(busy).toHaveAttribute("aria-disabled", "true");
      await user.click(busy);
    }
    expect(answerAsk).toHaveBeenCalledTimes(1);

    await act(async () => {
      retried.resolve(saved);
    });
    await waitFor(() => {
      expect(within(conversation).getByText(/Answered by/)).toBeInTheDocument();
      expect(within(margin).getByText(/Answered by/)).toBeInTheDocument();
    });
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(writes.rows()).toEqual([]);
  } finally {
    page.unmount();
    writes.clear();
  }
});

// Each surface reads the write's outcome from the store even when its tab is hidden while its
// Retry is out: when shown again, a landing has cleared the draft and shows the recorded answer,
// and a Dispatch refusal shows the refusal while keeping the draft.
test("a kept answer whose card is hidden while its Retry is out shows the outcome when shown again", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = {
    ...open,
    answer: { ...firstAnswer, text: "Ship it today." },
    state: "answered",
  };

  // Case 1: landing while hidden clears the draft and updates the card to Answered.
  {
    const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
    const answerAsk = answerAskAnswers();
    const { client, writes } = reloadWith(key, kept);
    const renderTab = (hidden: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <div data-testid="tab-panel" hidden={hidden}>
            <AskCard
              ask={open}
              getAskThread={async () => thread(saved)}
              initialThread={thread(open, [])}
            />
          </div>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const page = render(renderTab(false));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(S3_ANSWER);
      const retried = Promise.withResolvers<Ask>();
      answerAsk.mockImplementation(() => retried.promise);
      await user.click(
        within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
      );
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

      page.rerender(renderTab(true));
      await act(async () => {
        retried.resolve(saved);
      });
      await waitFor(() => expect(writes.rows()).toEqual([]));

      page.rerender(renderTab(false));
      await waitFor(() => expect(screen.getByText(/Answered by/)).toBeInTheDocument());
      expect(answerDraft(open.id)).toBe("");
      expect(writes.rows()).toEqual([]);
    } finally {
      page.unmount();
      writes.clear();
    }
  }

  // Case 2: Dispatch refusal while hidden shows the refusal alert when shown again and keeps draft.
  {
    const { key, kept } = await sentAnswer(open, "Ship", "Keep this draft.");
    const answerAsk = answerAskAnswers();
    const { client, writes } = reloadWith(key, kept);
    const renderTab = (hidden: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
          <div data-testid="tab-panel" hidden={hidden}>
            <AskCard
              ask={open}
              getAskThread={async () => thread(open, [])}
              initialThread={thread(open, [])}
            />
          </div>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const page = render(renderTab(false));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(S3_ANSWER);
      const retried = Promise.withResolvers<Ask>();
      answerAsk.mockImplementation(() => retried.promise);
      await user.click(
        within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
      );
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

      page.rerender(renderTab(true));
      await act(async () => {
        retried.reject(new ApiError(409, { code: "ASK_CLOSED", error: "ask is already answered" }));
      });
      await waitFor(() => expect(writes.rows()).toEqual([]));

      page.rerender(renderTab(false));
      await waitFor(() =>
        expect(screen.getByRole("alert").textContent).toContain(
          "This ask was already answered, so your answer was not saved."
        )
      );
      expect(screen.getAllByRole("alert")).toHaveLength(1);
      // The card keeps the kept answer's pick after the refusal, so the box is still the answer's.
      expect(screen.getByLabelText("Your answer")).toHaveValue("Keep this draft.");
      expect(writes.rows()).toEqual([]);
    } finally {
      page.unmount();
      writes.clear();
    }
  }
});

// Unchecking Other empties the answer, a write of the whole draft, also where the box is empty
// already: words typed and taken back with Ctrl+Z before it do not come back on Ctrl+Shift+Z.
test("Clear Other of an answer already empty after an undo leaves nothing to redo", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, multiple: true, state: "open" });
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  try {
    const card = within(view.container);
    const other = await card.findByRole("checkbox", { name: "Other" });
    await user.click(other);
    const answer = card.getByLabelText("Your answer");
    await user.click(answer);
    await user.keyboard("abc");
    await user.keyboard("{Control>}z{/Control}");
    expect(answer).toHaveValue("");

    await user.click(other);
    expect(other).not.toBeChecked();
    await user.click(answer);
    await user.keyboard("{Control>}{Shift>}z{/Shift}{/Control}");
    expect(answer).toHaveValue("");
    await user.keyboard("{Control>}z{/Control}");
    expect(answer).toHaveValue("");
  } finally {
    view.unmount();
  }
});
