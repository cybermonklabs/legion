import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type {
  AnswerAskInput,
  Artifact,
  ArtifactVersionContent,
  Ask,
  AskAnswer,
  AskRead,
  Comment,
  CreateCommentInput,
  InboxRow,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste does not carry
import { act, fireEvent, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { holdNotifications } from "../../__tests__/commits";
import { precedes } from "../../__tests__/document-order";
import { fileVersion } from "../../__tests__/document-rows";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressSendTwice, SECOND_PRESSES } from "../../__tests__/held-press";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { rows, textBoxes } from "../../__tests__/list-picks";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { keptBeforeReload, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { architectureTree, issueCollaborators, plannerAgent } from "../../__tests__/search-fixture";
import {
  answerAskAnswers,
  answerAskHandOns,
  answerIssueComments,
  answerThreadReads,
} from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, answerAskRequest, api } from "../../api/client";
import { askThreadQuery, myRepliesOwnerQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { MarkdownTableViewsProvider } from "../../components/markdown-table-state";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { successText } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { OrderPicker } from "../threads/order-picker-fixture";
import { quotableSelection } from "../threads/quote-reply";
import { replyRow, seedUnread } from "../threads/replies-fixture";
import { ReadHoldContext } from "../writes/read-hold";
import { writesOf } from "../writes/useWrites";
import { ApprovalRequestReview } from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import {
  answerDraft,
  answerDraftsSignedIn,
  reloadAnswerDrafts,
  setAnswerDraft,
  setAnswerPick,
} from "./answer-drafts";
import {
  answeredAsk,
  type DrawnCard,
  firstAnswer,
  installAskCardApiMocks,
  keyedCard,
  openAsk,
  renderCard,
  thread,
} from "./ask-card-fixture";
import { type HeadActs, HeadActsContext } from "./head-acts";
import { AskMoreMenu } from "./head-more";
import { selectWordsOf } from "./inbox-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";
import { reloadReplyDrafts, replyDraft, replyDraftsSignedIn, setReplyDraft } from "./reply-drafts";
import { ThreadBody } from "./ThreadBody";
import { formRefusalVersionsOf } from "./useAskAnswerForm";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

test.each(["compact", "framed"] as const)(
  "an answered ask sorts the question and answer tables independently in the %s card",
  async (place) => {
    const ask = answeredAsk({
      answer: {
        ...firstAnswer,
        selected: [],
        text: "| Check | Owner |\n| - | - |\n| Two | Bob |\n| One | Alice |",
      },
      options: [],
      question: "| Check | Owner |\n| - | - |\n| Delta | Bob |\n| Alpha | Alice |",
    });
    const { view } = renderCard(
      <MarkdownTableViewsProvider>
        {place === "framed" ? (
          paneCard(ask)
        ) : (
          <AskCard ask={ask} initialThread={thread(ask)} variant="compact" />
        )}
      </MarkdownTableViewsProvider>
    );
    const tables = await within(view.container).findAllByRole("table");
    expect(tables).toHaveLength(2);
    const [questionTable, answerTable] = tables;
    if (questionTable === undefined || answerTable === undefined)
      throw new Error("the ask draws no pair of tables");
    expect(answerTable.closest('[data-ask-result="answered"]') !== null).toBe(place === "framed");
    const question = within(questionTable);
    const answer = within(answerTable);
    const user = userEvent.setup();
    await user.click(await question.findByRole("button", { name: "Sort by Check" }));
    await waitFor(() => {
      expect(
        question.getByRole("columnheader", { name: /^Check/u }).getAttribute("aria-sort")
      ).toBe("ascending");
    });
    await afterFrameAndTasks();
    expect(answer.getByRole("columnheader", { name: /^Check/u }).hasAttribute("aria-sort")).toBe(
      false
    );
    await user.click(await answer.findByRole("button", { name: "Sort by Check" }));
    await waitFor(() => {
      expect(answer.getByRole("columnheader", { name: /^Check/u }).getAttribute("aria-sort")).toBe(
        "ascending"
      );
    });
    expect(question.getByRole("columnheader", { name: /^Check/u }).getAttribute("aria-sort")).toBe(
      "ascending"
    );
  }
);

test("choosing an option does not revisit another option's reference read", async () => {
  const user = userEvent.setup();
  const ask = answeredAsk({
    answer: null,
    id: "ask-pick-render",
    options: [{ label: "Ship" }, { description: "See #rollout before choosing.", label: "Hold" }],
    question: "Which way should we go?",
    state: "open",
  });
  const mapKey = ["references", "questions", "ask", ask.id];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(mapKey, { document: "spec-1", questions: [] });
  const getQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: "spec-1",
    questions: [],
  });
  const normalise = spyOn(client, "defaultQueryOptions");
  const questions = () =>
    normalise.mock.calls.filter(
      ([options]) =>
        Array.isArray(options.queryKey) && options.queryKey.join("/") === mapKey.join("/")
    ).length;
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />, client);
  try {
    const ship = await view.findByRole("radio", { name: "Ship" });
    expect(questions()).toBeGreaterThan(0);
    normalise.mockClear();
    await user.click(ship);
    expect(ship).toBeChecked();
    expect(questions()).toBe(0);
  } finally {
    view.unmount();
    normalise.mockRestore();
    getQuestions.mockRestore();
  }
});

test("the answerer can change an answer and sees both answers immediately", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const secondAnswer: AskAnswer = {
    at: "2026-10-08T02:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  const after = answeredAsk({ answer: secondAnswer });
  const sent: AnswerAskInput[] = [];
  let threadReads = 0;
  const refreshed = Promise.withResolvers<AskRead>();
  const getAskThread = async () => {
    threadReads += 1;
    return refreshed.promise;
  };
  answerAskAnswers().mockImplementation(async (_id, input) => {
    sent.push(input);
    return after;
  });
  const { view } = renderCard(
    <AskCard ask={before} getAskThread={getAskThread} initialThread={thread(before)} />
  );

  try {
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    const ship = (await view.findByRole("radio", { name: "Ship" })) as HTMLInputElement;
    expect(ship.checked).toBe(true);
    expect(ship).toHaveFocus();
    expect((view.getByLabelText("Your answer") as HTMLTextAreaElement).value).toBe("First note");
    await user.click(view.getByRole("radio", { name: "Hold" }));
    await user.clear(view.getByLabelText("Your answer"));
    await user.click(view.getByRole("button", { name: "Save answer" }));

    await waitFor(() =>
      expect(sent).toEqual([
        {
          expected_answer_at: firstAnswer.at,
          expected_edited_at: null,
          selected: ["Hold"],
        },
      ])
    );
    await waitFor(() => expect(view.getByText("Show 1 earlier answer")).toBeTruthy());
    expect(threadReads).toBe(1);
    await user.click(view.getByText("Show 1 earlier answer"));
    expect(view.getByText("First note")).toBeTruthy();
    expect(
      within(view.getByTestId("ask-ask-1")).getAllByRole("listitem")[1]?.dataset.selected
    ).toBe("true");
    expect(threadReads).toBe(1);
    refreshed.resolve(thread(after, [firstAnswer, secondAnswer]));
    await waitFor(() => expect(view.getByText("Show 1 earlier answer")).toBeTruthy());
  } finally {
    view.unmount();
  }
});

