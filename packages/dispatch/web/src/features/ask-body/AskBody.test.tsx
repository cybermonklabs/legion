import { beforeAll, expect, mock, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { precedes } from "../../__tests__/document-order";
import { pickNamed } from "../../__tests__/list-picks";
import { answerAskHandOns, answerIssueComments } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { AskCard } from "../inbox/AskCard";
import { answeredAsk, renderCard, thread } from "../inbox/ask-card-fixture";
import { cardIssue } from "../inbox/inbox-fixture";
import { useAskAnswerForm } from "../inbox/useAskAnswerForm";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskBody, type AskBodyProps } from "./AskBody";
import { AskHandOn } from "./AskHandOn";
import { ASKER, Body, bodyOf, openAsk, refuse } from "./ask-body-fixture";
import type { AskTextRenderer } from "./ask-text";

// The ask body (dispatch://INFRA-5702/spec#b-r-ask-body, #b-r-ask-reads) drawn on its own, as a
// caller with no card around it draws it: with the form `useAskAnswerForm` answers, which reads no
// thread here (`readThread: false`). A write of the form goes out through the client, so a case
// that sends one it does not answer itself fails by the network report (`__tests__/network.ts`).

// Every row mounts the form's label of the question (`useQuestionLabel`), which reads the question
// through the Markdown engine, a module loaded on first use (`markdown-engine.ts`), and the rows
// run in random order. A row that mounts before the engine has loaded gets the label when the load
// ends. Where that is between two of the row's waits, React reports the update outside `act`, as
// "the ask body sends no request" did in its last tick. So the engine is loaded before the rows
// begin, and each row draws the label in the commit that mounts it.
beforeAll(warmMarkdownRenderer);

