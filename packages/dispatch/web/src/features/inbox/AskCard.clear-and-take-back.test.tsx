import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { act, type RenderResult, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useMemo, useState } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { outlastTheWriteHold } from "../../__tests__/held-press";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import {
  answerAskAnswers,
  answerAskStates,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import type { Result } from "../../api/paths";
import type {
  Artifact,
  Ask,
  AskAnswer,
  AskRead,
  Comment,
  CreateCommentInput,
  InboxRow,
} from "../../api/types";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { ReadHoldContext } from "../writes/read-hold";
import { SECOND_PRESS_MS } from "../writes/second-press";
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
  firstAnswer,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  thread,
} from "./ask-card-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

function radio(view: RenderResult, name: string): HTMLInputElement {
  return view.getByRole("radio", { name }) as HTMLInputElement;
}

type AskWriteV2 = Result<"/api/v2/asks/{id}/state", "put">;

function askWritten(ask: Ask): AskWriteV2 {
  return {
    ...ask,
    document: null,
    issue: { assignee: "alice", key: "CORE-1", title: "Release planning" },
    kind: "question",
    last_reply: null,
    opened_event_id: ask.opened_event_id ?? 1,
    priority: null,
    ref: "dispatch://CORE-1/ask/ask-1",
    state: "open",
    urgency: "med",
    waiting_on: "human",
  };
}

