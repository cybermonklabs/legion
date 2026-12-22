import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render as renderPlain, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { renderToString } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";

import { holdNotifications } from "../../__tests__/commits";
import { displayTree } from "../../__tests__/display-trees";
import { precedes } from "../../__tests__/document-order";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { answerQuestionOf, NAMED_QUESTION } from "../../__tests__/question-answers";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  ArtifactText,
  AskRead,
  Comment,
  DecisionEntry,
  DecisionKeep,
  DecisionLink,
  IssueDecisions,
  IssueDetails,
  ReferenceTarget,
  ReferenceTargets,
} from "../../api/types";
import { selectedCardBg } from "../../theme/classes";
import type { StatementWords } from "../decision-card/adapters";
import { editorAttributes } from "../doc/editor-attributes";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { DecisionCard, DecisionList } from "./DecisionCard";
import { MarginProvider, useMargin } from "./margin-context";
import { stubViewport } from "./margin-fixture";
import type { DecisionMarginItem, MarkPlacement } from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const words =
  ":::decision{#d-1}\nStore notices in a table.\n\nA table keeps them through a restart.\n:::\n";

function item(decision: Partial<DecisionEntry>): DecisionMarginItem {
  const full: DecisionEntry = {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: "2026-10-02T00:00:00Z",
    changed_version: 2,
    decided_by: { id: "session-1", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: "choices-id",
      block: "CORE-1/choices-md#d-1",
      block_id: "d-1",
      ref: "dispatch://CORE-1/artifact/choices-md",
    },
    from_ask: [],
    kept: null,
    kept_by: null,
    kept_text_sum: null,
    kind: "agent",
    multiple: null,
    node: { id: "CORE-1/choices-md#d-1", kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: "dispatch://CORE-1/artifact/choices-md#b-d-1",
    replaced: false,
    resolution: null,
    selected: null,
    shaped: [],
    text: words,
    text_sha256: "sum-d-1",
    uncertainty: null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: true,
    ...decision,
  };
  return {
    blockId: "p-plan",
    // The card draws the reading Go made of the decision's text and parses none of it itself,
    // so a decision this test invents carries the reading the page's own engine makes of that
    // text (`__tests__/display-trees`).
    decision: { ...full, text_tree: displayTree(full.text) },
    documentId: full.document?.artifact_id,
    id: `decision:${full.node.id}:CORE-1/spec#p-plan`,
    kind: "decision",
  };
}

/** A card's decisions here hold their statements' words, or shape none: no name is read. */
const NO_EXCERPT = (): StatementWords => ({});

function renderCard(decision: Partial<DecisionEntry>, onSelect: (id: string) => void = () => {}) {
  return render(
    <MemoryRouter>
      <DecisionCard
        isClosed={false}
        issueKey="CORE-1"
        item={item(decision)}
        onSelect={onSelect}
        selected={false}
        statementExcerpt={NO_EXCERPT}
      />
    </MemoryRouter>
  );
}

test("a decision card names the decision, who made it, and opens the node that holds it", async () => {
  const view = renderCard({});
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    expect(card).toHaveAttribute(
      "data-margin-item",
      "decision:CORE-1/choices-md#d-1:CORE-1/spec#p-plan"
    );
    expect(card.getAttribute("data-decision-unsure")).toBeNull();
    expect(screen.getByText("Agent's decision")).toBeDefined();
    // The preview draws the head of the decision's own words, its blocks run together.
    expect(await screen.findByText(/A table keeps them through a restart\./)).toBeDefined();
    const link = screen.getByRole("link", { name: "Store notices in a table." });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/choices-md#b-d-1");
  } finally {
    view.unmount();
  }
});

