import { beforeAll, expect, jest, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import {
  pressEachControlAtItsOwnPlace,
  waitOutTheSecondOfANewVersion,
} from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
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
import { SECOND_PRESS_MS } from "../writes/second-press";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import {
  answerDraft,
  answerDraftsSignedIn,
  reloadAnswerDrafts,
  setAnswerDraft,
  setAnswerPick,
  useAnswerPick,
} from "./answer-drafts";
import {
  answeredAsk,
  firstAnswer,
  installAskCardApiMocks,
  renderCard,
  thread,
} from "./ask-card-fixture";

pressEachControlAtItsOwnPlace();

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

    await tick(SEND_DEADLINE_MS - 1_000);
    expect(card.queryByText(S2_ANSWER)).not.toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await tick(1_000);
    const status = card.getByRole("status");
    expect(status.textContent).toBe(S2_ANSWER);
    expect(card.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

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

test("unknown outcome: after a reload interrupted a sent answer, its card shows S3 beside one Pending changes row with no alert, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  const pending = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => pending.promise);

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
    const note = await screen.findByText(S3_ANSWER);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(/^Not confirmed: Answer to/)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    expect(screen.getAllByRole("button", { name: "Discard" })).toHaveLength(2);
    expect(note).toBeInTheDocument();

    page.rerender(renderPage(false));
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();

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

test("unknown outcome: after a reload, a kept answer whose Retry from Pending changes ended stopped again is dropped by the Discard on its card's own line", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const { key, kept } = await sentAnswer(open, "Ship", "");
  const answerAsk = answerAskAnswers();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, writes } = reloadWith(key, kept);
  const page = render(answerPage(client, open));
  const refusalOf = (id: number | undefined) => {
    const row = writes.rows().find((each) => each.id === id);
    return row?.status === "refused" ? row.refusal : undefined;
  };
  try {
    await screen.findByText(S3_ANSWER);
    const id = writes.rows().find((row) => row.key === key)?.id;
    const first = refusalOf(id);
    expect(first).toBeInstanceOf(SendStoppedError);

    const attempt = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => attempt.promise);
    await user.click(
      within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[2].key).toBe(key);
    expect(screen.queryByText(S3_ANSWER)).toBeNull();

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
    await user.click(within(before.view.container).getByLabelText("Reply or answer"));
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
    expect(
      (within(after.view.container).getByLabelText("Reply or answer") as HTMLTextAreaElement).value
    ).toBe("Keep this draft.");
  } finally {
    after.view.unmount();
    afterWrites.clear();
    realClock();
  }
});

test("nothing went out: a kept answer interrupted before any request went out says Not sent and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  const answerAsk = answerAskAnswers().mockResolvedValue(saved);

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

const S3_CLARIFICATION =
  "Dispatch has not confirmed your reply: it may have been sent. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be sent twice.";
const S4_CLARIFICATION =
  "Not sent: this page was closed before your reply went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be sent twice.";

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

async function sendReply(text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(await screen.findByLabelText("Reply or answer"));
  await user.paste(text);
  await user.click(screen.getByRole("button", { name: ASK_FORM_WORDS.reply }));
}

test("nothing went out: an ask reply a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry sends it", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments();
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(clarificationPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await sendReply("Ship what, exactly?");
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
        /^Not saved: Reply on .* — this page was closed before it went out\./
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

test("unknown outcome: an ask reply a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(clarificationPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await sendReply("Ship what, exactly?");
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
    expect(within(corner).getByText(/^Not confirmed: Reply on /)).toBeInTheDocument();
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
      await user.click(card.getByLabelText("Reply or answer"));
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
    expect(screen.getByLabelText("Reply or answer")).toHaveValue("Ship it today.");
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
    expect(screen.getByLabelText("Reply or answer")).toHaveValue("Ship it today.");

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
    const box = screen.getByLabelText("Reply or answer");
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

test("a kept ask reply's Retry holds Reply as Sending… while it is out, and its landing leaves words the draft took meanwhile", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(clarificationPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await sendReply("Ship what, exactly?");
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
      expect(screen.getByRole("button", { name: ASK_FORM_WORDS.reply })).toBeInTheDocument()
    );
    expect(screen.queryByRole("button", { name: ASK_FORM_WORDS.sending })).toBeNull();
    expect(answerDraft(open.id)).toBe("Ship it once the tests pass.");
    expect(screen.getByLabelText("Reply or answer")).toHaveValue("Ship it once the tests pass.");
    expect(posted).toHaveBeenCalledTimes(2);
  } finally {
    second.unmount();
    writes.clear();
  }
});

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
    expect(screen.getByTestId("pending-writes").textContent).toContain("ask is already answered");
    expect(writes.rows()).toHaveLength(1);
    expect(screen.getByLabelText("Reply or answer")).toHaveValue("Ship it today.");
  } finally {
    page.unmount();
    writes.clear();
  }
});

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