test("Clear selection shows once an option is picked, and clears it back to no choice", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    const option = await view.findByRole("radio", { name: /Ship/ });
    const live = option.closest("fieldset")?.querySelector('[aria-live="polite"]');
    expect(live).toBeEmptyDOMElement();
    expect(view.queryByRole("button", { name: "Clear selection" })).not.toBeInTheDocument();

    await user.click(radio(view, "Ship Go out today."));
    expect(view.getByRole("button", { name: "Answer" })).toBeTruthy();
    const clear = view.getByRole("button", { name: "Clear selection" });
    await user.click(clear);

    expect(radio(view, "Ship Go out today.").checked).toBe(false);
    expect(radio(view, "Hold Wait a week.").checked).toBe(false);
    expect(view.queryByRole("button", { name: "Clear selection" })).not.toBeInTheDocument();
    expect(radio(view, "Ship Go out today.")).toHaveFocus();
    expect(live).toHaveTextContent("Selection cleared.");
    await user.click(option);
    expect(live).toBeEmptyDOMElement();
    await user.click(view.getByRole("button", { name: "Clear selection" }));
    expect(live).toHaveTextContent("Selection cleared.");
    const answer = view.getByRole("button", { name: "Answer" });
    expect(answer).toHaveAttribute("aria-disabled", "true");
    expect(view.getByRole("button", { name: "Reply" })).toBeTruthy();
    await user.click(answer);
    expect(await view.findByText("Pick an option first.")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("Clear selection also clears Other", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    await user.click(await view.findByRole("radio", { name: "Other" }));
    await user.click(view.getByRole("button", { name: "Clear selection" }));
    expect(radio(view, "Other").checked).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a multiple-choice ask draws no Clear selection, since each box unticks", async () => {
  const user = userEvent.setup();
  const ask = openAsk({ multiple: true });
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    await user.click(await view.findByRole("checkbox", { name: /Ship/ }));
    expect(view.queryByRole("button", { name: "Clear selection" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("unticking Other on a multiple-choice ask keeps the words for Reply", async () => {
  const user = userEvent.setup();
  const ask = openAsk({ multiple: true });
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    const other = await view.findByRole("checkbox", { name: "Other" });
    await user.click(other);
    await user.type(view.getByRole("textbox", { name: "Reply or answer" }), "Can we wait?");
    await user.click(other);

    expect(other).not.toBeChecked();
    expect(view.getByRole("textbox", { name: "Reply or answer" })).toHaveValue("Can we wait?");
    expect(view.getByRole("button", { name: "Reply" })).not.toHaveAttribute("aria-disabled");
  } finally {
    view.unmount();
  }
});

test("picked, written, then cleared: the words go as a reply on the ask, record no answer, and leave no Selection cleared announcement", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const replies: CreateCommentInput[] = [];
  const answers = answerAskAnswers();
  answerIssueComments().mockImplementation(async (_key, input) => {
    replies.push(input);
    return {
      anchor: null,
      ask_id: input.ask_id ?? null,
      author: { id: "alice", kind: "user" },
      body: input.body,
      created_at: "2026-10-08T00:10:00Z",
      edited_at: null,
      id: "comment-1",
      issue_key: "CORE-1",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: "agent",
    } as never;
  });
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    await user.click(await view.findByRole("radio", { name: /Ship/ }));
    const box = view.getByRole("textbox", { name: "Reply or answer" });
    await user.click(box);
    await user.keyboard("I need the numbers before I choose.");
    await user.click(view.getByRole("button", { name: "Clear selection" }));
    const live = view
      .getByRole("radio", { name: /Ship/ })
      .closest("fieldset")
      ?.querySelector('[aria-live="polite"]');
    expect(live).toHaveTextContent("Selection cleared.");
    await user.click(view.getByRole("button", { name: "Reply" }));

    await waitFor(() => expect(replies).toHaveLength(1));
    expect(replies[0]).toMatchObject({
      ask_id: "ask-1",
      body: "I need the numbers before I choose.",
    });
    expect(answers).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(view.getByRole("textbox", { name: "Reply or answer" })).toHaveValue("")
    );
    expect(live).toBeEmptyDOMElement();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("the answerer takes back an answer: the question opens with the answer's words and no option picked", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const sent: { body: unknown; id: string }[] = [];
  answerAskStates().mockImplementation(async (id, body) => {
    sent.push({ body, id });
    return askWritten(reopened);
  });
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));

    await waitFor(() =>
      expect(sent).toEqual([
        { body: { expected_answer_at: firstAnswer.at, state: "open" }, id: "ask-1" },
      ])
    );
    const ship = (await view.findByRole("radio", { name: "Ship" })) as HTMLInputElement;
    expect(ship.checked).toBe(false);
    expect(radio(view, "Hold").checked).toBe(false);
    expect(ship).toHaveFocus();
    const box = view.getByRole("textbox", { name: "Reply or answer" }) as HTMLTextAreaElement;
    expect(box.value).toBe("First note");
    expect(view.queryByText(/Answered by/)).not.toBeInTheDocument();
    expect(view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

function resolvedAfterTakeBack(): AskRead {
  return thread(
    answeredAsk({
      answer: null,
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at: "2026-10-08T03:00:00Z",
        kind: "retracted",
        reason: "A newer question supersedes this one.",
      },
      state: "resolved",
    }),
    [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }]
  );
}

async function takeBackThenResolve(
  typed: string,
  check: (view: RenderResult) => void
): Promise<void> {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  answerAskStates().mockResolvedValue(askWritten(reopened));
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { queryClient, view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    const box = await view.findByRole("textbox", { name: "Reply or answer" });
    await waitFor(() => expect(box).toHaveValue("First note"));
    if (typed !== "") {
      await user.click(box);
      await user.keyboard(typed);
    }
    reads.mockResolvedValue(resolvedAfterTakeBack());
    act(() => {
      queryClient.setQueryData<AskRead>(["ask-thread", before.id], resolvedAfterTakeBack());
    });
    await waitFor(() =>
      expect(view.getByTestId("ask-resolution-badge").textContent).toBe("Retracted")
    );
    check(view);
  } finally {
    view.unmount();
    reads.mockRestore();
  }
}

test("a question closed after a take-back, with only the taken-back words in the box, says nothing was left unsent and drops those words", async () => {
  await takeBackThenResolve("", (view) => {
    expect(view.queryByTestId("ask-unsent-answer")).not.toBeInTheDocument();
    expect(answerDraft("ask-1")).toBe("");
  });
});

test("a question closed after a take-back keeps the not-sent notice for words changed since the take-back", async () => {
  await takeBackThenResolve(", then hold for the audit", (view) => {
    const unsent = view.getByTestId("ask-unsent-answer");
    expect(unsent).toHaveTextContent("First note, then hold for the audit");
    expect(unsent).toHaveTextContent(
      "This question closed before you sent your answer, so it was not sent."
    );
    expect(answerDraft("ask-1")).toBe("First note, then hold for the audit");
  });
});

test("words typed by hand that match an answer taken back earlier keep the not-sent notice when the question closes", async () => {
  const user = userEvent.setup();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const earlier = thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }]);
  const reads = spyOn(api, "getAsk").mockResolvedValue(earlier);
  const { queryClient, view } = renderCard(<AskCard ask={reopened} initialThread={earlier} />);
  try {
    const box = await view.findByRole("textbox", { name: "Reply or answer" });
    expect(box).toHaveValue("");
    await user.click(box);
    await user.keyboard(firstAnswer.text ?? "");
    reads.mockResolvedValue(resolvedAfterTakeBack());
    act(() => {
      queryClient.setQueryData<AskRead>(["ask-thread", reopened.id], resolvedAfterTakeBack());
    });
    await waitFor(() =>
      expect(view.getByTestId("ask-resolution-badge").textContent).toBe("Retracted")
    );
    expect(view.getByTestId("ask-unsent-answer")).toHaveTextContent("First note");
    expect(answerDraft("ask-1")).toBe("First note");
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("the words a take-back put back stay known as its words over a reload, so a close drops them without a not-sent notice", async () => {
  answerDraftsSignedIn("alice");
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const takenBack = thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }]);
  answerAskStates().mockResolvedValue(askWritten(reopened));
  const reads = spyOn(api, "getAsk").mockResolvedValue(takenBack);
  const first = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    await user.click(await first.view.findByRole("button", { name: "Take back answer" }));
    const box = await first.view.findByRole("textbox", { name: "Reply or answer" });
    await waitFor(() => expect(box).toHaveValue("First note"));
  } finally {
    first.view.unmount();
  }

  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  expect(answerDraft("ask-1")).toBe("First note");
  const again = renderCard(<AskCard ask={reopened} initialThread={takenBack} />);
  try {
    const box = await again.view.findByRole("textbox", { name: "Reply or answer" });
    expect(box).toHaveValue("First note");
    reads.mockResolvedValue(resolvedAfterTakeBack());
    act(() => {
      again.queryClient.setQueryData<AskRead>(["ask-thread", before.id], resolvedAfterTakeBack());
    });
    await waitFor(() =>
      expect(again.view.getByTestId("ask-resolution-badge").textContent).toBe("Retracted")
    );
    expect(again.view.queryByTestId("ask-unsent-answer")).not.toBeInTheDocument();
    await waitFor(() => expect(answerDraft("ask-1")).toBe(""));
  } finally {
    again.view.unmount();
    reads.mockRestore();
  }
});

