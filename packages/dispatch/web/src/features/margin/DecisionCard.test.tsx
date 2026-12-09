import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { renderToString } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { precedes } from "../../__tests__/document-order";
import { settle } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { answerQuestionOf, NAMED_QUESTION } from "../../__tests__/question-answers";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { ApiError, api } from "../../api/client";
import type {
  AskRead,
  DecisionEntry,
  DecisionKeep,
  DecisionLink,
  IssueDecisions,
  IssueDetails,
  ReferenceTarget,
  ReferenceTargets,
} from "../../api/types";
import type { StatementWords } from "../decision-card/adapters";
import { editorAttributes } from "../doc/editor-attributes";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DecisionCard, DecisionList } from "./DecisionCard";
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
function TwoCopies(): ReactNode {
  const read = useQuery(issueDecisionsQuery("CORE-1", false));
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
