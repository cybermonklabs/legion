import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { displayTree } from "../../__tests__/display-trees";
import { realClock, settle } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerQuestionOf, NAMED_ASK, NAMED_QUESTION } from "../../__tests__/question-answers";
import { answerIssueComments } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type {
  Artifact,
  ArtifactText,
  AskRead,
  Comment,
  DecisionEntry,
  DecisionKeep,
  DecisionLink,
  DisplayTree,
  IssueAskRow,
  IssueDecisions,
  ReferenceTarget,
} from "../../api/types";
import { loadStoredTextReader } from "../refs/display-reading";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildDispatchReference } from "../refs/routes";
import { stoppedWriteNote } from "../writes/keyed-write";
import { DecisionsPanel } from "./DecisionsPanel";
import type { DecisionsRead } from "./decision-entries";

const documentId = "dddddddd-dddd-4ddd-8ddd-dddddddddddd";
const askId = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const questionId = "qqqqqqqq-qqqq-4qqq-8qqq-qqqqqqqqqqqq";

const artifacts = [
  { id: "spec-id", issue_key: "CORE-1", kind: "doc", primary: true, project: "", slug: "spec" },
  {
    id: documentId,
    issue_key: "CORE-1",
    kind: "doc",
    name: "notes.md",
    primary: false,
    project: "",
    slug: "notes-md",
  },
] as unknown as Artifact[];

/** An entry of the Decisions read: by default an agent's decision under block `block` of
 *  notes.md, whose node holds it. */
function entry(
  fields: Partial<DecisionEntry> & Pick<DecisionEntry, "text"> & { block: string }
): DecisionEntry {
  const { block, ...entryFields } = fields;
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: "2026-11-01T00:00:00Z",
    changed_version: 3,
    decided_by: { id: "session-1", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: documentId,
      block: `CORE-1/notes-md#${block}`,
      block_id: block,
      ref: "dispatch://CORE-1/artifact/notes-md",
    },
    from_ask: [],
    kept: null,
    kept_by: null,
    kept_text_sum: null,
    kind: "agent",
    multiple: null,
    node: { id: `CORE-1/notes-md#${block}`, kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: `dispatch://CORE-1/artifact/notes-md#b-${block}`,
    replaced: false,
    resolution: null,
    selected: null,
    shaped: [],
    text_sha256: `sum-${block}`,
    // The panel draws the reading Go made of the decision's text and splits nothing itself, so
    // a decision a test invents carries the reading the page's own engine makes of that text
    // (`__tests__/display-trees`). `warmMarkdownRenderer` must have resolved first, which is
    // why every view below is built inside its test rather than beside it.
    text_tree: displayTree(fields.text),
    uncertainty: null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: false,
    ...entryFields,
  };
}

/** A link of a decision's to the spec block `blockId`, as the read answers it: the graph node of
 *  the block, with the block's own address. */
function shapedLink(blockId: string, stale: boolean): DecisionLink {
  return {
    changed_since_tie: false,
    created_at: "2026-11-01T00:00:00Z",
    created_version: 1,
    from_block: "store",
    stale,
    to: graphNode({
      block_id: blockId,
      id: `CORE-1/spec#${blockId}`,
      kind: "block",
      ref: buildDispatchReference({ block: { id: blockId }, key: "CORE-1", kind: "spec" }),
      text: blockId === "p1" ? "Notices are stored." : "Old rows expire.",
    }),
  };
}

function issueView(): IssueDecisions {
  const table = entry({
    block: "store",
    shaped: [shapedLink("p1", false), shapedLink("p 2", true)],
    text: "## Store notices in a table\n\nA table keeps them queryable.\n\nUnsure: the index may be slow.",
    uncertainty: "high",
    waiting_review: true,
  });
  // A person's decision is the answered ask itself: its node holds it.
  const named = entry({
    answer: "The person chose the name.",
    answer_state: "answered",
    answered_at: "2026-11-01T00:00:00Z",
    answered_by: "bob",
    block: "name",
    kind: "person",
    node: { id: askId, kind: "ask" },
    question: "Name them notices",
    ref: `dispatch://CORE-1/ask/${askId}`,
    selected: [],
    text: "Name them notices",
    text_tree: undefined,
  });
  const file = entry({
    block: "file",
    replaced: true,
    text: "### Keep them in a file\n\nA file was simpler.",
  });
  const open = entry({
    answer_state: "open",
    block: "q1",
    kind: "person",
    node: { id: questionId, kind: "ask" },
    question: "Which index should the table carry?",
    ref: `dispatch://CORE-1/ask/${questionId}`,
    text: "Which index should the table carry?",
    text_tree: undefined,
  });
  return { decisions: [], document: null, entries: [open, table, named, file], open_questions: [] };
}

// A decision's body draws through the shared engine, and a Change of a decision the read sent no
// reading of reads its words through the stored-text reader; both load lazily and the rows run
// in random order, so the file loads both before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
  await loadStoredTextReader();
});

// The panel reads the words of every statement a decision shaped through the batched names read
// (`useStatementExcerpts`), which answers no target unless a row names its statements
// (`nameStatements`).
let names: Mock<typeof api.getReferenceTargets>;
beforeEach(() => {
  names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
});

afterEach(() => {
  names.mockRestore();
  cleanup();
});

/** Answers the names read with the words of each statement `words` names by its address. */
function nameStatements(words: Readonly<Record<string, string>>): void {
  names.mockImplementation(async (refs) => ({
    targets: refs.flatMap((ref): ReferenceTarget[] => {
      const name = words[ref];
      return name === undefined ? [] : [{ gone: false, kind: "block", name, ref }];
    }),
  }));
}

function renderPanel(
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  documents: readonly Artifact[] = artifacts
) {
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DecisionsPanel artifacts={documents} isClosed={false} issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function list(name: string): HTMLElement {
  return screen.getByRole("region", { name });
}

/** The document `issueView` is the read of, which a Change's send reads to count which place
 *  of its quote is the decision's own (`changeAnchor`). */
const DECISIONS_TEXT = [
  ":::decision{#store}\n## Store notices in a table\n\nA table keeps them queryable.\n\nUnsure: the index may be slow.\n:::",
  ":::decision{#file}\n### Keep them in a file\n\nA file was simpler.\n:::",
].join("\n\n");

/** Answers the decisions document's text read with `DECISIONS_TEXT` and the reading the server
 *  sends of it. */
function spyDecisionsText() {
  return spyOn(api, "getArtifactText").mockImplementation(
    async (): Promise<ArtifactText> => ({
      markdown: DECISIONS_TEXT,
      markdown_tree: displayTree(DECISIONS_TEXT),
      token: "token",
      unsettled: false,
      version: 1,
    })
  );
}

test("the panel sorts the view into its four lists, in order", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(issueView());
  try {
    renderPanel();
    await screen.findByRole("region", { name: "Open questions" });
    const headings = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(headings).toEqual([
      "Open questions",
      "Waiting for your review",
      "Your decisions",
      "Replaced",
    ]);

    const question = within(list("Open questions")).getByRole("link", {
      name: "Which index should the table carry?",
    });
    // Each entry links the node that holds it: an open question its ask.
    expect(question).toHaveAttribute("href", `/issues/CORE-1/asks/${questionId}`);

    const waiting = list("Waiting for your review");
    expect(within(waiting).getByText("Store notices in a table")).toBeDefined();
    expect(within(waiting).getByRole("button", { name: "Keep" })).toBeDefined();
    expect(within(waiting).getByRole("button", { name: "Change" })).toBeDefined();
    // The accent is on the block the server read the doubt in - one of the decision tree's own
    // top-level blocks - which is drawn in the commit that mounts it.
    await waitFor(() =>
      expect(within(waiting).getByTestId("decision-unsure")).toHaveTextContent(
        "the index may be slow."
      )
    );
    // The name links the node that holds the decision, and each link of what it shaped opens the
    // node its own address names, the spec at that block, its id written as `encodeBlockId`
    // writes it.
    const shaped = within(waiting)
      .getAllByRole("link")
      .map((link) => link.getAttribute("href"));
    expect(shaped).toEqual([
      "/issues/CORE-1/artifacts/notes-md#b-store",
      "/issues/CORE-1/spec#b-p1",
      "/issues/CORE-1/spec#b-p%202",
    ]);

    const mine = list("Your decisions");
    expect(within(mine).getByText("Name them notices")).toBeDefined();
    expect(within(mine).getByRole("link", { name: "The ask it answers" })).toHaveAttribute(
      "href",
      `/issues/CORE-1/asks/${askId}`
    );
    expect(within(mine).queryByRole("button", { name: "Keep" })).not.toBeInTheDocument();

    expect(within(list("Replaced")).getByText("Keep them in a file")).toBeDefined();
  } finally {
    read.mockRestore();
  }
});

