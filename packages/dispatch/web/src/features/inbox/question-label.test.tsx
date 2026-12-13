import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import {
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../__tests__/reading-math";
import {
  answerAskAnswers,
  answerAskDeclines,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { AskRead, AskWithTrees, DisplayTree, IssueReferenceSummary } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { AskReplyComposer } from "./AskThread";
import type { OwnedAsk } from "./ask-name";
import { useQuestionLabel } from "./question-label";

/**
 * The label of every write on an ask - the line the Writes indicator reads - holds the question's
 * plain-text projection (`useQuestionLabel`), never its markdown: the bold goes, and the
 * `dispatch://` address reads as its issue's key alone, with no status and no title. CORE-2's
 * summary is in the cache before the card draws, so the issue is read at once and what each row
 * reads is the label, never whether the reference resolves.
 */
const QUESTION = "**Ship** it? dispatch://CORE-2";
const PROJECTED = "Ship it? CORE-2";

const summary: IssueReferenceSummary = {
  documents: [],
  key: "CORE-2",
  project: "CORE",
  status: "in_progress",
  title: "Cut the release",
};

let whoAmI: Mock<typeof api.whoAmI>;
let getReferences: Mock<typeof api.getReferences>;
let getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "ask-1", kind: "ask" }),
  });
  getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
});

afterEach(() => {
  whoAmI.mockRestore();
  getReferences.mockRestore();
  getIssueSubscribers.mockRestore();
});

/** An open question on CORE-1 whose words are `QUESTION`, carrying the reading the server sends
 *  beside them, as an Inbox read does. */
function openAsk(
  overrides: Partial<OwnedAsk> = {}
): OwnedAsk & Pick<AskWithTrees, "question_tree"> {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: QUESTION,
    question_tree: displayTree(QUESTION),
    state: "open",
    urgency: "med",
    waiting_on: "human",
    ...overrides,
  };
}

function thread(ask: OwnedAsk): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

/** `node` over a client signed in as alice that already holds CORE-2's summary, under the key
 *  registry an open dialog reaches Escape through. */
function draw(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue-summary", "CORE-2"], summary);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>{node}</KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, view };
}

/** The label of the one write out on `client`, once it has gone. */
async function labelOut(client: QueryClient): Promise<string | undefined> {
  await waitFor(() => expect(writesOf(client).rows()).toHaveLength(1));
  return writesOf(client).rows()[0]?.label;
}

/** A write that stays out, so its line is still in the store when the row reads it. */
const neverAnswered = <T,>(): Promise<T> => Promise.withResolvers<T>().promise;

test("an answer's label reads the question's plain-text projection", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  answerAskAnswers().mockImplementation(neverAnswered);
  const { client, view } = draw(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await user.click(card.getByLabelText("Your answer"));
    await user.paste("Ship it on Friday.");
    await user.click(card.getByRole("button", { name: "Answer" }));
    expect(await labelOut(client)).toBe(`Answer to “${PROJECTED}”`);
  } finally {
    view.unmount();
    writesOf(client).clear();
  }
});

test("a question back's label reads the question's plain-text projection", async () => {
  const user = userEvent.setup();
  const ask = openAsk();
  answerIssueComments().mockImplementation(neverAnswered);
  const { client, view } = draw(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await user.click(card.getByLabelText("Your answer"));
    await user.paste("Which build?");
    // The menu's Ask back sends the question back in one press.
    await user.click(card.getByRole("button", { name: "More actions" }));
    await user.click(await within(document.body).findByRole("menuitem", { name: "Ask back" }));
    expect(await labelOut(client)).toBe(`Question back on “${PROJECTED}”`);
  } finally {
    view.unmount();
    writesOf(client).clear();
  }
});

test("a reply's label reads the question's plain-text projection", async () => {
  const user = userEvent.setup();
  const ask = openAsk({
    answer: { at: "2026-10-08T01:00:00Z", selected: null, text: "Ship it.", user: "alice" },
    state: "answered",
  });
  answerIssueComments().mockImplementation(neverAnswered);
  const { client, view } = draw(<AskReplyComposer ask={ask} />);
  const form = within(view.container);
  try {
    await user.click(form.getByRole("textbox", { name: "Reply" }));
    await user.paste("Shipped.");
    await user.click(form.getByRole("button", { name: "Reply" }));
    expect(await labelOut(client)).toBe(`Reply on “${PROJECTED}”`);
  } finally {
    view.unmount();
    writesOf(client).clear();
  }
});

test("a decline's label reads the question's plain-text projection", async () => {
  const user = userEvent.setup();
  const ask = openAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskDeclines().mockImplementation(neverAnswered);
  const { client, view } = draw(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    // Decline to answer is the card's menu's, which opens its dialog.
    await user.click(await card.findByRole("button", { name: "More actions" }));
    await user.click(
      await within(document.body).findByRole("menuitem", { name: "Decline to answer" })
    );
    const dialog = card.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    expect(await labelOut(client)).toBe(`Decline of “${PROJECTED}”`);
  } finally {
    view.unmount();
    writesOf(client).clear();
  }
});