async function replyWithB(pick: string | undefined, words: string): Promise<void> {
  const user = userEvent.setup();
  const card = within(await screen.findByTestId("ask-ask-1"));
  if (pick !== undefined) await user.click(await card.findByRole("radio", { name: pick }));
  await user.click(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
  await user.paste(words);
  const hand =
    pick === undefined
      ? card.getByRole("button", { name: ASK_FORM_WORDS.answer })
      : card.getByRole("radio", { name: pick });
  act(() => hand.focus());
  await user.keyboard("b");
}

async function answerHeldOverReply(
  answerAsk: ReturnType<typeof answerAskAnswers>,
  pick: string | undefined,
  words: string
): Promise<void> {
  const user = userEvent.setup();
  const card = within(screen.getByTestId("ask-ask-1"));
  const box = card.getByLabelText(ASK_FORM_WORDS.reply_or_answer);
  expect(box).toHaveValue(words);
  if (pick !== undefined) expect(card.getByRole("radio", { name: pick })).toBeChecked();
  const answer = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
  expect(answer).toHaveAttribute("aria-disabled", "true");
  await user.click(answer);
  act(() => box.focus());
  await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
  expect(answerAsk).not.toHaveBeenCalled();
}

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
  test(`a reply from b that Dispatch refused, ${name}, holds Answer until Retry lands or the words change`, async () => {
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const posted = answerIssueComments().mockRejectedValueOnce(
      new ApiError(400, { error: "Dispatch refused this comment." })
    );
    const client = signedInClient();
    const page = render(keyedPage(client, open));
    try {
      const user = userEvent.setup();
      await replyWithB(pick, words);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Dispatch refused this comment.");
      await answerHeldOverReply(answerAsk, pick, words);

      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({ ask_id: open.id, body: words });
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() =>
        expect(screen.getByLabelText<HTMLTextAreaElement>(ASK_FORM_WORDS.reply_or_answer))
      );
      expect(answerAsk).not.toHaveBeenCalled();
    } finally {
      act(() => writesOf(client).clear());
      page.unmount();
    }
  });

  for (const edited of [true, false]) {
    test(`a refused reply from b, ${name}, sent again with Retry ${edited ? "after the reader changed the box, leaves the new words and the caret" : "with the box unchanged, empties the box"}`, async () => {
      answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
      const landed = Promise.withResolvers<Comment>();
      const posted = answerIssueComments()
        .mockRejectedValueOnce(new ApiError(409, { error: "Dispatch refused this comment." }))
        .mockReturnValue(landed.promise);
      const typed = "The EU region has the capacity.";
      const client = signedInClient();
      const page = render(keyedPage(client, open));
      try {
        const user = userEvent.setup();
        await replyWithB(pick, words);
        const alert = await screen.findByRole("alert");
        expect(alert).toHaveTextContent("Dispatch refused this comment.");
        const box = within(screen.getByTestId("ask-ask-1")).getByLabelText<HTMLTextAreaElement>(
          ASK_FORM_WORDS.reply_or_answer
        );
        if (edited) {
          await user.clear(box);
          await user.type(box, typed);
          box.setSelectionRange(4, 4);
        }
        await user.click(within(alert).getByRole("button", { name: "Retry" }));
        await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
        expect(posted.mock.calls[1]?.[1]).toEqual({ ask_id: open.id, body: words });
        await act(async () => landed.resolve({} as Comment));
        await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
        await afterFrameAndTasks();
        expect(posted).toHaveBeenCalledTimes(2);
        const after = screen.getByLabelText<HTMLTextAreaElement>(ASK_FORM_WORDS.reply_or_answer);
        expect(after).toHaveValue(edited ? typed : "");
        expect(answerDraft(open.id)).toBe(edited ? typed : "");
        if (edited) expect([after.selectionStart, after.selectionEnd]).toEqual([4, 4]);
      } finally {
        act(() => writesOf(client).clear());
        page.unmount();
      }
    });
  }

  test(`an edit of the words of a refused reply from b, ${name}, lets Answer take them`, async () => {
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const posted = answerIssueComments().mockRejectedValueOnce(
      new ApiError(400, { error: "Dispatch refused this comment." })
    );
    const client = signedInClient();
    const page = render(keyedPage(client, open));
    try {
      const user = userEvent.setup();
      await replyWithB(pick, words);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      await screen.findByRole("alert");
      const card = within(screen.getByTestId("ask-ask-1"));
      const box = card.getByLabelText(ASK_FORM_WORDS.reply_or_answer);
      await user.click(box);
      await user.keyboard(" now");
      const answer = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
      await waitFor(() => expect(answer).not.toHaveAttribute("aria-disabled"), {
        timeout: SECOND_PRESS_MS + 1_000,
      });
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

  test(`a reply from b a reload kept, ${name}, holds Answer until its Retry lands`, async () => {
    answerDraftsSignedIn("alice");
    const posted = answerIssueComments();
    const before = signedInClient();
    const beforeWrites = writesOf(before);
    beforeWrites.holdFor("alice");
    const first = render(keyedPage(before, open));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await replyWithB(pick, words);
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
      await answerHeldOverReply(answerAsk, pick, words);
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
  test(`a ${outcome} reply from b stays held after a reload with no kept write`, async () => {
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
      await user.click(card.getByLabelText("Reply or answer"));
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
      await answerHeldOverReply(answerAsk, "Ship", "Which region?");
      expect(card.getByRole("button", { name: "Answer" })).toHaveAccessibleDescription(
        ASK_FORM_WORDS.refused.reply_no_retry
      );
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      const box = card.getByLabelText("Reply or answer");
      const reader = userEvent.setup();
      await reader.click(box);
      await reader.keyboard(outcome === "stopped" ? "{Enter}" : " ");
      await answerHeldOverReply(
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
      const editedBox = card.getByLabelText("Reply or answer");
      await userEvent.setup().click(editedBox);
      await userEvent.setup().keyboard(" now");
      await waitFor(
        () =>
          expect(card.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled"),
        { timeout: SECOND_PRESS_MS + 1_000 }
      );
    } finally {
      act(() => writesOf(client).clear());
      second.unmount();
    }
  });
}

test("a reply from b goes as written, and whitespace alone sends nothing", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const client = signedInClient();
  const page = render(keyedPage(client, open));
  try {
    await replyWithB("Ship", " \n\t\n ");
    await userEvent.setup().clear(screen.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
    await replyWithB("Ship", "\n    code\n1) b  \n");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: "\n    code\n1) b  \n" });
  } finally {
    act(() => writesOf(client).clear());
    page.unmount();
  }
});

test("discarding a kept reply from b releases the hold on Answer", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await replyWithB("Ship", "Which region?");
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
    await answerHeldOverReply(answerAsk, "Ship", "Which region?");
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

test("a legacy draft keeps the existing ask-reply hold through a whitespace-only edit", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await replyWithB("Ship", "Which region?");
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
  expect(legacy).toHaveProperty("reply", "Which region?");
  delete legacy.reply;
  window.sessionStorage.setItem(draftKey, JSON.stringify(legacy));
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { client, writes } = reloadWith(key, kept);
  const page = render(keyedPage(client, open));
  try {
    await screen.findByText(S4_CLARIFICATION);
    await answerHeldOverReply(answerAsk, "Ship", "Which region?");
    const box = screen.getByLabelText("Reply or answer");
    const user = userEvent.setup();
    await user.click(box);
    await user.keyboard(" ");
    await answerHeldOverReply(answerAsk, "Ship", "Which region? ");
  } finally {
    act(() => writes.clear());
    page.unmount();
  }
});

for (const field of [undefined, "reply", "questionBack"] as const) {
  test(`an answer draft kept over a pick ${field === undefined ? "with no reply lets Answer send" : `with its reply under \`${field}\` holds Answer as a reply that may not have been sent`}`, async () => {
    const open = answeredAsk({ answer: null, state: "open" });
    answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    reloadAnswerDrafts();
    window.sessionStorage.setItem(
      `dispatch.draft:answer:${open.id}`,
      JSON.stringify({
        held: false,
        login: "alice",
        other: false,
        selected: ["Ship"],
        text: "Which region?",
        version: 1,
        ...(field === undefined ? {} : { [field]: "Which region?" }),
      })
    );
    answerDraftsSignedIn("alice");
    const client = signedInClient();
    const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />, client);
    try {
      const card = within(view.container);
      expect(await card.findByRole("radio", { name: "Ship" })).toBeChecked();
      expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("Which region?");
      const answer = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
      if (field === undefined) {
        expect(answer).not.toHaveAttribute("aria-disabled");
      } else {
        expect(answer).toHaveAttribute("aria-disabled", "true");
        expect(answer).toHaveAccessibleDescription(ASK_FORM_WORDS.refused.reply_no_retry);
      }
    } finally {
      writesOf(client).clear();
      view.unmount();
    }
  });
}

test("discarding a kept ask reply from Pending changes releases the hold on Answer", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await replyWithB("Ship", "Which region?");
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
    await answerHeldOverReply(answerAsk, "Ship", "Which region?");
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

test("a kept ask reply retried from Pending changes clears its draft without a card", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await replyWithB("Ship", "Which region?");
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
    expect(await screen.findByLabelText("Reply or answer")).toHaveValue("");
    expect(screen.getByRole("radio", { name: "Ship" })).toBeChecked();
    expect(screen.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
  } finally {
    act(() => writes.clear());
    page.unmount();
  }
});

test("discarding a kept ask reply on the sign-in page releases its draft after signing in", async () => {
  answerDraftsSignedIn("alice");
  const open = answeredAsk({ answer: null, state: "open" });
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(keyedPage(before, open));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await replyWithB("Ship", "Which region?");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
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

test("a reply from b the reader stopped past SEND_DEADLINE_MS holds Answer over the pick until its Retry lands", async () => {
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
    await user.click(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
    await user.paste("Which region?");
    act(() => ship.focus());
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    const key = posted.mock.calls[0]?.[2].key;
    await tick(SEND_DEADLINE_MS);
    await user.click(
      within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Stop trying" })
    );
    await act(async () => firstAttempt.reject(dropped()));
    await tick(0);
    const alert = await card.findByRole("alert");
    expect(alert).toHaveTextContent("Dispatch has not confirmed your reply");
    realClock();
    faked = false;
    await answerHeldOverReply(answerAsk, "Ship", "Which region?");

    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);
    await act(async () => landed.resolve({} as Comment));
    await waitFor(() =>
      expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("")
    );
    expect(answerAsk).not.toHaveBeenCalled();
  } finally {
    act(() => writesOf(client).clear());
    page.unmount();
    if (faked) realClock();
  }
});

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
    expect(screen.getByLabelText("Reply or answer")).toHaveValue("Ship it today.");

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
    expect(screen.getByLabelText("Reply or answer")).toHaveValue("Ship it today.");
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

for (const { name, ask, pick, box, selected } of [
  {
    ask: () => answeredAsk({ answer: null, state: "open" }),
    box: ASK_FORM_WORDS.reply_or_answer,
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
      await user.click(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
      await user.paste(words);
    }
  } finally {
    first.view.unmount();
  }
}

test("a card drawn again for an edit that dropped the picked option picks none, and over an empty box refuses Answer and Reply", async () => {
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
    expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(action).toHaveAccessibleDescription(ASK_FORM_WORDS.answer_refused.no_pick);
    const reply = card.getByRole("button", { name: ASK_FORM_WORDS.reply });
    expect(reply).toHaveAttribute("aria-disabled", "true");
    expect(reply).toHaveAccessibleDescription(ASK_FORM_WORDS.refused.empty);
    await userEvent.setup().click(action);
    await userEvent.setup().click(reply);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    again.view.unmount();
  }
});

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
    expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("Ship it today.");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(action).toHaveAccessibleDescription(ASK_FORM_WORDS.answer_refused.no_pick);
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.reply })).toBeInTheDocument();
    await userEvent.setup().click(action);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    again.view.unmount();
  }
});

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

test("after a reload whose new send of a kept answer Dispatch refuses, the card draws its pick and its action answers", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  answerDraftsSignedIn("alice");
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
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
    expect(screen.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("Ship it today.");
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
    act(() => writes.clear());
    page.unmount();
  }
});

async function pressAnswer(container: HTMLElement, pick: string, words: string): Promise<void> {
  const user = userEvent.setup();
  const card = within(container);
  await user.click(await card.findByRole("radio", { name: pick }));
  await user.click(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
  await user.paste(words);
  await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
}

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

test("an answer that may have been saved, then refused because the question changed, says both and offers no Retry", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const answerAsk = answerAskAnswers()
    .mockRejectedValueOnce(dropped())
    .mockRejectedValueOnce(refusedBeforeKey())
    .mockRejectedValueOnce(new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" }));
  const { queryClient, view } = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(open, [])}
      initialThread={thread(open, [])}
    />,
    signedInClient()
  );
  const card = within(view.container);

  try {
    await user.click(await card.findByRole("radio", { name: "Ship" }));
    await user.click(card.getByRole("button", { name: "Answer" }));
    await tick(2_000);
    expect(answerAsk).toHaveBeenCalledTimes(2);
    const doubt = "Dispatch has not confirmed your answer: it may have been saved.";
    expect(card.getByRole("alert").textContent).toStartWith(doubt);

    await user.click(card.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(answerAsk).toHaveBeenCalledTimes(3);
    expect(card.getByRole("alert").textContent).toBe(
      `${doubt} The last try was not saved, because the question changed.`
    );
    expect(card.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

test("an answer that may have been saved names no Retry once the card shows the ask as answered", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = { ...open, answer: firstAnswer, state: "answered" };
  answerAskAnswers().mockRejectedValueOnce(dropped()).mockRejectedValueOnce(refusedBeforeKey());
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
    await tick(2_000);
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["ask-thread"] });
    });
    await tick(0);
    expect(card.getByText(/Answered by/)).toBeInTheDocument();
    expect(card.getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed your answer: it may have been saved. The question has closed, and the record above shows how."
    );
    expect(card.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

const EDITED_AT = "2026-10-09T00:00:00Z";
const ANSWER_SPOT = { clientX: 300, clientY: 200 };

for (const cause of ["Dispatch refused it", "a read alone brought it"] as const) {
  test.each([
    "a click like an earlier press within a second",
    "a click held down across the edit",
    "a click held down from the older version until more than a second after the edit is drawn",
    "an Enter like an earlier press within a second",
    "a click more than 24 px from the earlier press at 300 ms",
    "a click more than 24 px away after a press elsewhere at 300 ms",
    "a click more than 24 px away after another key at 300 ms",
    "a click more than 24 px away after typing at 300 ms",
  ] as const)(
    `Answer: %s, after the question's edit is drawn because ${cause}, sends nothing, and a second later answers the edit once`,
    async (kind) => {
      jest.useFakeTimers();
      const refused = cause === "Dispatch refused it";
      const open = answeredAsk({ answer: null, state: "open" });
      const edited: Ask = {
        ...open,
        edited_at: EDITED_AT,
        options: [{ label: "Ship" }, { label: "Hold" }, { label: "Later" }],
      };
      const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
      if (refused) {
        answerAsk.mockRejectedValueOnce(
          new ApiError(409, { code: "ASK_EDITED", error: "the ask was edited" })
        );
      }
      const editRead = Promise.withResolvers<void>();
      const client = signedInClient();
      const drawn = (ask: Ask) => (
        <AskCard
          ask={ask}
          getAskThread={async () => {
            if (refused) await editRead.promise;
            return thread(edited, []);
          }}
          initialThread={thread(open, [])}
        />
      );
      const { rerender, view } = renderCard(drawn(open), client);
      const card = within(view.container);
      const user = userOnFakeClock();
      const answer = () => card.getByRole("button", { name: ASK_FORM_WORDS.answer });
      const enter = kind === "an Enter like an earlier press within a second";
      const far = kind.includes("more than 24 px");
      const farSpot = { ...ANSWER_SPOT, clientX: ANSWER_SPOT.clientX + 60 };
      const whole = async (target = answer()) => {
        if (enter) {
          act(() => target.focus());
          await user.keyboard("{Enter}");
        } else {
          await user.pointer([
            { coords: far ? farSpot : ANSWER_SPOT, keys: "[MouseLeft]", target },
          ]);
        }
        await tick(50);
      };
      const earlier = async () => {
        if (!far) return whole();
        await user.pointer([{ coords: ANSWER_SPOT, keys: "[MouseLeft]", target: answer() }]);
        await tick(50);
      };
      const heldLong = kind.startsWith("a click held down from");
      const held = heldLong || kind === "a click held down across the edit";
      const sends = () => answerAsk.mock.calls.map(([, input]) => input.expected_edited_at);
      try {
        await user.pointer([
          {
            coords: { ...ANSWER_SPOT, clientX: 100 },
            keys: "[MouseLeft]",
            target: await card.findByRole("radio", { name: "Ship" }),
          },
        ]);
        const box = card.getByLabelText(ASK_FORM_WORDS.reply_or_answer);
        act(() => box.focus());
        await user.keyboard("Ship it today.");
        if (refused) {
          await earlier();
          expect(sends()).toEqual([null]);
        } else if (enter) {
          await user.keyboard("{Shift>}{Enter}{/Shift}");
        } else if (!held) {
          await user.pointer([
            {
              coords: { ...ANSWER_SPOT, clientX: 310 },
              keys: "[MouseLeft]",
              target: view.container,
            },
          ]);
        }
        if (held) {
          await user.pointer([{ coords: ANSWER_SPOT, keys: "[MouseLeft>]", target: answer() }]);
        }
        expect(card.queryByRole("radio", { name: /^Later/ })).toBeNull();
        if (refused) await act(async () => editRead.resolve());
        else rerender(drawn(edited));
        expect(await card.findByRole("radio", { name: /^Later/ })).toBeInTheDocument();
        const words = box instanceof HTMLTextAreaElement ? box.value : "";
        expect(words.trim()).toBe("Ship it today.");
        if (far) {
          await tick(100);
          if (kind.includes("after a press elsewhere")) {
            await user.pointer([
              {
                coords: { ...ANSWER_SPOT, clientX: 900 },
                keys: "[MouseLeft]",
                target: view.container,
              },
            ]);
          } else if (kind.includes("after another key") || kind.includes("after typing")) {
            act(() => box.focus());
            await user.keyboard(kind.includes("after typing") ? "x{Backspace}" : "{ArrowLeft}");
          }
          await tick(200);
        } else {
          await tick(heldLong ? 1_500 : 100);
        }
        if (held) {
          await user.pointer([{ coords: ANSWER_SPOT, keys: "[/MouseLeft]", target: answer() }]);
          await tick(50);
        } else {
          await whole();
        }
        const before = refused ? [null] : [];
        expect(sends()).toEqual(before);

        await tick(far ? 750 : 1_000);
        const pressed = answer();
        await whole(pressed);
        await whole(pressed);
        expect(sends()).toEqual([...before, EDITED_AT]);
        expect(answerAsk.mock.calls.at(-1)?.[1]).toEqual({
          expected_edited_at: EDITED_AT,
          selected: ["Ship"],
          text: words,
        });
      } finally {
        writesOf(client).clear();
        view.unmount();
        realClock();
      }
    }
  );
}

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
    await waitOutTheSecondOfANewVersion();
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
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.reply })).toBeInTheDocument();
    await user.click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();

    answerAsk.mockImplementation(() => new Promise<never>(() => {}));
    await user.click(card.getByRole("radio", { name: /^Ship now/ }));
    await waitOutTheSecondOfANewVersion();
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