test("a read of the thread asked before a changed answer landed does not put back the answers it replaced", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const secondAnswer: AskAnswer = {
    at: "2026-10-08T02:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  const after = answeredAsk({ answer: secondAnswer });
  const reads: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
  const getAskThread = () => {
    const read = Promise.withResolvers<AskRead>();
    reads.push(read);
    return read.promise;
  };
  answerAskAnswers().mockResolvedValue(after);
  const { queryClient, view } = renderCard(
    <AskCard ask={before} getAskThread={getAskThread} initialThread={thread(before)} />,
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
  );
  const history = () =>
    within(view.getByTestId("ask-ask-1")).queryByText(/earlier answer/)?.textContent;
  try {
    const change = await view.findByRole("button", { name: "Change answer" });
    let asked = Promise.resolve();
    await act(async () => {
      asked = queryClient.refetchQueries({ queryKey: ["ask-thread", before.id] });
    });
    expect(reads).toHaveLength(1);

    await user.click(change);
    await user.click(await view.findByRole("radio", { name: "Hold" }));
    await user.clear(view.getByLabelText("Your answer"));
    await user.click(view.getByRole("button", { name: "Save answer" }));
    await waitFor(() => expect(history()).toBe("Show 1 earlier answer"));

    await act(async () => {
      reads[0]?.resolve(thread(before));
    });
    expect(history()).toBe("Show 1 earlier answer");

    const now = thread(after, [firstAnswer, secondAnswer]);
    await waitFor(() => expect(reads).toHaveLength(2));
    await act(async () => {
      reads[1]?.resolve(now);
      await asked;
    });
    await waitFor(() => expect(reads).toHaveLength(3));
    await act(async () => {
      reads[2]?.resolve(now);
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(reads).toHaveLength(3);
    expect(history()).toBe("Show 1 earlier answer");
  } finally {
    view.unmount();
  }
});

test("a changed answer keeps the null document of the ask's read in the thread it holds", async () => {
  const user = userEvent.setup();
  const before = answeredAsk({ question_document: null });
  const secondAnswer: AskAnswer = {
    at: "2026-10-08T02:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  const after = answeredAsk({ answer: secondAnswer });
  const refreshed = Promise.withResolvers<AskRead>();
  answerAskAnswers().mockResolvedValue(after);
  const { queryClient, view } = renderCard(
    <AskCard
      ask={before}
      getAskThread={() => refreshed.promise}
      initialThread={thread({ ...before, question_document: "the-document" })}
    />
  );
  try {
    expect(
      queryClient.getQueryData<AskRead>(["ask-thread", before.id])?.ask.question_document
    ).toBe("the-document");
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    await user.click(await view.findByRole("radio", { name: "Hold" }));
    await user.clear(view.getByLabelText("Your answer"));
    await user.click(view.getByRole("button", { name: "Save answer" }));
    await waitFor(() => expect(view.getByText("Show 1 earlier answer")).toBeTruthy());
    expect(
      queryClient.getQueryData<AskRead>(["ask-thread", before.id])?.ask.question_document
    ).toBeNull();

    await act(async () => {
      refreshed.resolve(thread({ ...after, question_document: null }, [firstAnswer, secondAnswer]));
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  } finally {
    view.unmount();
  }
});

function UnseededThreadRead({ id }: { id: string }): ReactNode {
  useQuery(askThreadQuery(id));
  return null;
}

test("a read of the thread asked before the card's seed does not put back the ask it replaced", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const secondAnswer: AskAnswer = {
    at: "2026-10-08T02:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  const thirdAnswer: AskAnswer = {
    at: "2026-10-08T03:00:00Z",
    selected: ["Ship"],
    text: "Third note",
    user: "alice",
  };
  const answered = answeredAsk({ answer: secondAnswer });
  const current = answeredAsk({ answer: thirdAnswer });
  const reads: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
  const getAsk = spyOn(api, "getAsk").mockImplementation(() => {
    const read = Promise.withResolvers<AskRead>();
    reads.push(read);
    return read.promise;
  });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = (card?: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <UnseededThreadRead id={open.id} />
        {card}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page());
  const history = () =>
    within(view.getByTestId("ask-ask-1")).queryByText(/earlier answer/)?.textContent;
  try {
    await waitFor(() => expect(reads).toHaveLength(1));
    const olderRead = queryClient
      .getQueryCache()
      .find({ exact: true, queryKey: ["ask-thread", open.id] })?.promise;

    const held = holdNotifications();
    try {
      view.rerender(
        page(
          <AskCard ask={answered} initialThread={thread(answered, [firstAnswer, secondAnswer])} />
        )
      );
    } finally {
      held.tell();
    }
    await waitFor(() => expect(history()).toBe("Show 1 earlier answer"));

    await act(async () => {
      reads[0]?.resolve(thread(open, []));
      await olderRead?.catch(() => undefined);
    });
    expect(history()).toBe("Show 1 earlier answer");

    await waitFor(() => expect(reads).toHaveLength(2));
    await act(async () => {
      reads[1]?.resolve(thread(current, [firstAnswer, secondAnswer, thirdAnswer]));
    });
    await waitFor(() => expect(history()).toBe("Show 2 earlier answers"));
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

function renderCountingReads(ask: Ask) {
  let reads = 0;
  const drawn = renderCard(
    <AskCard
      ask={ask}
      getAskThread={async () => {
        reads += 1;
        return thread(ask);
      }}
      initialThread={thread(ask)}
    />
  );
  return { ...drawn, reads: () => reads };
}

for (const state of ["open", "answered"] as const) {
  test(`an ${state} card off screen reads its thread on a refresh only once it is on screen`, async () => {
    const screen = installIntersectionObserver();
    const drawn = renderCountingReads(
      state === "open" ? answeredAsk({ answer: null, state }) : answeredAsk()
    );
    try {
      const card = drawn.view.getByTestId("ask-ask-1");
      act(() => screen.hide(card));
      await act(async () => refreshQueries(drawn.queryClient));
      expect(drawn.reads()).toBe(0);

      act(() => screen.show(card));
      await waitFor(() => expect(drawn.reads()).toBe(1));
    } finally {
      drawn.view.unmount();
      screen.restore();
    }
  });
}

for (const comesBack of ["record", "thread"] as const) {
  test(`a settled card reads its thread on a refresh while its thread is on screen and its record is not, and once both are off, only when its ${comesBack} comes back`, async () => {
    const screen = installIntersectionObserver();
    const drawn = renderCountingReads(answeredAsk());
    try {
      const record = drawn.view.getByTestId("ask-ask-1");
      const replies = drawn.view.getByTestId("thread-ask-1");
      act(() => screen.hide(record));
      act(() => screen.show(replies));
      await act(async () => refreshQueries(drawn.queryClient));
      await waitFor(() => expect(drawn.reads()).toBe(1));

      act(() => screen.hide(replies));
      await act(async () => refreshQueries(drawn.queryClient));
      expect(drawn.reads()).toBe(1);

      act(() => screen.show(comesBack === "record" ? record : replies));
      await waitFor(() => expect(drawn.reads()).toBe(2));
    } finally {
      drawn.view.unmount();
      screen.restore();
    }
  });
}

test("with no IntersectionObserver, a card counts as on screen and reads its thread on a refresh", async () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = undefined as unknown as typeof IntersectionObserver;
  try {
    const drawn = renderCountingReads(answeredAsk());
    try {
      await act(async () => refreshQueries(drawn.queryClient));
      await waitFor(() => expect(drawn.reads()).toBe(1));
    } finally {
      drawn.view.unmount();
    }
  } finally {
    globalThis.IntersectionObserver = original;
  }
});

test("Change answer is offered only to the person who gave a non-approval answer", async () => {
  const bob = renderCard(
    <AskCard
      ask={answeredAsk({ answer: { ...firstAnswer, user: "bob" } })}
      initialThread={thread(answeredAsk({ answer: { ...firstAnswer, user: "bob" } }))}
    />
  );
  try {
    await waitFor(() => expect(bob.view.getByText(/Answered by/)).toBeTruthy());
    expect(bob.view.queryByRole("button", { name: "Change answer" })).not.toBeInTheDocument();
  } finally {
    bob.view.unmount();
  }

  const approval = answeredAsk({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const review = renderCard(<AskCard ask={approval} initialThread={thread(approval)} />);
  try {
    await waitFor(() => expect(review.view.getByText(/Answered by/)).toBeTruthy());
    expect(review.view.queryByRole("button", { name: "Change answer" })).not.toBeInTheDocument();
  } finally {
    review.view.unmount();
  }
});

test("a stale change says the answer changed", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(before));
  answerAskAnswers().mockRejectedValue(
    new ApiError(409, { code: "ASK_ANSWER_CHANGED", error: "answer changed" })
  );
  const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);

  try {
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    await user.click(await view.findByRole("radio", { name: "Hold" }));
    await user.click(view.getByRole("button", { name: "Save answer" }));
    expect(
      await view.findByText("The answer changed since you opened it; here is the current one.")
    ).toBeTruthy();
    expect(view.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

for (const [code, message] of [
  ["NOT_ANSWERER", "Only the person who answered can change this answer."],
  ["ASK_APPROVAL_REVIEW", "An approval is a review; record a new review on the document."],
] as const) {
  test(`a change refused ${code} closes the form and shows the recorded answer`, async () => {
    const user = userEvent.setup();
    const before = answeredAsk();
    const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(before));
    answerAskAnswers().mockRejectedValue(new ApiError(409, { code, error: "refused" }));
    const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
    try {
      await user.click(await view.findByRole("button", { name: "Change answer" }));
      await user.click(await view.findByRole("radio", { name: "Hold" }));
      await user.click(view.getByRole("button", { name: "Save answer" }));
      expect(await view.findByText(message)).toBeTruthy();
      expect(view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument();
      expect(view.getByText(/Answered by/)).toBeTruthy();
      expect(view.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
      getAsk.mockRestore();
    }
  });
}

test("mode change opens the seeded form only when the viewer can change the answer", async () => {
  const mine = answeredAsk();
  const editable = renderCard(<AskCard ask={mine} initialThread={thread(mine)} mode="change" />);
  try {
    expect(await editable.view.findByRole("button", { name: "Save answer" })).toBeTruthy();
    expect(editable.view.queryByText(/Answered by/)).not.toBeInTheDocument();
    const ship = (await editable.view.findByRole("radio", { name: "Ship" })) as HTMLInputElement;
    expect(ship.checked).toBe(true);
  } finally {
    editable.view.unmount();
  }

  const theirs = answeredAsk({ answer: { ...firstAnswer, user: "bob" } });
  const readOnly = renderCard(
    <AskCard ask={theirs} initialThread={thread(theirs)} mode="change" />
  );
  try {
    await waitFor(() => expect(readOnly.view.getByText(/Answered by/)).toBeTruthy());
    expect(readOnly.view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument();
  } finally {
    readOnly.view.unmount();
  }
});

test("a compact card's change shows the seeded note, so nothing is sent unseen", async () => {
  const user = userEvent.setup();
  const mine = answeredAsk();
  const { view } = renderCard(
    <AskCard
      ask={mine}
      frame="block"
      initialThread={thread(mine)}
      thread="collapsed"
      variant="compact"
    />
  );
  try {
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    const note = (await view.findByLabelText("Your answer")) as HTMLTextAreaElement;
    expect(note.value).toBe("First note");
    expect(view.getByRole("button", { name: "Save answer" })).toBeTruthy();
    expect(view.getByRole("button", { name: "Cancel" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("Change answer then Cancel leaves the recorded answer alone and no draft behind", async () => {
  const user = userEvent.setup();
  const mine = answeredAsk();
  const { view } = renderCard(<AskCard ask={mine} initialThread={thread(mine)} />);
  const card = within(view.container);
  try {
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    expect((card.getByLabelText("Your answer") as HTMLTextAreaElement).value).toBe("First note");
    await user.click(card.getByRole("button", { name: "Cancel" }));

    expect(await card.findByText(/Answered by/)).toBeTruthy();
    expect(card.queryByTestId("ask-unsent-answer")).not.toBeInTheDocument();
    expect(answerDraft(mine.id)).toBe("");
  } finally {
    view.unmount();
  }
});

function askReply(id: string, createdAt: string): Comment {
  return {
    anchor: null,
    ask_id: "ask-1",
    author: { id: "session-1", kind: "session" },
    body: `Reply ${id}`,
    created_at: createdAt,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
  };
}

async function renderUnreadAsk(props: {
  markRead: boolean;
  thread: "inline" | "collapsed";
  answer?: AskAnswer;
}) {
  await warmMarkdownRenderer();
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const ask = answeredAsk(props.answer === undefined ? {} : { answer: props.answer });
  const replies = [
    askReply("reply-1", "2026-10-08T03:00:00Z"),
    askReply("reply-2", "2026-10-08T04:00:00.5Z"),
  ];
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  seedUnread(queryClient, { issue: "CORE-1" }, [ask.id]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard
          ask={ask}
          initialThread={{ ...thread(ask), replies }}
          markRead={props.markRead}
          thread={props.thread}
          variant="compact"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    cleanup: () => {
      view.unmount();
      mark.mockRestore();
      screen.restore();
    },
    mark,
    screen,
    view,
  };
}

for (const shape of ["inline", "collapsed"] as const) {
  test(`with markRead, the ${shape} thread is marked read once its newest reply is on screen, and not while only an older reply is`, async () => {
    const card = await renderUnreadAsk({ markRead: true, thread: shape });
    try {
      const older = (await card.view.findByText("Reply reply-1")).closest("li");
      const newest = (await card.view.findByText("Reply reply-2")).closest("li");
      if (older === null || newest === null) throw new Error("expected the replies' items");
      await dwellOn(card.screen, older);
      expect(card.mark).not.toHaveBeenCalled();
      await dwellOn(card.screen, newest);
      expect(card.mark.mock.calls).toEqual([
        ["ask-1", { read_through: "2026-10-08T04:00:00.5Z" }, keyedAttempt],
      ]);
    } finally {
      card.cleanup();
    }
  });

  test(`without markRead, the ${shape} thread is not marked read once its newest reply has been on screen`, async () => {
    const card = await renderUnreadAsk({ markRead: false, thread: shape });
    try {
      const newest = (await card.view.findByText("Reply reply-2")).closest("li");
      if (newest === null) throw new Error("expected the newest reply's item");
      await dwellOn(card.screen, newest);
      expect(card.mark).not.toHaveBeenCalled();
    } finally {
      card.cleanup();
    }
  });
}

test("an answer given after every reply marks the thread read through the answer once its record is on screen, and not while only the newest reply is", async () => {
  const answer: AskAnswer = {
    at: "2026-10-08T05:00:00.123456789Z",
    selected: ["Hold"],
    text: "Wait for the fix.",
    user: "bob@example.com",
  };
  const card = await renderUnreadAsk({ answer, markRead: true, thread: "collapsed" });
  try {
    const record = await card.view.findByTestId("ask-ask-1");
    const reply = (await card.view.findByText("Reply reply-2")).closest("li");
    if (reply === null) throw new Error("expected the newest reply's item");
    await dwellOn(card.screen, reply);
    expect(card.mark).not.toHaveBeenCalled();
    await dwellOn(card.screen, record);
    expect(card.mark.mock.calls).toEqual([["ask-1", { read_through: answer.at }, keyedAttempt]]);
  } finally {
    card.cleanup();
  }
});

function decisionBlockFixture(name: string): string {
  return readFileSync(
    join(import.meta.dir, "../../../../../contracts/fixtures/decision-blocks", name),
    "utf8"
  );
}

const earlierApproval = {
  approved: {
    at: "2026-10-05T14:30:00Z",
    by: { id: "alice", kind: "user" },
    carries_version: null,
    version: 11,
  },
} satisfies Partial<NonNullable<Ask["approval"]>>;

function approvalAsk(approval: Partial<NonNullable<Ask["approval"]>> = {}): Ask {
  return answeredAsk({
    answer: null,
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
      ...approval,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
    state: "open",
  });
}

function mockVersions(versions: Record<number, string>) {
  return spyOn(api, "getArtifactVersion").mockImplementation(async (_id, version) => ({
    authors: [],
    created_at: "2026-10-05T00:00:00Z",
    markdown: versions[version] ?? "",
    named: false,
    number: version,
    summary: null,
  }));
}

for (const variant of ["full", "compact"] as const) {
  test(`a ${variant} approval card names the earlier approval and diffs the two versions only when asked`, async () => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const ask = approvalAsk(earlierApproval);
    const getArtifactVersion = mockVersions({ 11: "Before\n", 12: "After\n" });
    const { view } = renderCard(
      variant === "full" ? (
        <AskCard ask={ask} initialThread={thread(ask)} />
      ) : (
        <AskCard ask={ask} documentLink={false} initialThread={thread(ask)} variant="compact" />
      )
    );
    const card = within(view.container);
    try {
      const line = card.getByText(/^Approved at version 11 on/);
      expect(line.textContent).toBe("Approved at version 11 on 2026-10-05 by alice");
      const time = line.querySelector("time");
      expect(time?.getAttribute("datetime")).toBe("2026-10-05T14:30:00Z");
      expect(time?.getAttribute("title")).toBe("2026-10-05T14:30:00Z");
      expect(card.getByText("Approve spec.md (version 12)?")).toBeTruthy();
      expect(card.queryByTestId("change-view")).not.toBeInTheDocument();
      expect(getArtifactVersion).not.toHaveBeenCalled();

      const show = card.getByRole("button", { name: "Show diff" });
      expect(show).toHaveAttribute("aria-expanded", "false");
      await user.click(show);
      const diff = await card.findByTestId("change-view");
      expect(getArtifactVersion.mock.calls).toEqual([
        ["artifact-1", 11],
        ["artifact-1", 12],
      ]);
      expect(diff.querySelector("del")?.textContent).toBe("Before");
      expect(diff.querySelector("ins")?.textContent).toBe("After");
      expect(card.queryByRole("button", { name: "Show diff" })).not.toBeInTheDocument();

      const hide = card.getByRole("button", { name: "Hide diff" });
      expect(hide).toHaveAttribute("aria-expanded", "true");
      await user.click(hide);
      expect(card.queryByTestId("change-view")).not.toBeInTheDocument();
      expect(card.getByRole("button", { name: "Show diff" })).toBeTruthy();
    } finally {
      view.unmount();
      getArtifactVersion.mockRestore();
    }
  });
}

test("a first approval request shows no earlier approval and no diff control", async () => {
  const ask = approvalAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await card.findByRole("radio", { name: "Approve" });
    expect(card.queryByText("Approval requested")).not.toBeInTheDocument();
    expect(card.queryByText(/Approved at version/)).not.toBeInTheDocument();
    expect(card.queryByRole("button", { name: "Show diff" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("the diff cuts every decision block, so answers alone leave nothing changed", async () => {
  const user = userEvent.setup();
  const ask = approvalAsk(earlierApproval);
  const getArtifactVersion = mockVersions({
    11: decisionBlockFixture("approved.md"),
    12: decisionBlockFixture("answered.md"),
  });
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await user.click(card.getByRole("button", { name: "Show diff" }));
    const diff = await card.findByTestId("change-view");
    expect(diff.querySelector("ins, del")).toBeNull();
    expect(diff).toHaveTextContent("The platform team asked for a rollback path.");
    expect(diff.textContent).not.toContain("ask{");
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("the diff keeps a paragraph changed beside the decision blocks", async () => {
  const user = userEvent.setup();
  const ask = approvalAsk(earlierApproval);
  const getArtifactVersion = mockVersions({
    11: decisionBlockFixture("approved.md"),
    12: decisionBlockFixture("paragraph-changed.md"),
  });
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await user.click(card.getByRole("button", { name: "Show diff" }));
    const diff = await card.findByTestId("change-view");
    const changed = diff.querySelector('[data-change="changed"]');
    expect(changed?.querySelector("ins")?.textContent).toBe(" and a canary");
    expect(changed?.querySelector("del")).toBeNull();
    expect(changed?.textContent).toBe("The service ships behind a flag and a canary.");
    expect(diff.textContent).not.toContain("ask{");
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("the diff stops loading at an approved version kept from a file, and diffs an empty one", async () => {
  const user = userEvent.setup();
  const fileRead = Promise.withResolvers<ArtifactVersionContent>();
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_id, version) =>
      version === 11
        ? fileRead.promise
        : {
            authors: [],
            created_at: "2026-10-05T00:00:00Z",
            markdown: version === 12 ? "After\n" : "",
            named: false,
            number: version,
            summary: null,
          }
  );
  try {
    const fromFile = approvalAsk(earlierApproval);
    const first = renderCard(<AskCard ask={fromFile} initialThread={thread(fromFile)} />);
    const card = within(first.view.container);
    try {
      await user.click(card.getByRole("button", { name: "Show diff" }));
      expect(card.getByText("Loading versions to compare…")).toBeInTheDocument();
      await act(async () => {
        fileRead.resolve(fileVersion(11));
      });
      expect(await card.findByText("Could not load versions to compare.")).toBeInTheDocument();
      expect(card.queryByText("Loading versions to compare…")).not.toBeInTheDocument();
      expect(card.queryByTestId("change-view")).not.toBeInTheDocument();
    } finally {
      first.view.unmount();
    }

    const fromEmpty = approvalAsk({ approved: { ...earlierApproval.approved, version: 10 } });
    const second = renderCard(<AskCard ask={fromEmpty} initialThread={thread(fromEmpty)} />);
    const emptyCard = within(second.view.container);
    try {
      await user.click(emptyCard.getByRole("button", { name: "Show diff" }));
      expect(await emptyCard.findByTestId("change-view")).toHaveTextContent("After");
      expect(emptyCard.queryByText("Could not load versions to compare.")).not.toBeInTheDocument();
    } finally {
      second.view.unmount();
    }
  } finally {
    getArtifactVersion.mockRestore();
  }
});

test("a question closed under the reader keeps their unsent answer, out of the form", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, state: "open" });
  const typed = "Only on a cold start, and only back to the last lease.";
  const { queryClient, view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  const card = within(view.container);
  try {
    await user.clear(card.getByLabelText("Ask a question back"));
    await user.click(card.getByLabelText("Ask a question back"));
    await user.paste(typed);

    act(() => {
      queryClient.setQueryData<AskRead>(
        ["ask-thread", open.id],
        thread(
          {
            ...open,
            resolution: {
              actor: { id: "session-1", kind: "session" },
              at: "2026-10-08T03:00:00Z",
              kind: "retracted",
              reason: "A newer question supersedes this one.",
            },
            state: "resolved",
          },
          []
        )
      );
    });

    await waitFor(() =>
      expect(card.getByTestId("ask-resolution-badge").textContent).toBe("Retracted")
    );
    expect(card.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
    expect(view.container.querySelector("[data-ask-answer]")).toBeNull();
    expect(card.getByTestId("ask-unsent-answer")).toHaveTextContent(typed);
  } finally {
    view.unmount();
  }
});

function resolvedAsk(kind: string, overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({
    answer: null,
    resolution: {
      actor: { id: "session-1", kind: "session" },
      at: "2026-10-08T03:00:00Z",
      kind,
      reason: "Settled elsewhere.",
    },
    state: "resolved",
    ...overrides,
  });
}

function recordReplies(sent: [string, CreateCommentInput][]): void {
  answerIssueComments().mockImplementation(async (issueKey, input): Promise<Comment> => {
    sent.push([issueKey, input]);
    return { ...askReply(`reply-${sent.length}`, "2026-10-08T04:00:00Z"), body: input.body ?? "" };
  });
}

test("a collapsed thread under a resolved ask offers Write a reply, and its reply goes on that ask", async () => {
  const user = userEvent.setup();
  for (const kind of ["resolved", "retracted", "declined", "withdrawn"]) {
    const resolved = resolvedAsk(kind);
    const sent: [string, CreateCommentInput][] = [];
    recordReplies(sent);
    const { view } = renderCard(
      <AskCard
        ask={resolved}
        getAskThread={async () => thread(resolved)}
        initialThread={thread(resolved)}
        thread="collapsed"
      />
    );
    const card = within(view.container);
    try {
      await user.click(await card.findByRole("button", { name: "Write a reply" }));
      await user.click(card.getByRole("textbox", { name: "Reply" }));
      await user.paste(`After the ${kind} ask.`);
      await user.click(card.getByRole("button", { name: "Reply" }));
      await waitFor(() =>
        expect(sent).toEqual([["CORE-1", { ask_id: "ask-1", body: `After the ${kind} ask.` }]])
      );
    } finally {
      view.unmount();
    }
  }
});

test("a reply draft outlives its ask resolving and its card remounting, and goes on that ask", async () => {
  const user = userEvent.setup();
  const answered = answeredAsk();
  const retracted = resolvedAsk("retracted", { answer: firstAnswer });
  const typed = "One more thing before this closes.";
  const sent: [string, CreateCommentInput][] = [];
  recordReplies(sent);
  const first = renderCard(<AskCard ask={answered} initialThread={thread(answered)} />);
  try {
    const card = within(first.view.container);
    await user.click(await card.findByRole("textbox", { name: "Reply" }));
    await user.paste(typed);

    act(() => {
      first.queryClient.setQueryData<AskRead>(["ask-thread", answered.id], thread(retracted));
    });
    await waitFor(() =>
      expect(card.getByTestId("ask-resolution-badge").textContent).toBe("Retracted")
    );
    expect(card.getByRole("textbox", { name: "Reply" })).toHaveValue(typed);
  } finally {
    first.view.unmount();
  }

  const again = renderCard(
    <AskCard
      ask={retracted}
      getAskThread={async () => thread(retracted)}
      initialThread={thread(retracted)}
    />
  );
  try {
    const card = within(again.view.container);
    expect(await card.findByRole("textbox", { name: "Reply" })).toHaveValue(typed);
    await user.click(card.getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(sent).toEqual([["CORE-1", { ask_id: "ask-1", body: typed }]]));
  } finally {
    again.view.unmount();
  }
});

for (const surface of ["inline", "collapsed"] as const) {
  test(`a reply typed under a retracted ask that opens again stays on screen in the ${surface} thread`, async () => {
    const user = userEvent.setup();
    const retracted = resolvedAsk("retracted");
    const reopened = answeredAsk({ answer: null, state: "open" });
    const typed = "Before this is picked up again: the lease is the cause.";
    const card = (ask: Ask) => (
      <AskCard
        ask={ask}
        getAskThread={async () => thread(ask, [])}
        initialThread={thread(ask, [])}
        thread={surface}
      />
    );
    const { queryClient, view } = renderCard(card(retracted));
    const scope = within(view.container);
    try {
      if (surface === "collapsed") {
        await user.click(await scope.findByRole("button", { name: "Write a reply" }));
      }
      await user.click(await scope.findByRole("textbox", { name: "Reply" }));
      await user.paste(typed);

      act(() => {
        queryClient.setQueryData<AskRead>(["ask-thread", retracted.id], thread(reopened, []));
      });
      view.rerender(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>{card(reopened)}</QueryClientProvider>
        </MemoryRouter>
      );
      expect(await scope.findByLabelText("Ask a question back")).toBeInTheDocument();
      expect(await scope.findByTestId("ask-unsent-reply")).toHaveTextContent(typed);
      expect(scope.queryByRole("textbox", { name: "Reply" })).not.toBeInTheDocument();
      const chevron = scope.getByRole("button", { name: "More actions" });
      act(() => chevron.focus());
      selectWordsOf(scope.getByTestId("ask-unsent-reply"));
      expect(quotableSelection()).not.toBeNull();
      expect(quotableSelection()?.define).toBeUndefined();
      await user.click(chevron);
      expect(
        within(document.body).getByRole("menuitem", { name: "Define selected words" })
      ).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Escape}");
    } finally {
      view.unmount();
      window.getSelection()?.removeAllRanges();
    }
  });
}

function paneCard(ask: Ask): ReactNode {
  return (
    <AskCard
      approvalFoot={() => null}
      ask={ask}
      documents={null}
      getAskThread={async () => thread(ask)}
      headFrame={AskCardHeadFrame}
      head={{
        issue: { status: "in_progress", title: "Ledger cluster move" },
        priority: { priority: null, priority_from: null, resolved_priority: null },
      }}
      initialThread={thread(ask)}
    />
  );
}

const NOTE = { name: "Note (optional)" } as const;

function plainCard(ask: Ask, surface: "inline" | "collapsed" = "inline"): ReactNode {
  return (
    <AskCard
      ask={ask}
      getAskThread={async () => thread(ask)}
      initialThread={thread(ask)}
      thread={surface}
    />
  );
}

function moveAsk(drawn: DrawnCard, draw: (ask: Ask) => ReactNode, ask: Ask): void {
  act(() => {
    drawn.queryClient.setQueryData<AskRead>(["ask-thread", ask.id], thread(ask));
  });
  drawn.view.rerender(
    <MemoryRouter>
      <QueryClientProvider client={drawn.queryClient}>{draw(ask)}</QueryClientProvider>
    </MemoryRouter>
  );
}

function expectNoUnsentReply(container: HTMLElement): void {
  const scope = within(container);
  expect(scope.queryByTestId("ask-unsent-reply")).not.toBeInTheDocument();
  expect(scope.queryByText(/opened again before you sent your reply/)).not.toBeInTheDocument();
}

test("a note typed in the approval pane's one box on the open ask is no unsent reply in the ask's card, inline or collapsed", async () => {
  const user = userEvent.setup();
  const open = approvalAsk();
  const typed = "A note I have not sent yet.";
  const pane = renderCard(paneCard(open));
  try {
    await user.click(await within(pane.view.container).findByRole("textbox", NOTE));
    await user.paste(typed);
  } finally {
    pane.view.unmount();
  }

  for (const surface of ["inline", "collapsed"] as const) {
    const { view } = renderCard(plainCard(open, surface));
    try {
      expect(
        await within(view.container).findByRole("radio", { name: "Approve" })
      ).toBeInTheDocument();
      expectNoUnsentReply(view.container);
    } finally {
      view.unmount();
    }
  }

  const again = renderCard(paneCard(open));
  try {
    expect(await within(again.view.container).findByRole("textbox", NOTE)).toHaveValue(typed);
  } finally {
    again.view.unmount();
  }
});

test("a reply typed under a settled ask is in the approval pane's reply box, and once the ask opens again the pane's card shows it unsent as every card does", async () => {
  const user = userEvent.setup();
  const open = approvalAsk();
  const withdrawn: Ask = {
    ...open,
    resolution: resolvedAsk("withdrawn").resolution,
    state: "resolved",
  };
  const typed = "Before this goes back for review: name the lease reading.";
  const card = renderCard(plainCard(withdrawn));
  const cardScope = within(card.view.container);
  let pane: DrawnCard | undefined;
  try {
    await user.click(await cardScope.findByRole("textbox", { name: "Reply" }));
    await user.paste(typed);

    pane = renderCard(paneCard(withdrawn));
    const paneScope = within(pane.view.container);
    expect(await paneScope.findByRole("textbox", { name: "Reply" })).toHaveValue(typed);
    expectNoUnsentReply(pane.view.container);

    moveAsk(card, plainCard, open);
    moveAsk(pane, paneCard, open);
    expect(await cardScope.findByTestId("ask-unsent-reply")).toHaveTextContent(typed);
    expect(await paneScope.findByTestId("ask-unsent-reply")).toHaveTextContent(typed);
    expect(paneScope.getByRole("textbox", NOTE)).toHaveValue("");
  } finally {
    card.view.unmount();
    pane?.view.unmount();
  }
});

test("a reply typed under a settled ask that opens again is not sent, inline and collapsed, and is back in the box once the ask settles again", async () => {
  const user = userEvent.setup();
  const open = approvalAsk();
  const withdrawn: Ask = {
    ...open,
    resolution: resolvedAsk("withdrawn").resolution,
    state: "resolved",
  };
  const typed = "Before this goes back for review: name the lease reading.";
  const collapsedCard = (ask: Ask) => plainCard(ask, "collapsed");
  const inline = renderCard(plainCard(withdrawn));
  const collapsed = renderCard(collapsedCard(withdrawn));
  const inlineScope = within(inline.view.container);
  const collapsedScope = within(collapsed.view.container);
  try {
    await user.click(await inlineScope.findByRole("textbox", { name: "Reply" }));
    await user.paste(typed);

    moveAsk(inline, plainCard, open);
    moveAsk(collapsed, collapsedCard, open);
    for (const scope of [inlineScope, collapsedScope]) {
      const unsent = await scope.findByTestId("ask-unsent-reply");
      expect(unsent).toHaveTextContent(typed);
      expect(unsent).toHaveTextContent(/opened again before you sent your reply/);
      expect(scope.queryByRole("textbox", { name: "Reply" })).not.toBeInTheDocument();
    }

    moveAsk(inline, plainCard, withdrawn);
    moveAsk(collapsed, collapsedCard, withdrawn);
    expect(await inlineScope.findByRole("textbox", { name: "Reply" })).toHaveValue(typed);
    await user.click(await collapsedScope.findByRole("button", { name: "Write a reply" }));
    expect(collapsedScope.getByRole("textbox", { name: "Reply" })).toHaveValue(typed);
    expectNoUnsentReply(inline.view.container);
    expectNoUnsentReply(collapsed.view.container);
  } finally {
    inline.view.unmount();
    collapsed.view.unmount();
  }
});

test("a note typed in the approval pane's one box is no unsent reply in the card while the ask is open, and is kept unsent once the ask settles", async () => {
  const user = userEvent.setup();
  const open = approvalAsk();
  const approved: Ask = {
    ...open,
    answer: { at: "2026-10-08T03:00:00Z", selected: ["Approve"], text: null, user: "bob" },
    state: "answered",
  };
  const typed = "A note I have not sent yet.";
  const pane = renderCard(paneCard(open));
  const card = renderCard(plainCard(open));
  const paneScope = within(pane.view.container);
  const cardScope = within(card.view.container);
  try {
    await user.click(await paneScope.findByRole("textbox", NOTE));
    await user.paste(typed);
    expect(await cardScope.findByRole("radio", { name: "Approve" })).toBeInTheDocument();
    expectNoUnsentReply(card.view.container);

    moveAsk(pane, paneCard, approved);
    moveAsk(card, plainCard, approved);
    expect(await paneScope.findByTestId("ask-unsent-answer")).toHaveTextContent(typed);
    expect(paneScope.queryByRole("textbox", NOTE)).not.toBeInTheDocument();
    expectNoUnsentReply(pane.view.container);
    expectNoUnsentReply(card.view.container);
  } finally {
    pane.view.unmount();
    card.view.unmount();
  }
});

test("the hand-on action is on an open question and on no closed one", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, state: "open" });
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }]);
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  try {
    const card = within(view.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    const page = within(document.body);
    await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
    expect(await page.findByRole("dialog", { name: "Hand this question to" })).toBeTruthy();
    expect(await page.findByRole("option", { name: "alice" })).toBeInTheDocument();
  } finally {
    view.unmount();
    listUsers.mockRestore();
  }

  const closedBy = (kind: "resolved" | "withdrawn"): Ask =>
    answeredAsk({
      answer: null,
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at: "2026-10-08T03:00:00Z",
        kind,
        reason: "Settled elsewhere.",
      },
      state: "resolved",
    });
  for (const closed of [answeredAsk(), closedBy("resolved"), closedBy("withdrawn")]) {
    const card = renderCard(<AskCard ask={closed} initialThread={thread(closed)} />);
    try {
      await waitFor(() => expect(card.view.getByTestId(`ask-${closed.id}`)).toBeInTheDocument());
      expect(card.view.container.querySelector("[data-ask-card]")).toBeNull();
      expect(
        within(card.view.container).queryByRole("button", { name: "More actions" })
      ).not.toBeInTheDocument();
    } finally {
      card.view.unmount();
    }
  }
});

test("a hand-on reads the ask's thread again, so a card reading that thread follows the write", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, state: "open" });
  const handedOn: Ask = {
    ...open,
    asked_of: "bob",
    asked_of_at: "2026-10-08T04:00:00Z",
    asked_of_by: "alice",
    waiting_on_person: "bob",
  };
  let threadReads = 0;
  let handed = false;
  const getAsk = spyOn(api, "getAsk").mockImplementation(async () => {
    threadReads += 1;
    return thread(handed ? handedOn : open, []);
  });
  const handAskTo = answerAskHandOns().mockImplementation(async () => {
    handed = true;
    return handedOn;
  });
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-08T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [],
    total: 0,
  });
  const { view } = renderCard(
    <ThreadBody thread={replyRow(open.id, { issue_status: "in_progress", kind: "ask" })} />
  );
  const card = within(view.container);
  try {
    await user.click(await card.findByRole("button", { name: "More actions" }));
    const page = within(document.body);
    await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
    const bob = await page.findByRole("option", { name: "bob" });
    const before = threadReads;
    await user.click(bob);
    await waitFor(() => expect(handAskTo).toHaveBeenCalled());
    await waitFor(() => expect(threadReads).toBeGreaterThan(before));
    await waitFor(() => expect(card.getByText(/Waiting on bob/)).toBeTruthy());
  } finally {
    view.unmount();
    getAsk.mockRestore();
    handAskTo.mockRestore();
    listMyReplies.mockRestore();
    listUsers.mockRestore();
  }
});

test("the hand-on list holds a text box that narrows its people, and a pick hands the question on", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({
    answer: null,
    asked_of: "alice",
    state: "open",
    waiting_on_person: "alice",
  });
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
    { login: "carol" },
  ]);
  const handAskTo = answerAskHandOns().mockResolvedValue({
    ...open,
    asked_of: "carol",
    waiting_on_person: "carol",
  });
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(open, []));
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  const page = within(document.body);
  try {
    const more = await within(view.container).findByRole("button", { name: "More actions" });
    const before = new Set(textBoxes());
    await user.click(more);
    await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
    const picker = await page.findByRole("dialog", { name: "Hand this question to" });
    await within(picker).findByRole("option", { name: "bob" });
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the hand-on list holds no text box of its own").toHaveLength(1);
    expect(within(picker).getByRole("option", { selected: true })).toHaveTextContent("alice");
    await user.type(own[0] as HTMLElement, "car");
    await waitFor(() =>
      expect(
        within(picker).queryAllByRole("option", { name: "bob" }),
        `"car" leaves bob in the hand-on list`
      ).toHaveLength(0)
    );
    expect(
      within(picker).queryAllByRole("option", { name: "alice" }),
      `"car" leaves alice in the hand-on list`
    ).toHaveLength(0);
    await user.click(within(picker).getByRole("option", { name: "carol" }));
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-1", { asked_of: "carol" }, keyedAttempt)
    );
    expect(page.queryByRole("dialog", { name: "Hand this question to" })).not.toBeInTheDocument();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    handAskTo.mockRestore();
    listUsers.mockRestore();
  }
});

test("the hand-on list says the people could not be loaded when their read fails", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({
    answer: null,
    asked_of: "alice",
    state: "open",
    waiting_on_person: "alice",
  });
  const listUsers = spyOn(api, "listUsers").mockRejectedValue(new Error("users unreachable"));
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(open, []));
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  const page = within(document.body);
  try {
    await user.click(await within(view.container).findByRole("button", { name: "More actions" }));
    await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
    const picker = await page.findByRole("dialog", { name: "Hand this question to" });
    expect(await within(picker).findByText("Could not load the people list.")).toBeTruthy();
    expect(rows(picker), "only the person asked now").toEqual(["✓alice"]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    listUsers.mockRestore();
  }
});

function threadReplyBodies(thread: HTMLElement): (string | null | undefined)[] {
  return Array.from(
    thread.querySelectorAll("li"),
    (item) => item.querySelector(".dispatch-markdown")?.textContent
  );
}

const THREAD_ORDER_KEY = userPreferenceStorageKey("alice", "inbox.thread-order");

for (const order of ["oldest", "newest"] as const) {
  test(`with ${order} first, the thread and the answer box read in that order`, async () => {
    window.localStorage.setItem(THREAD_ORDER_KEY, order);
    const open = answeredAsk({ answer: null, state: "open" });
    const replies = [
      askReply("reply-1", "2026-10-08T01:00:00Z"),
      askReply("reply-2", "2026-10-08T02:00:00Z"),
      askReply("reply-3", "2026-10-08T03:00:00Z"),
    ];
    const { view } = renderCard(
      <AskCard ask={open} initialThread={{ ...thread(open, []), replies }} />
    );
    try {
      await waitFor(() =>
        expect(threadReplyBodies(view.getByTestId("thread-ask-1"))).toEqual(
          order === "oldest"
            ? ["Reply reply-2", "Reply reply-3"]
            : ["Reply reply-3", "Reply reply-2"]
        )
      );
      const fold = view.getByRole("button", { name: "Show 1 earlier reply" });
      const newest = view.getByText("Reply reply-3");
      const answerBox = view.getByLabelText("Ask a question back");
      expect(precedes(fold, newest)).toBe(order === "oldest");
      expect(precedes(answerBox, view.getByTestId("thread-ask-1"))).toBe(order === "newest");
    } finally {
      view.unmount();
      window.localStorage.removeItem(THREAD_ORDER_KEY);
    }
  });
}

test("an open ask's thread keeps its fold and its element when the thread order changes", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, state: "open" });
  const replies = [
    askReply("reply-1", "2026-10-08T01:00:00Z"),
    askReply("reply-2", "2026-10-08T02:00:00Z"),
    askReply("reply-3", "2026-10-08T03:00:00Z"),
  ];
  const { queryClient, view } = renderCard(
    <>
      <OrderPicker />
      <AskCard ask={open} initialThread={{ ...thread(open, []), replies }} />
    </>
  );
  try {
    await waitFor(() => expect(queryClient.getQueryData(["whoami"])).toBeDefined());
    await waitFor(() =>
      expect(threadReplyBodies(view.getByTestId("thread-ask-1"))).toEqual([
        "Reply reply-2",
        "Reply reply-3",
      ])
    );
    await user.click(view.getByRole("button", { name: "Show 1 earlier reply" }));
    const threadElement = view.getByTestId("thread-ask-1");
    expect(threadReplyBodies(threadElement)).toEqual([
      "Reply reply-1",
      "Reply reply-2",
      "Reply reply-3",
    ]);
    expect(precedes(threadElement, view.getByLabelText("Ask a question back"))).toBe(true);
    const question = () => {
      const element = view.container.querySelector("[data-ask-question]");
      if (element === null) throw new Error("the card drew no question");
      return element;
    };
    expect(precedes(question(), threadElement)).toBe(true);

    for (const [pick, bodies] of [
      ["Newest first", ["Reply reply-3", "Reply reply-2", "Reply reply-1"]],
      ["Oldest first", ["Reply reply-1", "Reply reply-2", "Reply reply-3"]],
    ] as const) {
      await user.click(view.getByRole("button", { name: pick }));
      expect(view.getByTestId("thread-ask-1"), pick).toBe(threadElement);
      expect(precedes(question(), threadElement), pick).toBe(true);
      expect(precedes(view.getByLabelText("Ask a question back"), threadElement), pick).toBe(
        pick === "Newest first"
      );
      expect(
        within(threadElement)
          .getByRole("button", { name: "Show fewer replies" })
          .getAttribute("aria-expanded"),
        pick
      ).toBe("true");
      expect(threadReplyBodies(threadElement), pick).toEqual([...bodies]);
    }
  } finally {
    view.unmount();
    window.localStorage.removeItem(THREAD_ORDER_KEY);
  }
});

const FIVE_REPLIES = [1, 2, 3, 4, 5].map((place) =>
  askReply(`reply-${place}`, `2026-10-08T0${place}:00:00Z`)
);

for (const [host, state, drawn] of [
  ["a collapsed card", "open", { thread: "collapsed" }],
  ["a collapsed card", "answered", { thread: "collapsed" }],
  ["a decision block's collapsed card", "open", { frame: "block", thread: "collapsed" }],
  ["a decision block's collapsed card", "answered", { frame: "block", thread: "collapsed" }],
  ["an inline card", "answered", { thread: "inline" }],
] as const) {
  test(`${host} keeps an ${state} ask's thread and its opened fold when the thread order changes`, async () => {
    window.localStorage.setItem(THREAD_ORDER_KEY, "oldest");
    const ask = state === "open" ? answeredAsk({ answer: null, state: "open" }) : answeredAsk();
    const read = { ...thread(ask), replies: FIVE_REPLIES };
    const getAsk = spyOn(api, "getAsk").mockResolvedValue(read);
    const queryClient = new QueryClient({
      defaultOptions: {
        mutations: { retry: false },
        queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
      },
    });
    seedUnread(queryClient, { issue: "CORE-1" }, []);
    const user = userEvent.setup();
    const { view } = renderCard(
      <>
        <OrderPicker />
        <AskCard ask={ask} initialThread={read} markRead variant="compact" {...drawn} />
      </>,
      queryClient
    );
    const bodies = FIVE_REPLIES.map((reply) => reply.body);
    try {
      await waitFor(() => expect(queryClient.getQueryData(["whoami"])).toBeDefined());
      await user.click(await view.findByRole("button", { name: "Show 3 earlier replies" }));
      const threadElement = view.getByTestId("thread-ask-1");
      expect(threadReplyBodies(threadElement)).toEqual(bodies);
      await user.click(view.getByRole("button", { name: "Newest first" }));
      expect(view.getByTestId("thread-ask-1")).toBe(threadElement);
      expect(
        within(threadElement)
          .getByRole("button", { name: "Show fewer replies" })
          .getAttribute("aria-expanded")
      ).toBe("true");
      expect(threadReplyBodies(threadElement)).toEqual([...bodies].reverse());
    } finally {
      view.unmount();
      getAsk.mockRestore();
      window.localStorage.removeItem(THREAD_ORDER_KEY);
    }
  });
}

const FOUR_REPLIES = [1, 2, 3, 4].map((place) =>
  askReply(`reply-${place}`, `2026-10-08T0${place}:00:00Z`)
);

const openQuestion = answeredAsk({ answer: null, state: "open" });

const ANSWERING_HOSTS: readonly {
  readonly ask: Ask;
  readonly draw: (ask: Ask, read: AskRead) => ReactNode;
  readonly name: string;
  readonly question: string;
}[] = [
  {
    ask: openQuestion,
    draw: (ask, read) => <AskCard ask={ask} initialThread={read} />,
    name: "the Inbox list's and the reading pane's card",
    question: "[data-ask-question]",
  },
  {
    ask: openQuestion,
    draw: (ask, read) => (
      <AskCard
        ask={ask}
        initialThread={read}
        thread="inline"
        threadOn={{ issue: { key: "CORE-1", title: "Core" } }}
        unread={new Set(["reply-4"])}
        variant="full"
      />
    ),
    name: "an Inbox Reply row's ask",
    question: "[data-ask-question]",
  },
  {
    ask: openQuestion,
    draw: (ask, read) => (
      <AskCard ask={ask} initialThread={read} markRead thread="collapsed" variant="compact" />
    ),
    name: "the Conversation tab's card",
    question: "[data-ask-question]",
  },
  {
    ask: openQuestion,
    draw: (ask) => <AskCard ask={ask} documentLink={false} markRead variant="compact" />,
    name: "the margin's card",
    question: "[data-ask-question]",
  },
  {
    ask: openQuestion,
    draw: (ask) => (
      <AskCard ask={ask} frame="block" markRead thread="collapsed" variant="compact" />
    ),
    name: "a decision block's card",
    question: "[data-ask-header]",
  },
  {
    ask: answeredAsk(),
    draw: (ask, read) => <AskCard ask={ask} initialThread={read} mode="change" />,
    name: "the Answers page's Change answer",
    question: "[data-ask-question]",
  },
  {
    ask: approvalAsk(),
    draw: (ask, read) => <AskCard ask={ask} initialThread={read} />,
    name: "the Inbox list's approval request",
    question: "[data-ask-question]",
  },
];

function drawnOrder(card: HTMLElement, question: string): string[] {
  const named = (name: string, element: Element | null): [string, Element] => {
    if (element === null) throw new Error(`the card drew no ${name}`);
    return [name, element];
  };
  const fold = within(card).getByRole("button", {
    name: /^Show (\d+ earlier repl(y|ies)|fewer replies)$/,
  });
  const parts = [
    named("question", card.querySelector(question)),
    named(fold.textContent ?? "", fold),
    ...Array.from(within(card).getByTestId("thread-ask-1").querySelectorAll("li"), (item) =>
      named(item.querySelector(".dispatch-markdown")?.textContent ?? "", item)
    ),
    named("answer box", card.querySelector("[data-ask-answer]")),
  ];
  return parts
    .sort(([, first], [, second]) => (precedes(first, second) ? -1 : 1))
    .map(([name]) => name);
}

for (const host of ANSWERING_HOSTS) {
  for (const order of ["oldest", "newest"] as const) {
    test(`${host.name}, with ${order} first, draws the question, then the thread and the answer box in that order`, async () => {
      const user = userEvent.setup();
      window.localStorage.setItem(THREAD_ORDER_KEY, order);
      const read: AskRead = { ...thread(host.ask), replies: FOUR_REPLIES };
      const getAsk = spyOn(api, "getAsk").mockResolvedValue(read);
      const queryClient = new QueryClient({
        defaultOptions: {
          mutations: { retry: false },
          queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
        },
      });
      seedUnread(queryClient, { issue: "CORE-1" }, []);
      const { view } = renderCard(host.draw(host.ask, read), queryClient);
      const shown =
        order === "oldest"
          ? ["Reply reply-3", "Reply reply-4"]
          : ["Reply reply-4", "Reply reply-3"];
      const folded =
        order === "oldest"
          ? ["Reply reply-1", "Reply reply-2"]
          : ["Reply reply-2", "Reply reply-1"];
      try {
        const card = await view.findByTestId("ask-ask-1");
        await waitFor(() =>
          expect(threadReplyBodies(within(card).getByTestId("thread-ask-1"))).toEqual(shown)
        );
        expect(drawnOrder(card, host.question)).toEqual(
          order === "oldest"
            ? ["question", "Show 2 earlier replies", ...shown, "answer box"]
            : ["question", "answer box", ...shown, "Show 2 earlier replies"]
        );
        await user.click(within(card).getByRole("button", { name: "Show 2 earlier replies" }));
        expect(drawnOrder(card, host.question)).toEqual(
          order === "oldest"
            ? ["question", "Show fewer replies", ...folded, ...shown, "answer box"]
            : ["question", "answer box", ...shown, "Show fewer replies", ...folded]
        );
      } finally {
        view.unmount();
        getAsk.mockRestore();
        window.localStorage.removeItem(THREAD_ORDER_KEY);
      }
    });
  }
}

test("Define is not offered over a reply in an open ask's thread, and is over its question", async () => {
  const user = userEvent.setup();
  const defineWords = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard
        ask={openQuestion}
        initialThread={{ ...thread(openQuestion), replies: FOUR_REPLIES }}
      />
    </KeymapProvider>
  );
  try {
    const reply = await view.findByText("Reply reply-4");
    const chevron = view.getByRole("button", { name: "More actions" });
    const defineItem = () =>
      within(document.body).getByRole("menuitem", { name: "Define selected words" });
    act(() => chevron.focus());
    selectWordsOf(reply);
    await user.click(chevron);
    expect(defineItem()).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Escape}");
    await user.keyboard("d");
    expect(defineWords).not.toHaveBeenCalled();
    expect(document.querySelector("[data-define-popover]")).toBeNull();
    await user.keyboard("q");
    expect(view.getByRole("textbox", { name: "Ask a question back" })).toHaveValue(
      "> Reply reply-4\n\n"
    );

    const question = view.container.querySelector<HTMLElement>("[data-ask-question]");
    if (question === null) throw new Error("the card drew no question");
    act(() => chevron.focus());
    selectWordsOf(within(question).getByText(openQuestion.question));
    await user.click(chevron);
    expect(defineItem()).toHaveAttribute("aria-disabled", "false");
    await user.keyboard("{Escape}");
    await user.keyboard("d");
    expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
      { ask_id: openQuestion.id, words: [openQuestion.question] },
    ]);
  } finally {
    view.unmount();
    window.getSelection()?.removeAllRanges();
    defineWords.mockRestore();
  }
});