test("Keep records the decision and moves it from Waiting for your review to Your decisions", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(issueView());
  const keep = spyOn(api, "keepDecision").mockResolvedValue({
    artifact_id: documentId,
    block_id: "store",
    changed_version: 3,
    kept_at: "2026-11-02T00:00:00Z",
    kept_by: "alice",
  } satisfies DecisionKeep);
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await user.click(within(waiting).getByRole("button", { name: "Keep" }));

    await waitFor(() => expect(keep).toHaveBeenCalled());
    expect(keep.mock.calls[0]?.slice(0, 3)).toEqual([documentId, "store", "sum-store"]);
    await waitFor(() =>
      expect(
        within(list("Waiting for your review")).queryByText("Store notices in a table")
      ).not.toBeInTheDocument()
    );
    expect(within(list("Your decisions")).getByText("Store notices in a table")).toBeDefined();
  } finally {
    read.mockRestore();
    keep.mockRestore();
  }
});

// A `decision` block a person decided is that person's decision: its entry's `decided_by` names
// them, while its `kind` is the node's shape, `agent` for every block. It waits for no review,
// so the tab draws it under Your decisions, with no Keep, and not under Waiting for your review.
test("a decision block a person decided is drawn under Your decisions", async () => {
  const words = "Cap each table at a million rows";
  const view: IssueDecisions = {
    decisions: [],
    document: null,
    entries: [
      entry({
        block: "cap",
        decided_by: { id: "alice", kind: "person" },
        text: `## ${words}\n\nAlice chose the cap.`,
        waiting_review: false,
      }),
    ],
    open_questions: [],
  };
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(view);
  try {
    renderPanel();
    const mine = await screen.findByRole("region", { name: "Your decisions" });
    expect(within(mine).getByText(words)).toBeDefined();
    expect(screen.queryByRole("button", { name: "Keep" })).not.toBeInTheDocument();
    expect(within(list("Waiting for your review")).queryByText(words)).not.toBeInTheDocument();
  } finally {
    read.mockRestore();
  }
});

// A read of the decisions asked before a Keep answers the view from before it. Landing after the
// Keep's answer, it would put the kept decision back under Waiting for your review, Keep and all.
test("a read of the decisions asked before a Keep does not put the kept decision back as waiting", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const before = Promise.withResolvers<IssueDecisions>();
  const read = spyOn(api, "getIssueDecisions")
    .mockResolvedValueOnce(issueView())
    .mockReturnValueOnce(before.promise);
  const answer = Promise.withResolvers<DecisionKeep>();
  const keep = spyOn(api, "keepDecision").mockReturnValue(answer.promise);
  try {
    renderPanel(queryClient);
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    // A refresh of the decisions, asked before the Keep and still out.
    await act(async () => {
      void queryClient.invalidateQueries({ exact: true, queryKey: ["decisions", "CORE-1"] });
      await settle();
    });
    expect(read).toHaveBeenCalledTimes(2);

    await user.click(within(waiting).getByRole("button", { name: "Keep" }));
    await waitFor(() => expect(keep).toHaveBeenCalledTimes(1));
    const kept: DecisionKeep = {
      artifact_id: documentId,
      block_id: "store",
      changed_version: 3,
      kept_at: "2026-11-02T00:00:00Z",
      kept_by: "alice",
    };
    // The answer gives up the read still out and asks for the decisions again, after the Keep:
    // Dispatch holds the decision kept then.
    const view = issueView();
    read.mockResolvedValueOnce({
      ...view,
      entries: (view.entries ?? []).map((row) =>
        row.document?.block_id === kept.block_id
          ? { ...row, kept, kept_by: kept.kept_by, waiting_review: false }
          : row
      ),
    });
    await act(async () => {
      answer.resolve(kept);
      await settle();
    });
    await waitFor(() =>
      expect(within(list("Your decisions")).getByText("Store notices in a table")).toBeDefined()
    );

    // The read answers the view the server held before the Keep.
    await act(async () => {
      before.resolve(issueView());
      await settle();
    });
    await waitFor(() =>
      expect(queryClient.getQueryState(["decisions", "CORE-1"])?.fetchStatus).toBe("idle")
    );
    expect(
      within(list("Waiting for your review")).queryByText("Store notices in a table")
    ).not.toBeInTheDocument();
    expect(within(list("Your decisions")).getByText("Store notices in a table")).toBeDefined();
    expect(read).toHaveBeenCalledTimes(3);
  } finally {
    read.mockRestore();
    keep.mockRestore();
  }
});

test("Change opens the comment composer on notes.md, quoting the decision's first paragraph, and posts it as the issue's comment", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(issueView());
  const comment = answerIssueComments().mockResolvedValue({} as Comment);
  const text = spyDecisionsText();
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await user.click(within(waiting).getByRole("button", { name: "Change" }));

    const composer = within(waiting).getByRole("form", { name: "Change Store notices in a table" });
    expect(within(composer).getByTestId("decision-quote").textContent).toBe(
      "A table keeps them queryable."
    );
    await user.click(within(composer).getByLabelText("Your change"));
    await user.paste("Use a queue instead.");
    await user.click(within(composer).getByRole("button", { name: "Send change" }));

    await waitFor(() => expect(comment).toHaveBeenCalled());
    expect(comment.mock.calls[0]?.slice(0, 2)).toEqual([
      "CORE-1",
      {
        anchor: { artifact: documentId, occurrence: 0, quote: "A table keeps them queryable." },
        body: "Use a queue instead.",
      },
    ]);
  } finally {
    read.mockRestore();
    comment.mockRestore();
    text.mockRestore();
  }
});

// An agent's decision written to settle a question names it in its `from_ask`, and its card
// links that ask, as a section that cited an ask linked it before decisions were nodes.
test("an agent's decision links each ask its from_ask settles", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [
      entry({
        block: "store",
        from_ask: [askId],
        text: "## Store notices in a table\n\nA table keeps them queryable.",
        waiting_review: true,
      }),
    ],
    open_questions: [],
  });
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    expect(within(waiting).getByRole("link", { name: "The ask it answers" })).toHaveAttribute(
      "href",
      `/issues/CORE-1/asks/${askId}`
    );
  } finally {
    read.mockRestore();
  }
});

const decisionsDocumentId = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee";

/** The issue's documents as the release before stored them: its decisions document beside them. */
const beforeArtifacts = [
  ...artifacts,
  {
    id: decisionsDocumentId,
    issue_key: "CORE-1",
    kind: "doc",
    name: "decisions.md",
    primary: false,
    project: "",
    slug: "decisions-md",
  },
] as unknown as Artifact[];

