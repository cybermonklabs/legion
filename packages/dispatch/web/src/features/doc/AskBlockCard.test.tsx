import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the answer form's own submit, which user-event has no form for
import { act, fireEvent, render, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { answerRequests } from "../../__tests__/network";
import {
  answerArtifactComments,
  answerAskAnswers,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { api, type WriteBounds } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type {
  AnswerAskInput,
  Ask,
  AskRead,
  Comment,
  CreateCommentInput,
  TextAsk,
} from "../../api/types";
import { issue, specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReadTogether } from "../refs/reference-reads-together";
import type { DocumentOwner } from "../refs/routes";
import { AskBlockCard } from "./AskBlockCard";
import {
  type AskBlockHost,
  type ServedAsk,
  servedAskOf,
  servedAskOfBlock,
} from "./typed-block-drawing";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    bullet_list: { content: "list_item+", group: "block" },
    list_item: { content: "paragraph+" },
    ask: {
      attrs: {
        answer: { default: undefined },
        answered_at: { default: undefined },
        answered_by: { default: undefined },
        blockId: { default: null },
        copied_from: { default: undefined },
        copied_from_document: { default: undefined },
        invalid: { default: undefined },
        multiple: { default: false },
        selected: { default: undefined },
        // A server attribute has no default in the editor's schema: a block the server wrote no
        // state into holds none.
        state: { default: undefined },
        urgency: { default: "med" },
      },
      content: "paragraph+ bullet_list?",
      group: "block",
    },
  },
});

function askNode(
  attrs: Record<string, unknown>,
  options: string[] = ["Ship: Release it", "Hold"]
): ProseMirrorNode {
  return schema.node("ask", { blockId: "b-1", ...attrs }, [
    schema.node("paragraph", undefined, [schema.text("Should we ship?")]),
    ...(options.length === 0
      ? []
      : [
          schema.node(
            "bullet_list",
            undefined,
            options.map((option) =>
              schema.node("list_item", undefined, [
                schema.node("paragraph", undefined, [schema.text(option)]),
              ])
            )
          ),
        ]),
  ]);
}

const ask: Ask = {
  anchor: null,
  answer: null,
  author: {
    id: "01a086ad",
    kind: "session",
    origin: { session_title: "Architect for CORE-1" },
    owner: "sjawhar",
  },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "b-1",
  created_at: new Date(Date.now() - 3 * 60_000).toISOString(),
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
  question: "Should we ship?",
  state: "open",
  urgency: "high",
};

/** `ask` with `overrides`, asked three minutes before this moment. A row that reads the card's
 *  `3 minutes ago` builds its ask here as it runs: the card reads the clock as it draws, and
 *  `ask` is dated as the file loaded, which random order can put a minute before the row. */
function askedThreeMinutesAgo(overrides: Partial<Ask> = {}): Ask {
  return { ...ask, created_at: new Date(Date.now() - 3 * 60_000).toISOString(), ...overrides };
}

const answeredAsk: Ask = {
  ...ask,
  answer: {
    at: new Date(Date.now() - 2 * 60 * 60_000).toISOString(),
    selected: ["Ship"],
    text: "Ship it after the fix lands.",
    user: "bob",
  },
  state: "answered",
};

function reply(body: string): Comment {
  return {
    anchor: null,
    ask_id: ask.id,
    author: { id: "alice", kind: "user" },
    body,
    created_at: new Date().toISOString(),
    edited_at: null,
    id: `comment-${body.length}`,
    issue_key: ask.issue_key,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: "agent",
    ...commentDeliveryFields(),
  };
}