async function expectDefineOffered(
  view: RenderResult,
  from: Node,
  to: Node,
  offset: number
): Promise<void> {
  const user = userEvent.setup();
  const defineWords = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  try {
    const chevron = view.getByRole("button", { name: "More actions" });
    act(() => chevron.focus());
    const range = document.createRange();
    range.setStart(from, 0);
    range.setEnd(to, offset);
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    await user.click(chevron);
    expect(
      within(document.body).getByRole("menuitem", { name: "Define selected words" })
    ).toHaveAttribute("aria-disabled", "false");
    await user.keyboard("{Escape}");
    await user.keyboard("d");
    expect(defineWords).toHaveBeenCalledTimes(1);
  } finally {
    window.getSelection()?.removeAllRanges();
    defineWords.mockRestore();
  }
}

test("Define is offered over a selection from an open ask's question into its first option when its thread has no replies", async () => {
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={openQuestion} initialThread={thread(openQuestion, [])} />
    </KeymapProvider>
  );
  try {
    const question = await view.findByText(openQuestion.question);
    const threadElement = view.getByTestId("thread-ask-1");
    const option = view.getByText("Ship");
    expect(precedes(question, option)).toBe(true);
    expect(precedes(option, threadElement)).toBe(true);
    await expectDefineOffered(view, question, option, option.childNodes.length);
  } finally {
    view.unmount();
  }
});