// A decision's name is the words of its first block, as the server's read of a decision and the
// Decisions tab name it: a heading is named by its words, and the `###` that marks it a heading
// in the decision's markdown is none of them.
test("a decision that opens with a heading is named by the heading's words", () => {
  const view = renderCard({ text: ":::decision{#d1}\n### H\n\nWhy.\n:::\n" });
  try {
    expect(screen.getByRole("article", { name: "Decision: H" })).toBeDefined();
    expect(screen.getByRole("link", { name: "H" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/choices-md#b-d-1"
    );
  } finally {
    view.unmount();
  }
});

test("an unsure decision is drawn in the unsure colour and says so; a person's says whose", () => {
  const view = renderCard({
    kind: "person",
    node: { id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", kind: "ask" },
    question: "Store notices in a table?",
    ref: "dispatch://CORE-1/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    uncertainty: "high",
  });
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table?" });
    expect(card).toHaveAttribute("data-decision-unsure", "true");
    expect(screen.getByText("Unsure")).toBeDefined();
    expect(screen.getByText("A person's decision")).toBeDefined();
    expect(screen.getByRole("link", { name: "Store notices in a table?" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/asks/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
    );
  } finally {
    view.unmount();
  }
});

// A `decision` block is a person's decision where its decided_by names a person: kind is
// `agent` for every block, the node's shape, and the card names who decided from decided_by.
test("a decision block a person decided says it is a person's decision", () => {
  const view = renderCard({ decided_by: { id: "alice", kind: "person" }, waiting_review: false });
  try {
    expect(screen.getByText("A person's decision")).toBeDefined();
    expect(screen.queryByText("Agent's decision")).toBeNull();
  } finally {
    view.unmount();
  }
});

// The conversion of a decisions document moves a decision's `Unsure:` paragraph into its node's
// `uncertainty` and `uncertainty_reason`, so its words hold that paragraph no more. The shared
// card draws that level and reason below the body.
test("a converted decision draws the doubt its node holds", async () => {
  const view = renderCard({
    text: ':::decision{#d-1 uncertainty="high" uncertainty_reason="the index may be slow."}\nStore notices in a table.\n\nA table keeps them through a restart.\n:::\n',
    uncertainty: "high",
    uncertainty_reason: "the index may be slow.",
  });
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    expect(await within(card).findByText(/A table keeps them through a restart\./)).toBeDefined();
    expect(within(card).getByText("Unsure")).toBeDefined();
    expect(within(card).getByText("the index may be slow.")).toBeDefined();
  } finally {
    view.unmount();
  }
});

// The conversion of a decisions document writes a section's heading as the first paragraph of the
// decision it becomes, and the server names the decision by that paragraph. The card's heading
// shows all of it, so the body below the heading starts with the section's own words, as the
// Decisions tab draws it.
test("a converted decision is named by its first paragraph, which its body does not repeat", async () => {
  const view = renderCard({
    text: ":::decision{#d-1}\nFiles stay out of the corpus\n\nWe write no file beside the database.\n:::\n",
  });
  try {
    const card = screen.getByRole("article", { name: "Decision: Files stay out of the corpus" });
    expect(await within(card).findByText("We write no file beside the database.")).toBeDefined();
    expect(within(card).getAllByText("Files stay out of the corpus")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// The list's read of the statements' names hands each card a new lookup each time its answer
// changes - a statement of another decision named, a set of statements that grew - though the
// words it gives this card are the same (`useStatementExcerpts`). The passage is drawn from the
// decision's own words and their reading, so such a lookup keeps the nodes the passage was
// painted into, and new words of the decision draw it anew.
test("a new answer of the statements' names in the same words keeps the passage's nodes, and new decision words draw it anew", async () => {
  const onSelect = (): void => {};
  // Each draw hands the card a lookup of its own, as each answer of the names read does, and each
  // gives the same words: none, for a decision that shaped no statement.
  const draw = (marginItem: DecisionMarginItem) => (
    <MemoryRouter>
      <DecisionCard
        isClosed={false}
        issueKey="CORE-1"
        item={marginItem}
        onSelect={onSelect}
        selected={false}
        statementExcerpt={(): StatementWords => ({})}
      />
    </MemoryRouter>
  );
  const decided = item({});
  const view = render(draw(decided));
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    const held = await within(card).findByText("A table keeps them through a restart.");

    // The names read answers again: the same decision, and a new lookup in the same words.
    view.rerender(draw(decided));
    expect(
      within(card).getByText("A table keeps them through a restart."),
      "the passage's nodes were replaced when only the statements' lookup changed"
    ).toBe(held);
    expect(
      held.isConnected,
      "the passage's nodes left the page when only the statements' lookup changed"
    ).toBe(true);

    // New words of the decision draw the passage anew.
    const rewritten = item({
      text: ":::decision{#d-1}\nStore notices in a table.\n\nA queue keeps them through a restart.\n:::\n",
    });
    view.rerender(draw(rewritten));
    expect(await within(card).findByText("A queue keeps them through a restart.")).toBeDefined();
    expect(within(card).queryByText("A table keeps them through a restart.")).toBeNull();
  } finally {
    view.unmount();
  }
});

// A decision whose words still hold their `Unsure:` paragraph draws that paragraph in the body,
// and the doubt its node holds is not drawn a second time.
test("an unconverted decision holds its Unsure: paragraph once", async () => {
  const view = renderCard({
    text: ':::decision{#d-1 uncertainty="high"}\nStore notices in a table.\n\nUnsure: the index may be slow.\n:::\n',
    uncertainty: "high",
    uncertainty_reason: "the index may be slow.",
  });
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    await waitFor(() =>
      expect(within(card).getAllByText(/the index may be slow\./)).toHaveLength(1)
    );
  } finally {
    view.unmount();
  }
});

// An answer that carried no reading of the text - a pod of the build before this one, during a
// rolling deploy - hands the card the decision's markdown alone, its heading line first. The card
// draws the heading above the text, so the text leaves its heading out, as the Decisions tab's
// renderer does: the heading is drawn once.
test("a decision read with no reading of its text draws its heading once", async () => {
  const { decision, ...rest } = item({
    text: ":::decision{#d-1}\n## Store notices in a table\n\nA table keeps them through a restart.\n:::\n",
  });
  const view = render(
    <MemoryRouter>
      <DecisionCard
        isClosed={false}
        issueKey="CORE-1"
        item={{ ...rest, decision: { ...decision, text_tree: undefined } }}
        onSelect={() => {}}
        selected={false}
        statementExcerpt={NO_EXCERPT}
      />
    </MemoryRouter>
  );
  try {
    expect(await screen.findByText("A table keeps them through a restart.")).toBeDefined();
    expect(screen.getAllByText("Store notices in a table")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// A decision's name is markdown its writer wrote, and it names the card and words a link, neither
// of which holds markup: both read the name's plain-text projection, so a link in it is its words
// there and never the link's source. Drawn as the characters it is, the card would be named
// `Decision: Keep **notices** in [a table](https://example.test/table)`.
test("a heading that holds markdown names the card and its link in plain words", async () => {
  const view = renderCard({
    text: ":::decision{#d-1}\nKeep **notices** in [a table](https://example.test/table)\n:::\n",
  });
  try {
    expect(
      await screen.findByRole("article", { name: "Decision: Keep notices in a table" })
    ).toBeDefined();
    expect(screen.getByRole("link", { name: "Keep notices in a table" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/choices-md#b-d-1"
    );
  } finally {
    view.unmount();
  }
});

// The passage is a record of the document the decision is written in, so the card hands the
// renderer that document as the passage's source and a `#id` in it names a question block of that
// document, as it does in the Decisions panel. With no source the `#q2` stays the characters it is
// and the document's question map is never read.
test("a `#id` in the passage names the question of the decision's document", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: "choices-id",
    questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
  });
  // The link reads its ask for a name; the read stays out, which is no part of this row.
  const getAsk = spyOn(api, "getAsk").mockReturnValue(Promise.withResolvers<AskRead>().promise);
  const view = renderCard({ text: "Settled by #q2 before the rollout." });
  try {
    const linked = () =>
      [...view.container.querySelectorAll("[data-decision-text] [data-dispatch-ref]")].map(
        (reference) => reference.getAttribute("data-dispatch-ref")
      );
    await waitFor(() => expect(linked()).toEqual(["dispatch://CORE-1/ask/ask-2"]));
    expect(getReferenceQuestions).toHaveBeenCalledWith("artifact", "choices-id");
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
  }
});

// An ask's answer is a whole stored text, which the server reads past the one byte order mark it
// starts with, so the key right after the mark starts the text and is cited, as the Decisions tab
// links it. An agent's decision is its block's own content, cut from inside its document, where a
// U+FEFF it starts with is its first character and the key against it cites nothing
// (`blockTextIsAPiece`). Both are drawn from one reading, whose text is the key and its words, so
// what links is what each text cites.
test("a passage of an ask's answer that opens with a byte order mark links the key after it, and an agent's decision that does links nothing", async () => {
  const reading = displayTree("CORE-1 confirmed");
  const askId = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
  const answered = item({
    answer: "\ufeffCORE-1 confirmed",
    answer_state: "answered",
    answer_tree: reading,
    answered_at: "2026-10-02T00:00:00Z",
    answered_by: "bob",
    kind: "person",
    node: { id: askId, kind: "ask" },
    question: "Name them notices",
    ref: `dispatch://CORE-1/ask/${askId}`,
    selected: [],
    text: "Name them notices",
  });
  const decided = item({ text: "\ufeffCORE-1 confirmed" });
  // The cache says CORE-1 exists, so a bare `CORE-1` a text cites links. The row names what a
  // text links, never what a title says, so the summary's own read stays out and reaches no
  // network when the cached answer goes stale.
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const summary = spyOn(api, "getIssueSummary").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const view = renderPlain(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        {[answered, { ...decided, decision: { ...decided.decision, text_tree: reading } }].map(
          (shown) => (
            <DecisionCard
              isClosed={false}
              issueKey="CORE-1"
              item={shown}
              key={shown.id}
              onSelect={() => {}}
              selected={false}
              statementExcerpt={NO_EXCERPT}
            />
          )
        )}
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const [ask, agent] = screen.getAllByRole("article");
    if (ask === undefined || agent === undefined) throw new Error("the two cards were not drawn");
    await waitFor(() =>
      expect(
        [...ask.querySelectorAll("[data-decision-text] [data-dispatch-ref]")].map((reference) =>
          reference.getAttribute("data-dispatch-ref")
        )
      ).toEqual(["dispatch://CORE-1"])
    );
    await waitFor(() =>
      expect(agent.querySelector("[data-decision-text]")?.textContent).toContain("confirmed")
    );
    expect(agent.querySelector("[data-decision-text] [data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

/** Draws the margin's card of `shown` with CORE-1 known to the cache, so a bare `CORE-1` a text
 *  cites links, and answers the references the card links once the block that opens with
 *  `CORE-1 ships Friday.` has linked its key: the card's text is read in one body, so by then it
 *  has linked all it cites. The row names what a text links, never what a title says, so the
 *  summary's own read stays out and reaches no network when the cached answer goes stale. */
async function linksOnceFridayLinks(shown: DecisionMarginItem): Promise<string[]> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const summary = spyOn(api, "getIssueSummary").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const view = renderPlain(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DecisionCard
          isClosed={false}
          issueKey="CORE-1"
          item={shown}
          onSelect={() => {}}
          selected={false}
          statementExcerpt={NO_EXCERPT}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const card = screen.getByRole("article");
    await waitFor(() =>
      expect(
        within(card)
          .getByText(/ships Friday/)
          .querySelector("[data-dispatch-ref]")
          ?.getAttribute("data-dispatch-ref")
      ).toBe("dispatch://CORE-1")
    );
    return [...card.querySelectorAll("[data-dispatch-ref]")].map(
      (reference) => reference.getAttribute("data-dispatch-ref") ?? ""
    );
  } finally {
    view.unmount();
    summary.mockRestore();
  }
}

// An agent's decision is its block's own content, cut from inside its document, where a U+FEFF it
// starts with is its first character and the key against it cites nothing (`blockTextIsAPiece`).
// With no reading the card's text is the decision's blocks, trimmed as Go trims them, so the mark
// stays and the key after it links nothing there either, as the Decisions tab links it. The block
// after it starts with the key, which it cites, so the passage links that one key.
test("a passage of an agent's decision with no reading whose content opens with a U+FEFF links no key against it", async () => {
  const { decision, ...rest } = item({ text: "\ufeffCORE-1 confirmed\n\nCORE-1 ships Friday." });
  expect(
    await linksOnceFridayLinks({ ...rest, decision: { ...decision, text_tree: undefined } })
  ).toEqual(["dispatch://CORE-1"]);
});

/** The fields of an ask bob answered with `answer`, an answer that carried no reading of its
 *  words: a pod of the build before this one serves none during a rolling deploy. */
function answeredWithNoReading(answer: string): Partial<DecisionEntry> {
  const askId = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
  return {
    answer,
    answer_state: "answered",
    answered_at: "2026-10-02T00:00:00Z",
    answered_by: "bob",
    kind: "person",
    node: { id: askId, kind: "ask" },
    question: "Name them notices",
    ref: `dispatch://CORE-1/ask/${askId}`,
    selected: [],
    text: "Name them notices",
  };
}

// An ask's answer is a whole stored text, which the server reads past the one byte order mark it
// starts with: a second mark is a character of the text, and the key against it cites nothing.
// With no reading the card drops the answer's one mark before it splits it into blocks, so its
// text is pieces of the answer, the first of which opens with the second mark, read as a piece
// and spelled as one for the parse that draws it (`pieceMarkdown`), so it links no key after the
// mark, as the Decisions tab links it. The block after it starts with the key, which it cites,
// so the passage links that one.
test("a passage of an ask's answer with no reading that opens with two byte order marks links no key after them", async () => {
  expect(
    await linksOnceFridayLinks(
      item(answeredWithNoReading("\ufeff\ufeffCORE-1 confirmed\n\nCORE-1 ships Friday."))
    )
  ).toEqual(["dispatch://CORE-1"]);
});

// The server reads an ask's answer past the one byte order mark it starts with, so the `#` right
// after the mark opens a heading, which the passage leaves out, as it leaves out a heading of a
// reading and as the Decisions tab leaves this one out. With no reading the card drops that mark
// before it splits the answer, so its first block is that heading.
test("a passage of an ask's answer with no reading that opens with a byte order mark and a heading leaves the heading out", async () => {
  const view = renderCard(answeredWithNoReading("\ufeff# Why\n\nBody"));
  try {
    expect(await screen.findByText("Body")).toBeDefined();
    expect(view.container.querySelector("[data-decision-text]")?.textContent).toBe("Body");
  } finally {
    view.unmount();
  }
});

// The U+FEFF that opens the block after an answer's heading is a character of the text, at its
// byte 8, and no byte order mark, so the key right after it cites nothing. With no reading the
// passage is the answer's blocks below its heading, each a piece of it, so it is read as a piece
// and spelled as one for the parse that draws it (`pieceMarkdown`), which keeps the character, and
// links no key there, as the Decisions tab links it. The block after it starts with the key,
// which it cites, so the passage links that one.
test("a passage of an ask's answer with no reading whose body opens with a U+FEFF after its heading links no key against it", async () => {
  expect(
    await linksOnceFridayLinks(
      item(answeredWithNoReading("## Why\n\n\ufeffCORE-1 ships\n\nCORE-1 ships Friday."))
    )
  ).toEqual(["dispatch://CORE-1"]);
});

// A block of a decision's own content that opens with a U+FEFF is a piece of its document, where
// the character is content, so the server reads `\ufeff# Why` as a paragraph and no heading. With
// no reading the card parses the passage to draw it, and the parse reads a whole text and would
// drop the character as a byte order mark and draw a heading, so the passage is spelled as the
// piece it is (`pieceMarkdown`) and drawn as the server reads it, as the Decisions tab draws it.
test("a passage with no reading whose block opens with a U+FEFF before a `#` draws that block as a paragraph", async () => {
  const { decision, ...rest } = item({
    text: ":::decision{#d-1}\nStore notices in a table.\n\n\ufeff# Why\n:::\n",
  });
  const view = render(
    <MemoryRouter>
      <DecisionCard
        isClosed={false}
        issueKey="CORE-1"
        item={{ ...rest, decision: { ...decision, text_tree: undefined } }}
        onSelect={() => {}}
        selected={false}
        statementExcerpt={NO_EXCERPT}
      />
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-decision-text]")?.textContent).toContain("Why")
    );
    const passage = view.container.querySelector("[data-decision-text]");
    expect(passage?.querySelector("h1, h2, h3, h4, h5, h6")).toBeNull();
    expect(
      [...(passage?.querySelectorAll("p") ?? [])].map((paragraph) => paragraph.textContent)
    ).toEqual(["\ufeff# Why"]);
  } finally {
    view.unmount();
  }
});

// The name is a record of that document too, so the card's name reads a `#id` in it as the
// question it names in that document. Handed no record, the name keeps `#q2`.
test("a #id in the heading names the question of the decision's document in the card's name", async () => {
  const answers = answerQuestionOf("artifact", "choices-id");
  const view = renderCard({ text: ":::decision{#d-1}\nSettle #q2 first\n:::\n" });
  try {
    expect(
      await screen.findByRole("article", { name: `Decision: Settle ${NAMED_QUESTION} first` })
    ).toBeDefined();
  } finally {
    view.unmount();
    answers.restore();
  }
});

// Until the reader's engine has answered - the first paint, and for good where its chunk never
// loads - the card is named after its heading as written, never `Decision: ` with no words and an
// empty link (the reading list's `decision-heading-words`). A paint with no effects run is that
// state.
test("before the engine answers, the card is named after its heading as written", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const html = renderToString(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DecisionCard
          isClosed={false}
          issueKey="CORE-1"
          item={item({})}
          onSelect={() => {}}
          selected={false}
          statementExcerpt={NO_EXCERPT}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  expect(html).toContain('aria-label="Decision: Store notices in a table."');
  expect(html).toContain(">Store notices in a table.</a>");
});

test("selecting a decision card selects its margin item", async () => {
  const user = userEvent.setup();
  const selected: string[] = [];
  const view = renderCard({}, (id) => selected.push(id));
  try {
    await user.click(screen.getByRole("article", { name: "Decision: Store notices in a table." }));
    expect(selected).toEqual(["decision:CORE-1/choices-md#d-1:CORE-1/spec#p-plan"]);
  } finally {
    view.unmount();
  }
});

const DOCUMENT_ID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd";
const NO_PLACEMENTS: ReadonlyMap<string, MarkPlacement> = new Map();

/** The margin's decisions as `useMarginItems` makes them, from the decisions read the page
 *  holds: one decision beside two blocks of the spec is two cards. */
function TwoCopies({ reread = false }: { reread?: boolean }): ReactNode {
  const read = useQuery(issueDecisionsQuery("CORE-1", reread));
  const items = (read.data?.entries ?? []).flatMap((decision) =>
    ["p-plan", "p-test"].map((blockId) => ({
      blockId,
      decision,
      documentId: DOCUMENT_ID,
      id: `decision:${decision.node.id}:${blockId}`,
      kind: "decision" as const,
    }))
  );
  return (
    <DecisionList
      blockPlacements={NO_PLACEMENTS}
      decisions={items}
      hoveredItemId={undefined}
      isClosed={false}
      issueKey="CORE-1"
      onSelect={() => {}}
      selectedItemId={undefined}
    />
  );
}

// R21: a decision beside two statements draws two cards, each with Keep and Change. Both read
// the one decisions read, so a Keep pressed on one is drawn on both. The document the Keep names
// comes from each decision's own document, and the margin reads neither.
test("Keep on one copy settles the other", async () => {
  const user = userEvent.setup();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(["issue", "CORE-1"], {
    artifacts: [{ id: DOCUMENT_ID, kind: "doc", primary: false, slug: "choices-md" }],
    key: "CORE-1",
  } as unknown as IssueDetails);
  client.setQueryData<IssueDecisions>(["decisions", "CORE-1"], {
    decisions: [],
    document: null,
    entries: [item({}).decision],
    open_questions: [],
  });
  const keep = spyOn(api, "keepDecision").mockResolvedValue({
    artifact_id: DOCUMENT_ID,
    block_id: "d-1",
    changed_version: 2,
    kept_at: "2026-10-03T00:00:00Z",
    kept_by: "alice",
  } satisfies DecisionKeep);
  const view = render(
    <MemoryRouter>
      <TwoCopies />
    </MemoryRouter>,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    const copies = screen.getAllByRole("article", { name: "Decision: Store notices in a table." });
    expect(copies).toHaveLength(2);
    const keeps = screen.getAllByRole("button", { name: "Keep" });
    expect(keeps).toHaveLength(2);
    expect(screen.getAllByRole("button", { name: "Change" })).toHaveLength(2);
    await user.click(keeps[0] as HTMLElement);
    await waitFor(() => expect(screen.queryAllByRole("button", { name: "Keep" })).toHaveLength(0));
    expect(keep).toHaveBeenCalledTimes(1);
    expect(keep.mock.calls[0]?.slice(0, 3)).toEqual([DOCUMENT_ID, "d-1", "sum-d-1"]);
    expect(screen.getAllByText("Kept by alice")).toHaveLength(2);
  } finally {
    view.unmount();
    keep.mockRestore();
    client.clear();
  }
});

for (const action of [
  "Keep",
  "Key committed",
  "Send change",
  "Ctrl+Enter in Your change",
] as const) {
  test(`${action === "Key committed" ? "Keep" : action} hands the focus on once its write lands`, async () => {
    const user = userEvent.setup();
    const restoreWidth = stubViewport(1280);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(["whoami"], { kind: "user", login: "alice" });
    client.setQueryData(["issue", "CORE-1"], {
      artifacts: [{ id: DOCUMENT_ID, kind: "doc", primary: false, slug: "choices-md" }],
      key: "CORE-1",
    } as unknown as IssueDetails);
    const initial: IssueDecisions = {
      decisions: [],
      document: null,
      entries: [item({}).decision],
      open_questions: [],
    };
    const kept: DecisionKeep = {
      artifact_id: DOCUMENT_ID,
      block_id: "d-1",
      changed_version: 2,
      kept_at: "2026-10-03T00:00:00Z",
      kept_by: "alice",
    };
    const reviewed: IssueDecisions = {
      ...initial,
      entries: [item({ kept, waiting_review: false }).decision],
    };
    client.setQueryData(["decisions", "CORE-1"], initial);
    const answer = Promise.withResolvers<DecisionKeep>();
    const changed = Promise.withResolvers<Comment>();
    const read = Promise.withResolvers<IssueDecisions>();
    const keep = spyOn(api, "keepDecision").mockReturnValue(answer.promise);
    const create = answerIssueComments().mockReturnValue(changed.promise);
    const reread = spyOn(api, "getIssueDecisions").mockReturnValue(read.promise);
    const text = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: words,
      token: "token",
      unsettled: false,
      version: 1,
    });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {/* The margin's cards are drawn inside its aside at desktop width. */}
          <aside>
            <TwoCopies reread={action === "Key committed"} />
          </aside>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const card = screen.getAllByRole("article", {
        name: "Decision: Store notices in a table.",
      })[0] as HTMLElement;
      const controls = within(card);
      const fromField = action === "Ctrl+Enter in Your change";
      const sendsChange = action === "Send change" || fromField;
      if (sendsChange) {
        await user.click(controls.getByRole("button", { name: "Change" }));
        await user.type(controls.getByLabelText("Your change"), "Use a queue there.");
      }
      const pressed = fromField
        ? controls.getByLabelText("Your change")
        : controls.getByRole("button", { name: sendsChange ? "Send change" : "Keep" });
      if (fromField) {
        expect(document.activeElement).toBe(pressed);
        await user.keyboard("{Control>}{Enter}{/Control}");
      } else {
        act(() => pressed.focus());
        await user.keyboard("{Enter}");
      }
      if (sendsChange) {
        await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
        if (fromField) {
          expect(pressed).toHaveFocus();
          expect(pressed).toHaveAttribute("aria-disabled", "true");
          expect(pressed).toHaveAttribute("readonly");
          await user.keyboard("{Control>}{Enter}{/Control}");
          expect(create).toHaveBeenCalledTimes(1);
        }
        await act(async () => changed.resolve({} as Comment));
      } else {
        expect(keep).toHaveBeenCalledTimes(1);
        if (action === "Key committed") {
          const notices = holdNotifications();
          try {
            await act(async () =>
              answer.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "Already made" }))
            );
            expect(reread).toHaveBeenCalled();
          } finally {
            notices.tell();
          }
          await afterFrameAndTasks();
          expect(document.activeElement).toBe(pressed);
          await act(async () => read.resolve(reviewed));
        } else {
          await act(async () => answer.resolve(kept));
        }
      }
      expect(pressed).not.toBeInTheDocument();
      await afterFrameAndTasks();
      if (fromField) expect(create).toHaveBeenCalledTimes(1);
      const landing = sendsChange
        ? controls.getByRole("button", { name: "Change" })
        : controls.getByRole("link", { name: "Store notices in a table." });
      expect(document.activeElement).toBe(landing);
    } finally {
      answer.resolve(kept);
      changed.resolve({} as Comment);
      read.resolve(reviewed);
      view.unmount();
      keep.mockRestore();
      create.mockRestore();
      reread.mockRestore();
      text.mockRestore();
      stopFocusFixup();
      restoreWidth();
    }
  });
}

/** The margin's two cards of one decision at desktop width, inside its aside, with the decisions
 *  read taken (`TwoCopies`'s `reread`) and each later read of them answered `reread`. */
function marginDecisions(reread: Promise<IssueDecisions>) {
  const restoreWidth = stubViewport(1280);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(["issue", "CORE-1"], {
    artifacts: [{ id: DOCUMENT_ID, kind: "doc", primary: false, slug: "choices-md" }],
    key: "CORE-1",
  } as unknown as IssueDetails);
  client.setQueryData<IssueDecisions>(["decisions", "CORE-1"], {
    decisions: [],
    document: null,
    entries: [item({}).decision],
    open_questions: [],
  });
  const reads = spyOn(api, "getIssueDecisions").mockReturnValue(reread);
  const text = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: words,
    token: "token",
    unsettled: false,
    version: 1,
  });
  const view = renderPlain(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <aside>
          <TwoCopies reread />
        </aside>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const card = screen.getAllByRole("article", {
    name: "Decision: Store notices in a table.",
  })[0] as HTMLElement;
  return {
    controls: within(card),
    restore: () => {
      view.unmount();
      client.clear();
      reads.mockRestore();
      text.mockRestore();
      stopFocusFixup();
      restoreWidth();
    },
  };
}

/** The decisions read once the Keep is made: the decision kept by alice. */
function keptDecisions(): IssueDecisions {
  const kept: DecisionKeep = {
    artifact_id: DOCUMENT_ID,
    block_id: "d-1",
    changed_version: 2,
    kept_at: "2026-10-03T00:00:00Z",
    kept_by: "alice",
  };
  return {
    decisions: [],
    document: null,
    entries: [item({ kept, waiting_review: false }).decision],
    open_questions: [],
  };
}

// A Keep that may have been made - stopped, with no verdict of Dispatch's - reads the decisions
// again as one that landed with no answer does. That read draws the Keep, which takes Keep away
// while the press is still the reader's, and the focus goes to the decision's link, as after a
// landing.
test("a Keep that may have been made reads the decisions again and hands the focus on once that read lands", async () => {
  const keep = spyOn(api, "keepDecision").mockRejectedValue(new SendStoppedError());
  const page = marginDecisions(Promise.resolve(keptDecisions()));
  try {
    const pressed = page.controls.getByRole("button", { name: "Keep" });
    act(() => pressed.focus());
    await userEvent.setup().keyboard("{Enter}");
    expect(keep).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(
      page.controls.queryByRole("link", { name: "Store notices in a table." })
    );
    expect(pressed).not.toBeInTheDocument();
  } finally {
    page.restore();
    keep.mockRestore();
  }
});

// A Change still out past the write deadline, where Send change's own hold keeps the press live
// no longer, keeps its press the reader's while it is out: its late landing takes the form away,
// and the focus goes to Change, as after a landing in time.
test("a Send change that lands past the write deadline hands the focus on once its write lands", async () => {
  jest.useFakeTimers();
  const changed = Promise.withResolvers<Comment>();
  const create = answerIssueComments().mockReturnValue(changed.promise);
  const page = marginDecisions(new Promise(() => {}));
  try {
    const user = userOnFakeClock();
    await user.click(page.controls.getByRole("button", { name: "Change" }));
    await user.type(page.controls.getByLabelText("Your change"), "Use a queue there.");
    const pressed = page.controls.getByRole("button", { name: "Send change" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await tick(100);
    expect(create).toHaveBeenCalledTimes(1);
    await tick(SEND_DEADLINE_MS + 40_000, 5_000);
    expect(pressed).toHaveFocus();
    await act(async () => changed.resolve({} as Comment));
    await tick(100);
    expect(document.activeElement).toBe(page.controls.queryByRole("button", { name: "Change" }));
    expect(pressed).not.toBeInTheDocument();
  } finally {
    changed.resolve({} as Comment);
    page.restore();
    create.mockRestore();
    realClock();
  }
});

// A Keep that lands with no answer (`409 KEY_COMMITTED`) has every read asked again as it lands
// (`write-store.ts`). Offline, TanStack pauses the decisions read that starts, and answers a
// refetch of a paused read at once. Keep stays held through that read until it runs once the
// network returns, so it cannot be pressed again while the decision still shows waiting.
test("offline, a Keep that lands with no answer stays held until the decisions read runs", async () => {
  const online = onlineManager.isOnline();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(["issue", "CORE-1"], {
    artifacts: [{ id: DOCUMENT_ID, kind: "doc", primary: false, slug: "choices-md" }],
    key: "CORE-1",
  } as unknown as IssueDetails);
  const initial: IssueDecisions = {
    decisions: [],
    document: null,
    entries: [item({}).decision],
    open_questions: [],
  };
  const kept: DecisionKeep = {
    artifact_id: DOCUMENT_ID,
    block_id: "d-1",
    changed_version: 2,
    kept_at: "2026-10-03T00:00:00Z",
    kept_by: "alice",
  };
  const reviewed: IssueDecisions = {
    ...initial,
    entries: [item({ kept, waiting_review: false }).decision],
  };
  client.setQueryData(["decisions", "CORE-1"], initial);
  const answer = Promise.withResolvers<DecisionKeep>();
  const read = Promise.withResolvers<IssueDecisions>();
  const keep = spyOn(api, "keepDecision").mockReturnValue(answer.promise);
  const reread = spyOn(api, "getIssueDecisions").mockReturnValue(read.promise);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <TwoCopies reread />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = screen.getAllByRole("article", {
      name: "Decision: Store notices in a table.",
    })[0] as HTMLElement;
    const pressed = within(card).getByRole("button", { name: "Keep" });
    act(() => pressed.focus());
    await userEvent.setup().keyboard("{Enter}");
    expect(keep).toHaveBeenCalledTimes(1);

    act(() => onlineManager.setOnline(false));
    await act(async () =>
      answer.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "Already made" }))
    );
    await afterFrameAndTasks();
    expect(client.getQueryState(["decisions", "CORE-1"])?.fetchStatus).toBe("paused");
    expect(reread).not.toHaveBeenCalled();
    expect(pressed, "Keep let go while the decisions read was paused").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(pressed).toHaveFocus();

    act(() => onlineManager.setOnline(true));
    await waitFor(() => expect(reread).toHaveBeenCalled());
    expect(pressed).toHaveAttribute("aria-disabled", "true");
    await act(async () => read.resolve(reviewed));
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
  } finally {
    // The card and its reads go before the network returns, so no read paused offline goes on.
    view.unmount();
    client.clear();
    onlineManager.setOnline(online);
    read.resolve(reviewed);
    keep.mockRestore();
    reread.mockRestore();
  }
});

// The decisions' region stands as tall as its lowest card and follows a card's height the moment
// the card resizes, with no render of the list: a region that read the cards' heights at render
// kept a card's earlier height until an unrelated render - a hover - read it again, and the
// margin's scroll moved under the reader's press, as the anchored comments' did.
test("the decisions' region follows its card's height when the card resizes, with no render", () => {
  const resize = installResizeObserver();
  let height = 300;
  const decision = item({});
  const view = render(
    <MemoryRouter>
      <DecisionList
        blockPlacements={new Map([["p-plan", { pos: 5, top: 120 }]])}
        decisions={[decision]}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </MemoryRouter>
  );
  try {
    const region = screen.getByRole("region", { name: "Decisions" });
    const wrapper = region.firstElementChild;
    if (!(wrapper instanceof HTMLElement)) throw new Error("the card has no wrapper");
    wrapper.getBoundingClientRect = () => new DOMRect(0, 0, 200, height);
    resize.resize(wrapper);
    expect(region.style.minHeight).toBe(`${120 + 300 + 8}px`);
    height = 250;
    resize.resize(wrapper);
    expect(region.style.minHeight).toBe(`${120 + 250 + 8}px`);
  } finally {
    view.unmount();
    resize.restore();
  }
});

/** What a row reads of the margin `ReportedDecisions` draws in: the publish the editor makes at
 *  each placement report, and how many times `ReportedDecisions` has drawn, which it does each
 *  time the margin's value changes, as `ProofDocument`, which reads that value too, does. */
interface ReportingMargin {
  publish: ((placements: ReadonlyMap<string, MarkPlacement>) => void) | undefined;
  renders: number;
}

/** The decisions as `CommentsTab` draws them, at the block placements the margin holds, and the
 *  block they stand beside, as the editor draws it on the same page. */
function ReportedDecisions({
  decisions,
  margin,
}: {
  decisions: readonly DecisionMarginItem[];
  margin: ReportingMargin;
}): ReactNode {
  const { blockPlacements, setBlockPlacements } = useMargin();
  margin.publish = setBlockPlacements;
  margin.renders += 1;
  return (
    <>
      <p data-block-id="p-plan">The plan.</p>
      <DecisionList
        blockPlacements={blockPlacements}
        decisions={decisions}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </>
  );
}

// A decision card stands where the page draws its block now, against where the Decisions region
// starts, so it follows the block when either moves while the block's placement stays the same:
// a region opened above the Decisions moves the region down, and content above the editor moves
// the block. The editor reports after each change, a remote character among them, and a report
// that repeats the placements the margin holds leaves the margin's value as it was, so the
// document that reads it draws nothing again; the card is placed again all the same.
test("each placement report places a decision card again where its block and its region stand, and an equal report leaves the margin's value as it was", () => {
  let blockTop = 500;
  let origin = 100;
  // Stubbed on Element, the prototype that owns the method (`Margin.landing.test.tsx` says why).
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    const top =
      this.getAttribute("data-block-id") === "p-plan"
        ? blockTop
        : this.getAttribute("aria-label") === "Decisions"
          ? origin
          : 0;
    return { bottom: top, height: 0, left: 0, right: 0, top, width: 0, x: 0, y: top } as DOMRect;
  });
  const margin: ReportingMargin = { publish: undefined, renders: 0 };
  const decisions = [item({})];
  // Each report is a new map, as the editor reads one at each report, holding the same placement.
  const report = (): void => {
    const { publish } = margin;
    if (publish === undefined) throw new Error("the margin drew no list");
    act(() => publish(new Map([["p-plan", { pos: 5, top: 120 }]])));
  };
  const view = render(
    <MemoryRouter>
      <MarginProvider>
        <ReportedDecisions decisions={decisions} margin={margin} />
      </MarginProvider>
    </MemoryRouter>
  );
  try {
    report();
    const wrapper = screen.getByRole("article", {
      name: "Decision: Store notices in a table.",
    }).parentElement;
    expect(wrapper?.style.top).toBe(`${500 - 100}px`);
    const renders = margin.renders;

    // A region opened above the Decisions moves the region down, the block where it was.
    origin = 150;
    report();
    expect(wrapper?.style.top).toBe(`${500 - 150}px`);

    // Content above the editor moves the block down, the region where it was.
    blockTop = 560;
    report();
    expect(wrapper?.style.top).toBe(`${560 - 150}px`);

    // The reports after the first each repeated the placement the margin held.
    expect(margin.renders).toBe(renders);
  } finally {
    view.unmount();
    rect.mockRestore();
  }
});