/** The Decisions read as a server of the release before answers it: no `entries`, its open
 *  questions, and its decisions, each a `##` section of the issue's decisions document addressed
 *  by its heading block - the agent's waiting one, a person's that cites the ask it answers, and
 *  a replaced one. */
function beforeView(): DecisionsRead {
  const section = (
    block: string,
    text: string,
    fields: Partial<NonNullable<DecisionsRead["decisions"]>[number]>
  ) => ({
    asks: [],
    block_id: block,
    changed_at: "2026-11-01T00:00:00Z",
    changed_version: 3,
    heading: "",
    kept: null,
    kind: "agent",
    links: [],
    ref: `dispatch://CORE-1/artifact/decisions-md#b-${block}`,
    replaced: false,
    text,
    text_sha256: `sum-${block}`,
    text_tree: displayTree(text),
    unsure: false,
    waiting_review: false,
    ...fields,
  });
  return {
    decisions: [
      section(
        "h-store",
        "## Store notices in a table\n\nA table keeps them queryable.\n\nUnsure: the index may be slow.",
        {
          heading: "Store notices in a table",
          links: [shapedLink("p1", false)],
          unsure: true,
          waiting_review: true,
        }
      ),
      section("h-name", "## Name them notices\n\nThe person chose the name.", {
        asks: [askId],
        heading: "Name them notices",
        kind: "person",
      }),
      section("h-file", "## Keep them in a file\n\nA file was simpler.", {
        heading: "Keep them in a file",
        replaced: true,
      }),
    ],
    document: "dispatch://CORE-1/artifact/decisions-md",
    open_questions: [
      {
        block_id: "q1",
        id: questionId,
        issue_key: "CORE-1",
        kind: "question",
        multiple: false,
        options: [],
        question: "Which index should the table carry?",
        state: "open",
        urgency: "normal",
      } as unknown as IssueAskRow,
    ],
  };
}

// During a roll a page of this build can reach a server of the release before, which answers no
// `entries`. The tab then draws that read's open questions and decisions as it drew them before
// decisions were nodes, and never says the issue has none; a Keep is written against the block of
// the decisions document the decision's address names.
test("a Decisions read of the release before, with no entries, is drawn from its own lists", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(beforeView() as IssueDecisions);
  const keep = spyOn(api, "keepDecision").mockResolvedValue({
    artifact_id: decisionsDocumentId,
    block_id: "h-store",
    changed_version: 3,
    kept_at: "2026-11-02T00:00:00Z",
    kept_by: "alice",
  } satisfies DecisionKeep);
  try {
    renderPanel(undefined, beforeArtifacts);
    await screen.findByRole("region", { name: "Open questions" });
    expect(screen.queryByText("This issue has no decisions yet.")).not.toBeInTheDocument();
    expect(
      within(list("Open questions")).getByRole("link", {
        name: "Which index should the table carry?",
      })
    ).toHaveAttribute("href", `/issues/CORE-1/asks/${questionId}`);

    const waiting = list("Waiting for your review");
    expect(within(waiting).getByText("Store notices in a table")).toBeDefined();
    await waitFor(() =>
      expect(within(waiting).getByTestId("decision-unsure")).toHaveTextContent(
        "the index may be slow."
      )
    );
    expect(
      within(waiting)
        .getAllByRole("link")
        .map((link) => link.getAttribute("href"))
    ).toEqual(["/issues/CORE-1/artifacts/decisions-md#b-h-store", "/issues/CORE-1/spec#b-p1"]);

    const mine = list("Your decisions");
    expect(within(mine).getByText("Name them notices")).toBeDefined();
    expect(within(mine).getByRole("link", { name: "The ask it answers" })).toHaveAttribute(
      "href",
      `/issues/CORE-1/asks/${askId}`
    );
    expect(within(list("Replaced")).getByText("Keep them in a file")).toBeDefined();

    await user.click(within(waiting).getByRole("button", { name: "Keep" }));
    await waitFor(() => expect(keep).toHaveBeenCalled());
    expect(keep.mock.calls[0]?.slice(0, 3)).toEqual([
      decisionsDocumentId,
      "h-store",
      "sum-h-store",
    ]);
    await waitFor(() =>
      expect(within(list("Your decisions")).getByText("Store notices in a table")).toBeDefined()
    );
  } finally {
    read.mockRestore();
    keep.mockRestore();
  }
});

/** The view of one person's decision: an ask bob answered, `fields` its answer. */
function answeredView(fields: Partial<DecisionEntry>): IssueDecisions {
  const question = "Name them notices";
  return {
    decisions: [],
    document: null,
    entries: [
      entry({
        answer_state: "answered",
        answered_at: "2026-11-01T00:00:00Z",
        answered_by: "bob",
        block: "name",
        kind: "person",
        node: { id: askId, kind: "ask" },
        question,
        ref: `dispatch://CORE-1/ask/${askId}`,
        text: question,
        ...fields,
      }),
    ],
    open_questions: [],
  };
}

/** Counts the markdown parses the page's one engine makes from here on, which every body and
 *  preview of the panel reaches through (`markdown-engine.ts`, as `stored-text-drawing.test.tsx`
 *  counts them). Every tree a row seeds is read before this is called, since `displayTree` is a
 *  parse of that same engine. */
function countParses() {
  const engine = loadedEngine();
  if (engine === undefined) {
    throw new Error("the Markdown engine did not load");
  }
  return spyOn(engine, "parse");
}

// A person's decision is drawn by their answer, a stored text the server read for display
// beside it (`answer_tree`), so the tab draws that reading and parses no markdown, as it draws an
// agent's decision from the reading of its text.
test("a person's answer is drawn from the reading the server sent with it, parsing nothing", async () => {
  const answer = "The person chose **the name**.";
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    answeredView({ answer, answer_tree: displayTree(answer), selected: [] })
  );
  const parse = countParses();
  try {
    renderPanel();
    const mine = await screen.findByRole("region", { name: "Your decisions" });
    await waitFor(() => expect(within(mine).getByText("the name").tagName).toBe("STRONG"));
    expect(parse).not.toHaveBeenCalled();
  } finally {
    parse.mockRestore();
    read.mockRestore();
  }
});

// An answer that chose options and wrote nothing holds no stored text: the tab draws the labels
// chosen as the words they are, as the Answers page draws a chosen label, and parses nothing.
test("an answer of chosen options alone is drawn as their labels' words, parsing nothing", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    answeredView({ answer: null, selected: ["Notices", "A **bold** name"] })
  );
  const parse = countParses();
  try {
    renderPanel();
    const mine = await screen.findByRole("region", { name: "Your decisions" });
    expect(await within(mine).findByText("Notices, A **bold** name")).toBeDefined();
    expect(parse).not.toHaveBeenCalled();
  } finally {
    parse.mockRestore();
    read.mockRestore();
  }
});

// Two places of the panel hold no markup and draw their text's plain-text projection: an open
// question's link, and the name the Keep and the Change are given (the Change's form here). Each
// drops the formatting and reads a `dispatch://` address to an issue as the issue's key - the
// reading list's `issue-open-question` and `issue-decision`. Drawn as the characters they are,
// each would hold `**` and the address.
test("an open question and the Change's name read their text's plain-text projection", async () => {
  const user = userEvent.setup();
  const question = "**Which** index does dispatch://CORE-2 need?";
  const view: IssueDecisions = {
    decisions: [],
    document: null,
    entries: [
      entry({
        answer_state: "open",
        block: "q1",
        kind: "person",
        node: { id: questionId, kind: "ask" },
        question,
        ref: `dispatch://CORE-1/ask/${questionId}`,
        text: question,
      }),
      entry({
        block: "only",
        text: "## Warm dispatch://CORE-2 first\n\nIt is cheap.",
        waiting_review: true,
      }),
    ],
    open_questions: [],
  };
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(view);
  const summary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  }));
  try {
    renderPanel();
    const open = await screen.findByRole("region", { name: "Open questions" });
    expect(
      await within(open).findByRole("link", { name: "Which index does CORE-2 need?" })
    ).toHaveAttribute("href", `/issues/CORE-1/asks/${questionId}`);
    const waiting = list("Waiting for your review");
    await user.click(within(waiting).getByRole("button", { name: "Change" }));
    expect(
      await within(waiting).findByRole("form", { name: "Change Warm CORE-2 first" })
    ).toBeDefined();
  } finally {
    read.mockRestore();
    summary.mockRestore();
  }
});