test("Define is offered over a triple-click on an open ask's question whose range ends at offset 0 of its first reply's paragraph", async () => {
  const replies = [
    askReply("reply-1", "2026-10-08T01:00:00Z"),
    askReply("reply-2", "2026-10-08T02:00:00Z"),
  ];
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={openQuestion} initialThread={{ ...thread(openQuestion), replies }} />
    </KeymapProvider>
  );
  try {
    const question = await view.findByText(openQuestion.question);
    const paragraph = await view.findByText("Reply reply-1");
    expect(paragraph.tagName).toBe("P");
    expect(paragraph.closest("[data-reply]")).not.toBeNull();
    expect(view.queryByRole("button", { name: /earlier repl/ })).toBeNull();
    expect(precedes(question, paragraph)).toBe(true);
    await expectDefineOffered(view, question, paragraph, 0);
  } finally {
    view.unmount();
  }
});

test("an unread reply is never folded away", async () => {
  const screen = installIntersectionObserver();
  const ask = answeredAsk();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  seedUnread(queryClient, { issue: "CORE-1" }, []);
  queryClient.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, {
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [replyRow(ask.id, { kind: "ask", read_through: "2026-10-08T01:00:00Z" })],
    total: 1,
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={ask} initialThread={{ ...thread(ask), replies: FOUR_REPLIES }} markRead />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const threadElement = await view.findByTestId("thread-ask-1");
    await waitFor(() =>
      expect(threadReplyBodies(threadElement)).toEqual([
        "Reply reply-2",
        "Reply reply-3",
        "Reply reply-4",
      ])
    );
    expect(view.getByRole("button", { name: "Show 1 earlier reply" })).toBeTruthy();
  } finally {
    view.unmount();
    screen.restore();
  }
});

