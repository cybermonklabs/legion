import { beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import type { AnswerAskInput, Ask, AskRead, Comment } from "@legion/contracts";
// biome-ignore lint/style/noRestrictedImports: the pastes below carry a file, which user-event has no form for
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { realClock, tick } from "../../__tests__/fake-clock";
import {
  answerAskAnswers,
  answerAskHandOns,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { stopTheLateWrite, untilAttempted } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, type WriteBounds } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { SAME_KEY_CHANGE_NOTE } from "../writes/write-words";
import { AskCard } from "./AskCard";
import { answerDraft, setAnswerDraft } from "./answer-drafts";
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
beforeAll(warmMarkdownRenderer);

const dropped = (path: string) => new NetworkError(path, new TypeError("Failed to fetch"));

async function handOnTo(container: HTMLElement, person: string) {
  const user = userEvent.setup();
  await user.click(await within(container).findByRole("button", { name: "More actions" }));
  const page = within(document.body);
  await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
  const pick = await page.findByRole("option", { name: person });
  jest.useFakeTimers();
  await userOnFakeClock().click(pick);
}

async function askBack(user: UserEvent, container: HTMLElement) {
  await user.click(within(container).getByRole("button", { name: "Ask back" }));
}

test("a hand-on the reader stopped says that it may have been made, and not that a Retry is harmless", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const handAskTo = answerAskHandOns().mockRejectedValue(dropped("/api/v2/asks/ask-1"));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(open, []));
  const { queryClient, view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  const card = within(view.container);
  try {
    await handOnTo(view.container, "bob");
    await stopTheLateWrite(queryClient);

    expect(card.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the hand-on of this question", "made", {
        method: "PATCH",
        stopped: new SendStoppedError(),
      })
    );
    expect(card.getByRole("button", { name: "Retry" })).toBeVisible();
  } finally {
    realClock();
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
    getAsk.mockRestore();
  }
});

async function answerOpenQuestion(
  answer: (id: string, input: AnswerAskInput, bounds: WriteBounds) => Promise<Ask>
) {
  const open = answeredAsk({ answer: null, state: "open" });
  const answerAsk = answerAskAnswers().mockImplementation(answer);
  const rendered = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const card = within(rendered.view.container);
  await waitFor(() =>
    expect(rendered.queryClient.getQueryState(["whoami"])?.status).toBe("success")
  );
  await user.click(await card.findByRole("radio", { name: "Ship" }));
  await user.click(card.getByRole("button", { name: "Answer" }));
  return { ...rendered, answerAsk, card, open };
}

test("an answer the reader stopped says Retry asks again under its key, not that it failed", async () => {
  const { card, queryClient, view } = await answerOpenQuestion(() =>
    Promise.reject(dropped("/api/v2/asks/ask-1/state"))
  );
  try {
    await stopTheLateWrite(queryClient);
    expect(card.getByRole("alert").querySelector("p")?.textContent).toBe(
      `Dispatch has not confirmed your answer: it may have been saved. ${SAME_KEY_CHANGE_NOTE}`
    );
  } finally {
    realClock();
    view.unmount();
  }
});