// A link under a decision names the statement it shaped by its first line (the decision card's
// `decision-statement-line`), and never by the block's id. Its words are the names read's. A link
// holds no markup, so the line is the statement's text as plain words: the formatting is gone and
// a `dispatch://` address to an issue reads as the issue's key, as the same text reads in any
// other plain line. Drawn as the characters it is, the link would hold
// `**Warm** dispatch://CORE-2 before the cut.`.
test("a shaped block's link reads its first line as plain words, never by the block's id", async () => {
  const view = waitingView({
    shaped: [
      {
        changed_since_tie: false,
        created_at: "2026-11-01T00:00:00Z",
        created_version: 1,
        from_block: "only",
        stale: false,
        to: graphNode({
          block_id: "p1",
          id: "CORE-1/spec#p1",
          kind: "block",
          ref: "dispatch://CORE-1/spec#b-p1",
          text: "**Warm** dispatch://CORE-2 before the cut.",
        }),
      },
    ],
    text: "## Keep the notices queryable\n\nIt is cheap.",
  });
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(view);
  const summary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  }));
  nameStatements({ "dispatch://CORE-1/spec#b-p1": "**Warm** dispatch://CORE-2 before the cut." });
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    const link = await within(waiting).findByRole("link", { name: "Warm CORE-2 before the cut." });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/spec#b-p1");
    expect(within(waiting).queryByText(/Block p1/)).toBeNull();
    expect(link.textContent).not.toContain("**");
    expect(link.textContent).not.toContain("dispatch://");
  } finally {
    read.mockRestore();
    summary.mockRestore();
  }
});

// A decision shapes a node of any document of the issue (`decisionread`), a plan's task as well
// as a spec's block: each link opens the node its own address names, never the spec at the
// other document's block id.
test("a shaped node outside the spec links its own document at its block", async () => {
  const target = (
    ref: string | undefined,
    blockId: string,
    text: string,
    kind: DecisionLink["to"]["kind"] = "block"
  ): DecisionLink => ({
    changed_since_tie: false,
    created_at: "2026-11-01T00:00:00Z",
    created_version: 1,
    from_block: "only",
    stale: false,
    to: graphNode({
      block_id: blockId,
      id: `CORE-1/${blockId}`,
      kind,
      ...(ref === undefined ? {} : { ref }),
      text,
    }),
  });
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      shaped: [
        target("dispatch://CORE-1/artifact/plan-md#b-t1", "t1", "Order the plan tasks."),
        target("dispatch://CORE-1/spec#b-p1", "p1", "Spec paragraph."),
      ],
      text: "## Order the tasks by their needs\n\nThe plan reads them so.",
    })
  );
  nameStatements({
    "dispatch://CORE-1/artifact/plan-md#b-t1": "Order the plan tasks.",
    "dispatch://CORE-1/spec#b-p1": "Spec paragraph.",
  });
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    expect(
      await within(waiting).findByRole("link", { name: "Order the plan tasks." })
    ).toHaveAttribute("href", "/issues/CORE-1/artifacts/plan-md#b-t1");
    expect(within(waiting).getByRole("link", { name: "Spec paragraph." })).toHaveAttribute(
      "href",
      "/issues/CORE-1/spec#b-p1"
    );
  } finally {
    read.mockRestore();
  }
});

/** The two statements a decision of the tab below shaped: the address its tie names, where the
 *  tab links it, and the words the names read answers for it. */
const SHAPED = [
  {
    block: "p1",
    href: "/issues/CORE-1/spec#b-p1",
    name: "Notices are stored.",
    ref: "dispatch://CORE-1/spec#b-p1",
  },
  {
    block: "p 2",
    href: "/issues/CORE-1/spec#b-p%202",
    name: "Old rows expire.",
    ref: "dispatch://CORE-1/spec#b-p%202",
  },
] as const;

/** A refusal of a read, as Dispatch answers one it cannot serve now. */
const REFUSED = new ApiError(503, { code: "UNAVAILABLE", error: "the read is refused" });

/** A decision that waits for review whose ties name their statements by address alone, as the
 *  bare decisions read does today, so the words of each come from the names read alone. */
function unnamedView(): IssueDecisions {
  return waitingView({
    shaped: SHAPED.map(({ block, ref }) => ({
      changed_since_tie: false,
      created_at: "2026-11-01T00:00:00Z",
      created_version: 1,
      from_block: "store-why",
      stale: false,
      to: graphNode({ block_id: block, id: `CORE-1/spec#${block}`, kind: "block", ref }),
    })),
    text: "## Store notices in a table\n\nA table keeps them queryable.",
  });
}

// The statements a decision shaped are named by one batched read for the whole tab, and a
// decision's read ties each by its address alone. With that read refused the tab says so with a
// Retry, every statement is still a link to its block by the card's word for it, and the Retry
// names them again, the same links by their own words.
test("a refused read of the statements' names says so with a Retry, keeps every statement a link to its block, and the Retry names them", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(unnamedView());
  const names = spyOn(api, "getReferenceTargets")
    .mockRejectedValueOnce(REFUSED)
    .mockImplementation(async (refs) => ({
      targets: refs.flatMap((ref): ReferenceTarget[] => {
        const named = SHAPED.find((one) => one.ref === ref);
        return named === undefined ? [] : [{ gone: false, kind: "block", name: named.name, ref }];
      }),
    }));
  try {
    renderPanel();
    const alert = await screen.findByRole("alert");
    expect(
      within(alert).getByText("Could not load the statements these decisions shaped.")
    ).toBeInTheDocument();
    const retry = within(alert).getByRole("button", { name: "Retry" });
    const waiting = list("Waiting for your review");
    const unnamed = within(waiting).getAllByRole("link", { name: "A statement it shaped" });
    expect(unnamed).toHaveLength(SHAPED.length);
    for (const [index, { href }] of SHAPED.entries()) {
      expect(unnamed[index]).toHaveAttribute("href", href);
    }

    await user.click(retry);
    await waitFor(() => {
      for (const { href, name } of SHAPED) {
        expect(within(waiting).getByRole("link", { name })).toHaveAttribute("href", href);
      }
    });
    expect(within(waiting).queryByRole("link", { name: "A statement it shaped" })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    // One batched read of both statements, asked again by the Retry for the same two.
    const asked = SHAPED.map(({ ref }) => ref).sort();
    expect(names.mock.calls.map(([refs]) => [...refs])).toEqual([asked, asked]);
  } finally {
    read.mockRestore();
    names.mockRestore();
  }
});
// A Keep or a change the reader stopped may have been made: the card says so, and that its
// button is a press of its own, rather than the stopped write's own words, which are a
// composer's and promise a Retry the card does not offer.
test("a Keep the reader stopped says it may have been made, not a message's words", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(issueView());
  const keep = spyOn(api, "keepDecision").mockRejectedValue(
    new NetworkError("/api/v1/decisions/keep", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    renderPanel(queryClient);
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    jest.useFakeTimers();
    await userOnFakeClock().click(within(waiting).getByRole("button", { name: "Keep" }));
    await stopTheLateWrite(queryClient);
    expect(within(waiting).getByRole("alert").textContent).toBe(
      stoppedWriteNote("the Keep of “Store notices in a table”", "made", {
        anew: "Pressing Keep again sends a new Keep.",
      })
    );
  } finally {
    realClock();
    queryClient.clear();
    read.mockRestore();
    keep.mockRestore();
  }
});