test("a reply that is nothing but a reference shows its card", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "The other issue",
  });
  const ask = answeredAsk();
  const link = { ...askReply("reply-1", "2026-10-08T03:00:00Z"), body: "dispatch://CORE-2" };
  const { view } = renderCard(
    <AskCard ask={ask} initialThread={{ ...thread(ask), replies: [link] }} />
  );

  try {
    const reply = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>("[data-reply]");
      if (found === null) throw new Error("the reply has not rendered");
      return found;
    });
    const cards = await within(reply).findByRole("region", { name: "References" });
    expect(
      within(cards)
        .getByRole("link", { name: /The other issue/ })
        .getAttribute("href")
    ).toBe("/issues/CORE-2");
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

const planner = plannerAgent({
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  roles: [],
  session_id: "A",
});

const PLANNER_MENTION = "[@Planner](dispatch://agent/A)";

async function pickPlanner(view: RenderResult, field: HTMLTextAreaElement, prefix: string) {
  const user = userEvent.setup();
  await user.click(field);
  await user.clear(field);
  await user.paste(`${prefix}@`);
  await user.click(await view.findByRole("option", { name: /^Planner\b/ }));
  await waitFor(() => expect(field.value).toBe(`${prefix}${PLANNER_MENTION}`));
}

test("the answer box lists the session a pick names, and Answer sends the reference in its text", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([planner]);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    issueCollaborators()
  );
  const open = answeredAsk({ answer: null, options: [], state: "open" });
  const sent: AnswerAskInput[] = [];
  answerAskAnswers().mockImplementation(async (_id, input) => {
    sent.push(input);
    return open;
  });
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);

  try {
    const field = (await view.findByLabelText("Your answer")) as HTMLTextAreaElement;
    await pickPlanner(view, field, "Over to ");
    expect((await view.findByRole("list", { name: "Mention targets" })).textContent).toContain(
      "session:A"
    );
    await userEvent.setup().click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() =>
      expect(sent).toEqual([
        { expected_edited_at: null, selected: [], text: `Over to ${PLANNER_MENTION}` },
      ])
    );
  } finally {
    view.unmount();
    listAgents.mockRestore();
    listUsers.mockRestore();
    getArchitecture.mockRestore();
    getIssueCollaborators.mockRestore();
  }
});