// A reader's selection in a decision's passage stays on its words while the margin draws the card
// again for what is not its text: the block it stands beside moved by the document's layout, the
// pointer over it, the card selected. A decision whose words change still draws them.
test("a selection in a decision's passage outlasts the card's move, hover and selection, and new words still draw", async () => {
  const shown = item({});
  // `useMarginItems` makes a new item for each placement it reads, holding the same entry.
  const list = (top: number, hovered?: string, selected?: string, entry = shown) => (
    <MemoryRouter>
      <DecisionList
        blockPlacements={new Map([["p-plan", { pos: 5, top }]])}
        decisions={[{ ...entry }]}
        hoveredItemId={hovered}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={selected}
      />
    </MemoryRouter>
  );
  const passage = "A table keeps them through a restart.";
  const picked = "keeps them";
  const selection = document.getSelection() as Selection;
  const view = render(list(120));
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    const said = (await within(card).findByText(passage)).firstChild;
    if (!(said instanceof Text)) throw new Error("the passage holds no words");
    const start = said.data.indexOf(picked);
    act(() => {
      selection.setBaseAndExtent(said, start, said, start + picked.length);
    });
    expect(selection.toString()).toBe(picked);
    // Both ends of the selection stand in the passage the page draws now, round the same words.
    const kept = (): void => {
      const drawn = within(card).getByText(passage);
      expect(drawn.contains(selection.anchorNode)).toBe(true);
      expect(drawn.contains(selection.focusNode)).toBe(true);
      expect(selection.toString()).toBe(picked);
    };

    view.rerender(list(300));
    expect(card.parentElement?.style.top).toBe("300px");
    kept();
    view.rerender(list(300, shown.id));
    expect(card.className).toContain(selectedCardBg);
    kept();
    view.rerender(list(300, shown.id, shown.id));
    expect(card).toHaveAttribute("aria-current", "true");
    kept();

    const changed = words.replace("through a restart.", "through a restart and a deploy.");
    view.rerender(list(300, shown.id, shown.id, item({ text: changed })));
    expect(
      await within(card).findByText("A table keeps them through a restart and a deploy.")
    ).toBeDefined();
    expect(within(card).queryByText(passage)).toBeNull();
  } finally {
    view.unmount();
    selection.removeAllRanges();
  }
});