/** An open approval request for version 12 of `spec.md`, after an approval of version 11. */
function approvalAsk(): Ask {
  return openAsk({
    approval: {
      approved: {
        at: "2026-10-05T14:30:00Z",
        by: { id: "alice", kind: "user" },
        carries_version: null,
        version: 11,
      },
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
  });
}

/** A renderer that draws each text as it is, as a caller that hands its own renderer does. */
const plainText: AskTextRenderer = (text) => <p>{text.markdown}</p>;

/** Draws `node` with the reader signed in as `alice`, a fact the shell's cache already holds, so
 *  nothing is read for it. */
function draw(node: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  queryClient.setQueryData(issueQuery("CORE-1").queryKey, cardIssue("CORE-1"));
  queryClient.setQueryData(["subscribers", "CORE-1"], []);
  const { rerender, view } = renderCard(node, queryClient);
  return { ...view, rerender };
}

function FramedBody({
  ask,
  ...props
}: { ask: Ask } & Pick<
  AskBodyProps,
  | "answerFirst"
  | "approvalAwaits"
  | "approvalState"
  | "bylineIn"
  | "documentPanel"
  | "frame"
  | "questionTestId"
  | "snoozedUntil"
  | "statusLine"
  | "thread"
  | "time"
  | "who"
>) {
  const form = useAskAnswerForm({ ask, getAskThread: refuse, readThread: false });
  return (
    <AskBody
      agentNames="live"
      ask={ask}
      documentLink
      form={form}
      framed
      kindWords={false}
      renderText={plainText}
      rewrite={refuse}
      {...props}
    />
  );
}

test("a framed body puts its asker and time above the question without the old kind, state, or bullet", async () => {
  const view = draw(
    <FramedBody
      ask={openAsk()}
      frame="card"
      time={{ createdAt: "2026-10-06T12:00:00Z" }}
      who={{ author: { id: "bob", kind: "user" } }}
    />
  );
  try {
    const body = bodyOf(view.container);
    const byline = body.querySelector<HTMLElement>("[data-ask-byline]");
    const question = await within(body).findByText("Which release path?");
    if (byline === null) throw new Error("no byline");
    expect(within(byline).getByText("bob")).toBeTruthy();
    expect(within(byline).getByText("asked")).toBeTruthy();
    expect(byline.querySelector("time")?.dateTime).toBe("2026-10-06T12:00:00Z");
    expect(precedes(byline, question)).toBe(true);
    expect(body.querySelector("[data-ask-bullet]")).toBeNull();
    expect(body.querySelector("[data-ask-state-label]")).toBeNull();
    expect(within(body).queryByText("question", { exact: true })).toBeNull();
    expect(within(body).getByRole("radio", { name: "Ship" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("the framed byline keeps a session's name and its copy handles", async () => {
  const user = userEvent.setup();
  const author = {
    id: "01a086ad12345678",
    kind: "session" as const,
    origin: { session_title: "Release architect", tmux: "legion:1.2" },
    owner: "sjawhar",
  };
  const view = draw(<FramedBody ask={openAsk({ author })} frame="card" />);
  try {
    const byline = view.container.querySelector<HTMLElement>("[data-ask-byline]");
    if (byline === null) throw new Error("no byline");
    const asker = within(byline).getByRole("button", { name: /Release architect/ });
    expect(asker.querySelector("[data-ask-asker-name]")?.getAttribute("title")).toContain(
      author.id
    );
    await user.click(asker);
    const page = within(document.body);
    expect(await page.findByRole("button", { name: `Copy session ID ${author.id}` })).toBeTruthy();
    expect(page.getByRole("button", { name: "Copy session title Release architect" })).toBeTruthy();
    expect(page.getByRole("button", { name: "Copy tmux target legion:1.2" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a hosted block places one byline in its header, waits for the target, and can return it inline", () => {
  const ask = openAsk();
  const target = document.createElement("div");
  document.body.append(target);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { view, rerender } = renderCard(
    <FramedBody ask={ask} bylineIn={null} frame="block" />,
    client
  );
  try {
    expect(view.container.querySelector("[data-ask-byline]")).toBeNull();
    rerender(<FramedBody ask={ask} bylineIn={target} frame="block" />);
    expect(target.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
    expect(view.container.querySelector("[data-ask-byline]")).toBeNull();
    rerender(<FramedBody ask={ask} frame="block" />);
    expect(target.querySelector("[data-ask-byline]")).toBeNull();
    expect(view.container.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
  } finally {
    view.unmount();
    target.remove();
  }
});

test("the framed byline keeps its status place while a write fails and Retry uses its callback", async () => {
  const user = userEvent.setup();
  const retry = mock(() => {});
  const ask = approvalAsk();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { view, rerender } = renderCard(<FramedBody ask={ask} frame="card" />, client);
  try {
    const room = view.container.querySelector("[data-byline-badge-room]");
    expect(room).not.toBeNull();
    rerender(
      <FramedBody ask={ask} frame="card" statusLine={{ state: "pending", message: "Saving" }} />
    );
    expect(view.container.querySelector("[data-byline-badge-room]")).toBe(room);
    expect(
      within(room as HTMLElement)
        .getByRole("status")
        .getAttribute("aria-label")
    ).toBe("Saving");
    rerender(
      <FramedBody
        ask={ask}
        frame="card"
        statusLine={{ state: "failed", message: "The server refused the write.", onRetry: retry }}
      />
    );
    expect(view.container.querySelector("[data-byline-badge-room]")).toBe(room);
    const failure = within(room as HTMLElement).getByRole("button", { name: "Write failed" });
    expect(failure).toHaveAccessibleDescription("The server refused the write.");
    await user.click(failure);
    expect(within(room as HTMLElement).getByText("The server refused the write.")).toBeTruthy();
    await user.click(within(room as HTMLElement).getByRole("button", { name: "Retry" }));
    expect(retry).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a framed rewrite toggles the original wording without replacing its status place", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    question: "Clearer question",
    rewrite: {
      at: "2026-10-08T00:05:00Z",
      by: "person",
      original: { body: "Original question" },
      state: "rewritten",
    },
  });
  const view = draw(<FramedBody ask={ask} frame="card" />);
  try {
    const root = bodyOf(view.container);
    const body = within(root);
    const room = root.querySelector("[data-byline-badge-room]");
    expect(body.getByText("Clearer question")).toBeTruthy();
    await user.click(body.getByRole("button", { name: "Rewritten" }));
    expect(body.getByText("Original question")).toBeTruthy();
    expect(root.querySelector("[data-byline-badge-room]")).toBe(room);
    await user.click(body.getByRole("button", { name: "Original" }));
    expect(body.getByText("Clearer question")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a framed approval orders its state and replies, with no extra question when a document hosts it", async () => {
  const props = {
    approvalAwaits: false,
    approvalState: <p>Already reviewed</p>,
    ask: approvalAsk(),
    frame: "card" as const,
    questionTestId: "approval-question",
    thread: <p>Thread replies</p>,
  };
  const view = draw(<FramedBody {...props} />);
  try {
    const body = within(bodyOf(view.container));
    const question = await body.findByTestId("approval-question");
    const state = body.getByText("Already reviewed");
    const thread = body.getByText("Thread replies");
    expect(precedes(question, state)).toBe(true);
    expect(precedes(state, thread)).toBe(true);

    view.rerender(<FramedBody {...props} documentPanel={<p>Review document</p>} />);
    expect(body.queryByText(props.ask.question)).toBeNull();
    const document = body.getByText("Review document");
    expect(precedes(body.getByText("Already reviewed"), document)).toBe(true);
    expect(precedes(document, body.getByText("Thread replies"))).toBe(true);
    expect(body.queryByRole("radio", { name: "Approve" })).toBeNull();
    expect(body.getByRole("textbox", { name: "Ask a question back" })).toBeTruthy();
    expect(body.getByRole("button", { name: "Ask back" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a settled framed card keeps one byline and shows the approval state before its document", async () => {
  const ask = {
    ...approvalAsk(),
    answer: { at: "2026-10-08T00:00:00Z", selected: ["Approve"], text: null, user: "alice" },
    state: "answered" as const,
  };
  const props = {
    approvalState: <p>Approved version 12</p>,
    ask,
    frame: "card" as const,
    questionTestId: "settled-question",
  };
  const view = draw(<FramedBody {...props} />);
  try {
    const card = within(view.container);
    const byline = view.container.querySelector("[data-ask-byline]");
    const question = await card.findByTestId("settled-question");
    const state = card.getByText("Approved version 12");
    if (byline === null) throw new Error("no byline");
    expect(view.container.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
    expect(precedes(byline, question)).toBe(true);
    expect(precedes(question, state)).toBe(true);

    view.rerender(<FramedBody {...props} documentPanel={<p>Review document</p>} />);
    expect(card.queryByText(ask.question)).toBeNull();
    expect(view.container.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
    expect(precedes(card.getByText("Approved version 12"), card.getByText("Review document"))).toBe(
      true
    );
    expect(view.container.querySelector("[data-ask-state-label]")).toBeNull();
    expect(card.getByText(/Answered by/)).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("framed options precede the document and thread and remain associated with the answer form", async () => {
  const user = userEvent.setup();
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(() => new Promise<never>(() => {}));
  const view = draw(
    <FramedBody
      ask={openAsk()}
      documentPanel={<p>Decision document</p>}
      frame="card"
      thread={<p>Thread replies</p>}
    />
  );
  try {
    const root = bodyOf(view.container);
    const body = within(root);
    const option = await body.findByRole("radio", { name: "Ship" });
    const document = body.getByText("Decision document");
    const thread = body.getByText("Thread replies");
    const form = root.querySelector<HTMLFormElement>("[data-ask-answer-form]");
    if (form === null) throw new Error("no answer form");
    expect(precedes(option, document)).toBe(true);
    expect(precedes(document, thread)).toBe(true);
    expect(form.contains(option)).toBe(false);
    expect((option as HTMLInputElement).form).toBe(form);
    await user.click(option);
    expect(new FormData(form).has("ask-ask-1")).toBe(true);
    await user.click(body.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toEqual(expect.objectContaining({ selected: ["Ship"] }));
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("the narrow snooze notice keeps its place whether the ask is snoozed or clear", () => {
  const ask = openAsk();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { view, rerender } = renderCard(<FramedBody ask={ask} frame="card" />, client);
  try {
    const line = view.container.querySelector("[data-ask-snooze-room]");
    expect(line).not.toBeNull();
    expect(view.container.querySelector("[data-ask-snoozed]")).toBeNull();
    rerender(<FramedBody ask={ask} frame="card" snoozedUntil="9999-12-31T00:00:00.000Z" />);
    expect(view.container.querySelector("[data-ask-snooze-room]")).toBe(line);
    expect(view.container.querySelector("[data-ask-snoozed]")?.textContent).toBe(
      "Snoozed until you clear it"
    );
    rerender(<FramedBody ask={ask} frame="card" snoozedUntil="2026-10-06T12:00:00Z" />);
    expect(view.container.querySelector("[data-ask-snooze-room]")).toBe(line);
    expect(view.container.querySelector("[data-ask-snoozed] time")?.getAttribute("datetime")).toBe(
      "2026-10-06T12:00:00Z"
    );
  } finally {
    view.unmount();
  }
});

/** Each table of the issue page's list, its words being their keys: a surface with no tooltips,
 *  for the body to be drawn on, which the body reads no word of. */
function wordsByKey<Table>(): Table {
  return new Proxy({}, { get: (_table, key) => String(key) }) as Table;
}

const NO_TOOLTIPS: PageWords = {
  ANSWER_LINES: wordsByKey(),
  AUTHOR_KIND_WORDS: wordsByKey(),
  CONTROL_LABELS: wordsByKey(),
  PROPERTY_LABELS: wordsByKey(),
  STATE_LINES: wordsByKey(),
  authorText: { "data-author-text": "" },
  issueStatusWord: (token) => token,
  pageChrome: { "data-page-chrome": "" },
};

test("the question is drawn whole, with its picture", async () => {
  const view = draw(
    <Body
      ask={openAsk({
        question:
          "Which release path?\n\nThe map shows both.\n\n![Rollout map](dispatch://CORE-1/artifact/rollout-png@v1)",
      })}
    />
  );
  try {
    const body = within(bodyOf(view.container));
    expect(await body.findByText("Which release path?")).toBeTruthy();
    expect(body.getByText("The map shows both.")).toBeTruthy();
    expect(await body.findByRole("img", { name: "Rollout map" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("each option keeps its description, its role and the option mark", async () => {
  const single = draw(
    <Body
      ask={openAsk({ options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }] })}
    />
  );
  try {
    const body = within(bodyOf(single.container));
    const ship = await body.findByRole("radio", { name: "Ship Release it" });
    expect(ship).toHaveAttribute("data-ask-option", "");
    expect(await body.findByRole("radio", { name: "Hold" })).toHaveAttribute("data-ask-option", "");
  } finally {
    single.unmount();
  }
  const multiple = draw(<Body ask={openAsk({ multiple: true })} />);
  try {
    const body = within(bodyOf(multiple.container));
    expect(await body.findByRole("checkbox", { name: "Ship" })).toHaveAttribute(
      "data-ask-option",
      ""
    );
  } finally {
    multiple.unmount();
  }
});

test("Other keeps its role, and carries no option mark and no description", async () => {
  const view = draw(<Body ask={openAsk()} />);
  try {
    const root = bodyOf(view.container);
    const other = await within(root).findByRole("radio", { name: "Other" });
    expect(other).not.toHaveAttribute("data-ask-option");
    expect(root.querySelectorAll("[data-ask-option]")).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("the answer box stands in place under the options with the split button's action, and Save answer beside Cancel while an answer changes", async () => {
  const user = userEvent.setup();
  const open = draw(<Body ask={openAsk()} />);
  try {
    const body = within(bodyOf(open.container));
    const hold = await body.findByRole("radio", { name: "Hold" });
    // The box is named for what it holds while no option is picked: a question back.
    const box = body.getByRole("textbox", { name: "Ask a question back" });
    expect(box).toHaveAttribute("data-ask-answer", "");
    // With no option picked the action is Ask back.
    const action = body.getByRole("button", { name: "Ask back" });
    expect(precedes(hold, box)).toBe(true);
    expect(precedes(box, action)).toBe(true);
    expect(body.queryByRole("button", { name: "Add a note or answer in your own words" })).toBe(
      null
    );
  } finally {
    open.unmount();
  }

  const mine = draw(<Body ask={answeredAsk({ author: ASKER })} />);
  try {
    const body = within(bodyOf(mine.container));
    await user.click(await body.findByRole("button", { name: "Change answer" }));
    const box = within(bodyOf(mine.container)).getByRole("textbox", { name: "Your answer" });
    expect((box as HTMLTextAreaElement).value).toBe("First note");
    const save = within(bodyOf(mine.container)).getByRole("button", { name: "Save answer" });
    const cancel = within(bodyOf(mine.container)).getByRole("button", { name: "Cancel" });
    expect(save.parentElement).toBe(cancel.parentElement);
    expect(precedes(save, cancel)).toBe(true);
  } finally {
    mine.unmount();
  }
});

// On an ask that offers options - a question with options, and an approval request - an answer
// is an option, or Other with the reader's own words, so what the box holds while none is picked
// is a question back: the action reads Ask back, and the menu holds no Ask back.
test("on an ask that offers options the action reads Ask back until an option is picked, and the menu holds no Ask back", async () => {
  const user = userEvent.setup();
  // Each ask its own id, so no draft one leaves in its box is the next one's (`useAnswerDraft`).
  for (const [ask, option] of [
    [openAsk({ id: "ask-options" }), "Hold"],
    [{ ...approvalAsk(), id: "ask-approval" }, "Approve"],
  ] as const) {
    const view = draw(<Body ask={ask} />);
    try {
      const root = bodyOf(view.container);
      const body = within(root);
      await body.findByRole("radio", { name: option });
      // With nothing to send, Ask back refuses with its reason and is not disabled: a press
      // keeps the focus and sends nothing.
      const askBack = body.getByRole("button", { name: "Ask back" });
      expect(body.queryByRole("button", { name: "Answer" }), ask.kind).toBe(null);
      expect(askBack).toBeEnabled();
      expect(askBack).toHaveAttribute("aria-disabled", "true");
      expect(askBack).toHaveAccessibleDescription("Write something first.");
      await user.click(askBack);
      expect(askBack).toHaveFocus();
      expect(body.queryByText(/^(Sending…|Answering…|Could not send)/)).toBe(null);
      // The box holds a question back, which the action sends.
      const box = root.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
      if (box === null) throw new Error("the body draws no answer box");
      expect(box).toHaveAttribute("placeholder", "Ask a question back");
      await user.click(box);
      await user.paste("Can we wait for the freeze?");
      expect(body.getByRole("button", { name: "Ask back" })).not.toHaveAttribute("aria-disabled");
      const items = (await menuOf(user, root)).flat();
      expect(items, ask.kind).not.toContain("Ask back");
      expect(items, ask.kind).toContain("Hand this question to…");
      // Picking an option makes the action Answer.
      await user.click(body.getByRole("radio", { name: option }));
      expect(body.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
      expect(body.queryByRole("button", { name: "Ask back" })).toBe(null);
    } finally {
      view.unmount();
    }
  }
  // Other is an answer in the reader's own words, so picking it makes the action Answer too.
  const other = draw(<Body ask={openAsk({ id: "ask-other" })} />);
  try {
    const body = within(bodyOf(other.container));
    await user.click(await body.findByRole("radio", { name: "Other" }));
    expect(body.getByRole("button", { name: "Answer" })).toHaveAccessibleDescription(
      "Pick an option or write an answer."
    );
    expect(body.queryByRole("button", { name: "Ask back" })).toBe(null);
  } finally {
    other.unmount();
  }
});

// The body's question and options stand in a card that a decision block draws inside its live
// document, so a keystroke that draws them again holds the reader's typing up. The box is the one
// part of the body a keystroke draws: the rest is drawn again when a fact of the words changes,
// such as the box going from empty to holding them, and not at each keystroke.
test("a keystroke in the answer box draws the box and not the question or the options", async () => {
  const user = userEvent.setup();
  const drawn: string[] = [];
  const counted: AskTextRenderer = (text) => {
    drawn.push(text.markdown);
    return <p>{text.markdown}</p>;
  };
  const view = draw(<Body ask={openAsk({ id: "ask-typed" })} renderText={counted} />);
  try {
    const root = bodyOf(view.container);
    await within(root).findByRole("radio", { name: "Hold" });
    const box = root.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    if (box === null) throw new Error("the body draws no answer box");
    await user.click(box);
    await user.keyboard("C");
    drawn.length = 0;
    await user.keyboard("an we wait?");
    expect(box).toHaveValue("Can we wait?");
    expect(drawn).toEqual([]);
  } finally {
    view.unmount();
  }
});

// On an ask that offers no options the box's text is the answer: Answer is the action, the menu's
// Ask back sends what the box holds as a question back, and an answer that reads as a question
// offers Ask back instead and Answer with it anyway.
test("on an ask with no options Ask back is the split button's menu item, and a question-shaped answer offers Ask back instead and Answer with it anyway", async () => {
  const user = userEvent.setup();
  const posted = answerIssueComments();
  const view = draw(<Body ask={openAsk({ options: [] })} />);
  try {
    const body = within(bodyOf(view.container));
    // With nothing to send, Answer refuses with its reason and is not disabled: a press keeps
    // the focus and sends nothing.
    const answer = await body.findByRole("button", { name: "Answer" });
    expect(answer).toBeEnabled();
    expect(answer).toHaveAttribute("aria-disabled", "true");
    expect(answer).toHaveAccessibleDescription("Pick an option or write an answer.");
    await user.click(answer);
    expect(answer).toHaveFocus();
    // The menu's Ask back refuses the empty box with its own reason, and sends nothing.
    await user.click(body.getByRole("button", { name: "More actions" }));
    const item = await within(document.body).findByRole("menuitem", { name: "Ask back" });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription("Write something first.");
    await user.click(item);
    expect(posted).not.toHaveBeenCalled();
    // The box is the answer's throughout: on an ask with no options its words are the answer
    // unless the reader sends them as a question back.
    const box = body.getByRole("textbox", { name: "Your answer" });
    await user.click(box);
    await user.paste("Can we wait for the freeze?");
    expect(body.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
    await user.click(body.getByRole("button", { name: "Answer" }));
    const choice = await body.findByRole("group", { name: "Your answer reads as a question" });
    expect(within(choice).getByRole("button", { name: "Ask back instead" })).toBeTruthy();
    expect(within(choice).getByRole("button", { name: "Answer with it anyway" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// The menu's Ask back sends what the box holds as a question back at once, through the send the
// main half's Ask back uses, and never changes the main half's label: it stays Answer, since an
// ask with no options takes the box as its answer, and an ask with options takes it as an answer
// once an option is picked. (`b` is the card's own key, which the card's keys test presses:
// `inbox/AskCard.r7.test.tsx`.)
for (const [name, ask, pick] of [
  ["an ask with no options", openAsk({ id: "ask-b-none", options: [] }), undefined],
  ["an ask with options and a pick", openAsk({ id: "ask-b-options" }), "Hold"],
] as const) {
  test(`on ${name}, the menu's Ask back sends the box as a question back at once`, async () => {
    const user = userEvent.setup();
    const posted = answerIssueComments();
    const view = draw(<Body ask={ask} />);
    try {
      const root = bodyOf(view.container);
      const body = within(root);
      if (pick !== undefined) await user.click(await body.findByRole("radio", { name: pick }));
      const action = await body.findByRole("button", { name: "Answer" });
      const box = body.getByRole("textbox", { name: "Your answer" });
      await user.click(box);
      await user.paste("Can we wait for the freeze?");
      await user.click(body.getByRole("button", { name: "More actions" }));
      await user.click(await within(document.body).findByRole("menuitem", { name: "Ask back" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[1]).toEqual({
        ask_id: ask.id,
        body: "Can we wait for the freeze?",
      });
      // The main half never turned into Ask back: it is the answer's, as it was.
      expect(action).toHaveTextContent(/^(Answer|Answering…)/);
      expect(body.queryByRole("button", { name: "Ask back" })).toBe(null);
    } finally {
      view.unmount();
    }
  });
}

// Over an empty box the menu's Ask back refuses, as the main half's Ask back does, and sends
// nothing.
test("with an empty box the menu's Ask back refuses and sends nothing", async () => {
  const user = userEvent.setup();
  const posted = answerIssueComments();
  const view = draw(<Body ask={openAsk({ id: "ask-b-empty", options: [] })} />);
  try {
    const body = within(bodyOf(view.container));
    await body.findByRole("textbox", { name: "Your answer" });
    await user.click(body.getByRole("button", { name: "More actions" }));
    const item = await within(document.body).findByRole("menuitem", { name: "Ask back" });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription("Write something first.");
    await user.click(item);
    expect(posted).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

// The menu offers Ask back wherever the main half reads Answer, and never repeats it where the
// main half already asks back.
test("the menu offers Ask back only where the main half reads Answer", async () => {
  const user = userEvent.setup();
  const options = draw(<Body ask={openAsk({ id: "ask-menu-options" })} />);
  try {
    const root = bodyOf(options.container);
    const body = within(root);
    await body.findByRole("button", { name: "Ask back" });
    expect((await menuOf(user, root)).flat()).not.toContain("Ask back");
    await user.click(body.getByRole("radio", { name: "Hold" }));
    await body.findByRole("button", { name: "Answer" });
    expect((await menuOf(user, root)).flat()).toContain("Ask back");
  } finally {
    options.unmount();
  }
  const none = draw(<Body ask={openAsk({ id: "ask-menu-none", options: [] })} />);
  try {
    const root = bodyOf(none.container);
    await within(root).findByRole("button", { name: "Answer" });
    expect((await menuOf(user, root)).flat()).toContain("Ask back");
  } finally {
    none.unmount();
  }
});
// The choice a question-shaped answer offers is the form's, which outlives the body that drew it:
// an ask closed and reopened elsewhere draws it again. Ask back instead takes the focus for the
// reader's own submit, once: drawn again after the close took away the reader's control or Ask
// back instead itself, the focus on the body, it takes none, whether or not the reader acted
// meanwhile. The module doc of `components/focus-place.ts` states the rule.
test.each(["after the reader acted elsewhere", "with no act of the reader's since"] as const)(
  "Ask back instead drawn again for the kept choice, %s, takes no focus",
  async (since) => {
    const user = userEvent.setup();
    const draft = "Can we try the smaller batch first?";
    const open = openAsk({ options: [] });
    const withdrawn = openAsk({
      resolution: {
        actor: { id: "bob", kind: "user" },
        at: "2026-10-08T03:00:00Z",
        kind: "withdrawn",
        reason: "Withdrawn by the close of CORE-1.",
      },
      options: [],
      state: "resolved",
    });
    const held: { reopen?: (isOpen: boolean) => void } = {};
    function Reopened(): ReactNode {
      const [isOpen, setOpen] = useState(true);
      held.reopen = setOpen;
      return (
        <>
          {/* The page's own control, which the close takes away, as it takes Edit title. */}
          {isOpen ? <button type="button">Edit title</button> : null}
          <Body ask={isOpen ? open : withdrawn} />
        </>
      );
    }
    const view = draw(<Reopened />);
    try {
      const page = within(view.container);
      await user.click(await page.findByRole("textbox", { name: "Your answer" }));
      await user.paste(draft);
      await user.click(page.getByRole("button", { name: "Answer" }));
      const offered = await page.findByRole("button", { name: "Ask back instead" });
      expect(offered, "the reader's own submit gave Ask back instead no focus").toHaveFocus();

      if (since === "after the reader acted elsewhere") {
        await user.click(page.getByRole("button", { name: "Edit title" }));
      }
      act(() => held.reopen?.(false));
      expect(page.queryByRole("button", { name: "Ask back instead" })).toBe(null);
      expect(document.activeElement, "the close did not leave the focus on the body").toBe(
        document.body
      );

      act(() => held.reopen?.(true));
      await page.findByRole("button", { name: "Ask back instead" });
      expect(page.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" }).value).toBe(
        draft
      );
      expect(document.activeElement, "Ask back instead drawn again took the focus").toBe(
        document.body
      );
    } finally {
      view.unmount();
    }
  }
);

test("an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff", async () => {
  const view = draw(<Body ask={approvalAsk()} kindWords />);
  try {
    const body = within(bodyOf(view.container));
    expect(body.getByText("Approval requested")).toBeTruthy();
    expect(body.getByRole("link", { name: /spec\.md/ })).toBeTruthy();
    expect(await body.findByRole("radio", { name: "Approve" })).toBeTruthy();
    expect(await body.findByRole("radio", { name: "Request changes" })).toBeTruthy();
    expect(body.queryByRole("radio", { name: "Other" })).toBe(null);
    const line = body.getByText(/^Approved at version 11 on/);
    expect(line.textContent).toBe("Approved at version 11 on 2026-10-05 by alice");
    expect(body.getByRole("button", { name: "Show diff" })).toBeTruthy();
    // An approval request is answered with Approve or Request changes, and has no Decline.
    expect(body.queryByRole("button", { name: "Decline to answer" })).toBe(null);
  } finally {
    view.unmount();
  }
});

test("an anchored ask draws its quote and its document, and a block ask its Open in document link", async () => {
  const anchored = draw(
    <Body
      ask={{
        ...openAsk({
          anchor: {
            artifact_id: "artifact-design",
            block_id: "section-1",
            mark_id: "mark-1",
            orphaned: false,
            quote: "The chosen passage.",
            version: 1,
          },
        }),
        anchor_artifact: {
          name: "Design notes",
          primary: false,
          project: "CORE",
          slug: "design-notes",
        },
      }}
    />
  );
  try {
    const body = within(bodyOf(anchored.container));
    expect(body.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/design-notes#b-section-1"
    );
    expect(body.getByText("The chosen passage.")).toBeTruthy();
  } finally {
    anchored.unmount();
  }
  // Drawn outside its block, a block ask's question is read from its document with the marks the
  // ask's plain question leaves out (`useBlockQuestion`); this document holds no such block, so
  // the body draws the ask's own question.
  const documentRead = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [],
    markdown: "",
  } as never);
  const block = draw(
    <Body
      ask={openAsk({
        block_artifact: { id: "artifact-design", primary: false, slug: "design-notes" },
        block_id: "decision-1",
      })}
    />
  );
  try {
    expect(
      within(bodyOf(block.container)).getByRole("link", { name: "Open in document" })
    ).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-notes#b-decision-1");
    await waitFor(() => expect(documentRead).toHaveBeenCalledWith("artifact-design"));
  } finally {
    block.unmount();
    documentRead.mockRestore();
  }
});

test("an open question names whose turn it is only where it is not the reader's, and its menu holds Hand this question to… and Decline to answer", async () => {
  const user = userEvent.setup();
  const mine = draw(<Body ask={openAsk({ waiting_on_person: "alice" })} />);
  try {
    const body = within(bodyOf(mine.container));
    await body.findByRole("radio", { name: "Hold" });
    // The reader's own question waits on them wherever it is drawn.
    expect(body.queryByTestId("turn-ask-1")).toBe(null);
    expect(body.queryByText(/Asked of/)).toBe(null);
    expect(body.queryByRole("combobox", { name: "Hand this question to" })).toBe(null);
    expect(body.queryByRole("button", { name: "Decline to answer" })).toBe(null);
    await user.click(body.getByRole("button", { name: "More actions" }));
    const page = within(document.body);
    expect(await page.findByRole("menuitem", { name: "Hand this question to…" })).toBeTruthy();
    expect(page.getByRole("menuitem", { name: "Decline to answer" })).toBeTruthy();
  } finally {
    mine.unmount();
  }
  const theirs = draw(<Body ask={openAsk({ waiting_on: "agent" })} />);
  try {
    const body = within(bodyOf(theirs.container));
    expect((await body.findByTestId("turn-ask-1")).textContent).toBe("Waiting on carol");
  } finally {
    theirs.unmount();
  }
  const handedOn = draw(
    <Body
      ask={openAsk({
        asked_of: "bob",
        asked_of_at: "2026-10-08T00:10:00Z",
        asked_of_by: "dana",
        waiting_on_person: "bob",
      })}
    />
  );
  try {
    const body = bodyOf(handedOn.container);
    expect((await within(body).findByTestId("turn-ask-1")).textContent).toBe("Waiting on bob,");
    expect(body.querySelector("[data-ask-handed-on]")?.textContent).toMatch(/^handed on by dana /);
  } finally {
    handedOn.unmount();
  }
});

// R6 of INFRA-3135, a reader keeps what they can do on main (the red team's check (a) of
// 2026-11-27 19:0xZ): main's hand-on was a native select, whose open list headed the people with
// `<option disabled value="">Nobody</option>`, the option it held where the server names nobody.
// The shared list keeps that row: first, held, marked picked where the ask names nobody, and taken
// by no press. The card's own hand-on is its menu's Hand this question to… (`useAskCardMenu`);
// this list is `AskHandOn`'s, which a host draws beside the card: an issue's focused node, and an
// Inbox row whose hand-on is out or refused.
test("the hand-on list heads its people with Nobody, picked where the ask names nobody and taken by no press", async () => {
  const user = userEvent.setup();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const handAskTo = answerAskHandOns().mockImplementation(refuse);
  const view = draw(<AskHandOn ask={openAsk()} assignee={null} />);
  // The list is portalled to the body, outside the card's own container.
  const page = within(document.body);
  try {
    await user.click(
      within(view.container).getByRole("button", { name: pickNamed("Hand this question to") })
    );
    const list = await page.findByRole("listbox", { name: "Hand this question to options" });
    await within(list).findByRole("option", { name: "bob" });
    const nobody = within(list).getByRole("option", { name: "Nobody" });
    expect(within(list).getAllByRole("option")[0]).toBe(nobody);
    expect(nobody).toHaveAttribute("aria-disabled", "true");
    expect(nobody).toHaveAttribute("aria-selected", "true");
    await user.click(nobody);
    expect(page.getByRole("listbox", { name: "Hand this question to options" })).toBe(list);
    expect(handAskTo).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
  }
});

test("a settled ask draws its record, with its badge, inside the element its test id names", async () => {
  const declined = draw(
    <Body
      ask={openAsk({
        resolution: {
          actor: { id: "alice", kind: "user" },
          at: "2026-10-08T03:00:00Z",
          kind: "declined",
          reason: "Not mine to answer.",
        },
        state: "resolved",
      })}
    />
  );
  try {
    const record = within(declined.container).getByTestId("ask-ask-1");
    expect(record.querySelector("[data-ask-body]")).not.toBe(null);
    expect(within(record).getByTestId("ask-resolution-badge").textContent).toBe("Declined");
    expect(within(record).queryByRole("textbox")).toBe(null);
  } finally {
    declined.unmount();
  }
  const answered = draw(<Body ask={answeredAsk({ author: ASKER })} />);
  try {
    const record = within(answered.container).getByTestId("ask-ask-1");
    expect(record.querySelector("[data-ask-body]")).not.toBe(null);
    expect(record.textContent).toContain("Answered by");
    expect(within(record).getByRole("button", { name: "Change answer" })).toBeTruthy();
  } finally {
    answered.unmount();
  }
});

test("the first line draws the kind, the author and the time on a line of its own above the question", async () => {
  const card = draw(<Body ask={approvalAsk()} kindWords />);
  try {
    const body = bodyOf(card.container);
    const words = await within(body).findByText("Approve spec.md (version 12)?");
    const kind = within(body).getByText("question", { exact: true });
    // The line's end holds what leads it and who asked in a part of their own, beside the label
    // and the copy control (`CardAskHeader`), so it is found by its own mark.
    const end = kind.closest<HTMLElement>("[data-ask-card-end]");
    if (end === null) throw new Error("the kind stands in no line");
    // The line's end and the words share one row, the end first, and the end holds none of the
    // words: they have a line of their own under it.
    expect(end.parentElement?.contains(words)).toBe(true);
    expect(end.contains(words)).toBe(false);
    expect(precedes(end, words)).toBe(true);
    // On the line: the approval's mark beside the kind, then who asked, then when.
    const mark = within(end).getByText("Approval requested");
    const author = within(end).getByText("carol");
    const time = end.querySelector("time");
    if (time === null) throw new Error("the first line draws no time");
    expect(precedes(mark, kind)).toBe(true);
    expect(precedes(kind, author)).toBe(true);
    expect(precedes(author, time)).toBe(true);
    // The first time the body draws is the first line's.
    expect(body.querySelector("time")).toBe(time);
    expect(body.querySelector("[data-ask-bullet]")).not.toBe(null);
  } finally {
    card.unmount();
  }

  // In a document's ask block the block draws the question and the kind; the line keeps who
  // asked and when.
  const block = draw(<Body ask={openAsk()} frame="block" />);
  try {
    const body = within(bodyOf(block.container));
    await body.findByRole("radio", { name: "Ship" });
    expect(body.queryByText("Which release path?")).toBe(null);
    expect(body.queryByText("question", { exact: true })).toBe(null);
    expect(body.getByText("carol")).toBeTruthy();
    expect(bodyOf(block.container).querySelector("time")).not.toBe(null);
    expect(bodyOf(block.container).querySelector("[data-ask-bullet]")).toBe(null);
  } finally {
    block.unmount();
  }
});

test("a rewrite's badge stands in the first line's end, in who asked and when, after the time", async () => {
  const rewritten = openAsk({
    rewrite: {
      at: "2026-10-08T00:05:00Z",
      by: "person",
      original: { body: "Ship or hold?", options: [{ label: "Ship" }, { label: "Hold" }] },
      state: "rewritten",
    },
  });
  const card = draw(<Body ask={rewritten} />);
  try {
    const body = bodyOf(card.container);
    const badge = await within(body).findByRole("button", { name: "Rewritten" });
    const end = within(body)
      .getByText("question", { exact: true })
      .closest<HTMLElement>("[data-ask-card-end]");
    if (end === null) throw new Error("the kind stands in no line");
    const asked = end.querySelector("[data-ask-card-asked]");
    if (asked === null) throw new Error("the line draws no who asked and when");
    const time = asked.querySelector("time");
    if (time === null) throw new Error("who asked and when draw no time");
    // On the line itself, in the part that holds who asked and when, after the time: not on a
    // row of its own under the line, which would move the question's words down.
    expect(end.contains(badge)).toBe(true);
    expect(asked.contains(badge)).toBe(true);
    expect(precedes(time, badge)).toBe(true);
  } finally {
    card.unmount();
  }
});

test("inside NoTooltips no time carries a title", async () => {
  const outside = draw(<Body ask={approvalAsk()} />);
  try {
    const body = bodyOf(outside.container);
    await within(body).findByRole("radio", { name: "Approve" });
    const times = [...body.querySelectorAll("time")];
    // The first line's time, and the earlier approval's.
    expect(times).toHaveLength(2);
    for (const time of times) expect(time.hasAttribute("title")).toBe(true);
  } finally {
    outside.unmount();
  }
  const inside = draw(
    <PageWordsProvider words={NO_TOOLTIPS}>
      <Body ask={approvalAsk()} />
    </PageWordsProvider>
  );
  try {
    const body = bodyOf(inside.container);
    await within(body).findByRole("radio", { name: "Approve" });
    const times = [...body.querySelectorAll("time")];
    expect(times).toHaveLength(2);
    for (const time of times) expect(time.hasAttribute("title")).toBe(false);
  } finally {
    inside.unmount();
  }
});

test("the ask body sends no request", async () => {
  // A client that fails any call: every request the page makes goes through `fetch`.
  const request = spyOn(globalThis, "fetch").mockRejectedValue(
    new Error("the ask body sent a request")
  );
  const view = draw(
    <Body agentNames="cache" ask={approvalAsk()} kindWords renderText={plainText} />
  );
  try {
    const body = within(bodyOf(view.container));
    expect(await body.findByRole("radio", { name: "Approve" })).toBeTruthy();
    expect(body.getByRole("textbox", { name: "Ask a question back" })).toBeTruthy();
    expect(body.getByRole("button", { name: "More actions" })).toBeTruthy();
    // Every read the body could start has had its chance to.
    await waitFor(() => expect(body.getByText(/^Approved at version 11/)).toBeTruthy());
    const tick = Promise.withResolvers<void>();
    setTimeout(tick.resolve, 0);
    await tick.promise;
    expect(request).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    request.mockRestore();
  }
});

test("the urgency word stands beside the kind where the caller sets it, and nowhere else", async () => {
  const set = draw(<Body ask={openAsk({ urgency: "high" })} kindWords />);
  try {
    const body = bodyOf(set.container);
    const kind = await within(body).findByText("question", { exact: true });
    const high = within(body).getByText("High", { exact: true });
    // The urgency word, then the mark between them, then the kind: side by side on one line.
    expect(high.parentElement).toBe(kind.parentElement);
    expect(high.nextElementSibling?.nextElementSibling).toBe(kind);
  } finally {
    set.unmount();
  }
  const unset = draw(<Body ask={openAsk({ urgency: "high" })} />);
  try {
    const body = bodyOf(unset.container);
    await within(body).findByText("question", { exact: true });
    expect(within(body).queryByText("High", { exact: true })).toBe(null);
  } finally {
    unset.unmount();
  }
  // An ask of urgency med or low carries no word, wherever it is set.
  const med = draw(<Body ask={openAsk({ urgency: "med" })} kindWords />);
  try {
    const body = bodyOf(med.container);
    await within(body).findByText("question", { exact: true });
    expect(within(body).queryByText("Medium", { exact: true })).toBe(null);
  } finally {
    med.unmount();
  }
});

/** The menu the split button of `body` opens: each group's items, by name. It closes the menu
 *  again. */
async function menuOf(user: UserEvent, body: HTMLElement): Promise<string[][]> {
  await user.click(within(body).getByRole("button", { name: "More actions" }));
  const menu = await within(document.body).findByRole("menu", { name: "More actions" });
  const groups = Array.from(menu.querySelectorAll("[data-ask-menu] > div"), (group) =>
    Array.from(
      group.querySelectorAll<HTMLElement>("[role=menuitem]"),
      (item) => item.getAttribute("aria-label") ?? ""
    )
  );
  await user.keyboard("{Escape}");
  return groups;
}

/** Each host draws the shared card; page hosts use the page palette without tooltips. */
const HOSTS: readonly { readonly name: string; readonly draw: (ask: Ask) => ReactNode }[] = [
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} />,
    name: "the Inbox row",
  },
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} variant="full" />,
    name: "the reading pane",
  },
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} thread="inline" variant="full" />,
    name: "a reply thread's question card",
  },
  {
    draw: (ask) => (
      <AskCard
        ask={ask}
        initialThread={thread(ask)}
        markRead
        thread="collapsed"
        variant="compact"
      />
    ),
    name: "the Conversation tab",
  },
  {
    draw: (ask) => <AskCard ask={ask} documentLink={false} markRead variant="compact" />,
    name: "the margin",
  },
  {
    draw: (ask) => (
      <AskCard ask={ask} frame="block" markRead thread="collapsed" variant="compact" />
    ),
    name: "a decision block",
  },
  {
    draw: (ask) => <AskCard ask={ask} initialThread={thread(ask)} palette="main" />,
    name: "Dashboard's waiting list",
  },
  {
    draw: (ask) => (
      <PageWordsProvider words={NO_TOOLTIPS}>
        <AskCard ask={ask} initialThread={thread(ask)} palette="page" />
      </PageWordsProvider>
    ),
    name: "a Dashboard thread item",
  },
  {
    draw: (ask) => (
      <PageWordsProvider words={NO_TOOLTIPS}>
        <AskCard ask={ask} initialThread={thread(ask)} palette="page" />
      </PageWordsProvider>
    ),
    name: "the outline page's thread record",
  },
];

// On every surface that draws an open ask: one split button, whose action is Ask back on an ask
// that offers options while none is picked and Answer on one that offers none, and whose menu
// holds the card's other actions in three groups, Ask back among them where the action reads
// Answer, a shorter menu on an approval request, and no split button on the Answers page's
// change card, which keeps Save answer.
test("AskBody draws the split button on every host", async () => {
  const user = userEvent.setup();
  const asks = [
    {
      action: "Ask back",
      ask: openAsk(),
      menu: [
        ["Rewrite", "Hand this question to…"],
        ["Decline to answer"],
        ["Define selected words"],
      ],
    },
    {
      action: "Ask back",
      ask: approvalAsk(),
      menu: [["Hand this question to…"], ["Define selected words"]],
    },
    {
      action: "Answer",
      ask: openAsk({ id: "ask-free", options: [] }),
      menu: [
        ["Rewrite", "Ask back", "Hand this question to…"],
        ["Decline to answer"],
        ["Define selected words"],
      ],
    },
  ];
  // A host that hands the card no thread reads it (the margin, a decision block).
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) => {
    const drawn = asks.find((one) => one.ask.id === id)?.ask ?? openAsk();
    return thread(drawn);
  });
  try {
    for (const host of HOSTS) {
      for (const { action, ask, menu } of asks) {
        const view = draw(host.draw(ask));
        try {
          const body = bodyOf(view.container);
          const named = `${host.name}, ${ask.kind} with ${ask.options?.length ?? 0} options`;
          expect(
            await within(body).findAllByRole("button", { name: "More actions" }),
            host.name
          ).toHaveLength(1);
          expect(within(body).getByRole("button", { name: action }), named).toBeTruthy();
          expect(await menuOf(user, body), named).toEqual(menu);
        } finally {
          view.unmount();
        }
      }
    }

    // The Answers page's card changes a recorded answer: Save answer, and no split button.
    const answered = answeredAsk({ author: ASKER });
    const change = draw(<AskCard ask={answered} initialThread={thread(answered)} mode="change" />);
    try {
      const body = within(change.container);
      expect(await body.findByRole("button", { name: "Save answer" })).toBeTruthy();
      expect(body.queryByRole("button", { name: "More actions" })).toBe(null);
    } finally {
      change.unmount();
    }
  } finally {
    getAsk.mockRestore();
  }
});

test("a Rewrite failed badge on an answered ask offers no retry and no Try again (r)", async () => {
  const user = userEvent.setup();
  const rewriteAsk = spyOn(api, "rewriteAsk").mockImplementation(refuse);
  const answered = answeredAsk({
    author: ASKER,
    rewrite: {
      at: "2026-10-05T14:30:00Z",
      by: "person",
      original: { body: "Which service moves first?" },
      reason: "Model timed out.",
      state: "failed",
    },
  });
  const view = draw(<AskCard ask={answered} initialThread={thread(answered)} mode="change" />);
  try {
    const badge = await within(view.container).findByRole("button", { name: "Rewrite failed" });
    expect(badge).toHaveAttribute("title", "Model timed out.");
    expect(badge.getAttribute("title")).not.toContain("Try again (r)");
    await user.click(badge);
    expect(rewriteAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    rewriteAsk.mockRestore();
  }
});

test("after a failed rewrite press, an ask read with a later rewrite shows that rewrite", async () => {
  const user = userEvent.setup();
  const rewrite = mock(() => Promise.reject(new Error("Quota exceeded")));
  const initial = openAsk();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const { rerender, view } = renderCard(<Body ask={initial} rewrite={rewrite} />, queryClient);
  try {
    const body = bodyOf(view.container);
    await user.click(within(body).getByRole("button", { name: "More actions" }));
    await user.click(within(document.body).getByRole("menuitem", { name: "Rewrite" }));

    const failed = await within(body).findByRole("button", { name: "Rewrite failed" });
    expect(failed.getAttribute("title")).toContain("Quota exceeded");
    expect(rewrite).toHaveBeenCalledTimes(1);

    const updated = openAsk({
      question: "Clearer wording of the question.",
      rewrite: {
        at: new Date(Date.now() + 60_000).toISOString(),
        by: "person",
        original: { body: initial.question },
        state: "rewritten",
      },
    });
    rerender(<Body ask={updated} rewrite={rewrite} />);
    expect(await within(body).findByRole("button", { name: "Rewritten" })).toBeTruthy();
    expect(within(body).queryByRole("button", { name: "Rewrite failed" })).toBeNull();
  } finally {
    view.unmount();
  }
});