test("a change the reader stopped says it may have been posted, not a message's words", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(issueView());
  const comment = answerIssueComments().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/comments", new TypeError("Failed to fetch"))
  );
  const text = spyDecisionsText();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    renderPanel(queryClient);
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(within(waiting).getByRole("button", { name: "Change" }));
    const composer = within(waiting).getByRole("form", { name: "Change Store notices in a table" });
    await user.click(within(composer).getByLabelText("Your change"));
    await user.paste("Use a queue instead.");
    await user.click(within(composer).getByRole("button", { name: "Send change" }));
    await stopTheLateWrite(queryClient);
    expect(within(composer).getByRole("alert").textContent).toBe(
      stoppedWriteNote("your change", "posted", { anew: "Send posts it again as a new comment." })
    );
  } finally {
    realClock();
    queryClient.clear();
    read.mockRestore();
    comment.mockRestore();
    text.mockRestore();
  }
});

/** The view one decision of its own makes: it waits for review, so the row draws its Keep and
 *  Change beside the blocks of its text. */
function waitingView(fields: Partial<DecisionEntry> & Pick<DecisionEntry, "text">): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: [entry({ block: "only", waiting_review: true, ...fields })],
    open_questions: [],
  };
}

/** The quote the Change composer offers for the one decision `view` holds. */
async function quoteOf(view: IssueDecisions): Promise<string> {
  const user = userEvent.setup();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(view);
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await user.click(within(waiting).getByRole("button", { name: "Change" }));
    return within(waiting).getByTestId("decision-quote").textContent ?? "";
  } finally {
    read.mockRestore();
  }
}

// A Change anchors on the words of the decision's first block, which the server finds by
// matching them against the document's own flattened text: that text writes one space wherever
// two text runs are not adjacent in the document's positions (`pmdoc.buildFlattenedText`). The
// end of one list item and the start of the next are four positions apart, so the quote the
// composer sends must hold that space too, or `pmdoc.FindQuote` finds nothing to anchor on.
test("the quote of a first block that is a list holds one space between its items", async () => {
  const quote = await quoteOf(
    waitingView({
      text: "## Name them notices\n\n- **alpha**\n- beta\n\nThat is the whole of it.",
    })
  );
  expect(quote).toBe("alpha beta");
});

// The same rule at a hard break: the break is a leaf of its own and takes a position, so the
// two lines it divides are one space apart in the text the server matches a quote against.
test("the quote of a first block with a hard break holds one space between its lines", async () => {
  const quote = await quoteOf(
    waitingView({
      text: "## Wrap the lines\n\nline one  \nline two\n\nThat is the whole of it.",
    })
  );
  expect(quote).toBe("line one line two");
});

// `MarkdownBody` reads what a text cites out of the markdown it is handed, so each block is
// handed the decision's own markdown beside that block's reading. The words of a block hold
// neither a link's target nor the backticks that end a key, so a reading taken from them cites
// neither the ask this decision answers nor the key its code span names - both of which the
// server indexed for this same text.
test("a decision's references are read from its own markdown, not from the words of a block", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: `## Read the keys\n\nIt answers [the earlier ask](dispatch://CORE-1/ask/${askId}), and a \`CORE-9\`-style key names the issue it shaped.`,
    })
  );
  const summary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: "The ninth issue",
  }));
  const ask = spyOn(api, "getAsk").mockRejectedValue(new Error("the ask is not read here"));
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    const link = await waitFor(() => {
      const found = waiting.querySelector<HTMLElement>("a[data-dispatch-ref]");
      if (found === null) {
        throw new Error("the ask the decision links is still plain text");
      }
      return found;
    });
    expect(link.getAttribute("data-dispatch-ref")).toBe(`dispatch://CORE-1/ask/${askId}`);
    expect(link.getAttribute("href")).toBe(`/issues/CORE-1/asks/${askId}`);
    await waitFor(() => expect(summary).toHaveBeenCalledWith("CORE-9"));
  } finally {
    ask.mockRestore();
    read.mockRestore();
    summary.mockRestore();
  }
});

// An answer with no reading of its text is read from its Markdown, as the reading module chooses
// (`storedTextChoice`): the panel splits the markdown itself and parses each block, so the
// decision keeps its body, its doubt and its Change.
test("a decision whose answer carried no reading is still drawn, quoted and marked unsure", async () => {
  const user = userEvent.setup();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: "## Keep a log\n\nA log is enough.\n\nUnsure: the index may be slow.",
      text_tree: undefined,
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await waitFor(() => expect(within(waiting).getByText("A log is enough.")).toBeDefined());
    await waitFor(() =>
      expect(within(waiting).getByTestId("decision-unsure")).toHaveTextContent(
        "the index may be slow."
      )
    );
    await user.click(within(waiting).getByRole("button", { name: "Change" }));
    expect(within(waiting).getByTestId("decision-quote").textContent).toBe("A log is enough.");
  } finally {
    read.mockRestore();
  }
});

/** The text of the decision the S17 rows draw: a heading, a paragraph with a mark, a doubt. */
const S17_TEXT = "## Keep a log\n\nA log is **enough**.\n\nUnsure: the index may be slow.";

/** What the tab draws below the heading of a waiting decision whose text is `S17_TEXT` and whose
 *  reading is `tree`: its paragraphs, its strong words and its doubt, and whether the page's
 *  engine parsed any markdown to draw them. */
async function drawnBelowHeading(tree: DisplayTree | undefined) {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({ text: S17_TEXT, text_tree: tree })
  );
  const parse = countParses();
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    const paragraphs = await waitFor(() => {
      const drawn = [...waiting.querySelectorAll("[data-decision-text] p")].map(
        (paragraph) => paragraph.textContent
      );
      expect(drawn).toHaveLength(2);
      return drawn;
    });
    return {
      parsed: parse.mock.calls.length > 0,
      paragraphs,
      strong: [...waiting.querySelectorAll("[data-decision-text] strong")].map(
        (word) => word.textContent
      ),
      unsure: within(waiting).getByTestId("decision-unsure").textContent,
    };
  } finally {
    parse.mockRestore();
    read.mockRestore();
  }
}

// S17: the tab takes a decision's blocks by the reading module's choice (`storedTextChoice`). A
// reading whose `content` is an array is drawn block by block and nothing is parsed. This reading
// holds words the markdown does not, so a body drawn from the markdown would show other words.
test("a decision whose reading holds a content array is drawn from that reading's blocks, parsing nothing", async () => {
  const reading = displayTree(
    "## Keep a log\n\nThe server's **reading**.\n\nUnsure: the index may be slow."
  );
  expect(await drawnBelowHeading(reading)).toEqual({
    parsed: false,
    paragraphs: ["The server's reading.", "Unsure: the index may be slow."],
    strong: ["reading"],
    unsure: "Unsure: the index may be slow.",
  });
});

// S17: with no reading, the text is read from its Markdown and split into main's pieces
// (`blocksBelowHeading`): the heading left out, each block parsed to draw it, the doubt marked.
test("a decision with no reading is drawn from its markdown's pieces", async () => {
  expect(await drawnBelowHeading(undefined)).toEqual({
    parsed: true,
    paragraphs: ["A log is enough.", "Unsure: the index may be slow."],
    strong: ["enough"],
    unsure: "Unsure: the index may be slow.",
  });
});