const APPROVAL_OPTIONS = [{ label: "Approve" }, { label: "Request changes" }];

test("Take back is offered only to the person who gave the answer, and an approval answer offers it in the card's words with no Change answer", async () => {
  const theirs = answeredAsk({ answer: { ...firstAnswer, user: "bob" } });
  const bob = renderCard(<AskCard ask={theirs} initialThread={thread(theirs)} />);
  try {
    await waitFor(() => expect(bob.view.getByText(/Answered by/)).toBeTruthy());
    expect(bob.view.queryByRole("button", { name: /^Take back/ })).not.toBeInTheDocument();
  } finally {
    bob.view.unmount();
  }

  for (const [selected, label] of [
    ["Approve", "Take back approval"],
    ["Request changes", "Take back change request"],
  ] as const) {
    const approval = answeredAsk({
      answer: { ...firstAnswer, selected: [selected] },
      kind: "approval",
      options: APPROVAL_OPTIONS,
    });
    const review = renderCard(<AskCard ask={approval} initialThread={thread(approval)} />);
    try {
      expect(await review.view.findByRole("button", { name: label })).toBeInTheDocument();
      expect(
        review.view.queryByRole("button", { name: "Take back answer" })
      ).not.toBeInTheDocument();
      expect(review.view.queryByRole("button", { name: "Change answer" })).not.toBeInTheDocument();
    } finally {
      review.view.unmount();
    }

    const bobs = answeredAsk({
      answer: { ...firstAnswer, selected: [selected], user: "bob" },
      kind: "approval",
      options: APPROVAL_OPTIONS,
    });
    const other = renderCard(<AskCard ask={bobs} initialThread={thread(bobs)} />);
    try {
      await waitFor(() => expect(other.view.getByText(/Answered by/)).toBeTruthy());
      expect(other.view.queryByRole("button", { name: /^Take back/ })).not.toBeInTheDocument();
    } finally {
      other.view.unmount();
    }
  }
});