function pickHeldFor(askId: string): boolean {
  const { result, unmount } = renderHook(() => useAnswerPick(askId)[0].held);
  unmount();
  return result.current;
}

async function heldThroughWhitespace(
  card: ReturnType<typeof within>,
  askId: string,
  answerAsk: ReturnType<typeof answerAskAnswers>,
  posted: ReturnType<typeof answerIssueComments>,
  priorAnswers: number
): Promise<void> {
  const user = userEvent.setup();
  const box = card.getByLabelText("Reply or answer");
  await user.click(box);
  for (const key of [" ", "{Enter}"]) {
    await user.keyboard(key);
    const answer = card.getByRole("button", { name: "Answer" });
    expect(answer).toHaveAttribute("aria-disabled", "true");
    expect(card.getByRole("button", { name: "Reply" })).toBeInTheDocument();
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    expect(answerAsk).toHaveBeenCalledTimes(priorAnswers);
    expect(posted).not.toHaveBeenCalled();
    expect(pickHeldFor(askId)).toBe(true);
  }
  await user.keyboard(" changed");
  expect(pickHeldFor(askId)).toBe(false);
  expect(card.getByRole("button", { name: "Answer" })).toHaveAccessibleDescription(
    ASK_FORM_WORDS.answer_refused.no_pick
  );
  await waitFor(
    () => expect(card.getByRole("button", { name: "Reply" })).not.toHaveAttribute("aria-disabled"),
    { timeout: SECOND_PRESS_MS + 1_000 }
  );
}