test("new decision data and card order keep live wanted positions with equal placements", () => {
  const editor = document.createElement("div");
  for (const [name, value] of Object.entries(editorAttributes)) {
    editor.setAttribute(name, value);
  }
  const firstBlock = document.createElement("p");
  firstBlock.setAttribute("data-block-id", "p-plan");
  const secondBlock = document.createElement("p");
  secondBlock.setAttribute("data-block-id", "p-test");
  editor.append(firstBlock, secondBlock);
  document.body.append(editor);
  let editorTop = 90;
  // Each block's viewport top is its offset inside the editor plus the editor's top.
  const viewportTop = (element: Element): number => {
    if (element === firstBlock) return editorTop + 100;
    if (element === secondBlock) return editorTop + 300;
    if (element === editor) return editorTop;
    if (element.getAttribute("aria-label") === "Decisions") return 50;
    return 0;
  };
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    return new DOMRect(0, viewportTop(this), 200, 0);
  });
  const first = item({});
  const second = {
    ...item({ text: ":::decision{#d-2}\nExpire old rows.\n:::\n" }),
    blockId: "p-test",
    id: "decision:CORE-1/choices-md#d-2:CORE-1/spec#p-test",
  };
  const draw = (decisions: readonly DecisionMarginItem[]) => (
    <MemoryRouter>
      <DecisionList
        blockPlacements={
          new Map([
            ["p-plan", { pos: 5, top: 100 }],
            ["p-test", { pos: 9, top: 300 }],
          ])
        }
        decisions={decisions}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </MemoryRouter>
  );
  const view = render(draw([first, second]));
  try {
    const firstCard = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    const secondCard = screen.getByRole("article", { name: "Decision: Expire old rows." });
    expect(firstCard.parentElement?.style.top).toBe("140px");
    expect(secondCard.parentElement?.style.top).toBe("340px");

    const updated = item({ text: ":::decision{#d-1}\nKeep notices in a table.\n:::\n" });
    view.rerender(draw([updated, second]));
    expect(screen.getByRole("article", { name: "Decision: Keep notices in a table." })).toBe(
      firstCard
    );
    expect(firstCard.parentElement?.style.top).toBe("140px");

    // The ordered stack still changes when only the cards' order changes.
    view.rerender(draw([second, updated]));
    expect(secondCard.parentElement?.style.top).toBe("340px");
    expect(firstCard.parentElement?.style.top).toBe("348px");

    editorTop += 75;
    view.rerender(draw([second, updated]));
    expect(secondCard.parentElement?.style.top).toBe("415px");
    expect(firstCard.parentElement?.style.top).toBe("423px");
  } finally {
    view.unmount();
    rect.mockRestore();
    editor.remove();
  }
});

