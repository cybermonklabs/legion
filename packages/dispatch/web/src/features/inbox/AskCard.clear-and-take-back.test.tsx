import { beforeAll, expect, spyOn, test } from "bun:test";
import { type RenderResult, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import {
  answerAskAnswers,
  answerAskStates,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { AskAnswer, CreateCommentInput } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCard } from "./AskCard";
import {
  answeredAsk,
  firstAnswer,
  installAskCardApiMocks,
  openAsk,
  renderCard,
  thread,
} from "./ask-card-fixture";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

function radio(view: RenderResult, name: string): HTMLInputElement {
  return view.getByRole("radio", { name }) as HTMLInputElement;
}

test("Clear selection shows once an option is picked, and clears it back to no choice", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  try {
    await view.findByRole("radio", { name: /Ship/ });
    expect(view.queryByRole("button", { name: "Clear selection" })).not.toBeInTheDocument();

    await user.click(radio(view, "Ship Go out today."));
    expect(view.getByRole("button", { name: "Answer" })).toBeTruthy();
    const clear = view.getByRole("button", { name: "Clear selection" });
    await user.click(clear);

    expect(radio(view, "Ship Go out today.").checked).toBe(false);
    expect(radio(view, "Hold Wait a week.").checked).toBe(false);
    expect(view.queryByRole("button", { name: "Clear selection" })).not.toBeInTheDocument();
    expect(radio(view, "Ship Go out today.")).toHaveFocus();
    expect(view.getByText("Selection cleared.")).toBeTruthy();
    expect(view.getByRole("button", { name: "Ask back" })).toBeTruthy();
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

test("picked, written, then cleared: the words go as a reply on the ask and record no answer", async () => {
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
    const box = view.getByRole("textbox", { name: "Your answer" });
    await user.click(box);
    await user.keyboard("I need the numbers before I choose.");
    await user.click(view.getByRole("button", { name: "Clear selection" }));
    await user.click(view.getByRole("button", { name: "Ask back" }));

    await waitFor(() => expect(replies).toHaveLength(1));
    expect(replies[0]).toMatchObject({
      ask_id: "ask-1",
      body: "I need the numbers before I choose.",
    });
    expect(answers).not.toHaveBeenCalled();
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
    return reopened as never;
  });
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" } as AskAnswer])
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
    const box = view.getByRole("textbox", { name: "Ask a question back" }) as HTMLTextAreaElement;
    expect(box.value).toBe("First note");
    expect(view.queryByText(/Answered by/)).not.toBeInTheDocument();
    expect(view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("Take back answer is offered only to the person who gave a non-approval answer", async () => {
  const theirs = answeredAsk({ answer: { ...firstAnswer, user: "bob" } });
  const bob = renderCard(<AskCard ask={theirs} initialThread={thread(theirs)} />);
  try {
    await waitFor(() => expect(bob.view.getByText(/Answered by/)).toBeTruthy());
    expect(bob.view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
  } finally {
    bob.view.unmount();
  }

  const approval = answeredAsk({
    answer: { ...firstAnswer, selected: ["Approve"] },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const review = renderCard(<AskCard ask={approval} initialThread={thread(approval)} />);
  try {
    await waitFor(() => expect(review.view.getByText(/Answered by/)).toBeTruthy());
    expect(review.view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
  } finally {
    review.view.unmount();
  }
});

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

test("an open question shows an answer its answerer took back, marked taken back", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  const withdrawn = { ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" } as AskAnswer;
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
  const withdrawn = { ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" } as AskAnswer;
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