test("a pick held after an edit stays held over trailing whitespace until the words change", async () => {
  const { answerAsk, card, client, open, posted, view } = await heldAfterAnEdit();
  try {
    await heldThroughWhitespace(card, open.id, answerAsk, posted, 1);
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
    await heldThroughWhitespace(within(view.container), open.id, answerAsk, posted, 0);
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

test("a held pick stays held when the same words are written back, and a press sends nothing", async () => {
  const { answerAsk, card, client, open, posted, view } = await heldAfterAnEdit();
  try {
    act(() => setAnswerDraft(open.id, "Ship it today."));
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.reply })).toBeInTheDocument();
    expect(pickHeldFor(open.id)).toBe(true);
    await userEvent.setup().click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

test("an edit of the words lets a held pick go, and the action still reads Answer with Reply beside it", async () => {
  const { card, client, open, view } = await heldAfterAnEdit();
  try {
    const user = userEvent.setup();
    await user.click(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
    await user.keyboard(" Or hold it?");
    expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue(
      "Ship it today. Or hold it?"
    );
    expect(pickHeldFor(open.id)).toBe(false);
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.answer })).toHaveAccessibleDescription(
      ASK_FORM_WORDS.answer_refused.no_pick
    );
    await waitFor(
      () =>
        expect(card.getByRole("button", { name: ASK_FORM_WORDS.reply })).not.toHaveAttribute(
          "aria-disabled"
        ),
      { timeout: SECOND_PRESS_MS + 1_000 }
    );
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

test("clearing the box lets a held pick go, and Reply over the empty box is refused", async () => {
  const { answerAsk, card, client, open, posted, view } = await heldAfterAnEdit();
  try {
    const user = userEvent.setup();
    await user.clear(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer));
    expect(pickHeldFor(open.id)).toBe(false);
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.answer })).toHaveAccessibleDescription(
      ASK_FORM_WORDS.answer_refused.no_pick
    );
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.reply });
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
    await user.click(await card.findByLabelText(ASK_FORM_WORDS.reply_or_answer));
    await user.paste("Ship it today.");
    await user.click(card.getByRole("button", { name: ASK_FORM_WORDS.answer }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(await card.findByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("Ship it today.");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.reply })).toBeInTheDocument();
    await user.click(action);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();

    answerAsk.mockImplementation(() => new Promise<never>(() => {}));
    await user.click(card.getByRole("radio", { name: "Ship" }));
    await waitOutTheSecondOfANewVersion();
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

test("an answer refused because the question dropped its pick, over an empty box, refuses Answer and Reply", async () => {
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
    expect(card.getByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue("");
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(action).toHaveAccessibleDescription(ASK_FORM_WORDS.answer_refused.no_pick);
    const reply = card.getByRole("button", { name: ASK_FORM_WORDS.reply });
    expect(reply).toHaveAttribute("aria-disabled", "true");
    expect(reply).toHaveAccessibleDescription(ASK_FORM_WORDS.refused.empty);
    await user.click(action);
    await user.click(reply);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    writesOf(client).clear();
    view.unmount();
  }
});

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

test("a kept answer seeds no option the edited question dropped, and the held action stays refused", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const edited: Ask = {
    ...open,
    edited_at: "2026-10-09T00:00:00Z",
    options: [{ label: "Ship now" }, { label: "Hold" }],
  };
  const { key, kept } = await sentAnswer(open, "Ship", "Ship it today.");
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
    expect(await card.findByLabelText(ASK_FORM_WORDS.reply_or_answer)).toHaveValue(
      "Ship it today."
    );
    const action = card.getByRole("button", { name: ASK_FORM_WORDS.answer });
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(card.getByRole("button", { name: ASK_FORM_WORDS.reply })).toBeInTheDocument();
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
    expect(screen.getByTestId("pending-writes").textContent).toContain(words);
  } finally {
    page.unmount();
    writes.clear();
  }
});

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
    page.unmount();
    writes.clear();
  }
});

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
    page.unmount();
    writes.clear();
  }
});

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

test("a kept answer whose card is hidden while its Retry is out shows the outcome when shown again", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const saved: Ask = {
    ...open,
    answer: { ...firstAnswer, text: "Ship it today." },
    state: "answered",
  };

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
      await waitFor(() => expect(writes.rows()[0]?.status).toBe("refused"));

      page.rerender(renderTab(false));
      await waitFor(() =>
        expect(screen.getByRole("alert").textContent).toContain(
          "This ask was already answered, so your answer was not saved."
        )
      );
      expect(screen.getAllByRole("alert")).toHaveLength(1);
      expect(screen.getByLabelText("Reply or answer")).toHaveValue("Keep this draft.");
      expect(writes.rows()).toHaveLength(1);
    } finally {
      page.unmount();
      writes.clear();
    }
  }
});

test("Clear Other of an answer already empty after an undo leaves nothing to redo", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, multiple: true, state: "open" });
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  try {
    const card = within(view.container);
    const other = await card.findByRole("checkbox", { name: "Other" });
    await user.click(other);
    const answer = card.getByLabelText("Reply or answer");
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