// A decision card stands beside the first element of the page that holds its block's id, which
// the list looks up again on every commit, so under an equal report the card follows whichever
// element is first now. An element of the block drawn before the one the card stood beside
// takes the card, though that one stays in the page: in a new editor drawn first, in the same
// editor, or outside any editor.
test("a decision card follows its block's first element when the element is replaced, removed or put back, the card names another block, or an element of the block is drawn before it in a new editor, its own editor or outside an editor", () => {
  // Each element's viewport top; the region's is 50, so a card beside a drawn block wants the
  // block's viewport top less 50.
  const tops = new Map<Element, number>();
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    const top = this.getAttribute("aria-label") === "Decisions" ? 50 : (tops.get(this) ?? 0);
    return new DOMRect(0, top, 200, 0);
  });
  const block = (id: string, top: number): HTMLElement => {
    const element = document.createElement("p");
    element.setAttribute("data-block-id", id);
    tops.set(element, top);
    return element;
  };
  const editorAt = (top: number, ...blocks: HTMLElement[]): HTMLElement => {
    const editor = document.createElement("div");
    for (const [name, value] of Object.entries(editorAttributes)) {
      editor.setAttribute(name, value);
    }
    editor.append(...blocks);
    tops.set(editor, top);
    return editor;
  };
  const planned = block("p-plan", 190);
  const oldEditor = editorAt(90, planned, block("p-test", 390));
  const newEditor = editorAt(400, block("p-test", 460));
  const outside = block("p-test", 130);
  document.body.append(oldEditor);
  const beside = item({});
  const draw = (decision: DecisionMarginItem) => (
    <MemoryRouter>
      <DecisionList
        blockPlacements={
          new Map([
            ["p-plan", { pos: 5, top: 100 }],
            ["p-test", { pos: 9, top: 300 }],
          ])
        }
        decisions={[decision]}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </MemoryRouter>
  );
  const view = render(draw(beside));
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    expect(card.parentElement?.style.top).toBe("140px");

    // An element that replaces the block's places the card under an equal report.
    const replacement = block("p-plan", 250);
    planned.replaceWith(replacement);
    view.rerender(draw(beside));
    expect(card.parentElement?.style.top).toBe("200px");

    // With no element holding the block, the card wants the report's own top.
    replacement.remove();
    view.rerender(draw(beside));
    expect(card.parentElement?.style.top).toBe("100px");

    // The block's old element, put back, is measured where it now stands.
    tops.set(planned, 220);
    oldEditor.prepend(planned);
    view.rerender(draw(beside));
    expect(card.parentElement?.style.top).toBe("170px");

    // A card that names another block under the same key is placed by that block's element,
    // though the element it was placed by stays in the page.
    const besideTest = { ...beside, blockId: "p-test" };
    view.rerender(draw(besideTest));
    expect(card.parentElement?.style.top).toBe("340px");

    // A new editor drawn above the old one holds the block's first element, though the old
    // editor and its element stay in the page.
    document.body.prepend(newEditor);
    view.rerender(draw(besideTest));
    expect(card.parentElement?.style.top).toBe("410px");

    // An element of the block drawn before the card's own inside that editor is the block's
    // first, though the element the card stood beside stays in the page.
    newEditor.prepend(block("p-test", 430));
    view.rerender(draw(besideTest));
    expect(card.parentElement?.style.top).toBe("380px");

    // A copy of the block drawn before that editor, outside any editor, is then the block's
    // first, though the element the card stood beside still stands in the editor.
    document.body.prepend(outside);
    view.rerender(draw(besideTest));
    expect(card.parentElement?.style.top).toBe("80px");
  } finally {
    view.unmount();
    rect.mockRestore();
    oldEditor.remove();
    newEditor.remove();
    outside.remove();
  }
});