test("an answer stopped on a question that closed promises no Retry the card does not show", async () => {
  const { card, open, queryClient, view } = await answerOpenQuestion(() =>
    Promise.reject(dropped("/api/v2/asks/ask-1/state"))
  );
  try {
    await stopTheLateWrite(queryClient);
    act(() => {
      queryClient.setQueryData<AskRead>(
        ["ask-thread", open.id],
        thread(answeredAsk({ answer: firstAnswer, state: "answered" }))
      );
    });
    await waitFor(() =>
      expect(card.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument()
    );
    expect(card.getByRole("alert").textContent).toBe(
      stoppedWriteNote("your answer", "saved", {
        anew: "The question has closed, and the record above shows how.",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    view.unmount();
  }
});

test("a clarification the reader stopped says Retry asks again under its key, not that it failed", async () => {
  const createComment = answerIssueComments().mockRejectedValue(
    dropped("/api/v1/issues/CORE-1/comments")
  );
  const open = answeredAsk({ answer: null, state: "open" });
  const { queryClient, view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  const card = within(view.container);
  try {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const field = card.getByLabelText("Ask a question back");
    await user.click(field);
    await user.paste("Ship what, exactly?");
    await askBack(user, view.container);
    await stopTheLateWrite(queryClient);
    expect(card.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("your clarification", "sent", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

test.each([
  { code: "FORBIDDEN", offered: 1, said: "Dispatch answers FORBIDDEN", status: 403 },
  { code: "ISSUE_CLOSED", offered: 1, said: "Dispatch answers ISSUE_CLOSED", status: 409 },
  { code: "CAP_EXCEEDED", offered: 0, said: "Dispatch answers CAP_EXCEEDED", status: 413 },
])(
  "a question back that Dispatch refuses with $code offers $offered Retry on the card",
  async ({ code, offered, said, status }) => {
    const createComment = answerIssueComments().mockImplementation(() =>
      Promise.reject(new ApiError(status, { code, error: `Dispatch answers ${code}` }))
    );
    const open = answeredAsk({ answer: null, state: "open" });
    const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
    const card = within(view.container);
    try {
      const user = userEvent.setup();
      await user.click(card.getByLabelText("Ask a question back"));
      await user.paste("Ship what, exactly?");
      await askBack(user, view.container);
      expect(await card.findByRole("alert")).toHaveTextContent(said);
      expect(card.queryAllByRole("button", { name: "Retry" })).toHaveLength(offered);
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  }
);

test.each([
  { code: "FORBIDDEN", offered: 1, said: "Dispatch answers FORBIDDEN", status: 403 },
  { code: "INVALID_ANSWER", offered: 0, said: "Dispatch answers INVALID_ANSWER", status: 422 },
])(
  "an answer that Dispatch refuses with $code offers $offered Retry on the card",
  async ({ code, offered, said, status }) => {
    const { answerAsk, card, view } = await answerOpenQuestion(() =>
      Promise.reject(new ApiError(status, { code, error: `Dispatch answers ${code}` }))
    );
    try {
      await tick(0);
      expect(card.getByRole("alert")).toHaveTextContent(said);
      expect(card.queryAllByRole("button", { name: "Retry" })).toHaveLength(offered);
    } finally {
      realClock();
      view.unmount();
      answerAsk.mockRestore();
    }
  }
);

test("a reply the reader stopped says Retry asks again under its key", async () => {
  const createComment = answerIssueComments().mockRejectedValue(
    dropped("/api/v1/issues/CORE-1/comments")
  );
  const answered = answeredAsk();
  const { queryClient, view } = renderCard(
    <AskCard ask={answered} initialThread={thread(answered)} />
  );
  const card = within(view.container);
  try {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(card.getByRole("textbox", { name: "Reply" }));
    await user.paste("Shipping it on Friday.");
    await user.click(card.getByRole("button", { name: "Reply" }));
    await stopTheLateWrite(queryClient);
    expect(card.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("your reply", "posted", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

function nextQuestion(overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({
    answer: null,
    id: "ask-2",
    issue_key: "CORE-2",
    question: "Which window?",
    state: "open",
    ...overrides,
  });
}

async function retryTheRefusal() {
  await userOnFakeClock().pointer([
    {
      coords: { clientX: 300, clientY: 200 },
      keys: "[MouseLeft]",
      target: within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }),
    },
  ]);
  await tick(1_000);
}

function answersOnTheClock<T>(answer: T): () => Promise<T> {
  return () => {
    const { promise, resolve } = Promise.withResolvers<T>();
    setTimeout(() => resolve(answer), 100);
    return promise;
  };
}

test("a stopped hand-on's Retry after the card moves to another ask hands on the ask it was pressed on", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const next = nextQuestion();
  const handAskTo = answerAskHandOns().mockRejectedValue(dropped("/api/v2/asks/ask-1"));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(open, []));
  const { queryClient, rerender, view } = renderCard(
    <AskCard ask={open} initialThread={thread(open, [])} />
  );
  try {
    await handOnTo(view.container, "bob");
    await stopTheLateWrite(queryClient);
    const stopped = handAskTo.mock.calls.length;

    rerender(<AskCard ask={next} initialThread={thread(next, [])} />);
    handAskTo.mockResolvedValue({ ...open, asked_of: "bob" });
    await retryTheRefusal();

    expect(handAskTo).toHaveBeenCalledTimes(stopped + 1);
    const again = handAskTo.mock.calls.at(-1);
    expect(again?.[0]).toBe("ask-1");
    expect(again?.[1]).toEqual({ asked_of: "bob" });
  } finally {
    realClock();
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
    getAsk.mockRestore();
  }
});

test("a stopped answer's Retry after the card moves to another ask answers the ask it was pressed on", async () => {
  const { answerAsk, open, queryClient, rerender, view } = await answerOpenQuestion(() =>
    Promise.reject<Ask>(dropped("/api/v2/asks/ask-1/state"))
  );
  try {
    await stopTheLateWrite(queryClient);
    const stoppedKey = answerAsk.mock.calls[0]?.[2].key;
    const stopped = answerAsk.mock.calls.length;

    const next = nextQuestion();
    rerender(<AskCard ask={next} initialThread={thread(next, [])} />);
    answerAsk.mockImplementation(
      answersOnTheClock({ ...open, answer: firstAnswer, state: "answered" })
    );
    await retryTheRefusal();

    expect(answerAsk).toHaveBeenCalledTimes(stopped + 1);
    const again = answerAsk.mock.calls.at(-1);
    expect(again?.[0]).toBe("ask-1");
    expect(again?.[1]).toEqual({ expected_edited_at: null, selected: ["Ship"] });
    expect(again?.[2].key).toBe(stoppedKey);
  } finally {
    realClock();
    view.unmount();
  }
});

test("an answer that lands after the card moves to another ask leaves that ask's form and draft alone", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const next = nextQuestion();
  const lands = answersOnTheClock<Ask>({ ...open, answer: firstAnswer, state: "answered" });
  const answerAsk = answerAskAnswers().mockImplementation(() => lands());
  const onAnswered = mock((_id: string) => {});
  const { queryClient, rerender, view } = renderCard(
    <AskCard ask={open} initialThread={thread(open, [])} onAnswered={onAnswered} />
  );
  try {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await waitFor(() => expect(queryClient.getQueryState(["whoami"])?.status).toBe("success"));
    await user.click(await screen.findByRole("radio", { name: "Ship" }));
    await user.click(screen.getByRole("button", { name: "Answer" }));

    setAnswerDraft(next.id, "Hold until Friday");
    rerender(<AskCard ask={next} initialThread={thread(next, [])} onAnswered={onAnswered} />);
    await tick(1_000);

    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(answerAsk.mock.calls[0]?.[0]).toBe("ask-1");
    expect(onAnswered.mock.calls).toEqual([["ask-1"]]);
    expect(screen.queryAllByText(open.question).length).toBe(0);
    expect(screen.getByText(next.question)).toBeInTheDocument();
    expect(screen.getByLabelText<HTMLTextAreaElement>("Ask a question back").value).toBe(
      "Hold until Friday"
    );
    expect(answerDraft(next.id)).toBe("Hold until Friday");
  } finally {
    realClock();
    view.unmount();
  }
});

test("a stopped question back's Retry after the card moves to another ask posts on the ask it was pressed on", async () => {
  const createComment = answerIssueComments().mockRejectedValue(
    dropped("/api/v1/issues/CORE-1/comments")
  );
  const open = answeredAsk({ answer: null, state: "open" });
  const next = nextQuestion();
  const { queryClient, rerender, view } = renderCard(
    <AskCard ask={open} initialThread={thread(open, [])} />
  );
  try {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(screen.getByLabelText("Ask a question back"));
    await user.paste("Ship what, exactly?");
    await askBack(user, view.container);
    await stopTheLateWrite(queryClient);
    const stoppedKey = createComment.mock.calls[0]?.[2].key;
    const stopped = createComment.mock.calls.length;

    rerender(<AskCard ask={next} initialThread={thread(next, [])} />);
    createComment.mockImplementation(answersOnTheClock({} as Comment));
    await retryTheRefusal();

    expect(createComment).toHaveBeenCalledTimes(stopped + 1);
    const again = createComment.mock.calls.at(-1);
    expect(again?.[0]).toBe("CORE-1");
    expect(again?.[1]).toEqual({ ask_id: "ask-1", body: "Ship what, exactly?" });
    expect(again?.[2].key).toBe(stoppedKey);
    expect(answerDraft("ask-1")).toBe("");
  } finally {
    realClock();
    view.unmount();
    createComment.mockRestore();
  }
});

const shot = new File(["bytes"], "shot.png", { type: "image/png" });
const SHOT_STORED = {
  artifact: { kind: "image", name: "shot.png", slug: "shot-png" } as never,
  version: { number: 1 } as never,
};
const SHOT_TEXT = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";

test("a stopped upload's Retry after the card moves to another ask adds the file to the answer it was pasted into", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    dropped("/api/v1/issues/CORE-1/artifacts")
  );
  const open = answeredAsk({ answer: null, state: "open" });
  const next = nextQuestion();
  const { queryClient, rerender, view } = renderCard(
    <AskCard ask={open} initialThread={thread(open, [])} />
  );
  try {
    jest.useFakeTimers();
    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(screen.getByLabelText("Ask a question back"), {
      clipboardData: { files: [shot] },
    });
    await tick(1_000);
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(queryClient);
    const stoppedKey = uploadArtifact.mock.calls[0]?.[2].key;
    const stopped = uploadArtifact.mock.calls.length;

    rerender(<AskCard ask={next} initialThread={thread(next, [])} />);
    uploadArtifact.mockResolvedValue(SHOT_STORED);
    await retryTheRefusal();
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const again = uploadArtifact.mock.calls.at(-1);
    expect(again?.[0]).toEqual({ issue: "CORE-1" });
    expect(again?.[2].key).toBe(stoppedKey);
    expect(answerDraft("ask-1")).toBe(SHOT_TEXT);
    expect(screen.getByLabelText("Ask a question back")).toHaveValue("");
  } finally {
    realClock();
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a stopped upload's Retry after the card moves to another ask adds the file to the reply it was pasted into", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    dropped("/api/v1/issues/CORE-1/artifacts")
  );
  const answered = answeredAsk();
  const next = nextQuestion({ answer: firstAnswer, state: "answered" });
  const { queryClient, rerender, view } = renderCard(
    <AskCard ask={answered} initialThread={thread(answered)} />
  );
  try {
    jest.useFakeTimers();
    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(screen.getByRole("textbox", { name: "Reply" }), {
      clipboardData: { files: [shot] },
    });
    await tick(1_000);
    await untilAttempted(uploadArtifact, 1);
    await stopTheLateWrite(queryClient);
    const stoppedKey = uploadArtifact.mock.calls[0]?.[2].key;
    const stopped = uploadArtifact.mock.calls.length;

    rerender(<AskCard ask={next} initialThread={thread(next)} />);
    uploadArtifact.mockResolvedValue(SHOT_STORED);
    await retryTheRefusal();
    await untilAttempted(uploadArtifact, stopped + 1);
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const again = uploadArtifact.mock.calls.at(-1);
    expect(again?.[0]).toEqual({ issue: "CORE-1" });
    expect(again?.[2].key).toBe(stoppedKey);
    expect(screen.getByRole("textbox", { name: "Reply" })).toHaveValue("");
    rerender(<AskCard ask={answered} initialThread={thread(answered)} />);
    expect(screen.getByRole("textbox", { name: "Reply" })).toHaveValue(SHOT_TEXT);
  } finally {
    realClock();
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a card drawn again while its Approve is out gives the findings and takes the focus when Dispatch refuses it", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({
    answer: null,
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    state: "open",
  });
  const refused = Promise.withResolvers<never>();
  const answerAsk = answerAskAnswers().mockImplementation(() => refused.promise);
  const card = (time: number) => <AskCard ask={open} initialThread={thread(open, [])} key={time} />;
  const { rerender, view } = renderCard(card(1));
  const drawn = within(view.container);
  try {
    await user.click(await drawn.findByRole("radio", { name: "Approve" }));
    await user.click(drawn.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    rerender(card(2));
    expect(document.activeElement).toBe(document.body);
    await act(async () => refused.reject(specFormRefusal()));
    await waitFor(() =>
      expect(drawn.getByLabelText("Reason (required)")).toHaveValue(
        specFormRefusalBody.changes_reason
      )
    );
    await waitFor(() => expect(drawn.getByRole("button", { name: "Answer" })).toHaveFocus());
  } finally {
    view.unmount();
  }
});