const REQUEST_DOCUMENT: Artifact = {
  approval: { ask_id: "ask-1", carries_version: null, latest_version: 12, state: "awaiting" },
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

function approvalRequest(overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({
    approval: {
      artifact_id: REQUEST_DOCUMENT.id,
      documents: null,
      name: REQUEST_DOCUMENT.name,
      requested_version: 12,
      version: 12,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: APPROVAL_OPTIONS,
    question: "Approve spec.md (version 12)?",
    ...overrides,
  });
}

function RequestWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

function inboxApprovalCard(ask: Ask): ReactNode {
  return (
    <RequestWrites>
      <AskCard
        approvalFoot={({ held, heldAfterWrite, note }) => (
          <ApprovalRequestReview
            artifact={REQUEST_DOCUMENT}
            ask={ask as unknown as InboxRow}
            documents={[
              {
                artifact: REQUEST_DOCUMENT,
                document: {
                  artifact_id: REQUEST_DOCUMENT.id,
                  name: REQUEST_DOCUMENT.name,
                  requested_version: 12,
                  version: 12,
                },
                state: "awaiting",
              },
            ]}
            held={held}
            heldAfterWrite={heldAfterWrite}
            note={note}
            onAnswered={() => {}}
          />
        )}
        ask={ask}
        documents={null}
        headFrame={AskCardHeadFrame}
        head={{
          issue: { status: "in_progress", title: "Release planning" },
          priority: { priority: null, priority_from: null, resolved_priority: null },
        }}
        initialThread={thread(ask)}
      />
    </RequestWrites>
  );
}

for (const [selected, label, taken, words] of [
  ["Approve", "Take back approval", "Approval taken back", "Ship it once the audit is done."],
  [
    "Request changes",
    "Take back change request",
    "Change request taken back",
    "Name the rollback step.",
  ],
] as const) {
  test(`the approver presses ${label} on the Inbox card: the request goes open with the answer's time, and the card opens again with no decision picked and the words in the box`, async () => {
    const user = userEvent.setup();
    const given: AskAnswer = {
      at: "2026-10-09T01:00:00Z",
      selected: [selected],
      text: words,
      user: "alice",
    };
    const before = approvalRequest({ answer: given });
    const reopened = approvalRequest({ answer: null, state: "open", waiting_on_person: "alice" });
    const sent: { body: unknown; id: string }[] = [];
    answerAskStates().mockImplementation(async (id, body) => {
      sent.push({ body, id });
      return { ...askWritten(reopened), kind: "approval" };
    });
    const reads = spyOn(api, "getAsk").mockResolvedValue(
      thread(reopened, [{ ...given, withdrawn_at: "2026-10-09T01:30:00Z" }])
    );
    setAnswerPick(before.id, { held: false, other: false, selected: ["Request changes"] });
    const { view } = renderCard(inboxApprovalCard(before));
    try {
      await user.click(await view.findByRole("button", { name: label }));

      await waitFor(() =>
        expect(sent).toEqual([
          { body: { expected_answer_at: given.at, state: "open" }, id: "ask-1" },
        ])
      );
      const box = await view.findByRole("textbox", { name: "Note (optional)" });
      expect(box).toHaveValue(words);
      expect(view.queryByRole("textbox", { name: "Reason (required)" })).not.toBeInTheDocument();
      expect(view.getByRole("button", { name: "Approve" })).toBeInTheDocument();
      expect(view.getByRole("button", { name: "Request changes" })).toBeInTheDocument();
      expect(view.queryByRole("button", { name: label })).not.toBeInTheDocument();
      expect(await view.findByTestId("ask-answer-history")).toHaveTextContent(taken);
    } finally {
      view.unmount();
      reads.mockRestore();
    }
  });
}

test("a refused take-back says why and leaves the recorded answer", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(before));
  answerAskStates().mockRejectedValue(
    new ApiError(409, { code: "ASK_ANSWER_CHANGED", error: "answer changed" })
  );
  const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    expect(
      await view.findByText("The answer changed since you opened it; here is the current one.")
    ).toBeTruthy();
    expect(view.getByText(/Answered by/)).toBeTruthy();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("a take-back refusal remains visible when the new thread removes the control", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const now = answeredAsk({ answer: { ...firstAnswer, text: "Bob's answer", user: "bob" } });
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(now));
  answerAskStates().mockRejectedValue(
    new ApiError(403, { code: "NOT_ANSWERER", error: "not the answerer" })
  );
  const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));

    await view.findByText("Bob's answer");
    expect(view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
    expect(view.getByRole("alert")).toHaveTextContent(
      "Only the person who answered can take back this answer."
    );
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("the reopened card marks the answer taken back while its thread refresh is pending", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const updated = thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }]);
  const refresh = Promise.withResolvers<AskRead>();
  answerAskStates().mockResolvedValue(askWritten(reopened));
  const { view } = renderCard(
    <AskCard ask={before} getAskThread={() => refresh.promise} initialThread={thread(before)} />
  );
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    await view.findByRole("radio", { name: "Ship" });

    const history = view.getByTestId("ask-answer-history");
    expect(history).toHaveTextContent("Answer taken back");
    await user.click(within(history).getByText("Show 1 earlier answer"));
    expect(history.querySelector("[data-ask-answer-taken-back]")).toHaveTextContent("First note");
    refresh.resolve(updated);
    await waitFor(() =>
      expect(history.querySelector("time")).toHaveAttribute("datetime", "2026-10-08T01:30:00Z")
    );
  } finally {
    refresh.resolve(updated);
    view.unmount();
  }
});