test("a decision whose block a fold hides stands at the hidden block without reading its own box", () => {
  const hidden = document.createElement("div");
  hidden.setAttribute(OUTLINE_HIDDEN_ATTR, "");
  hidden.setAttribute("hidden", "until-found");
  const block = hidden.appendChild(document.createElement("p"));
  block.setAttribute("data-block-id", "p-plan");
  document.body.append(hidden);
  const hiddenBox = spyOn(hidden, "getBoundingClientRect").mockReturnValue({ top: 260 } as DOMRect);
  const blockBox = spyOn(block, "getBoundingClientRect").mockReturnValue({ top: 710 } as DOMRect);
  const view = render(
    <MemoryRouter>
      <DecisionList
        blockPlacements={new Map([["p-plan", { pos: 5, top: 120 }]])}
        decisions={[item({})]}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </MemoryRouter>
  );
  try {
    const wrapper = screen.getByRole("region", { name: "Decisions" }).firstElementChild;
    if (!(wrapper instanceof HTMLElement)) throw new Error("the card has no wrapper");
    expect(wrapper.style.top).toBe("260px");
    expect(hiddenBox).toHaveBeenCalled();
    expect(blockBox).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    blockBox.mockRestore();
    hiddenBox.mockRestore();
    hidden.remove();
  }
});

// A fold that closes over a decision's block inside a document editor places the card at the
// fold's hidden ancestor of the block, and one that opens places it at the block again, under an
// equal report in the same editor. The stack keeps an anchor's offset inside its editor until the
// element that places the card changes, so the fold must change that element for the card's new
// place to be read; and while the fold is closed the block's own box is not read, since a read
// inside a fold lays out what the fold hides.
test("a decision whose block a fold inside its editor hides stands at the hidden ancestor without reading the block's box, and at the block again once the fold opens", () => {
  const editor = document.createElement("div");
  for (const [name, value] of Object.entries(editorAttributes)) {
    editor.setAttribute(name, value);
  }
  const container = editor.appendChild(document.createElement("div"));
  const block = container.appendChild(document.createElement("p"));
  block.setAttribute("data-block-id", "p-plan");
  document.body.append(editor);
  // Each element's viewport top; the region's is 50, so a card wants its anchor's viewport top
  // less 50: 180 beside the block, 110 beside the container a closed fold hides.
  const tops = new Map<Element, number>([
    [editor, 90],
    [container, 160],
    [block, 230],
  ]);
  // Each element whose box was read since the row last emptied the set.
  const read = new Set<Element>();
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    read.add(this);
    const top = this.getAttribute("aria-label") === "Decisions" ? 50 : (tops.get(this) ?? 0);
    return new DOMRect(0, top, 200, 0);
  });
  const decision = item({});
  const draw = () => (
    <MemoryRouter>
      <DecisionList
        blockPlacements={new Map([["p-plan", { pos: 5, top: 120 }]])}
        decisions={[decision]}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </MemoryRouter>
  );
  const view = render(draw());
  try {
    const card = screen.getByRole("article", { name: "Decision: Store notices in a table." });
    expect(card.parentElement?.style.top).toBe("180px");

    // The fold closes over the container; the next commit's pass places the card by it.
    container.setAttribute(OUTLINE_HIDDEN_ATTR, "");
    container.setAttribute("hidden", "until-found");
    read.clear();
    view.rerender(draw());
    expect(card.parentElement?.style.top).toBe("110px");
    expect({ block: read.has(block), container: read.has(container) }).toEqual({
      block: false,
      container: true,
    });

    // The fold opens; the next commit's pass places the card by the block again.
    container.removeAttribute(OUTLINE_HIDDEN_ATTR);
    container.removeAttribute("hidden");
    view.rerender(draw());
    expect(card.parentElement?.style.top).toBe("180px");
  } finally {
    view.unmount();
    rect.mockRestore();
    editor.remove();
  }
});

/** The two statements the cards below shaped: the address each tie names, where the card links
 *  it, and the words the names read answers for it. */
const SHAPED = [
  {
    block: "p1",
    href: "/issues/CORE-1/spec#b-p1",
    name: "Notices are stored.",
    ref: "dispatch://CORE-1/spec#b-p1",
  },
  {
    block: "p2",
    href: "/issues/CORE-1/spec#b-p2",
    name: "Old rows expire.",
    ref: "dispatch://CORE-1/spec#b-p2",
  },
] as const;

/** A refusal of a read, as Dispatch answers one it cannot serve now. */
const REFUSED = new ApiError(503, { code: "UNAVAILABLE", error: "the read is refused" });

/** Where the spec's blocks stand in the document, which the cards below are placed by. */
const PLACED: ReadonlyMap<string, MarkPlacement> = new Map([
  ["p-plan", { pos: 5, top: 120 }],
  ["p-test", { pos: 9, top: 400 }],
]);

/** A tie to a statement by its address alone, as the bare decisions read has it, so the words of
 *  the statement come from the read of the statements' names alone. */
function tie({ block, ref }: (typeof SHAPED)[number]): DecisionLink {
  return {
    changed_since_tie: false,
    created_at: "2026-10-01T00:00:00Z",
    created_version: 1,
    from_block: "d-1",
    stale: false,
    to: graphNode({ block_id: block, id: `CORE-1/spec#${block}`, kind: "block", ref }),
  };
}