// S17: a reading with no `content` array holds no blocks and is no reading, so the tab draws the
// markdown's pieces, as it does where the answer carried none.
test("a decision whose reading holds no content array is drawn from its markdown's pieces", async () => {
  expect(await drawnBelowHeading({ type: "doc" })).toEqual({
    parsed: true,
    paragraphs: ["A log is enough.", "Unsure: the index may be slow."],
    strong: ["enough"],
    unsure: "Unsure: the index may be slow.",
  });
});

// The conversion of a decisions document moves a decision's `Unsure:` paragraph into its node's
// `uncertainty` and `uncertainty_reason`, so its words hold that paragraph no more. The shared
// card draws that level and reason below the body, once.
test("a converted decision draws the doubt its node holds", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: ':::decision{#only uncertainty="high" uncertainty_reason="the index may be slow."}\nKeep a log\n\nA log is enough.\n:::\n',
      uncertainty: "high",
      uncertainty_reason: "the index may be slow.",
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await waitFor(() => expect(within(waiting).getByText("A log is enough.")).toBeDefined());
    expect(within(waiting).getByText("Unsure")).toBeDefined();
    expect(within(waiting).getByText("the index may be slow.")).toBeDefined();
  } finally {
    read.mockRestore();
  }
});

// The conversion of a decisions document writes a section's heading as the first paragraph of the
// decision it becomes, and the server names a decision by that paragraph. The tab names the
// decision by it, as it named the section by its heading, and draws it once: the body below the
// name starts with the section's own words. A Change still quotes the decision's first block that
// is no heading, as the issue page's Change does (`anchorQuote`).
test("a converted decision is named by its first paragraph, which its body does not repeat", async () => {
  const user = userEvent.setup();
  const reason = "a reader who wants a file export would change this.";
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: `:::decision{#only uncertainty="high" uncertainty_reason="${reason}"}\nFiles stay out of the corpus\n\nWe write no file beside the database.\n:::\n`,
      uncertainty: "high",
      uncertainty_reason: reason,
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    expect(within(waiting).getByRole("heading", { level: 3 }).textContent).toBe(
      "Files stay out of the corpus"
    );
    await waitFor(() =>
      expect(within(waiting).getByText("We write no file beside the database.")).toBeDefined()
    );
    expect(within(waiting).getAllByText("Files stay out of the corpus")).toHaveLength(1);
    await user.click(within(waiting).getByRole("button", { name: "Change" }));
    const composer = within(waiting).getByRole("form", {
      name: "Change Files stay out of the corpus",
    });
    expect(within(composer).getByTestId("decision-quote").textContent).toBe(
      "Files stay out of the corpus"
    );
  } finally {
    read.mockRestore();
  }
});

// A card's title is plain text linked to the decision. A first paragraph that holds a link stays
// in the body so the reader can see and open that link.
test("a decision whose first paragraph holds a link keeps that paragraph, its link with it, in its body", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: ":::decision{#only}\nSee [the runbook](https://example.com/r) for the window.\n\nWe rotate weekly.\n:::\n",
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    expect(within(waiting).getByRole("heading", { level: 3 }).textContent).toBe(
      "See the runbook for the window."
    );
    await waitFor(() => expect(within(waiting).getByText("We rotate weekly.")).toBeDefined());
    const link = within(waiting).getByRole("link", { name: "the runbook" });
    expect(link).toHaveAttribute("href", "https://example.com/r");
  } finally {
    read.mockRestore();
  }
});

// A first block that holds inline code, emphasis, a reference, an image, or list structure carries
// content the plain title cannot show, so the card keeps that block in its body.
test("a decision whose first block holds inline code, emphasis, a mention, an image, or a list keeps that block in its body", async () => {
  const ask = spyOn(api, "getAsk").mockRejectedValue(new Error("the ask is not read here"));
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [
      entry({
        block: "code",
        text: ":::decision{#code}\nUse `pg_stat` for timing.\n\nIt needs no restart.\n:::\n",
        waiting_review: true,
      }),
      entry({
        block: "em",
        text: ":::decision{#em}\nDo *not* drop the table.\n\nOld rows stay readable.\n:::\n",
        waiting_review: true,
      }),
      entry({
        block: "mention",
        text: `:::decision{#mention}\nSee dispatch://CORE-1/ask/${askId} for the window.\n\nWe rotate weekly.\n:::\n`,
        waiting_review: true,
      }),
      entry({
        block: "img",
        text: ":::decision{#img}\nLayout ![shot.png](https://example.com/shot.png)\n\nKeep the spacing.\n:::\n",
        waiting_review: true,
      }),
      entry({
        block: "list",
        text: ":::decision{#list}\n- Keep logs\n- Rotate weekly\n:::\n",
        waiting_review: true,
      }),
    ],
    open_questions: [],
  });
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    const cardOf = (block: string): HTMLElement => {
      const card = waiting.querySelector<HTMLElement>(`li[data-decision="${block}"]`);
      if (card === null) throw new Error(`missing card for ${block}`);
      return card;
    };
    await waitFor(() => expect(cardOf("code").querySelector("code")?.textContent).toBe("pg_stat"));
    expect(within(cardOf("code")).getByRole("heading", { level: 3 }).textContent).toBe(
      "Use pg_stat for timing."
    );
    expect(cardOf("em").querySelector("em")?.textContent).toBe("not");
    const mentionLink = await waitFor(() => {
      const found = cardOf("mention").querySelector<HTMLElement>("a[data-dispatch-ref]");
      if (found === null) throw new Error("the mention link is missing from the body");
      return found;
    });
    expect(mentionLink.getAttribute("href")).toBe(`/issues/CORE-1/asks/${askId}`);
    const image = cardOf("img").querySelector<HTMLImageElement>("img");
    expect(image?.getAttribute("src")).toBe("https://example.com/shot.png");
    expect(image?.getAttribute("alt")).toBe("shot.png");
    expect([...cardOf("list").querySelectorAll("li")].map((item) => item.textContent)).toEqual([
      "Keep logs",
      "Rotate weekly",
    ]);
  } finally {
    ask.mockRestore();
    read.mockRestore();
  }
});

// An answer with no reading of its text names the decision by the first line of its markdown
// (`decisionName`). A first paragraph that runs over two lines is more than that name, so the body
// still draws the whole paragraph: hiding it would lose every line after the first.
test("a decision with no reading whose first paragraph spans two lines keeps its words", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: ":::decision{#only}\nKeep a log for each run\nand rotate it weekly.\n\nA log is enough.\n:::\n",
      text_tree: undefined,
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    expect(within(waiting).getByRole("heading", { level: 3 }).textContent).toBe(
      "Keep a log for each run"
    );
    await waitFor(() => expect(within(waiting).getByText("A log is enough.")).toBeDefined());
    expect(
      within(waiting).getByText(/^Keep a log for each run\s+and rotate it weekly\.$/)
    ).toBeDefined();
  } finally {
    read.mockRestore();
  }
});

// Without a server reading, a single-line first paragraph that holds a link still stays in the
// body so the reader can open that link.
test("a decision with no reading whose first paragraph holds a link keeps that paragraph in its body", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: ":::decision{#only}\nSee [the runbook](https://example.com/r) for the window.\n\nWe rotate weekly.\n:::\n",
      text_tree: undefined,
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await waitFor(() => expect(within(waiting).getByText("We rotate weekly.")).toBeDefined());
    const link = within(waiting).getByRole("link", { name: "the runbook" });
    expect(link).toHaveAttribute("href", "https://example.com/r");
  } finally {
    read.mockRestore();
  }
});