test("Answer sends a text that opens with indented code with its indent, and whitespace alone sends nothing", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, options: [], state: "open" });
  const sent: AnswerAskInput[] = [];
  answerAskAnswers().mockImplementation(async (_id, input) => {
    sent.push(input);
    return open;
  });
  const { view } = renderCard(<AskCard ask={open} initialThread={thread(open, [])} />);
  try {
    const field = (await view.findByLabelText("Your answer")) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste(" \n\t\n ");
    await user.click(view.getByRole("button", { name: "Answer" }));
    await user.clear(field);
    await user.paste("\n    code\n1) b  \n");
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() =>
      expect(sent).toEqual([
        { expected_edited_at: null, selected: [], text: "\n    code\n1) b  \n" },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("an answer to an ask block outside an Inbox hands the focus to the form's nearest focusable ancestor, as before", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const open = answeredAsk({ answer: null, state: "open" });
  answerAskAnswers().mockReturnValue(out.promise);
  const { view } = renderCard(
    <div data-testid="document-ask-block" tabIndex={-1}>
      <AskCard
        ask={open}
        frame="block"
        getAskThread={async () => thread(open)}
        initialThread={thread(open)}
        onAnswered={() => {}}
      />
    </div>
  );
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    const send = view.getByRole("button", { name: "Answer" });
    await user.click(send);
    await act(async () => out.resolve(answeredAsk()));
    await waitFor(() => expect(send).not.toBeInTheDocument());
    expect(view.getByTestId("document-ask-block")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("keyboard Send from a decision option outside Inbox hands focus back to its block", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const open = answeredAsk({ answer: null, state: "open" });
  const send = answerAskAnswers().mockReturnValue(out.promise);
  const { view } = renderCard(
    <KeymapProvider>
      <div data-testid="document-ask-block" tabIndex={-1}>
        <AskCard
          ask={open}
          frame="block"
          getAskThread={async () => thread(open)}
          initialThread={thread(open)}
          onAnswered={() => {}}
        />
      </div>
    </KeymapProvider>
  );
  try {
    const choice = await view.findByRole("radio", { name: "Ship" });
    await user.click(choice);
    expect(choice).toHaveFocus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
    await act(async () => out.resolve(answeredAsk()));
    await waitFor(() => expect(choice).not.toBeInTheDocument());
    expect(view.getByTestId("document-ask-block")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Ask back instead outside an Inbox, pressed by the reader, hands the focus to the form's nearest focusable ancestor once their question back lands", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, options: [], state: "open" });
  const sent: [string, CreateCommentInput][] = [];
  recordReplies(sent);
  const { view } = renderCard(
    <main data-testid="main-content" tabIndex={-1}>
      <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
    </main>
  );
  try {
    await user.click(await view.findByLabelText("Your answer"));
    await user.paste("How does this fit our release plan?");
    await user.click(view.getByRole("button", { name: "Answer" }));
    const instead = await view.findByRole("button", { name: "Ask back instead" });
    expect(instead).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(instead).not.toBeInTheDocument());
    expect(sent).toHaveLength(1);
    expect(view.getByTestId("main-content")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("b on Ask back instead keeps focus until the question lands, then hands it to the ancestor", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, options: [], state: "open" });
  const out = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockReturnValue(out.promise);
  const { view } = renderCard(
    <KeymapProvider>
      <div data-testid="ancestor" tabIndex={-1}>
        <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
      </div>
    </KeymapProvider>
  );
  try {
    await user.click(await view.findByLabelText("Your answer"));
    await user.paste("How does this fit our release plan?");
    await user.click(view.getByRole("button", { name: "Answer" }));
    const instead = await view.findByRole("button", { name: "Ask back instead" });
    expect(instead).toHaveFocus();
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(instead).toHaveTextContent("Sending…"));
    expect(instead).toHaveFocus();
    await act(async () => out.resolve(askReply("reply-1", "2026-10-08T04:00:00Z")));
    await waitFor(() => expect(instead).not.toBeInTheDocument());
    expect(view.getByTestId("ancestor")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

const ASKED_BACK = "How does this fit our release plan?";

function askBackCard(open: Ask): ReactNode {
  return (
    <KeymapProvider>
      <div data-testid="ancestor" tabIndex={-1}>
        <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
      </div>
    </KeymapProvider>
  );
}

async function undoesTo(user: UserEvent, box: HTMLTextAreaElement): Promise<string> {
  await user.click(box);
  await user.keyboard("{Control>}z{/Control}");
  return box.value;
}

test("signed in, b on Ask back instead closes the choice once the question lands, hands the focus to the ancestor, and undo brings nothing back", async () => {
  answerDraftsSignedIn("alice");
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, options: [], state: "open" });
  const out = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockReturnValue(out.promise);
  const client = signedInClient();
  const { view } = renderCard(askBackCard(open), client);
  try {
    await user.click(await view.findByLabelText("Your answer"));
    await user.paste(ASKED_BACK);
    await user.click(view.getByRole("button", { name: "Answer" }));
    const instead = await view.findByRole("button", { name: "Ask back instead" });
    expect(instead).toHaveFocus();
    await user.keyboard("b");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await act(async () => out.resolve(askReply("reply-1", "2026-10-08T04:00:00Z")));
    await waitFor(() => expect(instead).not.toBeInTheDocument());
    expect(view.getByTestId("ancestor")).toHaveFocus();
    const box = view.getByLabelText("Your answer") as HTMLTextAreaElement;
    expect(box).toHaveValue("");
    expect(await undoesTo(user, box)).toBe("");
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
  }
});

const FOOT_REPLIES = [
  {
    box: (container: HTMLElement) => within(container).findByRole("textbox", NOTE),
    card: (open: Ask) => approvalNoteCard(open, () => {}),
    name: "an approval's Reply",
    open: () => approvalAsk(),
    send: async (user: UserEvent, container: HTMLElement) => {
      await user.click(within(container).getByRole("button", { name: "Reply" }));
    },
  },
  {
    box: (container: HTMLElement) => within(container).findByLabelText("Your answer"),
    card: askBackCard,
    name: "an ask back by b",
    open: () => answeredAsk({ answer: null, options: [], state: "open" }),
    send: async (user: UserEvent, container: HTMLElement) => {
      act(() => within(container).getByRole("button", { name: "Answer" }).focus());
      await user.keyboard("b");
    },
  },
] as const;

for (const surface of FOOT_REPLIES) {
  test(`signed in, ${surface.name} that lands empties the box, and undo brings nothing back`, async () => {
    answerDraftsSignedIn("alice");
    const user = userEvent.setup();
    const open = surface.open();
    const out = Promise.withResolvers<Comment>();
    const posted = answerIssueComments().mockReturnValue(out.promise);
    const client = signedInClient();
    const { view } = renderCard(surface.card(open), client);
    try {
      const box = (await surface.box(view.container)) as HTMLTextAreaElement;
      await user.click(box);
      await user.paste(ASKED_BACK);
      await surface.send(user, view.container);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      await act(async () => out.resolve(askReply("reply-1", "2026-10-08T04:00:00Z")));
      await waitFor(() => expect(box).toHaveValue(""));
      await afterFrameAndTasks();
      expect(answerDraft(open.id)).toBe("");
      expect(await undoesTo(user, box)).toBe("");
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
    }
  });

  test(`signed in, words changed after a refusal stay with their undo when ${surface.name} lands`, async () => {
    answerDraftsSignedIn("alice");
    const user = userEvent.setup();
    const open = surface.open();
    const landed = Promise.withResolvers<Comment>();
    const posted = answerIssueComments()
      .mockRejectedValueOnce(new ApiError(409, { error: "Dispatch refused this reply." }))
      .mockReturnValue(landed.promise);
    const client = signedInClient();
    const { view } = renderCard(surface.card(open), client);
    const scope = within(view.container);
    const changed = `${ASKED_BACK} Before Friday.`;
    try {
      const box = (await surface.box(view.container)) as HTMLTextAreaElement;
      await user.click(box);
      await user.paste(ASKED_BACK);
      await surface.send(user, view.container);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      await scope.findByRole("alert");
      await user.click(box);
      box.setSelectionRange(box.value.length, box.value.length);
      await user.paste(" Before Friday.");
      expect(box).toHaveValue(changed);
      await user.click(within(scope.getByRole("alert")).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls.at(-1)?.[1]).toEqual({ ask_id: open.id, body: ASKED_BACK });
      await act(async () => landed.resolve(askReply("reply-1", "2026-10-08T04:00:00Z")));
      await waitFor(() => expect(scope.queryByText(/Sending|Replying/)).toBeNull());
      await afterFrameAndTasks();
      expect(box).toHaveValue(changed);
      expect(answerDraft(open.id)).toBe(changed);
      expect(await undoesTo(user, box)).toBe(ASKED_BACK);
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
    }
  });
}

test("an answer outside an Inbox that lands with no answer to give lands the focus as the ask is read again, and a later close of the form drawn again leaves it on the body", async () => {
  const user = userEvent.setup();
  const open = answeredAsk({ answer: null, state: "open" });
  let served = thread(open);
  answerAskAnswers().mockImplementation(async () => {
    served = thread(answeredAsk());
    throw new ApiError(409, { code: "KEY_COMMITTED", error: "made" });
  });
  const { queryClient, view } = renderCard(
    <main data-testid="main-content" tabIndex={-1}>
      <AskCard ask={open} getAskThread={async () => served} initialThread={thread(open)} />
    </main>
  );
  const readAgain = (now: Ask) =>
    act(async () => {
      served = thread(now);
      await queryClient.refetchQueries({ queryKey: ["ask-thread", open.id] });
    });
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(view.queryByRole("button", { name: "Answer" })).toBeNull());
    expect(
      document.activeElement,
      "the form the reader's own answer closed left the focus off its nearest focusable ancestor"
    ).toBe(view.getByTestId("main-content"));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    await readAgain(open);
    const again = await view.findByRole("button", { name: "Answer" });
    act(() => again.focus());
    await readAgain(
      answeredAsk({
        answer: { at: "2026-10-08T03:00:00Z", selected: ["Hold"], text: null, user: "bob" },
      })
    );
    await waitFor(() => expect(again).not.toBeInTheDocument());
    expect(
      document.activeElement,
      "a close of the form drawn again took the focus by the spent answer"
    ).toBe(document.body);
  } finally {
    view.unmount();
  }
});

const APPROVAL_NOTE = "Approved with a note for the release.";

const NOTE_DOCUMENTS = [
  {
    artifact: noteDocument("ask-a"),
    document: { artifact_id: "artifact-1", name: "spec.md", requested_version: 12, version: 12 },
    state: "awaiting" as const,
  },
];

function noteDocument(askId: string): Artifact {
  return {
    approval: { ask_id: askId, carries_version: null, latest_version: 12, state: "awaiting" },
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec-md",
    session_id: null,
    slug: "spec-md",
    versions: [],
  };
}

function NoteWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

type FootDocuments = Parameters<typeof ApprovalRequestReview>[0]["documents"];

const APPROVED_DOCUMENTS: FootDocuments = [
  {
    artifact: noteDocument("ask-a"),
    document: { artifact_id: "artifact-1", name: "spec.md", requested_version: 12, version: 12 },
    state: "approved",
  },
];

const STORED_PICK = { held: false, other: false, selected: ["Approve"] };

function approvalNoteCard(
  ask: Ask,
  onAnswered: () => void,
  {
    approvalAwaits,
    documents = NOTE_DOCUMENTS,
  }: { approvalAwaits?: boolean; documents?: FootDocuments } = {}
): ReactNode {
  return (
    <NoteWrites>
      <AskCard
        approvalAwaits={approvalAwaits}
        approvalFoot={({ held, note }) => (
          <ApprovalRequestReview
            artifact={noteDocument(ask.id)}
            ask={ask as unknown as InboxRow}
            documents={documents}
            held={held}
            note={note}
            onAnswered={onAnswered}
          />
        )}
        ask={ask}
        documents={null}
        getAskThread={async () => thread(ask)}
        headFrame={AskCardHeadFrame}
        head={{
          issue: { status: "in_progress", title: "Ledger cluster move" },
          priority: { priority: null, priority_from: null, resolved_priority: null },
        }}
        initialThread={thread(ask)}
      />
    </NoteWrites>
  );
}

test("an approval sent with a note leaves no unsent copy of the note once the card draws it answered", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-approved-note" };
  const answered: Ask = {
    ...open,
    answer: {
      at: "2026-10-09T01:00:00Z",
      selected: ["Approve"],
      text: APPROVAL_NOTE,
      user: "alice",
    },
    state: "answered",
  };
  const answer = answerAskAnswers().mockResolvedValue(answered);
  const read = spyOn(api, "getAsk").mockResolvedValue(thread(answered));
  let landed = false;
  const drawn = renderCard(
    approvalNoteCard(open, () => {
      landed = true;
    })
  );
  const scope = within(drawn.view.container);
  try {
    await user.type(await scope.findByRole("textbox", NOTE), APPROVAL_NOTE);
    await user.click(scope.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(landed).toBe(true));
    expect(answer.mock.calls.at(-1)?.[1]).toMatchObject({
      selected: ["Approve"],
      text: APPROVAL_NOTE,
    });
    drawn.rerender(approvalNoteCard(answered, () => {}));
    expect(await scope.findByText(APPROVAL_NOTE)).toBeInTheDocument();
    expect(drawn.view.container.querySelector('[data-ask-result="approved"]')).not.toBeNull();
    expect(answerDraft(open.id)).toBe("");
    expect(scope.queryByTestId("ask-unsent-answer")).not.toBeInTheDocument();
  } finally {
    drawn.view.unmount();
    read.mockRestore();
  }
});

test("an approval Dispatch refused keeps its note in the box", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-refused-note" };
  const answer = answerAskAnswers().mockRejectedValue(
    new ApiError(400, { error: "Dispatch refused this approval." })
  );
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  try {
    const box = await scope.findByRole("textbox", NOTE);
    await user.type(box, APPROVAL_NOTE);
    await user.click(scope.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    expect(await scope.findByText("Dispatch refused this approval.")).toBeInTheDocument();
    expect(answerDraft(open.id)).toBe(APPROVAL_NOTE);
    expect(scope.getByRole("textbox", NOTE)).toHaveValue(APPROVAL_NOTE);
  } finally {
    drawn.view.unmount();
  }
});

for (const place of ["the send button", "the box the reader moved to"] as const) {
  test(`a broken statement's refusal of the foot's Approve leaves the focus on ${place}`, async () => {
    const user = userEvent.setup();
    const open = { ...approvalAsk(), id: `ask-refused-form-${place}` };
    const refused = Promise.withResolvers<Ask>();
    const answer = answerAskAnswers().mockReturnValue(refused.promise);
    const drawn = renderCard(approvalNoteCard(open, () => {}));
    const scope = within(drawn.view.container);
    try {
      const box = await scope.findByRole("textbox", NOTE);
      await user.click(scope.getByRole("button", { name: "Approve" }));
      await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
      if (place === "the box the reader moved to") await user.click(box);
      await act(async () => refused.reject(specFormRefusal()));
      const send = await scope.findByRole("button", { name: "Send request for changes" });
      const reason = scope.getByRole("textbox", { name: "Reason (required)" });
      expect(reason).toHaveValue(specFormRefusalBody.changes_reason);
      await afterFrameAndTasks();
      expect(place === "the send button" ? send : reason).toHaveFocus();
    } finally {
      drawn.view.unmount();
    }
  });
}

test("a broken statement's refusal of the foot's kept approval, sent again with Retry, moves the focus to the send button", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = { ...approvalAsk(), id: "ask-refused-kept-form" };
  const answer = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    about: formRefusalVersionsOf(open),
    label: "Approval of spec.md",
    request: answerAskRequest(open.id, {
      expected_edited_at: open.edited_at,
      selected: ["Approve"],
    }),
    subject: `approval:${open.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  const drawn = renderCard(
    approvalNoteCard(open, () => {}),
    client
  );
  const scope = within(drawn.view.container);
  try {
    const retry = await scope.findByRole("button", { name: "Retry" });
    answer.mockRejectedValue(specFormRefusal());
    await user.click(retry);
    await tick(0);
    const send = await scope.findByRole("button", { name: "Send request for changes" });
    await waitFor(() => expect(send).toHaveFocus());
  } finally {
    drawn.view.unmount();
    writes.clear();
    realClock();
  }
});

test("Cancel after a refused Retry of a kept request for changes takes its error away and keeps the reason", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = { ...approvalAsk(), id: "ask-refused-kept-changes" };
  const reason = "Step 4 needs the staging number.";
  const answer = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Answer to “Approve spec.md?”",
    request: answerAskRequest(open.id, {
      expected_edited_at: open.edited_at,
      selected: ["Request changes"],
      text: reason,
    }),
    subject: `answer:${open.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  setAnswerPick(open.id, { held: false, other: false, selected: ["Request changes"] });
  const drawn = renderCard(
    approvalNoteCard(open, () => {}),
    client
  );
  const scope = within(drawn.view.container);
  try {
    await user.type(await scope.findByRole("textbox", { name: "Reason (required)" }), reason);
    answer.mockRejectedValue(new ApiError(403, { code: "FORBIDDEN", error: "Not a reviewer." }));
    await user.click(await scope.findByRole("button", { name: "Retry" }));
    await tick(0);
    expect(await scope.findByRole("alert")).toBeInTheDocument();
    await user.click(scope.getByRole("button", { name: "Cancel" }));
    await tick(0);
    expect(await scope.findByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(scope.queryByRole("alert")).toBeNull();
    expect(answerDraft(open.id)).toBe(reason);
  } finally {
    drawn.view.unmount();
    writes.clear();
    realClock();
  }
});

test("Ctrl+Enter in an approval's note box replies, and sends no approval, while a pick the foot never drew is stored", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-stored-pick-key" };
  const answer = answerAskAnswers().mockImplementation(() => Promise.withResolvers<Ask>().promise);
  const posted = answerIssueComments().mockResolvedValue({} as Comment);
  setAnswerPick(open.id, STORED_PICK);
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  try {
    await user.type(await scope.findByRole("textbox", NOTE), APPROVAL_NOTE);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: APPROVAL_NOTE });
  } finally {
    drawn.view.unmount();
  }
});

test("an approval that no longer awaits review keeps its Reply while a pick the foot never drew is stored", async () => {
  const open = { ...approvalAsk(earlierApproval), id: "ask-stored-pick-reply" };
  setAnswerPick(open.id, STORED_PICK);
  const drawn = renderCard(
    approvalNoteCard(open, () => {}, { approvalAwaits: false, documents: APPROVED_DOCUMENTS })
  );
  const scope = within(drawn.view.container);
  try {
    expect(await scope.findByRole("textbox", NOTE)).toBeInTheDocument();
    expect(scope.getByRole("button", { name: "Reply" })).toBeInTheDocument();
    expect(scope.queryByRole("button", { name: "Approve" })).toBeNull();
  } finally {
    drawn.view.unmount();
  }
});

test("an approval that no longer awaits review draws its foot as if nothing were picked while a stored Request changes pick is kept", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(earlierApproval), id: "ask-stored-changes-reply" };
  const answer = answerAskAnswers().mockImplementation(() => Promise.withResolvers<Ask>().promise);
  const posted = answerIssueComments().mockResolvedValue({} as Comment);
  setAnswerPick(open.id, { held: false, other: false, selected: ["Request changes"] });
  const drawn = renderCard(
    approvalNoteCard(open, () => {}, { approvalAwaits: false, documents: APPROVED_DOCUMENTS })
  );
  const scope = within(drawn.view.container);
  try {
    const box = await scope.findByRole("textbox", NOTE);
    expect(scope.getByRole("button", { name: "Reply" })).toBeInTheDocument();
    expect(scope.getByRole("button", { name: "More actions" })).toBeInTheDocument();
    expect(scope.queryByRole("button", { name: "Send request for changes" })).toBeNull();
    expect(scope.queryByRole("button", { name: "Cancel" })).toBeNull();
    await user.type(box, APPROVAL_NOTE);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: open.id, body: APPROVAL_NOTE });
  } finally {
    drawn.view.unmount();
  }
});