// The statements the decisions shaped are named by one batched read for the whole list. With that
// read refused the error stands after the Decisions region and outside it, every statement stays a
// link to its block by the card's word for it, and pressing Retry names the statements and clears
// the alert.
test("a refused read of the statements' names is told after the decisions' region and outside it, and the Retry names the statements and clears the alert", async () => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<ReferenceTargets>();
  const names = spyOn(api, "getReferenceTargets")
    .mockReturnValueOnce(held.promise)
    .mockImplementation(async (refs) => ({
      targets: refs.flatMap((ref): ReferenceTarget[] => {
        const named = SHAPED.find((one) => one.ref === ref);
        return named === undefined ? [] : [{ gone: false, kind: "block", name: named.name, ref }];
      }),
    }));
  const decisions = [
    item({ shaped: [tie(SHAPED[0])] }),
    {
      ...item({
        document: {
          artifact_id: "choices-id",
          block: "CORE-1/choices-md#d-2",
          block_id: "d-2",
          ref: "dispatch://CORE-1/artifact/choices-md",
        },
        node: { id: "CORE-1/choices-md#d-2", kind: "decision" },
        ref: "dispatch://CORE-1/artifact/choices-md#b-d-2",
        shaped: [tie(SHAPED[1])],
        text: ":::decision{#d-2}\nName them notices.\n:::\n",
      }),
      blockId: "p-test",
      id: "decision:CORE-1/choices-md#d-2:p-test",
    },
  ];
  const view = render(
    <MemoryRouter>
      <DecisionList
        blockPlacements={PLACED}
        decisions={decisions}
        hoveredItemId={undefined}
        isClosed={false}
        issueKey="CORE-1"
        onSelect={() => {}}
        selectedItemId={undefined}
      />
    </MemoryRouter>
  );
  try {
    const region = screen.getByRole("region", { name: "Decisions" });
    expect(screen.queryByRole("alert")).toBeNull();

    // The read refused: the error stands after the region and outside it, and every statement
    // stays a link to its block by the card's word for it.
    await act(async () => {
      held.reject(REFUSED);
      await settle();
    });
    const alert = await screen.findByRole("alert");
    expect(
      within(alert).getByText("Could not load the statements these decisions shaped.")
    ).toBeInTheDocument();
    expect(region.contains(alert)).toBe(false);
    expect(precedes(region, alert)).toBe(true);
    const unnamed = within(region).getAllByRole("link", { name: "A statement it shaped" });
    expect(unnamed).toHaveLength(SHAPED.length);
    for (const [index, { href }] of SHAPED.entries()) {
      expect(unnamed[index]).toHaveAttribute("href", href);
    }

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => {
      for (const { href, name } of SHAPED) {
        expect(within(region).getByRole("link", { name })).toHaveAttribute("href", href);
      }
    });
    expect(within(region).queryByRole("link", { name: "A statement it shaped" })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    // One batched read of both statements, asked again by the Retry for the same two.
    const asked = SHAPED.map(({ ref }) => ref).sort();
    expect(names.mock.calls.map(([refs]) => [...refs])).toEqual([asked, asked]);
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

// A kept Change stays kept in the tab until the Change that takes its place is kept: while the
// card's Send reads the decision's document again, a reload of the tab still finds a record of it,
// so the reader's words are never in no place (the root's R3).
test("a kept Change stays kept in the tab while the card's Send reads the document again", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const answerText = (): ArtifactText => ({
    markdown: words,
    markdown_tree: displayTree(words),
    token: "token",
    unsettled: false,
    version: 1,
  });
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () => answerText());
  const card = item({});
  // Every record of a Change of this decision the tab keeps, which a reload takes up.
  const keptChanges = () =>
    Object.keys(window.sessionStorage)
      .filter((name) => name.startsWith("dispatch.write:"))
      .map(
        (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as { subject?: string }
      )
      .filter((record) => record.subject === `change:${card.decision.ref}`);
  const drawn = (client: QueryClient) =>
    renderPlain(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <DecisionCard
            isClosed={false}
            issueKey="CORE-1"
            item={card}
            onSelect={() => {}}
            selected={false}
            statementExcerpt={NO_EXCERPT}
          />
        </MemoryRouter>
      </QueryClientProvider>
    );
  try {
    // Page 1: the card's Change goes out, and Dispatch never answers it.
    const before = signedInClient();
    const first = drawn(before);
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      const user = userEvent.setup();
      await user.click(await screen.findByRole("button", { name: "Change" }));
      await user.type(screen.getByLabelText("Your change", { exact: false }), "Keep one table.");
      await user.click(screen.getByRole("button", { name: "Send change" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    // Page 2, after the reload: the kept Change's Send pressed while the document's text read is
    // held.
    const { client, writes } = reloadWith(key, kept);
    const second = drawn(client);
    try {
      const user = userEvent.setup();
      const send = await screen.findByRole("button", { name: "Send change" });
      expect(keptChanges()).toHaveLength(1);
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      await user.click(send);
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      expect(posted.mock.calls[1]).toBeUndefined();
      expect(
        keptChanges(),
        "while the kept Change's Send reads the document, a reload finds no record of the Change"
      ).toHaveLength(1);

      await act(async () => reread.resolve(answerText()));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(keptChanges()).toHaveLength(1);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});

// A kept Change the reader discards from Pending changes while the card's Send reads the
// decision's document again is gone: once the read answers, the card's Send sends nothing and the
// tab keeps no record of the Change, since the reader's own act on that write stands.
test("a kept Change discarded from Pending changes while the card's Send reads the document sends nothing", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const answerText = (): ArtifactText => ({
    markdown: words,
    markdown_tree: displayTree(words),
    token: "token",
    unsettled: false,
    version: 1,
  });
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () => answerText());
  const card = item({});
  // Every record of a Change of this decision the tab keeps, which a reload takes up.
  const keptChanges = () =>
    Object.keys(window.sessionStorage)
      .filter((name) => name.startsWith("dispatch.write:"))
      .map(
        (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as { subject?: string }
      )
      .filter((record) => record.subject === `change:${card.decision.ref}`);
  // The card beside the shell's Pending changes, as the issue page draws them.
  const drawn = (client: QueryClient) =>
    renderPlain(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <PendingWritesIndicator />
          <DecisionCard
            isClosed={false}
            issueKey="CORE-1"
            item={card}
            onSelect={() => {}}
            selected={false}
            statementExcerpt={NO_EXCERPT}
          />
        </MemoryRouter>
      </QueryClientProvider>
    );
  try {
    // Page 1: the card's Change goes out, and Dispatch never answers it.
    const before = signedInClient();
    const first = drawn(before);
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      const user = userEvent.setup();
      await user.click(await screen.findByRole("button", { name: "Change" }));
      await user.type(screen.getByLabelText("Your change", { exact: false }), "Keep one table.");
      await user.click(screen.getByRole("button", { name: "Send change" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    // Page 2, after the reload: the kept Change's Send pressed while the document's text read is
    // held, then Discard pressed on the Pending changes row of that write.
    const { client, writes } = reloadWith(key, kept);
    const second = drawn(client);
    try {
      const user = userEvent.setup();
      const send = await screen.findByRole("button", { name: "Send change" });
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      await user.click(send);
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      const corner = screen.getByTestId("pending-writes");
      await user.click(within(corner).getByRole("button", { name: "Discard" }));
      expect(keptChanges()).toHaveLength(0);
      // The form the Send opened holds its own Send, and its field, while the read is out, so the
      // reader cannot write in it then.
      const heldSend = () =>
        screen
          .queryByLabelText("Your change", { exact: false })
          ?.closest("form")
          ?.querySelector('button[type="submit"][aria-disabled="true"]') ?? null;
      expect(heldSend()).not.toBeNull();

      await act(async () => reread.resolve(answerText()));
      // The read answered: the form's Send is let go, unless the card's Send posted the Change.
      await waitFor(() => {
        if (posted.mock.calls[1] === undefined) expect(heldSend()).toBeNull();
      });
      expect(
        posted.mock.calls[1],
        "the card's Send posted the Change the reader discarded from Pending changes"
      ).toBeUndefined();
      expect(keptChanges()).toHaveLength(0);
      expect(writes.rows()).toEqual([]);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});

/** The read of the decision's document a Change's Send makes, as Dispatch answers it. */
const documentAnswer = (): ArtifactText => ({
  markdown: words,
  markdown_tree: displayTree(words),
  token: "token",
  unsettled: false,
  version: 1,
});

/** `card` as the comments margin draws it, over `client`. */
function drawnCard(client: QueryClient, card: DecisionMarginItem) {
  return renderPlain(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DecisionCard
          isClosed={false}
          issueKey="CORE-1"
          item={card}
          onSelect={() => {}}
          selected={false}
          statementExcerpt={NO_EXCERPT}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

/** Page 1 of a reload that keeps the card's Change: its form sends "Keep one table.", whose
 *  request goes out, or, where `held`, which another tab's sign-out holds, so that it never goes
 *  out. Answers the key it was pressed under and what the tab keeps of it, which page 2 takes up
 *  (`reloadWith`). */
async function keptCardChange(
  card: DecisionMarginItem,
  { held = false }: { held?: boolean } = {}
): Promise<{ key: string; kept: Record<string, unknown> }> {
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  if (held) beforeWrites.holdFor("alice");
  const first = drawnCard(before, card);
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Change" }));
    await user.type(screen.getByLabelText("Your change", { exact: false }), "Keep one table.");
    await user.click(screen.getByRole("button", { name: "Send change" }));
    await waitFor(() => expect(beforeWrites.rows()[0]?.sent).toBe(!held));
    const key = beforeWrites.rows()[0]?.key ?? "";
    return { key, kept: keptWriteOf(key) };
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
}

// A kept Change's own Send, on the line the reload drew for it, keeps the focus while the read of
// the decision's document it starts is out, and a second press then reads and sends nothing: held,
// not disabled, since a browser takes the focus off a button that disables itself under the
// reader's press. The write that follows the read stands in for the kept one and takes the line
// away, and the focus goes back to the card's Change rather than to the page, where it stays once
// the write lands.
test("a kept Change's Send on the card keeps the focus while its read is out, and hands it to Change once its write takes the line away", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () =>
    documentAnswer()
  );
  const card = item({});
  try {
    const { key, kept } = await keptCardChange(card);

    // Page 2, after the reload: the kept Change's Send pressed with Enter, its read held, then its
    // write held.
    const { client, writes } = reloadWith(key, kept);
    const stopFocusFixup = emulateChromiumFocusFixup();
    // The margin's cards are drawn inside its aside, the region a hand-off walks back over.
    const second = renderPlain(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <aside>
            <DecisionCard
              isClosed={false}
              issueKey="CORE-1"
              item={card}
              onSelect={() => {}}
              selected={false}
              statementExcerpt={NO_EXCERPT}
            />
          </aside>
        </MemoryRouter>
      </QueryClientProvider>
    );
    const reread = Promise.withResolvers<ArtifactText>();
    const landed = Promise.withResolvers<Comment>();
    try {
      const user = userEvent.setup();
      const send = await screen.findByRole("button", { name: "Send change" });
      documentText.mockImplementation(() => reread.promise);
      posted.mockImplementation(() => landed.promise);
      const reads = documentText.mock.calls.length;
      const sends = posted.mock.calls.length;
      act(() => send.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(documentText.mock.calls.length).toBe(reads + 1));
      await afterFrameAndTasks();
      expect(document.activeElement, "the kept Send keeps the focus while its read is out").toBe(
        send
      );
      expect(send).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Enter}");
      expect(documentText.mock.calls.length, "a second press reads nothing").toBe(reads + 1);
      expect(posted.mock.calls.length).toBe(sends);

      await act(async () => reread.resolve(documentAnswer()));
      await waitFor(() => expect(posted.mock.calls.length).toBe(sends + 1));
      await afterFrameAndTasks();
      expect(send, "the write stands in for the kept Change").not.toBeInTheDocument();
      const change = screen.getByRole("button", { name: "Change" });
      expect(document.activeElement, "the focus goes back to Change while the write is out").toBe(
        change
      );

      await act(async () => landed.resolve({} as Comment));
      await afterFrameAndTasks();
      expect(document.activeElement, "the focus stays on Change once the write lands").toBe(change);
    } finally {
      reread.resolve(documentAnswer());
      landed.resolve({} as Comment);
      stopFocusFixup();
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});

// A kept Change's Send on the card that Dispatch refuses leaves the reader's words where the card
// sends them again: the Send opens the form with the kept words in its field, and the refusal
// leaves them there, with the refusal said under them.
test("a kept Change's Send on the card that Dispatch refuses keeps its words in the form", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () =>
    documentAnswer()
  );
  const card = item({});
  try {
    const { key, kept } = await keptCardChange(card);

    // Page 2, after the reload: the kept Change's Send, which Dispatch refuses.
    const { client, writes } = reloadWith(key, kept);
    const second = drawnCard(client, card);
    try {
      const user = userEvent.setup();
      const send = await screen.findByRole("button", { name: "Send change" });
      posted.mockRejectedValue(
        new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
      );
      await user.click(send);
      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe("the quote is not in the document");
      expect(screen.getByLabelText("Your change", { exact: false })).toHaveValue("Keep one table.");
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});

// The same Send pressed while the card's form holds words the reader typed leaves those words in
// the field, and a refusal puts the kept words above them, a blank line between, with the refusal
// said in the form: neither text is lost, and the reader edits the one field.
test("a kept Change's Send on the card that Dispatch refuses puts its words above the words typed in the form", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () =>
    documentAnswer()
  );
  const card = item({});
  try {
    const { key, kept } = await keptCardChange(card);

    // Page 2, after the reload: the form open with words typed, then the kept Change's Send,
    // which Dispatch refuses.
    const { client, writes } = reloadWith(key, kept);
    const second = drawnCard(client, card);
    try {
      const user = userEvent.setup();
      const send = await screen.findByRole("button", { name: "Send change" });
      await user.click(screen.getByRole("button", { name: "Change" }));
      await user.type(screen.getByLabelText("Your change", { exact: false }), "Keep two tables.");
      posted.mockRejectedValue(
        new ApiError(422, { code: "COMMENT_INVALID", error: "the comment cannot be posted" })
      );
      await user.click(send);
      const alert = await screen.findByRole("alert");
      const form = screen.getByRole("form");
      expect(form).toContainElement(alert);
      expect(alert.textContent).toBe("the comment cannot be posted");
      expect(within(form).getByLabelText("Your change", { exact: false })).toHaveValue(
        "Keep one table.\n\nKeep two tables."
      );
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});

// A Change the reader cancels while its send is out is not lost with the form: where Dispatch
// refuses it, the form opens again with the reader's words and the refusal, to send them again.
test("a Change cancelled on the card while its send is out opens again with its words when Dispatch refuses it", async () => {
  const refusal = Promise.withResolvers<never>();
  const posted = answerIssueComments().mockImplementation(() => refusal.promise);
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () =>
    documentAnswer()
  );
  const client = signedInClient();
  const view = drawnCard(client, item({}));
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Change" }));
    await user.type(screen.getByLabelText("Your change", { exact: false }), "Keep one table.");
    await user.click(screen.getByRole("button", { name: "Send change" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("form")).toBeNull();

    await act(async () =>
      refusal.reject(
        new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
      )
    );
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe("the quote is not in the document");
    expect(screen.getByLabelText("Your change", { exact: false })).toHaveValue("Keep one table.");
  } finally {
    view.unmount();
    writesOf(client).clear();
    documentText.mockRestore();
  }
});

// Every surface of a decision's Change is busy while any write of it is out: while the card's
// form reads the document for its Send, the Retry of a kept Change that never went out holds, so
// the kept Change does not go out under its own key beside the form's.
test("nothing went out: a kept Change's Retry on the card holds while its form's Send reads the document", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () =>
    documentAnswer()
  );
  const card = item({});
  try {
    const { key, kept } = await keptCardChange(card, { held: true });

    // Page 2, after the reload: the form's Send pressed while the document's text read is held,
    // then the kept Change's Retry pressed.
    const { client, writes } = reloadWith(key, kept);
    const second = drawnCard(client, card);
    try {
      const user = userEvent.setup();
      const retry = await screen.findByRole("button", { name: "Retry" });
      await user.click(screen.getByRole("button", { name: "Change" }));
      await user.type(screen.getByLabelText("Your change", { exact: false }), "Keep two tables.");
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      await user.click(screen.getByRole("button", { name: "Send change" }));
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      await user.click(retry);

      await act(async () => reread.resolve(documentAnswer()));
      await waitFor(() => expect(posted).toHaveBeenCalled());
      expect(
        posted.mock.calls.map((call) => call[2].key),
        "the kept Change went out under its own key beside the form's Send"
      ).not.toContain(key);
      expect(posted.mock.calls[0]?.[1].body).toBe("Keep two tables.");
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});

// A Retry pressed on the card's own kept Change is a press in the page: where Dispatch refuses it,
// the card keeps its line of the Change, which says Dispatch's refusal as the one alert, inside the
// card, while Pending changes still names the write with no alert of its own (b-c-refused-retry).
test("nothing went out: a kept Change's refused own Retry on the card is its one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const documentText = spyOn(api, "getArtifactText").mockImplementation(async () =>
    documentAnswer()
  );
  const card = item({});
  try {
    const { key, kept } = await keptCardChange(card, { held: true });

    // Page 2, after the reload: the card beside Pending changes.
    const { client, writes } = reloadWith(key, kept);
    const second = renderPlain(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <PendingWritesIndicator />
          <DecisionCard
            isClosed={false}
            issueKey="CORE-1"
            item={card}
            onSelect={() => {}}
            selected={false}
            statementExcerpt={NO_EXCERPT}
          />
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      const article = await screen.findByRole("article");
      const retry = await within(article).findByRole("button", { name: "Retry" });
      expect(screen.queryByRole("alert")).toBeNull();
      const refused = Promise.withResolvers<never>();
      posted.mockImplementation(() => refused.promise);
      await userEvent.setup().click(retry);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[2].key).toBe(key);
      const words = "the comment cannot be posted";
      await act(async () => {
        refused.reject(new ApiError(422, { code: "COMMENT_INVALID", error: words }));
      });
      await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain(words);
      expect(article).toContainElement(alert);
      const corner = screen.getByTestId("pending-writes");
      expect(corner).not.toContainElement(alert);
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(/^Not saved: Change to .* — the comment cannot be posted$/)
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    documentText.mockRestore();
  }
});