// An open question is its ask's record, and a decision is a block of the document it is written
// in: a `#id` in either names the question of that record's document, so the question's link and
// the Change's name read it as the question it names, and the decision's body links it. Handed no
// record, each keeps `#q2`.
test("a #id in an open question and in a decision's name names the question of its record", async () => {
  const view: IssueDecisions = {
    decisions: [],
    document: null,
    entries: [
      entry({
        answer_state: "open",
        block: "q1",
        kind: "person",
        node: { id: questionId, kind: "ask" },
        question: "Decide #q2 now?",
        ref: `dispatch://CORE-1/ask/${questionId}`,
        text: "Decide #q2 now?",
      }),
      entry({
        block: "only",
        text: ":::decision{#only}\nSettle #q2 first\n\nIt is cheap.\n:::\n",
        waiting_review: true,
      }),
    ],
    open_questions: [],
  };
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(view);
  for (const [kind, id, words] of [
    ["ask", questionId, `Decide ${NAMED_QUESTION} now?`],
    ["artifact", documentId, `Change Settle ${NAMED_QUESTION} first`],
  ] as const) {
    const answers = answerQuestionOf(kind, id);
    const user = userEvent.setup();
    const panel = renderPanel();
    try {
      if (kind === "ask") {
        const open = await screen.findByRole("region", { name: "Open questions" });
        expect(await within(open).findByRole("link", { name: words })).toBeDefined();
      } else {
        const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
        await waitFor(() =>
          expect(waiting.querySelector(`[data-dispatch-ref="${NAMED_ASK}"]`)).not.toBeNull()
        );
        await user.click(within(waiting).getByRole("button", { name: "Change" }));
        await waitFor(() =>
          expect(within(waiting).getByRole("form", { name: words })).toBeDefined()
        );
      }
    } finally {
      panel.unmount();
      answers.restore();
    }
  }
  read.mockRestore();
});

// Each block of an answer that carried no reading cites what its own markdown holds and nothing
// the decision's other blocks hold. The browser parsed that block's markdown to draw it, so a
// `#q2` another block cites is no reference of this one: read from the whole decision, the
// escaped `\#q2` below would be painted into a link to an ask this block never named.
test("a block of an answer with no reading cites its own markdown, not the decision's", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: "## Name the region\n\nIt answers #q2.\n\nWrite \\#q2 for the literal.",
      text_tree: undefined,
    })
  );
  const questions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: documentId,
    questions: [{ ask: askId, block_id: "q2", reference: `dispatch://CORE-1/ask/${askId}` }],
  });
  // The link reads the ask it names, so the row answers that read rather than leaving it to
  // reach a network no test serves.
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    answers: [],
    ask: {
      block_id: "q2",
      id: askId,
      issue_key: "CORE-1",
      kind: "question",
      options: [],
      question: "Which region?",
      state: "open",
    } as unknown as IssueAskRow,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  } as unknown as AskRead);
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    const cited = await waitFor(() => {
      const found = waiting.querySelector<HTMLElement>("a[data-dispatch-ref]");
      if (found === null) {
        throw new Error("the `#q2` of the block that cites it is still plain text");
      }
      return found;
    });
    expect(cited.getAttribute("data-dispatch-ref")).toBe(`dispatch://CORE-1/ask/${askId}`);
    // The link stands in the block whose own markdown cites the question, and the reference
    // draws under the ask's own title rather than under the `#q2` the author wrote.
    expect(cited.closest("p")?.textContent).toContain("It answers");
    // One reference link in the whole card, asserted before the literal is looked for: a text
    // lookup finds only an element whose own text nodes hold the phrase, so a literal that had
    // been linked would leave its paragraph unmatched and the row would die where that lookup
    // throws for finding nothing, rather than here, where the count says what went wrong.
    expect(waiting.querySelectorAll("a[data-dispatch-ref]")).toHaveLength(1);
    // And it is the citing block's: the block that wrote the reference escaped draws it as the
    // text it is, under no anchor of its own.
    const literal = within(waiting).getByText(/Write #q2 for the literal/);
    expect(literal.querySelector("a[data-dispatch-ref]")).toBeNull();
  } finally {
    getAsk.mockRestore();
    questions.mockRestore();
    read.mockRestore();
  }
});

// An ask's answer is a whole stored text, which the server reads past the one byte order mark it
// starts with, so the key right after the mark starts the text and is cited. An agent's decision
// is its block's own content, cut from inside its document, where a U+FEFF it starts with is its
// first character and the key against it cites nothing (`blockTextIsAPiece`). Both are drawn from
// one reading, whose text is the key and its words, so what links is what each text cites.
test("an ask's answer that opens with a byte order mark links the key after it, and an agent's decision that does links nothing", async () => {
  const reading = displayTree("CORE-1 confirmed");
  const answered = answeredView({
    answer: "\ufeffCORE-1 confirmed",
    answer_tree: reading,
    selected: [],
  });
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue({
    ...answered,
    entries: [
      ...(answered.entries ?? []),
      entry({
        block: "only",
        text: "\ufeffCORE-1 confirmed",
        text_tree: reading,
        waiting_review: true,
      }),
    ],
  });
  // The cache says CORE-1 exists, so a bare `CORE-1` a text cites links. The row names what a
  // text links, never what a title says, so the summary's own read stays out and reaches no
  // network when the cached answer goes stale.
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const summary = spyOn(api, "getIssueSummary").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    renderPanel(queryClient);
    const mine = await screen.findByRole("region", { name: "Your decisions" });
    await waitFor(() =>
      expect(
        [...mine.querySelectorAll("[data-decision-text] [data-dispatch-ref]")].map((reference) =>
          reference.getAttribute("data-dispatch-ref")
        )
      ).toEqual(["dispatch://CORE-1"])
    );
    const waiting = list("Waiting for your review");
    await waitFor(() =>
      expect(waiting.querySelector("[data-decision-text]")?.textContent).toContain("confirmed")
    );
    expect(waiting.querySelector("[data-decision-text] [data-dispatch-ref]")).toBeNull();
  } finally {
    summary.mockRestore();
    read.mockRestore();
  }
});

/** Draws `view` with CORE-1 known to the cache, so a bare `CORE-1` a text cites links, and
 *  answers the references the region named `region` links once the block that opens with
 *  `CORE-1 ships Friday.` has linked its key: every block reads the one cached summary, so by
 *  then each has linked what it cites. The row names what a text links, never what a title says,
 *  so the summary's own read stays out and reaches no network when the cached answer goes stale. */
async function linksOnceFridayLinks(view: IssueDecisions, region: string): Promise<string[]> {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(view);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const summary = spyOn(api, "getIssueSummary").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  try {
    renderPanel(queryClient);
    const drawn = await screen.findByRole("region", { name: region });
    await waitFor(() =>
      expect(
        within(drawn)
          .getByText(/ships Friday/)
          .querySelector("[data-dispatch-ref]")
          ?.getAttribute("data-dispatch-ref")
      ).toBe("dispatch://CORE-1")
    );
    return [...drawn.querySelectorAll("[data-dispatch-ref]")].map(
      (reference) => reference.getAttribute("data-dispatch-ref") ?? ""
    );
  } finally {
    summary.mockRestore();
    read.mockRestore();
  }
}

// An agent's decision is its block's own content, cut from inside its document, where a U+FEFF it
// starts with is its first character and the key against it cites nothing (`blockTextIsAPiece`).
// With no reading the tab splits the markdown itself and trims each block as Go trims it, so the
// mark stays and the key after it links nothing there either. The block after it starts with the
// key, which it cites, so the decision links that one key.
test("an agent's decision with no reading whose content opens with a U+FEFF links no key against it", async () => {
  expect(
    await linksOnceFridayLinks(
      waitingView({ text: "\ufeffCORE-1 confirmed\n\nCORE-1 ships Friday.", text_tree: undefined }),
      "Waiting for your review"
    )
  ).toEqual(["dispatch://CORE-1"]);
});