test("the approval's foot holds Approve while the reply it sent is out", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-reply-holds-approve" };
  const answer = answerAskAnswers();
  const posted = answerIssueComments().mockImplementation(
    () => Promise.withResolvers<Comment>().promise
  );
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  try {
    await user.type(await scope.findByRole("textbox", NOTE), APPROVAL_NOTE);
    await user.click(scope.getByRole("button", { name: "Reply" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    const approve = scope.getByRole("button", { name: "Approve" });
    expect(approve).toHaveAttribute("aria-disabled", "true");
    await user.click(approve);
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();
  } finally {
    drawn.view.unmount();
  }
});

for (const edited of [true, false]) {
  test(`a refused reply to an approval, sent again with Retry ${edited ? "after the reader changed the box" : "with the box unchanged"}, ${edited ? "leaves the new words and the caret" : "empties the box"}`, async () => {
    const user = userEvent.setup();
    const open = { ...approvalAsk(), id: `ask-reply-retry-${edited ? "edited" : "same"}` };
    const sent = "Who signs off on the rollback?";
    const typed = "The rollback has an owner now.";
    const landed = Promise.withResolvers<Comment>();
    const posted = answerIssueComments()
      .mockRejectedValueOnce(new ApiError(409, { error: "Dispatch refused this reply." }))
      .mockReturnValue(landed.promise);
    const drawn = renderCard(approvalNoteCard(open, () => {}));
    const scope = within(drawn.view.container);
    try {
      const box = (await scope.findByRole("textbox", NOTE)) as HTMLTextAreaElement;
      await user.type(box, sent);
      await user.click(scope.getByRole("button", { name: "Reply" }));
      const alert = await scope.findByRole("alert");
      expect(alert).toHaveTextContent("Dispatch refused this reply.");
      if (edited) {
        await user.clear(box);
        await user.type(box, typed);
        box.setSelectionRange(4, 4);
      }
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({ ask_id: open.id, body: sent });
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() => expect(scope.queryByRole("alert")).toBeNull());
      await afterFrameAndTasks();
      expect(posted).toHaveBeenCalledTimes(2);
      expect(box).toHaveValue(edited ? typed : "");
      expect(answerDraft(open.id)).toBe(edited ? typed : "");
      if (edited) expect([box.selectionStart, box.selectionEnd]).toEqual([4, 4]);
    } finally {
      drawn.view.unmount();
    }
  });
}

for (const edited of [true, false]) {
  test(`a refused request for changes, sent again with Retry ${edited ? "after the reader changed the reason, keeps the new reason" : "with the reason unchanged, empties the reason"}`, async () => {
    const user = userEvent.setup();
    const open = { ...approvalAsk(), id: `ask-changes-retry-${edited ? "edited" : "same"}` };
    const sent = "Step 4 needs the staging number.";
    const typed = "Step 5 needs the rollback owner.";
    const landed = Promise.withResolvers<Ask>();
    const answer = answerAskAnswers()
      .mockRejectedValueOnce(new ApiError(409, { error: "Dispatch refused this answer." }))
      .mockReturnValue(landed.promise);
    const drawn = renderCard(approvalNoteCard(open, () => {}));
    const scope = within(drawn.view.container);
    try {
      await user.click(await scope.findByRole("button", { name: "Request changes" }));
      const box = (await scope.findByRole("textbox", {
        name: "Reason (required)",
      })) as HTMLTextAreaElement;
      await user.type(box, sent);
      await user.click(scope.getByRole("button", { name: "Send request for changes" }));
      const alert = await scope.findByRole("alert");
      expect(alert).toHaveTextContent("Dispatch refused this answer.");
      if (edited) {
        await user.clear(box);
        await user.type(box, typed);
      }
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(answer).toHaveBeenCalledTimes(2));
      expect(answer.mock.calls[1]?.[1]).toMatchObject({
        selected: ["Request changes"],
        text: sent,
      });
      await act(async () =>
        landed.resolve({
          ...open,
          answer: {
            at: "2026-10-08T01:00:00Z",
            selected: ["Request changes"],
            text: sent,
            user: "alice",
          },
          state: "answered",
        })
      );
      await waitFor(() => expect(scope.queryByRole("alert")).toBeNull());
      await afterFrameAndTasks();
      expect(answer).toHaveBeenCalledTimes(2);
      expect(answerDraft(open.id)).toBe(edited ? typed : "");
      if (edited) {
        const unsent = scope.getByTestId("ask-unsent-answer");
        expect(unsent).toHaveTextContent(typed);
        expect(unsent).toHaveTextContent(ASK_CARD_WORDS.unsent_after_answer);
      } else expect(scope.queryByTestId("ask-unsent-answer")).toBeNull();
    } finally {
      drawn.view.unmount();
    }
  });
}

for (const note of ["", "Looks right to me."]) {
  test(`a reply typed in an open approval's own reply box before its foot took replies shows in the foot's box${note === "" ? "" : ", after the note"}`, async () => {
    const open = { ...approvalAsk(), id: `ask-stranded-reply-${note === "" ? "alone" : "note"}` };
    const reply = "Who signs off on the rollback?";
    setReplyDraft(open.id, { text: reply, writtenSettled: false });
    if (note !== "") setAnswerDraft(open.id, note);
    const drawn = renderCard(approvalNoteCard(open, () => {}));
    const scope = within(drawn.view.container);
    try {
      const kept = note === "" ? reply : `${note}\n\n${reply}`;
      expect(await scope.findByRole("textbox", NOTE)).toHaveValue(kept);
      expect(answerDraft(open.id)).toBe(kept);
      expect(replyDraft(open.id)).toBe("");
    } finally {
      drawn.view.unmount();
    }
  });
}

test("a reply typed in an open approval's own reply box, too long to keep together with the note in the foot's box, stays kept over a reload and moves into the box once it has room", async () => {
  answerDraftsSignedIn("alice");
  replyDraftsSignedIn("alice");
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-stranded-reply-long" };
  const note = "The note runs long. ".repeat(2_000).trim();
  const reply = "The reply runs long. ".repeat(1_500).trim();
  setReplyDraft(open.id, { text: reply, writtenSettled: false });
  setAnswerDraft(open.id, note);
  const first = renderCard(approvalNoteCard(open, () => {}));
  try {
    await within(first.view.container).findByRole("textbox", NOTE);
    await afterFrameAndTasks();
  } finally {
    first.view.unmount();
  }

  reloadAnswerDrafts();
  reloadReplyDrafts();
  answerDraftsSignedIn("alice");
  replyDraftsSignedIn("alice");
  expect(answerDraft(open.id)).toBe(note);
  expect(replyDraft(open.id)).toBe(reply);

  const again = renderCard(approvalNoteCard(open, () => {}));
  try {
    const box = await within(again.view.container).findByRole("textbox", NOTE);
    expect(box).toHaveValue(note);
    await user.clear(box);
    await waitFor(() => expect(box).toHaveValue(reply));
    expect(replyDraft(open.id)).toBe("");
  } finally {
    again.view.unmount();
  }
});