function threadRead(of: Ask, replies: Comment[] = []): AskRead {
  return {
    ask: of,
    answers: [],
    claimant: null,
    edits: [],
    followers: [],
    replies,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

// The block reaches the API only through the shared card; each test says what the server answers.
// Its writes are routes set before each test (`answerAskAnswers`, `answerIssueComments`,
// `answerArtifactComments`), which the preload lets go after each one. Its read is a spy on
// `api.getAsk`, and every test file shares one process and one `api`, so that spy is put back once
// the file is done: one left on `api.getAsk` answers every later file's card, and a later `spyOn`
// of the same method hands back this spy with those calls already counted.
let answerAsk: Mock<(id: string, input: AnswerAskInput, bounds: WriteBounds) => Promise<Ask>>;
const getAsk = spyOn(api, "getAsk");
/** Ask back's comment, of the ask's issue or of its document, by what the route is called with. */
type PostComment = (on: string, input: CreateCommentInput, bounds: WriteBounds) => Promise<Comment>;
let createComment: Mock<PostComment>;
let createArtifactComment: Mock<PostComment>;
/** The bounds every write the card makes carries: its press's key, which a retry reuses. */
const keyedAttempt = expect.objectContaining({ key: expect.any(String) });

const ownerIssue = { ...issue, priority: 1, resolved_priority: 1 } as const;
const ownerIssueKey = issueQuery(ownerIssue.key).queryKey;

beforeEach(() => {
  // Answer and Ask back invalidate the issue detail the document host already loaded.
  answerRequests(http.get(`/api/v1/issues/${ownerIssue.key}`, () => Response.json(ownerIssue)));
  answerAsk = answerAskAnswers();
  // Ask back is a comment of the ask's issue, or of its document, which each test answers.
  createComment = answerIssueComments();
  createArtifactComment = answerArtifactComments();
});

afterEach(() => {
  getAsk.mockReset();
});

afterAll(() => {
  getAsk.mockRestore();
});

function renderCard({
  ask: indexed = ask,
  indexed: hasIndexedAsk = true,
  node,
  onAnswered = () => {},
  owner,
  readOnly = false,
  rowResolution = false,
  served,
  thread = threadRead(indexed),
  withPageReads = false,
}: {
  ask?: Ask;
  /** Render as the server would before it has indexed the block: no ask row at all. */
  indexed?: boolean;
  node: ProseMirrorNode;
  onAnswered?: (id: string) => void;
  owner?: DocumentOwner;
  readOnly?: boolean;
  /** Render as a closed issue's current document does. */
  rowResolution?: boolean;
  /** The server's read of the ask the block shows (`servedAskOf`). */
  served?: ServedAsk;
  /** What `GET /asks/{id}` answers for the block's ask. */
  thread?: AskRead;
  /** Draw this block under the document view's reference loader. */
  withPageReads?: boolean;
}) {
  getAsk.mockResolvedValue(thread);
  const section = document.createElement("section");
  const header = document.createElement("div");
  const question = document.createElement("div");
  question.dataset.proofBlockContent = "";
  question.textContent = node.firstChild?.textContent ?? "";
  const footer = document.createElement("div");
  section.append(header, question, footer);
  document.body.append(section);
  const host: AskBlockHost = { footer, header, key: 1, node };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  queryClient.setQueryDefaults(ownerIssueKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(ownerIssueKey, ownerIssue);
  if (owner !== undefined) {
    queryClient.setQueryDefaults(["artifact-ref", `${owner.project}/${owner.slug}`], {
      staleTime: Number.POSITIVE_INFINITY,
    });
    queryClient.setQueryData(["artifact-ref", `${owner.project}/${owner.slug}`], {
      ...specArtifact,
      issue_key: null,
      primary: false,
      project: owner.project,
      slug: owner.slug,
    });
  }
  const user = userEvent.setup();
  const card = (
    <AskBlockCard
      ask={hasIndexedAsk ? indexed : undefined}
      host={host}
      inBody={false}
      onAnswered={onAnswered}
      owner={owner}
      readOnly={readOnly}
      rowResolution={rowResolution}
      served={served}
    />
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        {withPageReads ? <ReadTogether waiting={false}>{card}</ReadTogether> : card}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const scoped = within(footer);
  return {
    header: within(header),
    footer: scoped,
    queryClient,
    section,
    user,
    /** The compact card's answer box, which stands in place, by the name it has in either mode:
     *  the answer's, or the question back's while the action asks one. */
    async answerField() {
      return (await scoped.findByLabelText(
        /^(Your answer|Ask a question back)$/
      )) as HTMLTextAreaElement;
    },
    /** The option rows of the record under the block, which a reply in the same footer - a
     *  list item of its own - is no part of. */
    recordRows() {
      return within(scoped.getByRole("list", { name: "Options" }))
        .getAllByRole("listitem")
        .map((row) => [(row as HTMLElement).dataset.selected, row.textContent]);
    },
    unmount() {
      view.unmount();
      section.remove();
    },
  };
}

// The block's thread is the same ask-thread query as the margin's, not a title-only ask query.
// Keep the batch outstanding to prove the block asks no single read beside it and draws its
// options meanwhile - an open ask's options are the form's choices - then answer with two replies
// and check both the query it fills and the thread the block draws.
test("an in-document ask block reads its complete thread through the document's batch", async () => {
  const thread = threadRead(ask, [reply("First complete reply."), reply("Second complete reply.")]);
  const held = Promise.withResolvers<void>();
  const reads = spyOn(api, "getReferenceReads").mockImplementation(async (paths) => {
    await held.promise;
    return {
      items: paths.map((read) => ({ body: thread, read, status: 200 })),
      limit: paths.length,
      offset: 0,
      total: paths.length,
    } as never;
  });
  const card = renderCard({ node: askNode({}), withPageReads: true });
  try {
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    expect(reads.mock.calls).toEqual([[[`/api/v1/asks/${ask.id}`]]]);
    expect(getAsk).not.toHaveBeenCalled();
    expect(card.footer.getByRole("radio", { name: "Ship Release it" })).toBeDefined();
    expect(card.footer.getByRole("radio", { name: "Hold" })).toBeDefined();
    expect(card.queryClient.getQueryData<AskRead>(["ask-thread", ask.id])).toBeUndefined();
    await act(async () => held.resolve());
    await waitFor(() => {
      expect(card.queryClient.getQueryData<AskRead>(["ask-thread", ask.id])).toEqual(thread);
      for (const row of thread.replies ?? []) {
        expect(card.footer.getByText(row.body)).toBeDefined();
      }
    });
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    held.resolve();
    card.unmount();
    card.queryClient.clear();
    reads.mockRestore();
  }
});

test.each([
  ["blocking", "Blocking"],
  ["high", "High"],
  ["med", "Medium"],
  ["low", "Low"],
] as const)(
  "an open %s decision names its urgency in the block header and hosts the shared ask card, which names who asked",
  async (urgency, label) => {
    const card = renderCard({ ask: askedThreeMinutesAgo({ urgency }), node: askNode({ urgency }) });
    const writeText = spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);
    try {
      const head = card.section.querySelector<HTMLElement>("[data-ask-card-head]");
      if (head === null) throw new Error("the decision has no card head");
      expect(card.section.querySelectorAll("[data-ask-card-head]")).toHaveLength(1);
      expect(within(head).getByRole("link", { name: "CORE-1 Review the spec" })).toBeDefined();
      expect(within(head).getByRole("button", { name: /Priority of CORE-1/ })).toBeDefined();
      expect(head.querySelector("[data-ask-head-urgency]")).toHaveTextContent(label);
      expect(card.header.getByText("Decision")).toBeDefined();
      expect(card.section.querySelector("[data-dispatch-ask-asked]")).toBeNull();
      expect(card.section.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
      const byline = card.section.querySelector<HTMLElement>(
        "[data-ask-block-byline] > [data-ask-byline]"
      );
      const question = card.section.querySelector("[data-proof-block-content]");
      if (byline === null || question === null) {
        throw new Error("the block is missing its byline or editor question");
      }
      expect(
        byline.compareDocumentPosition(question) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
      const hosted = card.footer.getByRole("article", { name: `Urgency: ${label}` });
      expect(hosted.dataset.testid).toBe("ask-ask-1");
      // The asker's name includes its attribution; its live link is outside the button.
      const asker = await within(byline).findByRole("button", { name: "Architect for CORE-1" });
      const agent = asker.closest<HTMLElement>("[data-agent-name]");
      expect(agent?.textContent).toContain("Architect for CORE-1 (for sjawhar)");
      const live = within(agent as HTMLElement).getByRole("link", {
        name: "Open live conversation with Architect for CORE-1 (for sjawhar)",
      });
      expect(asker.contains(live)).toBe(false);
      await waitFor(() =>
        expect(within(byline).getByText("3 minutes ago", { exact: false })).toBeDefined()
      );
      expect(card.section.querySelectorAll("[data-proof-block-content]")).toHaveLength(1);
      expect(within(hosted).queryByText("Should we ship?")).not.toBeInTheDocument();
      expect(within(card.section).getAllByText("Should we ship?")).toHaveLength(1);
      expect(card.section.querySelectorAll("[data-ask-more]")).toHaveLength(1);
      expect(card.section.querySelectorAll('[aria-label^="Copy reference"]')).toHaveLength(1);
      await card.user.click(await card.header.findByRole("button", { name: /^More for / }));
      const reference = "dispatch://CORE-1/ask/ask-1";
      const copy = card.header.getByRole("menuitem", { name: `Copy reference ${reference}` });
      await card.user.click(copy);
      await waitFor(() => expect(writeText.mock.calls).toEqual([[reference]]));
    } finally {
      writeText.mockRestore();
      card.unmount();
    }
  }
);

test.each([false, true])(
  "a block's More menu copies its reference and session handles (readOnly=%s)",
  async (readOnly) => {
    const sessionAsk: Ask = {
      ...ask,
      author: {
        id: "session-123",
        kind: "session",
        origin: { session_title: "Release planner", tmux: "dev:4.7" },
        owner: "sjawhar",
      },
    };
    const card = renderCard({ ask: sessionAsk, node: askNode({}), readOnly });
    const clipboard = navigator.clipboard;
    const copied: string[] = [];
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: async (text: string) => void copied.push(text) },
    });
    try {
      await card.user.click(await card.header.findByRole("button", { name: /^More for / }));
      expect(card.section.querySelectorAll("[data-ask-more]")).toHaveLength(1);
      expect(card.section.querySelectorAll("[data-copy-ref]")).toHaveLength(1);
      expect(card.section.querySelector("[data-ask-copy]")?.getAttribute("data-ask-copy")).toBe(
        "dispatch://CORE-1/ask/ask-1"
      );
      for (const [name, value] of [
        ["Copy reference dispatch://CORE-1/ask/ask-1", "dispatch://CORE-1/ask/ask-1"],
        ["Copy session ID session-123", "session-123"],
        ["Copy session title Release planner", "Release planner"],
        ["Copy tmux target dev:4.7", "dev:4.7"],
      ] as const) {
        await card.user.click(card.header.getByRole("menuitem", { name }));
        await waitFor(() => expect(copied.at(-1)).toBe(value));
      }
    } finally {
      Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
      card.unmount();
    }
  }
);

test("a project document block names its document without inventing an issue or priority", () => {
  const card = renderCard({
    ask: { ...ask, issue_key: null },
    node: askNode({}),
    owner: { project: "CORE", slug: "spec" },
  });
  try {
    const head = card.section.querySelector<HTMLElement>("[data-ask-card-head]");
    expect(head).not.toBeNull();
    expect(head).toHaveTextContent("CORE");
    expect(head).toHaveTextContent("spec.md");
    expect(head).toHaveTextContent("Project document");
    expect(head?.querySelector("[data-ask-head-priority]")).toBeNull();
  } finally {
    card.unmount();
  }
});

test.each([
  ["open", "open there"],
  ["answered", "answered there"],
  ["resolved", "resolved there"],
] as const)(
  "a block copied from a %s ask names its source's document and state from its own attributes",
  (state, there) => {
    const card = renderCard({
      indexed: false,
      node: askNode({
        copied_from: "ask-source",
        copied_from_document: "dispatch://CORE-1/artifact/plan",
        state,
      }),
    });
    try {
      const link = card.header.getByRole("link", { name: "CORE-1 plan" });
      expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/plan#b-b-1");
      expect(card.header.getByText(/Copied from/).textContent).toBe(
        `Copied from CORE-1 plan, ${there}`
      );
      // No ask of its own: no composer, the block's attributes record what its source shows.
      expect(card.footer.queryByLabelText("Your answer")).not.toBeInTheDocument();
      expect(getAsk).not.toHaveBeenCalled();
    } finally {
      card.unmount();
    }
  }
);

test("a block copied from an issue's spec links to the spec", () => {
  const card = renderCard({
    indexed: false,
    node: askNode({ copied_from: "ask-source", copied_from_document: "dispatch://CORE-1/spec" }),
  });
  try {
    const link = card.header.getByRole("link", { name: "the spec" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/spec#b-b-1");
  } finally {
    card.unmount();
  }
});

test("a copied block's link names its block as encodeBlockId writes it", () => {
  const card = renderCard({
    indexed: false,
    node: askNode({
      blockId: "ship_it",
      copied_from: "ask-source",
      copied_from_document: "dispatch://CORE-1/artifact/plan",
    }),
  });
  try {
    const link = card.header.getByRole("link", { name: "CORE-1 plan" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/plan#b-ship%5Fit");
  } finally {
    card.unmount();
  }
});

test("a project document's copied block links to its source under the project", () => {
  const card = renderCard({
    indexed: false,
    node: askNode({
      copied_from: "ask-source",
      copied_from_document: "dispatch://CORE/artifact/plan",
    }),
    owner: { project: "CORE", slug: "notes" },
  });
  try {
    const link = card.header.getByRole("link", { name: "CORE/plan" });
    expect(link).toHaveAttribute("href", "/projects/CORE/documents/plan#b-b-1");
  } finally {
    card.unmount();
  }
});

// The source document's reference is the server's, so a document whose name is past the bound
// text is held to (2683 characters, which a new upload's reference key still holds) is linked
// all the same, at the block, for an issue's document and a project's.
test.each([
  ["CORE-1", "CORE-1 ", "/issues/CORE-1/artifacts/"],
  ["CORE", "CORE/", "/projects/CORE/documents/"],
] as const)("a block copied from a long-named %s document links to it", (owner, name, path) => {
  const slug = "a".repeat(2683);
  const card = renderCard({
    indexed: false,
    node: askNode({
      copied_from: "ask-source",
      copied_from_document: `dispatch://${owner}/artifact/${slug}`,
    }),
  });
  try {
    const link = card.header.getByRole("link", { name: `${name}${slug}` });
    expect(link).toHaveAttribute("href", `${path}${slug}#b-b-1`);
  } finally {
    card.unmount();
  }
});

test("three copied blocks render their sources without reading one ask", () => {
  const cards = ["open", "answered", "resolved"].map((state) =>
    renderCard({
      indexed: false,
      node: askNode({
        copied_from: `ask-${state}`,
        copied_from_document: "dispatch://CORE-1/spec",
        state,
      }),
    })
  );
  try {
    for (const card of cards) {
      expect(card.header.getByRole("link", { name: "the spec" })).toBeDefined();
    }
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    for (const card of cards) card.unmount();
  }
});

test("a copy whose source was answered after it settled shows the answer settlement wrote into it", () => {
  // Answering the source settles its copies again, which writes the answer into each copied block.
  const card = renderCard({
    indexed: false,
    node: askNode({
      answer: "After the fix lands.",
      answered_at: new Date(Date.now() - 60_000).toISOString(),
      answered_by: "bob",
      copied_from: "ask-source",
      copied_from_document: "dispatch://CORE-1/artifact/plan",
      selected: ["Ship"],
      state: "answered",
    }),
  });
  try {
    expect(card.header.getByText(/Copied from/).textContent).toBe(
      "Copied from CORE-1 plan, answered there"
    );
    expect(card.section.querySelector("[data-dispatch-ask-answer]")?.textContent).toBe(
      "After the fix lands."
    );
    expect(card.footer.queryByLabelText("Your answer")).not.toBeInTheDocument();
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

test("a block with an ask of its own names no source, whatever its attributes hold", () => {
  const card = renderCard({
    node: askNode({
      copied_from: "ask-source",
      copied_from_document: "dispatch://CORE-1/spec",
      state: "open",
    }),
  });
  try {
    expect(card.header.queryByText(/Copied from/)).not.toBeInTheDocument();
  } finally {
    card.unmount();
  }
});

/** The ask a copy of block `b-1` on another document is a copy of: the issue plan's, answered. */
const copySource: Ask = {
  ...answeredAsk,
  block_artifact: { id: "artifact-plan", primary: false, slug: "plan" },
  id: "ask-source",
};

/** Another document's ask under the copy's block id, which the issue's asks list beside the
 *  copy's source: a block id such as `b-1` or `decision` is no document's own. */
const sameIdElsewhere: Ask = {
  ...answeredAsk,
  block_artifact: { id: "artifact-notes", primary: false, slug: "notes-md" },
  id: "ask-elsewhere",
};

/** What a copy's block asks, below its opening line. */
const COPY_BODY = "Should we ship?\n\n- Ship: Release it\n- Hold\n:::\n";

/** The live text of the copy's document as this release serves it: no state in the markdown, and
 *  the block's entry of `asks` as `entry` gives it. */
function copyText(entry: Omit<TextAsk, "block_id">) {
  return {
    asks: [{ block_id: "b-1", ...entry }],
    markdown: `:::ask{#b-1 urgency="high"}\n${COPY_BODY}`,
  };
}

test("a copy reads its source's state and answer from the ask its live text names, not from its own attributes", () => {
  // The copy's block holds none of the answer: it is on the source ask alone, which the issue's
  // asks list carries, and the copy's document's live text names that ask as its source by id.
  // Another document's ask under the same block id, listed first, is no source of it.
  const text = copyText({
    copied_from: "ask-source",
    copied_from_document: "dispatch://CORE-1/artifact/plan",
    state: "answered",
  });
  const served = servedAskOfBlock([sameIdElsewhere, copySource], text, "artifact-copy", "b-1");
  expect(served).toEqual({ ask: copySource, copiedFrom: "dispatch://CORE-1/artifact/plan" });
  const card = renderCard({ indexed: false, node: askNode({ state: "open" }), served });
  try {
    expect(card.header.getByText(/Copied from/).textContent).toBe(
      "Copied from CORE-1 plan, answered there"
    );
    expect(card.section.querySelector("[data-dispatch-ask-answer]")?.textContent).toBe(
      "Ship it after the fix lands."
    );
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

/** The read of a block no ask stands behind yet, and that names no source: open, with no answer. */
const openRead: ServedAsk = {
  rendered: {
    answerText: "",
    answeredAt: undefined,
    answeredBy: "",
    copiedFrom: undefined,
    selected: [],
    state: "open",
  },
};

test("a block whose live text names no source takes no other document's ask under its block id", () => {
  const open = copyText({ state: "open" });
  expect(servedAskOfBlock([sameIdElsewhere], open, "artifact-copy", "b-1")).toEqual(openRead);
  // A source the asks do not list - a project document's, whose asks list no other document's -
  // is read from the live text's entry, which names it, never from the ask of the same block id.
  const unlisted = copyText({
    answer: "Ship it.",
    answered_at: "2026-11-16T09:00:00Z",
    answered_by: "carol",
    copied_from: "ask-unlisted",
    copied_from_document: "dispatch://CORE/artifact/plan",
    selected: [],
    state: "answered",
  });
  expect(servedAskOfBlock([sameIdElsewhere], unlisted, "artifact-copy", "b-1")).toEqual({
    rendered: {
      answerText: "Ship it.",
      answeredAt: "2026-11-16T09:00:00Z",
      answeredBy: "carol",
      copiedFrom: { ask: "ask-unlisted", document: "dispatch://CORE/artifact/plan" },
      selected: [],
      state: "answered",
    },
  });
  // Until the live text is read, nothing names a source.
  expect(servedAskOfBlock([sameIdElsewhere], undefined, "artifact-copy", "b-1")).toBeUndefined();
  // The block's own ask is read whatever the text says.
  const own = servedAskOfBlock([sameIdElsewhere], open, "artifact-notes", "b-1");
  expect(own).toEqual({ ask: sameIdElsewhere });
});

// A Dispatch of the release before sends no `asks` and names a copy's source on its opening line
// (`copied_from`), which the page reads where the member is absent: by that id, as it reads a
// text of this release's, and by no ask of another document that shares the block id.
test("a copy on a text of the release before reads the source its opening line names", () => {
  const asks = [sameIdElsewhere, copySource];
  const named = {
    markdown: `:::ask{#b-1 urgency="high" state="answered" answered_by="bob" copied_from="ask-source" copied_from_document="dispatch://CORE-1/artifact/plan"}\n${COPY_BODY}`,
  };
  expect(servedAskOfBlock(asks, named, "artifact-copy", "b-1")).toEqual({
    ask: copySource,
    copiedFrom: "dispatch://CORE-1/artifact/plan",
  });
  const unnamed = { markdown: `:::ask{#b-1 urgency="high" state="open"}\n${COPY_BODY}` };
  expect(servedAskOfBlock(asks, unnamed, "artifact-copy", "b-1")).toEqual(openRead);
});

test("a read-only block reads who answered, when and what from the server, whatever its attributes hold", () => {
  const card = renderCard({
    node: askNode({ state: "open" }),
    readOnly: true,
    served: servedAskOf([answeredAsk], "artifact-1", "b-1"),
  });
  try {
    expect(card.header.getByText("Answered by bob")).toBeInTheDocument();
    // The server's selection ticks Ship and leaves Hold, which the block's attributes never held.
    expect(card.recordRows().map(([selected]) => selected)).toEqual(["true", "false"]);
    expect(card.section.querySelector("[data-dispatch-ask-answer]")?.textContent).toBe(
      "Ship it after the fix lands."
    );
  } finally {
    card.unmount();
  }
});

test("the frame stamps the state the server reads, so an answered block's source list stays folded under the caret", () => {
  // The block records no answer and no state, which the shell stamps as open; the document's
  // styles show the source list in an open block the caret is in, so the card stamps the
  // server's read over it.
  const card = renderCard({
    ask: answeredAsk,
    node: askNode({}),
    served: servedAskOf([answeredAsk], "artifact-1", "b-1"),
  });
  try {
    expect(card.section.getAttribute("data-dispatch-ask-state")).toBe("answered");
  } finally {
    card.unmount();
  }
});

test("without the server's read the frame stamps the state the block records", () => {
  const card = renderCard({ indexed: false, node: askNode({ state: "resolved" }), readOnly: true });
  try {
    expect(card.section.getAttribute("data-dispatch-ask-state")).toBe("resolved");
  } finally {
    card.unmount();
  }
});

test("a block that records no state reads as open where no server read is given", () => {
  // Settlement takes the state off a live block once the answer is held on the ask's node alone,
  // and the editor gives the attribute no default: a block with no ask row and no read of one
  // shows the open ask it was written as.
  const card = renderCard({ indexed: false, node: askNode({}), readOnly: true });
  try {
    expect(card.section.getAttribute("data-dispatch-ask-state")).toBe("open");
    expect(card.header.queryByText("Closed")).not.toBeInTheDocument();
    expect(card.header.queryByText("Resolved")).not.toBeInTheDocument();
    expect(card.header.queryByText(/^Answered by/)).not.toBeInTheDocument();
  } finally {
    card.unmount();
  }
});

test("the hosted card offers the options as the shared choice rows, plus Other, and answers through the ask route", async () => {
  answerAsk.mockImplementation(async (_id, input) => ({
    ...ask,
    answer: {
      at: new Date().toISOString(),
      selected: input.selected ?? null,
      text: input.text ?? "",
      user: "alice",
    },
    state: "answered",
  }));
  const answered: string[] = [];
  const card = renderCard({
    node: askNode({ urgency: "med" }),
    onAnswered: (id) => answered.push(id),
  });
  try {
    // Option labels render through MarkdownBody, asynchronously.
    const ship = (await card.footer.findByRole("radio", {
      name: "Ship Release it",
    })) as HTMLInputElement;
    expect(card.footer.getByRole("radio", { name: "Hold" })).toBeDefined();
    expect(card.footer.getByRole("radio", { name: "Other" })).toBeDefined();
    // Nothing chosen: the box holds a question back, and the action under it is Ask back, which
    // refuses the empty box with its reason, focusable rather than disabled.
    const refused = card.footer.getByRole("button", { name: "Ask back" }) as HTMLButtonElement;
    expect(refused.disabled).toBe(false);
    expect(refused.getAttribute("aria-disabled")).toBe("true");
    expect(refused).toHaveAccessibleDescription("Write something first.");
    expect(card.footer.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
    await card.user.click(ship);
    expect(ship.checked).toBe(true);
    const submit = card.footer.getByRole("button", { name: "Answer" });
    expect((submit as HTMLButtonElement).disabled).toBe(false);
    expect(submit.getAttribute("aria-disabled")).toBeNull();
    await card.user.click(submit);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]).toEqual([
      "ask-1",
      { expected_edited_at: null, selected: ["Ship"] },
      keyedAttempt,
    ]);
    await waitFor(() => expect(answered).toEqual(["ask-1"]));
    // The recorded choice shows at once, before the document round-trips the answer.
    await waitFor(() => expect(card.section.querySelector("form")).toBeNull());
    await waitFor(() =>
      expect(card.recordRows()).toEqual([
        ["true", "✓ShipRelease it"],
        ["false", "Hold"],
      ])
    );
    expect(card.footer.getByText("Answered by", { exact: false })).toBeDefined();
  } finally {
    card.unmount();
  }
});

test("Other opens the composer; the words are the answer and no option is recorded", async () => {
  answerAsk.mockResolvedValue({ ...ask, state: "answered" });
  const card = renderCard({ node: askNode({ urgency: "med" }) });
  try {
    await card.user.click(await card.footer.findByRole("radio", { name: "Other" }));
    const field = card.footer.getByLabelText("Your answer");
    const submit = card.footer.getByRole("button", { name: "Answer" });
    // A refused Answer keeps its place in the tab order and says why (`RefusableButton`), so it
    // carries `aria-disabled` rather than `disabled`.
    expect(submit).toHaveAttribute("aria-disabled", "true");
    await card.user.click(field);
    await card.user.paste("Neither, actually.");
    expect(submit).not.toHaveAttribute("aria-disabled");
    await card.user.click(submit);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]).toEqual([
      "ask-1",
      { expected_edited_at: null, selected: [], text: "Neither, actually." },
      keyedAttempt,
    ]);
  } finally {
    card.unmount();
  }
});

test("with multiple choice, Other sits beside the options and both are sent", async () => {
  answerAsk.mockResolvedValue({ ...ask, multiple: true, state: "answered" });
  const card = renderCard({
    ask: { ...ask, multiple: true },
    node: askNode({ multiple: true, urgency: "high" }),
  });
  try {
    const ship = (await card.footer.findByRole("checkbox", {
      name: "Ship Release it",
    })) as HTMLInputElement;
    await card.user.click(ship);
    await card.user.click(card.footer.getByRole("checkbox", { name: "Other" }));
    expect(ship.checked).toBe(true);
    const submit = card.footer.getByRole("button", { name: "Answer" });
    // Other still needs words, even with an option ticked beside it.
    expect(submit).toHaveAttribute("aria-disabled", "true");
    await card.user.click(card.footer.getByLabelText("Your answer"));
    await card.user.paste("And a canary first.");
    expect(submit).not.toHaveAttribute("aria-disabled");
    await card.user.click(submit);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]).toEqual([
      "ask-1",
      { expected_edited_at: null, selected: ["Ship"], text: "And a canary first." },
      keyedAttempt,
    ]);
  } finally {
    card.unmount();
  }
});

test("a decision with no options answers in words alone", async () => {
  answerAsk.mockResolvedValue({ ...ask, options: [], state: "answered" });
  const card = renderCard({
    ask: { ...ask, options: [] },
    node: askNode({ urgency: "low" }, []),
  });
  try {
    expect(card.footer.queryByRole("radio")).not.toBeInTheDocument();
    const field = await card.answerField();
    const submit = card.footer.getByRole("button", { name: "Answer" });
    expect(submit).toHaveAttribute("aria-disabled", "true");
    await card.user.click(field);
    await card.user.paste(" Go. ");
    expect(submit).not.toHaveAttribute("aria-disabled");
    // The answer form's own submit: user-event has no form for it.
    fireEvent.submit(card.section.querySelector("form") as HTMLFormElement);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]).toEqual([
      "ask-1",
      { expected_edited_at: null, selected: [], text: " Go. " },
      keyedAttempt,
    ]);
  } finally {
    card.unmount();
  }
});

test("until the server has indexed the block into an ask, the block shows its options with nothing to answer", async () => {
  const card = renderCard({ indexed: false, node: askNode({ urgency: "med" }) });
  try {
    expect(card.section.querySelector("[data-dispatch-ask-asked]")).toBeNull();
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.footer.queryAllByRole("button")).toHaveLength(0);
    await waitFor(() =>
      expect(card.recordRows().map(([selected]) => selected)).toEqual(["false", "false"])
    );
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

// A decision offers options, so while none is picked the action asks back: one press sends the
// box as a question back.
test("Ask back on an issue document's decision posts a clarification on the issue, shows it under the block, and leaves the decision open", async () => {
  const posted = reply("Ship to which environment?");
  createComment.mockResolvedValue(posted);
  const card = renderCard({ node: askNode({ urgency: "high" }) });
  try {
    // No exchange yet: nothing to disclose.
    expect(card.footer.queryByRole("button", { name: /repl/ })).not.toBeInTheDocument();
    const field = await card.answerField();
    const askBack = card.footer.getByRole("button", { name: "Ask back" });
    // Nothing to send yet.
    expect(askBack).toHaveAttribute("aria-disabled", "true");
    await card.user.click(field);
    await card.user.paste("Ship to which environment?");
    expect(askBack).not.toHaveAttribute("aria-disabled");
    getAsk.mockResolvedValue(threadRead(ask, [posted]));
    await card.user.click(askBack);
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]).toEqual([
      "CORE-1",
      { ask_id: "ask-1", body: "Ship to which environment?" },
      keyedAttempt,
    ]);
    expect(answerAsk).not.toHaveBeenCalled();
    // The composer clears for the next turn and the exchange stays visible under the block.
    await waitFor(() => expect(field.value).toBe(""));
    await waitFor(() => expect(card.footer.getByText("Ship to which environment?")).toBeDefined());
    // A clarification is not an answer: the composer is still here, still asking back.
    expect(card.footer.getByRole("button", { name: "Ask back" })).toBeDefined();
    expect(card.section.querySelector("form")).not.toBeNull();
  } finally {
    card.unmount();
  }
});

test("Ask back on a project document's decision posts the clarification on the document", async () => {
  const documentAsk: Ask = {
    ...ask,
    artifact_id: "doc-1",
    block_artifact: { id: "doc-1", primary: false, slug: "design" },
    issue_key: null,
  };
  createArtifactComment.mockResolvedValue({
    ...reply("Before or after the freeze?"),
    artifact_id: "doc-1",
    issue_key: null,
  });
  const card = renderCard({
    ask: documentAsk,
    node: askNode({ urgency: "med" }),
    owner: { project: "CORE", slug: "design" },
  });
  try {
    await card.user.click(await card.answerField());
    await card.user.paste("Before or after the freeze?");
    await card.user.click(card.footer.getByRole("button", { name: "Ask back" }));
    await waitFor(() => expect(createArtifactComment).toHaveBeenCalledTimes(1));
    expect(createArtifactComment.mock.calls[0]).toEqual([
      "doc-1",
      { ask_id: "ask-1", body: "Before or after the freeze?" },
      keyedAttempt,
    ]);
    expect(createComment).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

test("a question typed with no option chosen goes back in one press of Ask back, as the Inbox card's does", async () => {
  createComment.mockResolvedValue(reply("Which release train?"));
  const card = renderCard({ node: askNode({ urgency: "med" }) });
  try {
    await card.user.click(await card.answerField());
    await card.user.paste("Which release train?");
    expect(card.footer.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
    await card.user.click(card.footer.getByRole("button", { name: "Ask back" }));
    expect(
      card.footer.queryByRole("group", { name: "Your answer reads as a question" })
    ).not.toBeInTheDocument();
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]).toEqual([
      "CORE-1",
      { ask_id: "ask-1", body: "Which release train?" },
      keyedAttempt,
    ]);
    expect(answerAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

test("an existing exchange shows its newest replies under an open decision", async () => {
  const card = renderCard({
    node: askNode({ urgency: "med" }),
    thread: threadRead(ask, [reply("Ship where?"), reply("To staging first.")]),
  });
  try {
    await waitFor(() => expect(card.footer.getByText("Ship where?")).toBeDefined());
    expect(card.footer.getByText("To staging first.")).toBeDefined();
    expect(card.footer.queryByRole("button", { name: /Show .* more/ })).not.toBeInTheDocument();
  } finally {
    card.unmount();
  }
});

test("an answered decision hosts the shared record: who answered and when, the chosen option, the note, and its exchange", async () => {
  // The record's rows are read before its exchange arrives, which holds only where the engine
  // draws the rows in the commit that mounts the card (`MarkdownBody`).
  await warmMarkdownRenderer();
  const card = renderCard({
    ask: answeredAsk,
    node: askNode({ answered_by: "bob", selected: ["Ship"], state: "answered", urgency: "low" }),
    thread: threadRead(answeredAsk, [reply("Ship where?")]),
  });
  try {
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.section.querySelector("[data-dispatch-ask-answered]")).toBeNull();
    const record = card.section.querySelector<HTMLElement>("[data-ask-record]");
    if (record === null) throw new Error("the answered block has no record");
    expect(record).toHaveTextContent("Answered by bob");
    expect(record.querySelector("time")?.dateTime).toBe(answeredAsk.answer?.at);
    expect(card.section.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
    expect(card.section.querySelectorAll("[data-ask-record-row]")).toHaveLength(1);
    expect(within(card.section).getAllByText("Should we ship?")).toHaveLength(1);
    await waitFor(() =>
      expect(card.recordRows()).toEqual([
        ["true", "✓ShipRelease it"],
        ["false", "Hold"],
      ])
    );
    await waitFor(() =>
      expect(within(record).getByText("Ship it after the fix lands.")).toBeDefined()
    );
    expect(await card.footer.findByText("Ship where?")).toBeDefined();
    expect(card.section.querySelectorAll("[data-ask-card-head]")).toHaveLength(1);
    expect(card.section.querySelector("[data-ask-block-byline] [data-ask-byline]")).not.toBeNull();
    expect(card.header.getByText("Answered")).toBeDefined();
    expect(card.section.querySelectorAll("[data-ask-more]")).toHaveLength(1);
    await card.user.click(await card.header.findByRole("button", { name: /^More for / }));
    const askCopy = { name: "Copy reference dispatch://CORE-1/ask/ask-1" };
    expect(card.header.getByRole("menuitem", askCopy)).toBeInTheDocument();
    expect(within(card.section).getAllByRole("menuitem", askCopy)).toHaveLength(1);
    expect(
      card.footer.getByRole("button", {
        name: "Copy reference dispatch://CORE-1/comment/comment-11",
      })
    ).toBeInTheDocument();
  } finally {
    card.unmount();
  }
});

test("a hosted block whose ask has no recorded author says when it was asked, without a dangling separator", async () => {
  const card = renderCard({
    ask: askedThreeMinutesAgo({ author: { id: "", kind: "user" } }),
    node: askNode({ urgency: "high" }),
  });
  try {
    expect(card.footer.getByRole("article", { name: "Urgency: High" })).toBeDefined();
    const asked = await card.header.findByText("asked");
    const meta = asked.closest("[data-ask-block-byline] > [data-ask-byline]");
    if (meta === null) throw new Error("the block is missing its byline");
    expect(meta.querySelector("[data-ask-asker-name]")).toBeNull();
    await waitFor(() => expect(meta).toHaveTextContent("3 minutes ago"));
    expect(meta.textContent?.startsWith("asked")).toBe(true);
  } finally {
    card.unmount();
  }
});

test("a reply written in Markdown keeps its paragraphs and list inside the block", async () => {
  const card = renderCard({
    node: askNode({ urgency: "med" }),
    thread: threadRead(ask, [reply("Two things first:\n\n- the branch\n- the tag\n\nThen ship.")]),
  });
  try {
    const body = await waitFor(() => {
      const found = card.footer.getByText("Then ship.").closest(".dispatch-markdown");
      if (found === null) throw new Error("the reply body is not a MarkdownBody");
      return found;
    });
    expect(Array.from(body.querySelectorAll("li"), (item) => item.textContent)).toEqual([
      "the branch",
      "the tag",
    ]);
    expect(body.querySelectorAll("p")).toHaveLength(2);
  } finally {
    card.unmount();
  }
});

// A live document's resolved decision keeps its thread's reply behind Write a reply, as every
// collapsed thread under a settled ask does; there is no answer form, and the reply's own form
// waits for the control.
test("a resolved decision hosts the shared resolution record, with Write a reply and no form", async () => {
  const resolved: Ask = {
    ...ask,
    resolution: {
      actor: { id: "01a086ad", kind: "session" },
      at: new Date().toISOString(),
      kind: "resolved",
      reason: "No longer needed.",
    },
    state: "resolved",
  };
  const card = renderCard({ ask: resolved, node: askNode({ state: "resolved" }) });
  try {
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.header.getByText("Resolved")).toBeDefined();
    expect(
      card.section.querySelector("[data-ask-card-head] [data-ask-state='resolved']")
    ).not.toBeNull();
    const stateLine = card.footer.getByTestId("ask-ask-1").querySelector("[data-ask-record-row]");
    expect(stateLine).toHaveTextContent("Resolved by");
    await waitFor(() => expect(stateLine).toHaveTextContent("No longer needed."));
    expect(card.section.querySelectorAll("[data-ask-record-row]")).toHaveLength(1);
    expect(card.section.querySelectorAll("[data-ask-byline]")).toHaveLength(1);
    expect(card.section.querySelector("[data-ask-block-byline] [data-ask-byline]")).not.toBeNull();
    expect(within(card.section).getAllByText("Should we ship?")).toHaveLength(1);
    await card.user.click(await card.header.findByRole("button", { name: /^More for / }));
    expect(
      card.header.getByRole("menuitem", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    ).toBeInTheDocument();
    expect(card.section.querySelectorAll('[aria-label^="Copy reference"]')).toHaveLength(1);
    expect(card.footer.getByRole("button", { name: "Write a reply" })).toBeInTheDocument();
  } finally {
    card.unmount();
  }
});

// Read-only surfaces (a version view, a closed issue) render the block's own attributes: no
// card, so nothing to answer or ask back, and the header carries what the card would have said.

test("a read-only surface shows an open decision's options with nothing to answer or ask back, and names who asked", () => {
  const card = renderCard({
    ask: askedThreeMinutesAgo(),
    node: askNode({ urgency: "med" }),
    readOnly: true,
  });
  try {
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.footer.queryByRole("button", { name: "Ask back" })).not.toBeInTheDocument();
    expect(card.footer.queryByRole("button")).not.toBeInTheDocument();
    expect(card.recordRows().map(([selected]) => selected)).toEqual(["false", "false"]);
    expect(card.section.querySelector("[data-dispatch-ask-asked]")?.textContent).toBe(
      "Asked by Architect for CORE-1 (for sjawhar)·3 minutes ago"
    );
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

test("a read-only block whose ask has no recorded author still says when it was asked", () => {
  const card = renderCard({
    ask: askedThreeMinutesAgo({ author: { id: "", kind: "user" } }),
    node: askNode({ urgency: "med" }),
    readOnly: true,
  });
  try {
    expect(card.section.querySelector("[data-dispatch-ask-asked]")?.textContent).toBe(
      "Asked3 minutes ago"
    );
  } finally {
    card.unmount();
  }
});

test("a read-only answered decision names who answered and when, ticks the chosen option, and shows the note", async () => {
  const card = renderCard({
    node: askNode({
      answer: "Ship it after the fix lands.",
      answered_at: new Date(Date.now() - 2 * 60 * 60_000).toISOString(),
      answered_by: "bob",
      selected: ["Ship"],
      state: "answered",
      urgency: "low",
    }),
    readOnly: true,
  });
  try {
    expect(card.section.querySelector("form")).toBeNull();
    const answered = card.section.querySelector("[data-dispatch-ask-answered]");
    expect(answered?.textContent).toContain("Answered by bob");
    await waitFor(() => expect(answered?.querySelector("time")?.textContent).toBe("2 hours ago"));
    await waitFor(() =>
      expect(card.recordRows()).toEqual([
        ["true", "✓ShipRelease it"],
        ["false", "Hold"],
      ])
    );
    expect(card.section.querySelector("[data-dispatch-ask-answer]")?.textContent).toBe(
      "Ship it after the fix lands."
    );
  } finally {
    card.unmount();
  }
});

test("a read-only Other answer is recorded under an Other label", () => {
  const card = renderCard({
    node: askNode({ answer: "Neither.", answered_by: "bob", selected: [], state: "answered" }),
    readOnly: true,
  });
  try {
    expect(card.footer.getByText("Other")).toBeDefined();
    expect(card.section.querySelector("[data-dispatch-ask-answer]")?.textContent).toBe("Neither.");
  } finally {
    card.unmount();
  }
});

test("a read-only resolved decision shows its state and no form", () => {
  const card = renderCard({ node: askNode({ state: "resolved" }), readOnly: true });
  try {
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.header.getByText("Resolved")).toBeDefined();
  } finally {
    card.unmount();
  }
});

// A closed issue's current document: a block whose own state and ask row are both resolved shows
// the row's record, as the close that withdrew it wrote it. A version view never does.

const withdrawnAsk: Ask = {
  ...ask,
  resolution: {
    actor: { id: "legion-daemon:CORE", kind: "session" },
    at: new Date().toISOString(),
    kind: "withdrawn",
    reason: "Withdrawn by the close of CORE-1.",
  },
  state: "resolved",
};

test("a closed issue's resolved block shows its withdrawn row's record and no composer", () => {
  const card = renderCard({
    ask: withdrawnAsk,
    node: askNode({ state: "resolved" }),
    readOnly: true,
    rowResolution: true,
  });
  try {
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.footer.queryByRole("radio")).not.toBeInTheDocument();
    const block = within(card.section);
    const record = card.footer.getByRole("article");
    const badge = block.getByTestId("ask-resolution-badge");
    expect(record).toContainElement(badge);
    expect(badge).toHaveTextContent(/^Withdrawn$/);
    expect(block.queryByText("Resolved")).not.toBeInTheDocument();
    expect(record).toHaveTextContent("Withdrawn when legion-daemon:CORE closed the issue");
    expect(card.section).not.toHaveTextContent("Withdrawn by the close");
    const recordLines = card.section.querySelectorAll("[data-ask-record-row]");
    expect(recordLines).toHaveLength(1);
    expect(recordLines[0]).toHaveTextContent(/\basked\b/i);
    const question = card.section.querySelector("[data-proof-block-content]");
    if (question === null) throw new Error("the resolved decision lost its question");
    expect(
      question.compareDocumentPosition(recordLines[0]) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(card.section.querySelector("[data-dispatch-ask-asked]")).toBeNull();
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

test("a closed issue's block still reading open keeps its own attributes over a withdrawn row", () => {
  const card = renderCard({
    ask: withdrawnAsk,
    node: askNode({ state: "open" }),
    readOnly: true,
    rowResolution: true,
  });
  try {
    expect(card.footer.queryByTestId("ask-resolution-badge")).not.toBeInTheDocument();
    expect(card.recordRows().map(([selected]) => selected)).toEqual(["false", "false"]);
  } finally {
    card.unmount();
  }
});

test("a version view's resolved block reads its own attributes, not its row's withdrawal", () => {
  const card = renderCard({
    ask: withdrawnAsk,
    node: askNode({ state: "resolved" }),
    readOnly: true,
  });
  try {
    expect(card.header.getByText("Resolved")).toBeDefined();
    expect(card.footer.queryByTestId("ask-resolution-badge")).not.toBeInTheDocument();
    expect(card.section.textContent).not.toContain("Withdrawn");
  } finally {
    card.unmount();
  }
});

test("a malformed decision says what is wrong and offers no card", () => {
  const card = renderCard({ node: askNode({ urgency: "high" }, ["Ship", ": no label"]) });
  try {
    expect(card.header.getByText("Malformed")).toBeDefined();
    expect(card.header.getByText("Option 2 has no label")).toBeDefined();
    expect(card.section.querySelector("form")).toBeNull();
    expect(card.footer.queryByRole("article")).not.toBeInTheDocument();
    expect(
      card.footer.getByText("Fix the block text; the decision re-activates once it parses.")
    ).toBeDefined();
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});