// An ask's answer is a whole stored text, which the server reads past the one byte order mark it
// starts with: a second mark is a character of the text, and the key against it cites nothing.
// With no reading the tab drops the answer's one mark before it splits it, so its first block is
// a piece that opens with the second mark, read as a piece, and it links no key there either. The
// block after it starts with the key, which it cites, so the answer links that one key.
test("an ask's answer with no reading that opens with two byte order marks links no key after them", async () => {
  expect(
    await linksOnceFridayLinks(
      answeredView({
        answer: "\ufeff\ufeffCORE-1 confirmed\n\nCORE-1 ships Friday.",
        selected: [],
      }),
      "Your decisions"
    )
  ).toEqual(["dispatch://CORE-1"]);
});

// An ask's answer is a whole stored text, which the server reads past the one byte order mark it
// starts with, so the `#` right after the mark opens a heading, which the tab leaves out of the
// body as it leaves out a heading of a reading. With no reading the tab drops that mark before it
// splits the answer, so its first block is that heading and the body is the block after it.
test("an ask's answer with no reading that opens with a byte order mark and a heading leaves the heading out", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    answeredView({ answer: "\ufeff# Why\n\nBody", selected: [] })
  );
  try {
    renderPanel();
    const mine = await screen.findByRole("region", { name: "Your decisions" });
    await waitFor(() => expect(within(mine).getByText("Body")).toBeDefined());
    expect(mine.querySelector("[data-decision-text]")?.textContent).toBe("Body");
  } finally {
    read.mockRestore();
  }
});

// The U+FEFF that opens the block after an answer's heading is no byte order mark: the server
// reads the answer past the one mark a whole text starts with, and this one is a character of the
// text, at its byte 8, so the key right after it cites nothing. With no reading every block the
// tab splits the answer into is a piece of it, the first one it draws among them, so that block
// reads its key as the server does. The block after it starts with the key, which it cites, so
// the answer links that one key.
test("an ask's answer with no reading whose body opens with a U+FEFF after its heading links no key against it", async () => {
  expect(
    await linksOnceFridayLinks(
      answeredView({
        answer: "## Why\n\n\ufeffCORE-1 ships\n\nCORE-1 ships Friday.",
        selected: [],
      }),
      "Your decisions"
    )
  ).toEqual(["dispatch://CORE-1"]);
});

// A block of a decision's own content that opens with a U+FEFF is a piece of its document, where
// the character is content, so the server reads `\ufeff# Why` as a paragraph and no heading. With
// no reading the tab parses the block to draw it, and the parse reads a whole text and would drop
// the character as a byte order mark and draw a heading, so the block is spelled as the piece it
// is (`pieceMarkdown`) and drawn as the server reads it.
test("a decision with no reading whose block opens with a U+FEFF before a `#` draws that block as a paragraph", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: ":::decision{#only}\nKeep a log\n\n\ufeff# Why\n:::\n",
      text_tree: undefined,
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await waitFor(() =>
      expect(waiting.querySelector("[data-decision-text]")?.textContent).toContain("Why")
    );
    const body = waiting.querySelector("[data-decision-text]");
    expect(body?.querySelector("h1, h2, h3, h4, h5, h6")).toBeNull();
    expect(
      [...(body?.querySelectorAll("p") ?? [])].map((paragraph) => paragraph.textContent)
    ).toEqual(["\ufeff# Why"]);
  } finally {
    read.mockRestore();
  }
});

// A blank line, as the server's Markdown parser reads one, holds only spaces and tabs, so a line
// of only U+FEFF between two lines is a line of one paragraph, which the server reads whole. With
// no reading the tab splits the markdown at those blank lines alone (`BLANK_LINE`), never at
// JavaScript's `\s`, which holds U+FEFF: split there, the decision's first line would stand as a
// block of its own, be left out as the decision's name, and lose the paragraph's other lines.
test("a decision with no reading whose paragraph holds a line of only U+FEFF keeps that paragraph one block", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: ":::decision{#only}\nKeep a log\n\ufeff\nA log is enough.\n:::\n",
      text_tree: undefined,
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    expect(within(waiting).getByRole("heading", { level: 3 }).textContent).toBe("Keep a log");
    await waitFor(() => expect(within(waiting).getByText(/A log is enough\./)).toBeDefined());
    // The body draws the one paragraph, its soft breaks as spaces, the mark among its words.
    expect(
      [...waiting.querySelectorAll("[data-decision-text] p")].map(
        (paragraph) => paragraph.textContent
      )
    ).toEqual(["Keep a log \ufeff A log is enough."]);
  } finally {
    read.mockRestore();
  }
});

/** The reading of `text` with a mark no schema of this build carries over each of its blocks,
 *  which `engine.draw` refuses as it refuses any tree its schema does not fit
 *  (`markdown-serializer.ts`): a pod of a later build reads a text under its own schema, and a
 *  mark that schema grew is one this page cannot draw. A body that cannot draw its tree shows
 *  the text it was handed instead (`useRenderedMarkdown`), which is what this row reads. */
function refusedTree(text: string): DisplayTree {
  const tree = displayTree(text);
  const blocks = tree?.content as readonly DisplayTree[] | undefined;
  if (tree === undefined || blocks === undefined) {
    throw new Error("the engine read no tree for the decision's text");
  }
  return {
    ...tree,
    content: blocks.map((node) => ({ ...node, marks: [{ type: "aMarkOfALaterSchema" }] })),
  };
}

// A block whose tree cannot be drawn shows the text that body was handed, so each body is
// handed its own block's text and no more: the decision's whole text in every one of them
// would draw that text once per block, heading line and all. The heading links the node that
// holds the decision by its plain words, read from its own node of the same tree, so it shows
// its own words when that node is refused.
test("a block whose tree the engine refuses shows its own text alone", async () => {
  const text = "## Keep a log\n\nA log is enough.\n\nUnsure: the index may be slow.";
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({ text, text_tree: refusedTree(text) })
  );
  // The engine reports every tree it refuses, one report per block drawn.
  const logged = quietConsoleError();
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    const fallbacks = await waitFor(() => {
      const found = waiting.querySelectorAll<HTMLElement>("[data-markdown-fallback]");
      expect(found).toHaveLength(2);
      return found;
    });
    expect([...fallbacks].map((body) => body.textContent)).toEqual([
      "A log is enough.",
      "Unsure: the index may be slow.",
    ]);
    expect(within(waiting).getByRole("heading", { level: 3 }).textContent).toBe("Keep a log");
    // The heading is the card's own line, never a line of a body, and the text below it is
    // drawn once however many blocks it holds.
    expect(waiting.textContent).not.toContain("#");
    expect(waiting.textContent?.split("A log is enough.")).toHaveLength(2);
    expect(logged).toHaveBeenCalled();
  } finally {
    logged.mockRestore();
    read.mockRestore();
  }
});

// The server marks a decision unsure for a paragraph whose markdown starts `Unsure:` and for
// nothing else (`api/decisions.go`), so the accent the panel draws follows that rule exactly: a
// strong `Unsure:`, a list item, a quote and a code block are the decision's words like any
// other, and `decision.unsure` stays false for every one of them.
test("only a plain paragraph that starts Unsure: takes the accent", async () => {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue(
    waitingView({
      text: [
        "## Where the doubt is",
        "Unsure: the index may be slow.",
        "**Unsure:** the strong one.",
        "- Unsure: the list one.",
        "> Unsure: the quoted one.",
        "```\nUnsure: the fenced one.\n```",
      ].join("\n\n"),
    })
  );
  try {
    renderPanel();
    const waiting = await screen.findByRole("region", { name: "Waiting for your review" });
    await waitFor(() =>
      expect(within(waiting).getByText("the fenced one.", { exact: false })).toBeDefined()
    );
    expect(
      within(waiting)
        .queryAllByTestId("decision-unsure")
        .map((block) => block.textContent)
    ).toEqual(["Unsure: the index may be slow."]);
  } finally {
    read.mockRestore();
  }
});