test("a confirmed take-back restores the answer words after a lost response", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const withdrawn = { ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" };
  answerAskStates().mockRejectedValue(new SendStoppedError());
  const { queryClient, view } = renderCard(
    <AskCard
      ask={before}
      getAskThread={async () => thread(reopened, [withdrawn])}
      initialThread={thread(before)}
    />
  );
  const ledgerKey = ["me", "answers"];
  queryClient.setQueryData(ledgerKey, { rows: [] });
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    await view.findByTestId("ask-answer-history");

    expect(view.getByRole("textbox", { name: "Reply or answer" })).toHaveValue("First note");
    expect(view.queryByRole("alert")).not.toBeInTheDocument();
    expect(queryClient.getQueryState(ledgerKey)?.isInvalidated).toBe(true);
  } finally {
    view.unmount();
  }
});

test("an answer made on this card stops drawing when another card takes it back", async () => {
  const user = userEvent.setup();
  const ask = answeredAsk({ answer: null, state: "open" });
  const answered = answeredAsk();
  answerAskAnswers().mockResolvedValue(answered);
  const { queryClient, view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await view.findByRole("button", { name: "Take back answer" });

    act(() => {
      queryClient.setQueryData(
        ["ask-thread", ask.id],
        thread(ask, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
      );
    });

    expect(await view.findByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(view.getByRole("radio", { name: "Hold" })).not.toBeChecked();
    expect(view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a newer answer replaces the one this card sent and uses the new take-back timestamp", async () => {
  const user = userEvent.setup();
  const ask = answeredAsk({ answer: null, state: "open" });
  const answered = answeredAsk();
  const updatedAnswer: AskAnswer = {
    ...firstAnswer,
    at: "2026-10-08T01:00:00.001Z",
    selected: ["Hold"],
    text: "A later answer",
  };
  const updated = answeredAsk({ answer: updatedAnswer });
  answerAskAnswers().mockResolvedValue(answered);
  const states = answerAskStates().mockResolvedValue(askWritten(ask));
  const { queryClient, view } = renderCard(
    <AskCard ask={ask} getAskThread={async () => thread(ask)} initialThread={thread(ask)} />
  );
  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await view.findByRole("button", { name: "Take back answer" });

    act(() => {
      queryClient.setQueryData(
        ["ask-thread", ask.id],
        thread(updated, [firstAnswer, updatedAnswer])
      );
    });

    await view.findByText("A later answer");
    await outlastTheWriteHold(() => view.getByRole("button", { name: "Take back answer" }));
    await user.click(view.getByRole("button", { name: "Take back answer" }));
    await waitFor(() =>
      expect(states).toHaveBeenCalledWith(
        ask.id,
        { expected_answer_at: updatedAnswer.at, state: "open" },
        expect.anything()
      )
    );
  } finally {
    view.unmount();
  }
});

test("a late take-back keeps focus where the reader moved it", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const result = Promise.withResolvers<AskWriteV2>();
  answerAskStates().mockReturnValue(result.promise);
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { view } = renderCard(
    <>
      <button type="button">Elsewhere</button>
      <AskCard ask={before} initialThread={thread(before)} />
    </>
  );
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    const elsewhere = view.getByRole("button", { name: "Elsewhere" });
    await user.click(elsewhere);
    result.resolve(askWritten(reopened));

    await view.findByRole("radio", { name: "Ship" });
    expect(elsewhere).toHaveFocus();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("a repeat press while taking back an answer sends one request", async () => {
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const result = Promise.withResolvers<AskWriteV2>();
  const states = answerAskStates().mockReturnValue(result.promise);
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    const takeBack = await view.findByRole("button", { name: "Take back answer" });
    act(() => {
      takeBack.click();
      takeBack.click();
    });
    await view.findByRole("button", { name: /Taking back/ });
    result.resolve(askWritten(reopened));

    await view.findByRole("radio", { name: "Ship" });
    expect(states).toHaveBeenCalledTimes(1);
  } finally {
    result.resolve(askWritten(reopened));
    view.unmount();
    reads.mockRestore();
  }
});

test("a take-back pressed while the card's read is held says why and sends nothing, and a press once the read lands takes the answer back", async () => {
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const states = answerAskStates().mockResolvedValue(askWritten(reopened));
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  let land: () => void = () => {};
  function ListedRead({ children }: { children: ReactNode }): ReactNode {
    const [read, setRead] = useState<"held" | "landed">("held");
    const [pressed, setPressed] = useState(false);
    land = () => setRead("landed");
    const hold = useMemo(
      () => (read === "held" ? { press: () => setPressed(true), pressed } : undefined),
      [pressed, read]
    );
    return <ReadHoldContext value={hold}>{children}</ReadHoldContext>;
  }
  const { view } = renderCard(
    <ListedRead>
      <AskCard ask={before} initialThread={thread(before)} />
    </ListedRead>
  );
  try {
    const held = await view.findByRole("button", { name: "Take back answer" });
    expect(view.queryByText(THREAD_UNREAD_REFUSAL)).not.toBeInTheDocument();
    act(() => held.click());
    expect(
      view.getByText(THREAD_UNREAD_REFUSAL),
      "the card says why the press waits while its read is held"
    ).toBeVisible();
    expect(states).not.toHaveBeenCalled();

    act(() => land());
    const free = await view.findByRole("button", { name: "Take back answer" });
    act(() => free.click());
    await waitFor(() => expect(states).toHaveBeenCalledTimes(1));
    await view.findByRole("radio", { name: "Ship" });
    expect(view.queryByText(THREAD_UNREAD_REFUSAL)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

async function toJustBefore(heldFrom: number): Promise<void> {
  await tick(heldFrom + SECOND_PRESS_MS - 10 - performance.now());
}

test("a Take back that appears as the answer lands reads busy for the second after it, a press in that second takes nothing back, and a press as the second ends takes the answer back", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = openAsk();
  const given: AskAnswer = { at: firstAnswer.at, selected: ["Ship"], text: null, user: "alice" };
  const answered: Ask = { ...ask, answer: given, state: "answered" };
  const landing = Promise.withResolvers<Ask>();
  const sent = answerAskAnswers().mockReturnValue(landing.promise);
  const states = answerAskStates().mockResolvedValue(
    askWritten({ ...ask, answer: null, state: "open" })
  );
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(answered));
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const takeBack = () => view.getByRole("button", { name: "Take back answer" });
  try {
    await tick(50);
    await user.click(radio(view, "Ship Go out today."));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await tick(0);
    expect(sent).toHaveBeenCalledTimes(1);
    await act(async () => landing.resolve(answered));
    const heldFrom = performance.now();
    await tick(0);
    expect(takeBack(), "Take back reads busy in the second after the answer lands").toHaveAttribute(
      "aria-busy",
      "true"
    );
    expect(takeBack()).toHaveAttribute("aria-disabled", "true");
    await user.click(takeBack());
    await tick(0);
    expect(states, "a press on the held Take back takes nothing back").not.toHaveBeenCalled();

    await toJustBefore(heldFrom);
    expect(takeBack(), "Take back is held until the second ends").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await tick(20);
    expect(takeBack()).not.toHaveAttribute("aria-disabled");
    expect(takeBack()).not.toHaveAttribute("aria-busy");
    await user.click(takeBack());
    await tick(0);
    expect(states).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    reads.mockRestore();
  }
});

test("a take-back that lands holds the reopened card's Reply busy for the second after it, as any write of the card does, and frees it as the second ends", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const landing = Promise.withResolvers<AskWriteV2>();
  const states = answerAskStates().mockReturnValue(landing.promise);
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  const reply = () => view.getByRole("button", { name: "Reply" });
  try {
    await tick(50);
    await user.click(view.getByRole("button", { name: "Take back answer" }));
    await tick(0);
    expect(states).toHaveBeenCalledTimes(1);
    await act(async () => landing.resolve(askWritten(reopened)));
    const heldFrom = performance.now();
    await tick(0);
    expect(view.getByRole("textbox", { name: "Reply or answer" })).toHaveValue(firstAnswer.text);
    expect(reply()).toHaveAttribute("aria-busy", "true");
    expect(reply()).toHaveAttribute("aria-disabled", "true");

    await toJustBefore(heldFrom);
    expect(reply(), "Reply is held until the second ends").toHaveAttribute("aria-disabled", "true");
    await tick(20);
    expect(reply()).not.toHaveAttribute("aria-disabled");
    expect(reply()).not.toHaveAttribute("aria-busy");
  } finally {
    realClock();
    view.unmount();
    reads.mockRestore();
  }
});

test("the approval foot holds Request changes busy for the second after a reply lands, a press in that second opens nothing, and a press as the second ends opens the reason", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRequest({ answer: null, state: "open", waiting_on_person: "alice" });
  const landing = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockReturnValue(landing.promise);
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  setAnswerDraft(ask.id, "Which section changed?");
  const { view } = renderCard(inboxApprovalCard(ask));
  const changes = () => view.getByRole("button", { name: "Request changes" });
  const reason = () => view.queryByRole("textbox", { name: "Reason (required)" });
  try {
    await tick(50);
    expect(changes()).not.toHaveAttribute("aria-disabled");
    await user.click(view.getByRole("button", { name: "Reply" }));
    await tick(0);
    expect(posted).toHaveBeenCalledTimes(1);
    await act(async () => landing.resolve({} as Comment));
    const heldFrom = performance.now();
    await tick(0);
    expect(
      changes(),
      "Request changes reads busy in the second after the reply lands"
    ).toHaveAttribute("aria-busy", "true");
    expect(changes()).toHaveAttribute("aria-disabled", "true");
    await user.click(changes());
    expect(reason(), "a press on the held Request changes opens nothing").toBeNull();

    await toJustBefore(heldFrom);
    expect(changes(), "Request changes is held until the second ends").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await tick(20);
    expect(changes()).not.toHaveAttribute("aria-disabled");
    await user.click(changes());
    expect(reason()).not.toBeNull();
  } finally {
    realClock();
    view.unmount();
    reads.mockRestore();
    setAnswerDraft(ask.id, "");
    setAnswerPick(ask.id, { held: false, other: false, selected: [] });
  }
});

test("a take-back sent before a reload stays in Pending changes, and its Retry sends it again under its key and opens the question", async () => {
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const states = answerAskStates().mockImplementation(() => new Promise<never>(() => {}));
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(before));
  const first = signedInClient();
  let key = "";
  let kept: Record<string, unknown> = {};
  const earlier = renderCard(<AskCard ask={before} initialThread={thread(before)} />, first);
  try {
    await userEvent
      .setup()
      .click(await earlier.view.findByRole("button", { name: "Take back answer" }));
    await waitFor(() => expect(states).toHaveBeenCalledTimes(1));
    key = states.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.subject).toBe(`take-back:${before.id}`);
  } finally {
    earlier.view.unmount();
    writesOf(first).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const again = renderCard(
    <>
      <PendingWritesIndicator />
      <AskCard ask={before} initialThread={thread(before)} />
    </>,
    client
  );
  try {
    const corner = await screen.findByTestId("pending-writes");
    const row = await within(corner).findByRole("listitem");
    expect(row).toHaveTextContent(`Take back the answer to “${before.question}”`);
    states.mockResolvedValue(askWritten(reopened));
    reads.mockResolvedValue(
      thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
    );
    await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(states).toHaveBeenCalledTimes(2));
    expect(states.mock.calls[1]?.[0]).toBe(before.id);
    expect(states.mock.calls[1]?.[1]).toEqual({
      expected_answer_at: firstAnswer.at,
      state: "open",
    });
    expect(states.mock.calls[1]?.[2].key).toBe(key);
    expect(await again.view.findByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(again.view.getByTestId("ask-answer-history")).toHaveTextContent("Answer taken back");
    expect(
      again.view.getByRole("textbox", { name: "Reply or answer" }),
      "the retried take-back opens the question with the answer's words, as a take-back does"
    ).toHaveValue(firstAnswer.text);
  } finally {
    again.view.unmount();
    writes.clear();
    reads.mockRestore();
  }
});

test("a take-back pressed while another tab signs out is kept through a reload, and its Retry sends it under its key and opens the question", async () => {
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const states = answerAskStates().mockResolvedValue(askWritten(reopened));
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(before));
  const first = signedInClient();
  writesOf(first).holdFor("alice");
  let key = "";
  let kept: Record<string, unknown> = {};
  const earlier = renderCard(<AskCard ask={before} initialThread={thread(before)} />, first);
  try {
    await userEvent
      .setup()
      .click(await earlier.view.findByRole("button", { name: "Take back answer" }));
    const held = await waitFor(() => {
      const row = writesOf(first)
        .rows()
        .find((write) => write.subject === `take-back:${before.id}`);
      if (row === undefined) throw new Error("the take-back made no write");
      return row;
    });
    expect(states).not.toHaveBeenCalled();
    key = held.key;
    kept = keptWriteOf(key);
  } finally {
    earlier.view.unmount();
    writesOf(first).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const again = renderCard(
    <>
      <PendingWritesIndicator />
      <AskCard ask={before} initialThread={thread(before)} />
    </>,
    client
  );
  try {
    const corner = await screen.findByTestId("pending-writes");
    const row = await within(corner).findByRole("listitem");
    expect(row).toHaveTextContent(`Take back the answer to “${before.question}”`);
    reads.mockResolvedValue(
      thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
    );
    await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(states).toHaveBeenCalledTimes(1));
    expect(states.mock.calls[0]?.[0]).toBe(before.id);
    expect(states.mock.calls[0]?.[1]).toEqual({
      expected_answer_at: firstAnswer.at,
      state: "open",
    });
    expect(states.mock.calls[0]?.[2].key).toBe(key);
    expect(await again.view.findByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(again.view.getByTestId("ask-answer-history")).toHaveTextContent("Answer taken back");
  } finally {
    again.view.unmount();
    writes.clear();
    reads.mockRestore();
  }
});

test("Change answer is held while take-back is pending", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const answer = askWritten(reopened);
  const result = Promise.withResolvers<AskWriteV2>();
  answerAskStates().mockReturnValue(result.promise);
  const { view } = renderCard(
    <AskCard
      ask={before}
      getAskThread={async () =>
        thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
      }
      initialThread={thread(before)}
    />
  );
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    await view.findByRole("button", { name: /Taking back/ });
    const change = view.getByRole("button", { name: "Change answer" });
    expect(change).toHaveAttribute("aria-disabled", "true");
    await user.click(change);
    result.resolve(answer);

    expect(await view.findByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument();
  } finally {
    result.resolve(answer);
    view.unmount();
  }
});

test("an acknowledged take-back keeps an old answered thread read from closing the form or dropping the answer from its history", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(before));
  answerAskStates().mockResolvedValue(askWritten(reopened));
  const { queryClient, view } = renderCard(<AskCard ask={before} initialThread={thread(before)} />);
  try {
    await user.click(await view.findByRole("button", { name: "Take back answer" }));
    await waitFor(() => {
      expect(reads).toHaveBeenCalled();
      expect(queryClient.isFetching({ queryKey: ["ask-thread", before.id] })).toBe(0);
      expect(queryClient.getQueryData<AskRead>(["ask-thread", before.id])).toEqual(thread(before));
    });

    expect(view.getByRole("radio", { name: "Ship" })).not.toBeChecked();
    expect(view.getByRole("textbox", { name: "Reply or answer" })).toHaveValue("First note");
    const history = view.getByTestId("ask-answer-history");
    expect(history).toHaveTextContent("Answer taken back");
    await user.click(within(history).getByText("Show 1 earlier answer"));
    expect(history.querySelector("[data-ask-answer-taken-back]")).toHaveTextContent("First note");
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("an open question shows an answer its answerer took back, marked taken back", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const withdrawn: AskAnswer = { ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" };
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask, [withdrawn])} />);
  try {
    const history = await view.findByTestId("ask-answer-history");
    expect(history.textContent).toContain("Answer taken back");
    await user.click(within(history).getByText("Show 1 earlier answer"));
    expect(history.textContent).toContain("Ship");
    expect(history.textContent).toContain("First note");
    expect(history.textContent).toContain("taken back");
  } finally {
    view.unmount();
  }
});

test("an answered question marks an earlier answer that was taken back", async () => {
  const user = userEvent.setup();
  const second: AskAnswer = {
    at: "2026-10-08T02:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  const ask = answeredAsk({ answer: second });
  const withdrawn: AskAnswer = { ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" };
  const { view } = renderCard(
    <AskCard ask={ask} initialThread={thread(ask, [withdrawn, second])} />
  );
  try {
    const history = await view.findByTestId("ask-answer-history");
    await user.click(within(history).getByText("Show 1 earlier answer"));
    expect(history.textContent).toContain("taken back");
  } finally {
    view.unmount();
  }
});