/** The reading text of the shared math fixture, each formula a node of the stored tree the server
 *  sends where it stores math, and text in the tree an ordinary server sends: with the label
 *  each tree's projection gives, the whole question, uncut. */
const MATH_LABELS = [
  [
    READING_MATH_TREE,
    "Compare x^2 first. \\frac{a}{b} \\begin{equation}x=y\\end{equation} \\sqrt{y}",
  ],
  [
    READING_MATH_TEXT_TREE,
    "Compare $x^2$ first. $$ \\frac{a}{b} $$ $$ \\begin{equation}x=y\\end{equation} $$ \\sqrt{y}",
  ],
] as const;

/** An open question whose words are `question`, the math fixture's text unless given, read into
 *  `tree`. */
function mathAsk(
  tree: DisplayTree,
  question = READING_MATH_TEXT
): OwnedAsk & Pick<AskWithTrees, "question_tree"> {
  return { ...openAsk({ question }), question_tree: tree };
}

// An answer's label is the question's projection whole: each formula of the stored tree reads as
// its source among the words, both display formulas and the fence after the line, none of it cut
// and no dollar or fence left. Over an ordinary server's tree the same text is characters, and
// the label holds them as that tree reads.
test("write-label: an answer's label holds each stored formula's source among the question's words, uncut", async () => {
  for (const [tree, words] of MATH_LABELS) {
    const user = userEvent.setup();
    const ask = mathAsk(tree);
    answerAskAnswers().mockImplementation(neverAnswered);
    const { client, view } = draw(<AskCard ask={ask} initialThread={thread(ask)} />);
    const card = within(view.container);
    try {
      await user.click(card.getByLabelText("Your answer"));
      await user.paste("Ship it on Friday.");
      await user.click(card.getByRole("button", { name: "Answer" }));
      expect(await labelOut(client)).toBe(`Answer to “${words}”`);
    } finally {
      view.unmount();
      writesOf(client).clear();
    }
  }
});

// Rewrite names its write by the same projection of the question the card's form reads
// (`useAskAnswerForm`'s `questionLabel`), so a stored formula reads there as its source too.
test("write-label: a Rewrite's label holds each stored formula's source among the question's words, uncut", async () => {
  for (const [tree, words] of MATH_LABELS) {
    const user = userEvent.setup();
    const ask = mathAsk(tree);
    const rewriteAsk = spyOn(api, "rewriteAsk").mockImplementation(neverAnswered);
    const { client, view } = draw(<AskCard ask={ask} initialThread={thread(ask)} />);
    const card = within(view.container);
    try {
      await user.click(await card.findByRole("button", { name: "More actions" }));
      await user.click(await within(document.body).findByRole("menuitem", { name: "Rewrite" }));
      expect(await labelOut(client)).toBe(`Rewrite of “${words}”`);
    } finally {
      view.unmount();
      writesOf(client).clear();
      rewriteAsk.mockRestore();
    }
  }
});

/** The line `useQuestionLabel` gives a write on `mathAsk(tree, question)`, drawn, and noted at
 *  each render in `lines`. */
function QuestionLine({
  lines,
  question,
  tree,
}: {
  lines: string[];
  question?: string;
  tree: DisplayTree;
}): ReactNode {
  const { line, reads } = useQuestionLabel(mathAsk(tree, question));
  const drawn = line();
  lines.push(drawn);
  return (
    <>
      {reads}
      <output data-testid="question-line">{drawn}</output>
    </>
  );
}

// Until the reader's engine has answered, a label names the question by its own characters,
// dollars and fences included, since nothing else gives its words; then by the projection.
test("write-label: a label names the question as written until the engine answers, then its projection", async () => {
  for (const [tree, words] of MATH_LABELS) {
    const lines: string[] = [];
    const { view } = draw(<QuestionLine lines={lines} tree={tree} />);
    try {
      await waitFor(() => expect(screen.getByTestId("question-line").textContent).toBe(words));
      expect(lines[0]).toBe(READING_MATH_TEXT);
    } finally {
      view.unmount();
    }
  }
});

// A label is the question's projection uncut, whatever its length: a question that runs on for
// 500 characters after its four formulas is named by all of it, the formulas' sources first.
test("write-label: a label holds the whole projection, words past 400 characters after the four formulas included", async () => {
  const tail = "z".repeat(500);
  const tree: DisplayTree = {
    ...READING_MATH_TREE,
    content: [
      ...READING_MATH_TREE.content,
      { content: [{ text: tail, type: "text" }], type: "paragraph" },
    ],
  };
  const { view } = draw(
    <QuestionLine lines={[]} question={`${READING_MATH_TEXT}\n\n${tail}`} tree={tree} />
  );
  try {
    await waitFor(() =>
      expect(screen.getByTestId("question-line").textContent).toBe(
        `Compare x^2 first. \\frac{a}{b} \\begin{equation}x=y\\end{equation} \\sqrt{y} ${tail}`
      )
    );
  } finally {
    view.unmount();
  }
});