test("the approval's foot holds Approve while a picture pasted into the note uploads, takes no click like the one on it while held as it frees, and Enter sends the note with it", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-upload-holds-approve" };
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const answer = answerAskAnswers().mockResolvedValue({ ...open, state: "answered" });
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  try {
    const box = (await scope.findByRole("textbox", NOTE)) as HTMLTextAreaElement;
    await user.click(box);
    await user.paste(APPROVAL_NOTE);
    fireEvent.paste(box, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await scope.findByText("Uploading file…");
    const approve = scope.getByRole("button", { name: "Approve" });
    expect(approve).toHaveAttribute("aria-disabled", "true");
    await user.click(approve);
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();

    land();
    const withPicture = `${APPROVAL_NOTE} ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)`;
    await waitFor(() => expect(box.value).toBe(withPicture));
    await user.click(scope.getByRole("button", { name: "Approve" }));
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    expect(answer.mock.calls[0]?.[1]).toMatchObject({
      selected: ["Approve"],
      text: withPicture,
    });
  } finally {
    drawn.view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("the approval's foot holds Send request for changes while a picture pasted into the reason uploads, then sends the reason with it", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-upload-holds-changes" };
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const answer = answerAskAnswers().mockResolvedValue({ ...open, state: "answered" });
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  const reason = "Step 4 needs the staging number.";
  try {
    await user.click(await scope.findByRole("button", { name: "Request changes" }));
    const box = (await scope.findByRole("textbox", {
      name: "Reason (required)",
    })) as HTMLTextAreaElement;
    await user.click(box);
    await user.paste(reason);
    fireEvent.paste(box, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await scope.findByText("Uploading file…");
    const send = scope.getByRole("button", { name: "Send request for changes" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    await user.click(send);
    act(() => send.focus());
    await user.keyboard("{Enter}");
    act(() => send.closest("form")?.requestSubmit());
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();

    land();
    const withPicture = `${reason} ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)`;
    await waitFor(() => expect(box.value).toBe(withPicture));
    expect(send).not.toHaveAttribute("aria-disabled");
    await user.click(send);
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    expect(answer.mock.calls[0]?.[1]).toMatchObject({
      selected: ["Request changes"],
      text: withPicture,
    });
  } finally {
    drawn.view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("Send request for changes stays held for a picture that still uploads after the reader left the item and came back", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-upload-held-on-return" };
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const answer = answerAskAnswers().mockResolvedValue({ ...open, state: "answered" });
  const first = renderCard(approvalNoteCard(open, () => {}));
  const reason = "Step 4 needs the staging number.";
  let again: DrawnCard | undefined;
  try {
    const scope = within(first.view.container);
    await user.click(await scope.findByRole("button", { name: "Request changes" }));
    const box = await scope.findByRole("textbox", { name: "Reason (required)" });
    await user.click(box);
    await user.paste(reason);
    fireEvent.paste(box, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await scope.findByText("Uploading file…");
    first.view.unmount();

    again = renderCard(
      approvalNoteCard(open, () => {}),
      first.queryClient
    );
    const back = within(again.view.container);
    const send = await back.findByRole("button", { name: "Send request for changes" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    await user.click(send);
    act(() => send.closest("form")?.requestSubmit());
    await afterFrameAndTasks();
    expect(answer).not.toHaveBeenCalled();

    land();
    const withPicture = `${reason} ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)`;
    const reasonBox = back.getByRole("textbox", { name: "Reason (required)" });
    await waitFor(() => expect(reasonBox).toHaveValue(withPicture));
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await user.click(send);
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    expect(answer.mock.calls[0]?.[1]).toMatchObject({
      selected: ["Request changes"],
      text: withPicture,
    });
  } finally {
    again?.view.unmount();
    land();
    uploadArtifact.mockRestore();
  }
});

test("Cancel of Request changes hands the focus back to Request changes and keeps the reason", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-cancel-changes" };
  const drawn = renderCard(paneCard(open));
  const scope = within(drawn.view.container);
  const reason = "Step 4 needs the staging number.";
  try {
    await user.click(await scope.findByRole("button", { name: "Request changes" }));
    const box = await scope.findByRole("textbox", { name: "Reason (required)" });
    await waitFor(() => expect(box).toHaveFocus());
    await user.type(box, reason);
    await user.tab();
    expect(scope.getByRole("button", { name: "Cancel" })).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(scope.queryByRole("button", { name: "Cancel" })).toBeNull());
    await afterFrameAndTasks();
    expect(scope.getByRole("button", { name: "Request changes" })).toHaveFocus();
    expect(answerDraft(open.id)).toBe(reason);
  } finally {
    drawn.view.unmount();
  }
});

test("Next change in the head's More closes the menu and hands the focus back to More", async () => {
  const user = userEvent.setup();
  let jumped = 0;
  const { view } = renderCard(
    <AskMoreMenu
      label="Approve spec.md"
      namesQuestion={false}
      onNextChange={() => {
        jumped += 1;
      }}
      openPage={undefined}
      reference={undefined}
      sessionAuthor={undefined}
    />
  );
  try {
    const more = view.getByRole("button", { name: "More" });
    await user.click(more);
    expect(within(document.body).getByRole("menuitem", { name: "Next change" })).toHaveFocus();
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(jumped).toBe(1);
    expect(within(document.body).queryByRole("menuitem", { name: "Next change" })).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the head's More is drawn while it holds the thread's own acts alone, so Pin in More is never cut off", async () => {
  const user = userEvent.setup();
  const { view } = renderCard(
    <HeadActsContext value={() => ({ pinned: false, toggle: () => {} })}>
      <AskMoreMenu
        acts="ask-1"
        label="Ship it?"
        namesQuestion={false}
        openPage={undefined}
        reference={undefined}
        sessionAuthor={undefined}
      />
    </HeadActsContext>
  );
  try {
    await user.click(view.getByRole("button", { name: "More" }));
    expect(within(document.body).getByRole("menuitem", { name: "Pin" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("Pin in the head's More pins nothing while the card still reads its question, and asks the card to say so", async () => {
  const user = userEvent.setup();
  const toggle = jest.fn();
  const press = jest.fn();
  const { view } = renderCard(
    <ReadHoldContext value={{ press, pressed: false }}>
      <HeadActsContext value={() => ({ pinned: false, toggle })}>
        <AskMoreMenu
          acts="ask-1"
          label="Ship it?"
          namesQuestion={false}
          openPage={undefined}
          reference={undefined}
          sessionAuthor={undefined}
        />
      </HeadActsContext>
    </ReadHoldContext>
  );
  try {
    await user.click(view.getByRole("button", { name: "More" }));
    await user.click(within(document.body).getByRole("menuitem", { name: "Pin" }));
    expect({ asked: press.mock.calls.length, pinned: toggle.mock.calls.length }).toEqual({
      asked: 1,
      pinned: 0,
    });
  } finally {
    view.unmount();
  }
});

test("More shuts when its last entry goes while it is open, so the next Escape reaches the page", async () => {
  const user = userEvent.setup();
  const pin: HeadActs = () => ({ pinned: false, toggle: () => {} });
  const drawn = (acts: HeadActs) => (
    <HeadActsContext value={acts}>
      <AskMoreMenu
        acts="ask-1"
        label="Ship it?"
        namesQuestion={false}
        openPage={undefined}
        reference={undefined}
        sessionAuthor={undefined}
      />
    </HeadActsContext>
  );
  const { rerender, view } = renderCard(drawn(pin));
  const heard = jest.fn();
  window.addEventListener("keydown", heard);
  try {
    await user.click(view.getByRole("button", { name: "More" }));
    expect(within(document.body).getByRole("menuitem", { name: "Pin" })).toBeTruthy();
    rerender(drawn(() => null));
    expect(view.queryByRole("button", { name: "More" })).toBeNull();
    await user.keyboard("{Escape}");
    expect(heard).toHaveBeenCalledTimes(1);
    rerender(drawn(pin));
    expect(within(document.body).queryByRole("menuitem", { name: "Pin" })).toBeNull();
  } finally {
    window.removeEventListener("keydown", heard);
    view.unmount();
  }
});

test("the head draws no More while it holds the thread's own acts alone and nothing gives an act", () => {
  const { view } = renderCard(
    <AskMoreMenu
      acts="ask-1"
      label="Ship it?"
      namesQuestion={false}
      openPage={undefined}
      reference={undefined}
      sessionAuthor={undefined}
    />
  );
  try {
    expect(view.queryByRole("button", { name: "More" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a copy in the head's More is said under the row pressed last, and only once its own answer is there", async () => {
  const user = userEvent.setup();
  const answers: (() => void)[] = [];
  const write = spyOn(navigator.clipboard, "writeText").mockImplementation(
    () => new Promise<void>((resolve) => answers.push(resolve))
  );
  const { view } = renderCard(
    <AskMoreMenu
      label="Ship it?"
      namesQuestion={false}
      openPage={undefined}
      reference={undefined}
      sessionAuthor={{ id: "planner", title: "planner" }}
    />
  );
  const page = within(document.body);
  const answer = async (press: number) => {
    await act(async () => answers[press]?.());
  };
  const marks = () =>
    page
      .getAllByRole("menuitem")
      .map((row) => row.querySelector("[data-icon]")?.getAttribute("data-icon"));
  try {
    await user.click(view.getByRole("button", { name: "More" }));
    const id = page.getByRole("menuitem", { name: "Copy session ID planner" });
    const title = page.getByRole("menuitem", { name: "Copy session title planner" });
    await user.click(id);
    await answer(0);
    expect(marks()).toEqual(["check", "copy"]);
    await user.click(title);
    expect(marks()).toEqual(["copy", "copy"]);
    await user.click(id);
    await answer(1);
    expect(marks()).toEqual(["copy", "copy"]);
    await answer(2);
    expect(marks()).toEqual(["check", "copy"]);
  } finally {
    write.mockRestore();
    view.unmount();
  }
});

test("Open page in the head's More opens an agent in the workspace from inside the card, and leaves a press with Ctrl to the browser", async () => {
  const user = userEvent.setup();
  const open = jest.fn((_session: string, _source: HTMLElement) => true);
  const { view } = renderCard(
    <AgentWorkspaceNavigation value={{ activeSession: null, open, shown: true }}>
      <AskMoreMenu
        label="Ship it?"
        namesQuestion={false}
        openPage="/agents/planner/live"
        reference={undefined}
        sessionAuthor={undefined}
      />
    </AgentWorkspaceNavigation>
  );
  const page = within(document.body);
  const kept = jest.fn((event: MouseEvent) => {
    const followed = !event.defaultPrevented;
    event.preventDefault();
    return followed;
  });
  window.addEventListener("click", kept);
  try {
    const more = view.getByRole("button", { name: "More" });
    await user.click(more);
    const row = page.getByRole("menuitem", { name: "Open page" });
    expect(row).toHaveAttribute("href", "/agents/planner/live");
    kept.mockClear();
    fireEvent.click(row, { ctrlKey: true });
    expect(open).not.toHaveBeenCalled();
    expect(kept.mock.results.map(({ value }) => value)).toEqual([true]);
    expect(page.queryByRole("menu")).toBeNull();
    await user.click(more);
    await user.click(page.getByRole("menuitem", { name: "Open page" }));
    expect(open.mock.calls.map(([session]) => session)).toEqual(["planner"]);
    expect(view.container).toContainElement(open.mock.calls[0]?.[1] ?? null);
    expect(page.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    window.removeEventListener("click", kept);
    view.unmount();
  }
});

for (const { outcome, tone, words, works } of [
  { outcome: "finished", tone: successText, words: "Copied", works: true },
  { outcome: "failed", tone: dangerText, words: "Copy failed - planner", works: false },
] as const) {
  test(`a ${outcome} copy is said in the head's More while it is open, and in the head once it is shut`, async () => {
    const user = userEvent.setup();
    const write = spyOn(navigator.clipboard, "writeText").mockImplementation(async () => {
      if (!works) throw new Error("Clipboard denied");
    });
    const { view } = renderCard(
      <AskMoreMenu
        label="Ship it?"
        namesQuestion={false}
        openPage={undefined}
        reference={undefined}
        sessionAuthor={{ id: "planner" }}
      />
    );
    const page = within(document.body);
    const inHead = () => within(view.container).queryByText(words, { ignore: "code" });
    const said = (place: HTMLElement) =>
      place.querySelector("[data-copy-status]")?.textContent ?? place.textContent;
    try {
      const more = view.getByRole("button", { name: "More" });
      const status = view.getByRole("status", { name: "Reference copy status" });
      await user.click(more);
      const row = page.getByRole("menuitem", { name: "Copy session ID planner" });
      expect(row).toHaveAttribute("title", "Copy session ID planner");
      await user.click(row);
      const menu = page.getByRole("menu", { name: "More" });
      await waitFor(() => expect(said(menu)).toBe(words));
      expect(row).toHaveFocus();
      expect(inHead()).toBeNull();
      expect(status).toBeEmptyDOMElement();
      await user.keyboard("{Escape}");
      expect(page.queryByRole("menu")).toBeNull();
      expect(more).toHaveFocus();
      expect(said(status)).toBe(words);
      const note = status.querySelector("[data-copy-status]");
      expect(note).toHaveClass("text-xs", "font-medium", tone);
      expect(note).not.toHaveClass("max-w-64");
    } finally {
      write.mockRestore();
      view.unmount();
    }
  });
}

test("a mark that leaves the head with the focus in it takes no focus when it is drawn again later", async () => {
  const user = userEvent.setup();
  const open = openAsk({ id: "ask-mark-back" });
  const card = (marks: boolean) => (
    <>
      <button type="button">Elsewhere</button>
      <AskCard
        ask={open}
        getAskThread={async () => thread(open)}
        headFrame={AskCardHeadFrame}
        head={{
          actions: {},
          issue: { status: "in_progress", title: "Ledger cluster move" },
          mark: marks ? { marked: false, onMark: () => {} } : undefined,
          priority: { priority: null, priority_from: null, resolved_priority: null },
        }}
        initialThread={thread(open)}
      />
    </>
  );
  const drawn = renderCard(card(true));
  try {
    const mark = drawn.view.getByRole("checkbox", { name: /^Select / });
    mark.focus();
    expect(mark).toHaveFocus();
    drawn.rerender(card(false));
    await afterFrameAndTasks();
    expect(drawn.view.queryByRole("checkbox", { name: /^Select / })).toBeNull();
    const elsewhere = drawn.view.getByRole("button", { name: "Elsewhere" });
    await user.click(elsewhere);
    expect(elsewhere).toHaveFocus();
    drawn.rerender(card(true));
    await afterFrameAndTasks();
    expect(drawn.view.getByRole("checkbox", { name: /^Select / })).toBeTruthy();
    expect(elsewhere, "the focus the reader moved since").toHaveFocus();
  } finally {
    drawn.view.unmount();
  }
});

test("Skip to the answer in the head's More closes the menu and hands the focus on to the answer's first option", async () => {
  const user = userEvent.setup();
  const open = openAsk({ id: "ask-skip-answer" });
  let skipped = 0;
  const { view } = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(open)}
      headFrame={AskCardHeadFrame}
      head={{
        actions: {
          onSkipToAnswer: () => {
            skipped += 1;
          },
        },
        issue: { status: "in_progress", title: "Ledger cluster move" },
        priority: { priority: null, priority_from: null, resolved_priority: null },
      }}
      initialThread={thread(open)}
    />
  );
  const scope = within(view.getByTestId("ask-ask-skip-answer"));
  try {
    const more = scope.getByRole("button", { name: /^More for / });
    await user.click(more);
    expect(
      within(document.body).getByRole("menuitem", { name: "Skip to the answer" })
    ).toHaveFocus();
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(skipped).toBe(1);
    expect(
      within(document.body).queryByRole("menuitem", { name: "Skip to the answer" })
    ).toBeNull();
    expect(scope.getByRole("radio", { name: /^Ship\b/ })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("an outline card draws no card frame, while a block keeps its own spacing", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const draw = (frame: "block" | "outline") =>
    renderCard(
      <AskCard
        ask={open}
        frame={frame}
        getAskThread={async () => thread(open)}
        initialThread={thread(open)}
        thread="collapsed"
      />
    ).view;
  for (const [frame, look] of [
    ["outline", "relative"],
    ["block", "relative mt-3"],
  ] as const) {
    const view = draw(frame);
    try {
      await view.findByRole("radio", { name: "Ship" });
      const card = view.container.querySelector(`[data-ask-card="${open.id}"]`);
      expect([frame, card?.className]).toEqual([frame, look]);
    } finally {
      view.unmount();
    }
  }
});

test("an outline card draws no thread of its own, open or answered, and keeps the field that asks back", async () => {
  const open = answeredAsk({ answer: null, state: "open" });
  const read = {
    ...thread(open),
    replies: [
      {
        anchor: null,
        ask_id: open.id,
        author: { id: "alice", kind: "user" as const },
        body: "An earlier reply on this question.",
        created_at: "2026-09-09T02:00:00Z",
        edited_at: null,
        id: "reply-outline-1",
        issue_key: "CORE-1",
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        suggestion: null,
        turn: null,
        ...commentDeliveryFields(),
      },
    ],
  };
  const draw = (frame: "card" | "outline") =>
    renderCard(
      <AskCard
        ask={open}
        frame={frame}
        getAskThread={async () => read}
        initialThread={read}
        thread="collapsed"
      />
    ).view;
  const card = draw("card");
  try {
    await card.findByRole("radio", { name: "Ship" });
    expect(
      card.container.querySelectorAll("[data-ask-answer-thread]").length,
      "a card of its own draws its thread, so this test can tell the two apart"
    ).toBe(1);
  } finally {
    card.unmount();
  }
  const outline = draw("outline");
  try {
    await outline.findByRole("radio", { name: "Ship" });
    expect(
      outline.container.querySelectorAll("[data-ask-answer-thread]").length,
      "the outline draws no thread: the rows under the question are the thread"
    ).toBe(0);
    expect(
      outline.queryByRole("textbox", { name: "Ask a question back" }) ??
        outline.queryByRole("textbox", { name: /answer/iu }),
      "the outline keeps the field a reply is written in"
    ).not.toBeNull();
  } finally {
    outline.unmount();
  }
});

for (const second of SECOND_PRESSES) {
  test(`Ctrl+Enter pressed twice ${second} on a picked option sends one answer`, async () => {
    const user = userEvent.setup();
    const open = answeredAsk({ answer: null, state: "open" });
    const send = answerAskAnswers().mockReturnValue(Promise.withResolvers<Ask>().promise);
    const { view } = renderCard(
      <KeymapProvider>
        <AskCard
          ask={open}
          frame="block"
          getAskThread={async () => thread(open)}
          initialThread={thread(open)}
          onAnswered={() => {}}
        />
      </KeymapProvider>
    );
    try {
      const choice = await view.findByRole("radio", { name: "Ship" });
      await user.click(choice);
      expect(choice).toHaveFocus();
      await pressSendTwice(user, choice, second, () => send.mock.calls.length);
      expect(send).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  });

  test(`Ctrl+Enter pressed twice ${second} in the answer box sends one answer`, async () => {
    const user = userEvent.setup();
    const open = answeredAsk({ answer: null, options: [], state: "open" });
    const send = answerAskAnswers().mockReturnValue(Promise.withResolvers<Ask>().promise);
    const { view } = renderCard(keyedCard(open));
    try {
      const box = await view.findByRole("textbox", { name: "Your answer" });
      await user.type(box, "Ship on Friday.");
      await pressSendTwice(user, box, second, () => send.mock.calls.length);
      expect(send).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  });

  test(`Ctrl+Enter pressed twice ${second} in an approval's note box sends one reply and no approval`, async () => {
    const user = userEvent.setup();
    const open = { ...approvalAsk(), id: `ask-note-twice-${SECOND_PRESSES.indexOf(second)}` };
    const answer = answerAskAnswers().mockReturnValue(Promise.withResolvers<Ask>().promise);
    const posted = answerIssueComments().mockReturnValue(Promise.withResolvers<Comment>().promise);
    const drawn = renderCard(approvalNoteCard(open, () => {}));
    const scope = within(drawn.view.container);
    try {
      const box = await scope.findByRole("textbox", NOTE);
      await user.type(box, APPROVAL_NOTE);
      await pressSendTwice(user, box, second, () => posted.mock.calls.length);
      expect({ approvals: answer.mock.calls.length, replies: posted.mock.calls.length }).toEqual({
        approvals: 0,
        replies: 1,
      });
    } finally {
      drawn.view.unmount();
    }
  });
}
