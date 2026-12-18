import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import type {
  Actor,
  AskRead,
  CommentRead,
  GraphReferences,
  IssueReferenceSummary,
  MessageRead,
  ReferenceTarget,
} from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { NoTooltips } from "../issue-page/NoTooltips";
import { namesOf, Publisher } from "../issue-page/projection-fixture";
import { RowText } from "../issue-page/RowText";
import { targetNaming } from "../issue-page/target-naming";
import { forgetStoredTextReader, loadStoredTextReader } from "./display-reading";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { ReferenceNamesProvider } from "./reference-names";
import { askQuery, blockQuery } from "./reference-target";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

/**
 * An address of a post - a comment, an ask, a part of an ask, a message, or a block of a comment
 * or a message - that stands alone in a body reads as a citation, `<KEY> · <kind> by <author>`
 * (`post-citation.ts`'s `postCitation`), never as the post's own first characters, which read as
 * a cut quote. Every row below that names a post fails where a link names it by its first
 * characters again (`linkTitleMax`): each post's words are other words than its citation. A link
 * whose words its author wrote, a `#id`, which names an ask by no address of it, and every other
 * kind of reference read by their own rules.
 *
 * Everything here is made up: this repository is public, so nothing names a real person or
 * project.
 */

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is; and
// the stored-text reader, which reads an ask's question the batched read sent no tree of.
beforeAll(async () => {
  await warmMarkdownRenderer();
  await loadStoredTextReader();
});

/** A person, who reads as their login wherever an actor is named. */
const ALICE: Actor = { id: "alice", kind: "user" };
/** A session whose write carries its title, which names it where no registry is read. */
const PLANNER: Actor = {
  id: "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d",
  kind: "session",
  origin: { session_title: "Release planner" },
};

const COMMENT_ID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f";
const MESSAGE_ID = "4d5e6f7a-8b9c-4d0e-9f1a-2b3c4d5e6f7a";
const ASK_ID = "5e6f7a8b-9c0d-4e1f-8a2b-3c4d5e6f7a8b";
const DOCUMENT_COMMENT_ID = "6f7a8b9c-0d1e-4f2a-9b3c-4d5e6f7a8b9c";
const EDITED_ID = "7f8a9b0c-1d2e-4f3a-8b4c-5d6e7f8a9b0c";
const DELETED_ID = "8a9b0c1d-2e3f-4a4b-9c5d-6e7f8a9b0c1d";
const LOADING_ID = "9b0c1d2e-3f4a-4b5c-8d6e-7f8a9b0c1d2e";
const FAILED_ID = "0c1d2e3f-4a5b-4c6d-9e7f-8a9b0c1d2e3f";
const MISSING_ID = "1d2e3f4a-5b6c-4d7e-8f8a-9b0c1d2e3f4a";
const HIDDEN_ID = "2e3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6b";
const INVALID_ID = "3f4a5b6c-7d8e-4f9a-8b0c-1d2e3f4a5b6c";
const FAILED_ASK_ID = "4a5b6c7d-8e9f-4a0b-9c1d-2e3f4a5b6c7d";

const COMMENT = `dispatch://CORE-1/comment/${COMMENT_ID}`;
const MESSAGE = `dispatch://CORE-1/message/${MESSAGE_ID}`;
const ASK = `dispatch://CORE-1/ask/${ASK_ID}`;
/** An ask whose own read fails, as a read the server could not answer does. */
const FAILED_ASK = `dispatch://CORE-1/ask/${FAILED_ASK_ID}`;

/** The ask by a short id: the prefix of its id an address may write in place of the whole. */
const SHORT_ASK = `dispatch://CORE-1/ask/${ASK_ID.slice(0, 8)}`;

/** The words each post says, none of which a citation holds. */
const COMMENT_BODY = "Hold the deploy until the mirror replays the whole ledger.";
const MESSAGE_BODY = "The mirror finished its replay at noon.";
const QUESTION = "Should the mirror replay the ledger before the deploy?";

const CORE_1: IssueReferenceSummary = {
  documents: [
    {
      id: "artifact-notes",
      kind: "doc",
      latest_version: 1,
      name: "notes.md",
      primary: false,
      slug: "notes-md",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Replay the mirror",
};

function commentRead(id: string, fields: Record<string, unknown> = {}): CommentRead {
  return {
    comment: {
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: null,
      author: ALICE,
      body: COMMENT_BODY,
      body_tree: displayTree(COMMENT_BODY),
      created_at: "2026-11-01T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
      ...fields,
    },
    replies: [],
  } as unknown as CommentRead;
}

function messageRead(): MessageRead {
  return {
    message: {
      author: PLANNER,
      body: MESSAGE_BODY,
      body_tree: displayTree(MESSAGE_BODY),
      broadcast_id: null,
      created_at: "2026-11-01T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id: MESSAGE_ID,
      in_reply_to: null,
      issue_key: "CORE-1",
      reply_block: null,
      target: null,
    },
    replies: [],
  } as unknown as MessageRead;
}

/** The ask, asked by the planner session and answered by alice: its read names the part id of
 *  each option and of its answer, and none of its question. */
function askRead(): AskRead {
  return {
    answers: [],
    ask: {
      anchor: null,
      answer: {
        at: "2026-11-02T00:00:00Z",
        id: "a1",
        selected: ["Yes"],
        text: null,
        user: "alice",
      },
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: PLANNER,
      block_id: null,
      created_at: "2026-11-01T00:00:00Z",
      edited_at: null,
      id: ASK_ID,
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      options: [
        { id: "o1", label: "Yes" },
        { id: "o2", label: "No" },
      ],
      question: QUESTION,
      question_tree: displayTree(QUESTION),
      state: "answered",
      urgency: "med",
    },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  } as unknown as AskRead;
}

/** A block's graph read: its words, and the maker its node names. */
function blockRead(
  reference: string,
  parent: { id: string; kind: string },
  words: string,
  maker: Actor
): GraphReferences {
  const block = reference.slice(reference.indexOf("#b-") + 3);
  return {
    edges: [],
    node: graphNode({
      block_id: block,
      id: `${parent.kind}/${parent.id}#${block}`,
      kind: "block",
      made_by: [maker],
      parent,
      ref: reference,
      text: words,
      text_tree: displayTree(words),
    }),
  };
}

/** Every block read the rows draw, by its reference. */
const BLOCKS: ReadonlyMap<string, GraphReferences> = new Map([
  [
    `${COMMENT}#b-b2`,
    blockRead(`${COMMENT}#b-b2`, { id: COMMENT_ID, kind: "comment" }, COMMENT_BODY, ALICE),
  ],
  [
    `${MESSAGE}#b-b1`,
    blockRead(`${MESSAGE}#b-b1`, { id: MESSAGE_ID, kind: "message" }, MESSAGE_BODY, PLANNER),
  ],
  [`${ASK}#b-q1`, blockRead(`${ASK}#b-q1`, { id: ASK_ID, kind: "ask" }, QUESTION, PLANNER)],
  [`${ASK}#b-o2`, blockRead(`${ASK}#b-o2`, { id: ASK_ID, kind: "ask" }, "No", PLANNER)],
  [`${ASK}#b-a1`, blockRead(`${ASK}#b-a1`, { id: ASK_ID, kind: "ask" }, "Yes", ALICE)],
  [
    `${FAILED_ASK}#b-a1`,
    blockRead(`${FAILED_ASK}#b-a1`, { id: FAILED_ASK_ID, kind: "ask" }, "Yes", ALICE),
  ],
  // The graph read of an address that writes the ask's id short answers the part by its whole
  // reference.
  [`${SHORT_ASK}#b-a1`, blockRead(`${ASK}#b-a1`, { id: ASK_ID, kind: "ask" }, "Yes", ALICE)],
]);

/** The spies a row put on the API client, taken off again once it ends. */
const spies: { mockRestore(): void }[] = [];

beforeEach(() => {
  spies.push(
    spyOn(api, "getComment").mockImplementation((id: string) => {
      switch (id) {
        case EDITED_ID:
          return Promise.resolve(commentRead(id, { edited_at: "2026-11-03T00:00:00Z" }));
        case DELETED_ID:
          return Promise.resolve(
            commentRead(id, {
              body: "",
              body_tree: undefined,
              deleted_at: "2026-11-03T00:00:00Z",
              deleted_by: { id: "bob", kind: "user" },
            })
          );
        case LOADING_ID:
          // A read that never answers: the comment loads for as long as the row runs.
          return new Promise<CommentRead>(() => {});
        case FAILED_ID:
          return Promise.reject(new ApiError(500, { code: "INTERNAL", error: "the store broke" }));
        case HIDDEN_ID:
          return Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not yours" }));
        case INVALID_ID:
          return Promise.reject(
            new ApiError(400, { code: "INVALID_REFERENCE", error: "names no comment" })
          );
        case MISSING_ID:
          return Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no comment" }));
        case DOCUMENT_COMMENT_ID:
          return Promise.resolve(commentRead(id, { issue_key: null }));
        default:
          return Promise.resolve(commentRead(id));
      }
    }),
    spyOn(api, "getMessage").mockResolvedValue(messageRead()),
    // The ask's own read under a prefix is refused, as Dispatch refuses one another issue's ask
    // shares: only the whole id names the ask.
    spyOn(api, "getAsk").mockImplementation((id: string) =>
      id === ASK_ID
        ? Promise.resolve(askRead())
        : id === FAILED_ASK_ID
          ? Promise.reject(new ApiError(500, { code: "INTERNAL", error: "the store broke" }))
          : Promise.reject(new ApiError(409, { code: "ID_AMBIGUOUS", error: "two asks share it" }))
    ),
    spyOn(api, "getReferences").mockImplementation((reference: string) => {
      const read = BLOCKS.get(reference);
      return read === undefined
        ? Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no block" }))
        : Promise.resolve(read);
    }),
    spyOn(api, "getIssueSummary").mockResolvedValue(CORE_1),
    spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
      id: "artifact-runbook",
      kind: "doc",
      latest_version: 1,
      name: "runbook.md",
      project: "CORE",
      slug: "runbook-md",
    })
  );
});

afterEach(() => {
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

function freshClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

/** `markdown` drawn by the body renderer, as a comment, a message or a document's body is: the
 *  text of the record `source`, where it names one. */
function body(markdown: string, client: QueryClient = freshClient(), source?: TextSource) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} source={source} />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

/** The link the body drew for `reference`, read anew each time: a paint replaces the element. */
function linkTo(container: HTMLElement, reference: string): HTMLAnchorElement | null {
  return container.querySelector<HTMLAnchorElement>(`a[data-dispatch-ref="${reference}"]`);
}

/** Each post's bare address, and the citation it reads as once its reads have answered. */
const CITED: readonly (readonly [post: string, address: string, citation: string])[] = [
  ["a comment", COMMENT, "CORE-1 · comment by alice"],
  ["an ask", ASK, "CORE-1 · question by Release planner"],
  ["an ask's question part", `${ASK}#b-q1`, "CORE-1 · question by Release planner"],
  ["an ask's option part", `${ASK}#b-o2`, "CORE-1 · question by Release planner"],
  ["an ask's answer part", `${ASK}#b-a1`, "CORE-1 · answer by alice"],
  ["a message", MESSAGE, "CORE-1 · message by Release planner"],
  ["a block of a comment", `${COMMENT}#b-b2`, "CORE-1 · block of a comment by alice"],
  ["a block of a message", `${MESSAGE}#b-b1`, "CORE-1 · block of a message by Release planner"],
  [
    "a project document's comment",
    `dispatch://CORE/artifact/runbook-md/comment/${DOCUMENT_COMMENT_ID}`,
    "runbook.md · comment by alice",
  ],
];

for (const [post, address, citation] of CITED) {
  test(`a bare address of ${post} reads as its citation, never as its own words`, async () => {
    const view = body(`See ${address} first.`);
    try {
      await waitFor(() => expect(linkTo(view.container, address)?.textContent).toBe(citation));
      expect(view.container.textContent).toBe(`See ${citation} first.`);
      // The link still opens the post: the citation names it, and the peek shows its words.
      expect(linkTo(view.container, address)?.getAttribute("href")).toMatch(/^\//u);
    } finally {
      view.unmount();
    }
  });
}

// An address that writes the ask's id short is read under the whole id its graph read answers
// (`useWholeRouteRead`), as every read behind the reference is, so no read is made, or cached,
// under the prefix. A part's graph read names the part and not its ask, so the address resolves
// no whole id of the ask, and the part reads as a target still unread does: its key and its kind.
test("a bare address of an ask's part that writes the ask's id short reads nothing under the prefix", async () => {
  const address = `${SHORT_ASK}#b-a1`;
  const short = ASK_ID.slice(0, 8);
  const client = freshClient();
  const view = body(`See ${address} first.`, client);
  try {
    await waitFor(() =>
      expect(client.getQueryState(["references", "to", address])?.status).toBe("success")
    );
    await waitFor(() => expect(view.container.textContent).toBe("See CORE-1 · question first."));
    expect(api.getAsk).not.toHaveBeenCalledWith(short);
    expect(client.getQueryState(["ask", short])).toBeUndefined();
  } finally {
    view.unmount();
  }
});

// A `#id` is a `#` and a question block's id, which names the ask settled for that block by no
// address of it, so it reads as the ask's own words, its question, where an address of the same
// ask in the same body reads as its citation.
test("a #id reads as its question's own words, and an address of the same ask as its citation", async () => {
  spies.push(
    spyOn(api, "getReferenceQuestions").mockResolvedValue({
      document: "artifact-spec",
      questions: [{ ask: ASK_ID, block_id: "q2", reference: ASK }],
    })
  );
  const source: TextSource = { id: MESSAGE_ID, issue: "CORE-1", kind: "message" };
  const citation = "CORE-1 · question by Release planner";
  const view = body(`Settle #q2 first, as ${ASK} asks.`, freshClient(), source);
  try {
    await waitFor(() =>
      expect(view.container.textContent).toBe(`Settle ${QUESTION} first, as ${citation} asks.`)
    );
    expect(
      [...view.container.querySelectorAll(`a[data-dispatch-ref="${ASK}"]`)].map(
        (link) => link.textContent
      )
    ).toEqual([QUESTION, citation]);
  } finally {
    view.unmount();
  }
});

// Only the ask's own read says a part of it is its answer, and an answer part's maker is the
// person who answered it, who asked nothing. While that read has not answered, and where it
// failed for any reason but that the ask does not exist, the part reads as a question, so it names
// no maker: its key and its kind alone. The part's read and the ask's failed read are in hand
// before the body is drawn, so the link never reads anything else first.
test("an answer part whose ask's read failed reads as its key and question, with no author", async () => {
  const address = `${FAILED_ASK}#b-a1`;
  const client = freshClient();
  await client.prefetchQuery(blockQuery(address));
  await client.prefetchQuery(askQuery(FAILED_ASK_ID));
  expect(client.getQueryState(["ask", FAILED_ASK_ID])?.status).toBe("error");
  const view = body(`See ${address} first.`, client);
  try {
    await waitFor(() =>
      expect(linkTo(view.container, address)?.textContent).toBe("CORE-1 · question")
    );
    expect(view.container.textContent).toBe("See CORE-1 · question first.");
  } finally {
    view.unmount();
  }
});

test("a link whose words its author wrote keeps them once the comment it names has answered", async () => {
  const client = freshClient();
  const view = body(`See [the hold on the deploy](${COMMENT}) first.`, client);
  try {
    // The comment's read has answered, so a name drawn over the words would have come by now.
    await waitFor(() =>
      expect(client.getQueryState(["comment", COMMENT_ID])?.status).toBe("success")
    );
    await waitFor(() =>
      expect(linkTo(view.container, COMMENT)?.textContent).toBe("the hold on the deploy")
    );
    expect(view.container.textContent).toBe("See the hold on the deploy first.");
  } finally {
    view.unmount();
  }
});

test("an issue's address reads as its status mark and its key, its title in its name, and a document's as its title", async () => {
  const notes = "dispatch://CORE-1/artifact/notes-md";
  const view = body(`See dispatch://CORE-1 and ${notes}.`);
  try {
    const issue = await within(view.container).findByRole("link", {
      name: "CORE-1, In progress, Replay the mirror",
    });
    const mark = issue.querySelector("svg[data-status-glyph]");
    expect(mark).toHaveAttribute("aria-label", "In progress");
    expect(mark?.parentElement).toHaveClass("whitespace-nowrap");
    expect(issue.textContent?.trim()).toBe("CORE-1");
    expect(view.container.textContent?.replace(/\s+/g, " ").trim()).toBe(
      "See CORE-1 and notes.md."
    );
    expect(within(view.container).getByRole("link", { name: "notes.md" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("an edited comment's citation ends with its edit mark", async () => {
  const address = `dispatch://CORE-1/comment/${EDITED_ID}`;
  const view = body(`See ${address}.`);
  try {
    await waitFor(() =>
      expect(linkTo(view.container, address)?.textContent).toBe(
        "CORE-1 · comment by alice · edited"
      )
    );
  } finally {
    view.unmount();
  }
});

test("a deleted comment reads as its citation and its deleted line, all in the deleted line's italic", async () => {
  const address = `dispatch://CORE-1/comment/${DELETED_ID}`;
  const view = body(`See ${address}.`);
  try {
    const whole = "CORE-1 · comment by alice · Deleted by bob";
    await waitFor(() => expect(linkTo(view.container, address)?.textContent).toBe(whole));
    const italic = linkTo(view.container, address)?.querySelector("[data-post-deleted]");
    expect(italic?.textContent).toBe(whole);
    expect(italic?.classList.contains("italic")).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a comment that is still loading reads as its key and its kind, and stays a link", async () => {
  const address = `dispatch://CORE-1/comment/${LOADING_ID}`;
  const view = body(`See ${address}.`);
  try {
    await waitFor(() =>
      expect(linkTo(view.container, address)?.textContent).toBe("CORE-1 · comment")
    );
    expect(api.getComment).toHaveBeenCalledWith(LOADING_ID);
    expect(linkTo(view.container, address)?.getAttribute("href")).toMatch(/^\//u);
  } finally {
    view.unmount();
  }
});

test("a comment whose read failed for another reason than that it does not exist reads as its key and its kind", async () => {
  const address = `dispatch://CORE-1/comment/${FAILED_ID}`;
  const client = freshClient();
  const view = body(`See ${address}.`, client);
  try {
    await waitFor(() => expect(client.getQueryState(["comment", FAILED_ID])?.status).toBe("error"));
    await waitFor(() =>
      expect(linkTo(view.container, address)?.textContent).toBe("CORE-1 · comment")
    );
    expect(view.container.querySelector("[data-dispatch-missing]")).toBeNull();
  } finally {
    view.unmount();
  }
});

// Dispatch refuses the read of a comment the reader may not see: the address names no post the
// reader can cite, so it reads as the words its author wrote, and never as the key and kind a
// citation reads while its post loads.
test("a comment the reader may not see reads as the words its author wrote", async () => {
  const address = `dispatch://CORE-1/comment/${HIDDEN_ID}`;
  const client = freshClient();
  const view = body(`See ${address}.`, client);
  try {
    await waitFor(() => expect(client.getQueryState(["comment", HIDDEN_ID])?.status).toBe("error"));
    await waitFor(() => expect(view.container.textContent).toBe(`See ${address}.`));
  } finally {
    view.unmount();
  }
});

// Dispatch refuses as invalid the read of a comment it cannot answer as asked: the address names
// no post the reader can cite, so it reads as the words its author wrote, as a comment the reader
// may not see does.
test("a comment whose read Dispatch refuses as invalid reads as the words its author wrote", async () => {
  const address = `dispatch://CORE-1/comment/${INVALID_ID}`;
  const client = freshClient();
  const view = body(`See ${address}.`, client);
  try {
    await waitFor(() =>
      expect(client.getQueryState(["comment", INVALID_ID])?.status).toBe("error")
    );
    await waitFor(() => expect(view.container.textContent).toBe(`See ${address}.`));
  } finally {
    view.unmount();
  }
});

test("a comment Dispatch answers does not exist reads as the words its author wrote, with no link", async () => {
  const address = `dispatch://CORE-1/comment/${MISSING_ID}`;
  const view = body(`See ${address}.`);
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-dispatch-missing]")?.textContent).toBe(address)
    );
    expect(linkTo(view.container, address)).toBeNull();
    expect(view.container.textContent).toBe(`See ${address}.`);
  } finally {
    view.unmount();
  }
});

/**
 * The page's batched read of what its references name (`GET /api/v1/reference-targets`), as it
 * answers each post: with its author, the type of a part of an ask, and the name of the project
 * document an item of one is on.
 */
const TARGETS: readonly ReferenceTarget[] = [
  { author: ALICE, gone: false, kind: "comment", name: COMMENT_BODY, ref: COMMENT },
  { author: PLANNER, gone: false, kind: "ask", name: QUESTION, ref: ASK },
  {
    ask_part: "option",
    author: PLANNER,
    gone: false,
    kind: "block",
    name: "No",
    ref: `${ASK}#b-o2`,
    text_tree: displayTree("No"),
  },
  {
    ask_part: "answer",
    author: ALICE,
    gone: false,
    kind: "block",
    name: "Yes",
    ref: `${ASK}#b-a1`,
    text_tree: displayTree("Yes"),
  },
  { author: PLANNER, gone: false, kind: "message", name: MESSAGE_BODY, ref: MESSAGE },
  {
    author: ALICE,
    gone: false,
    kind: "block",
    name: COMMENT_BODY,
    ref: `${COMMENT}#b-b2`,
    text_tree: displayTree(COMMENT_BODY),
  },
  {
    author: ALICE,
    document_name: "runbook.md",
    gone: false,
    kind: "comment",
    name: COMMENT_BODY,
    ref: `dispatch://CORE/artifact/runbook-md/comment/${DOCUMENT_COMMENT_ID}`,
  },
  {
    author: ALICE,
    edited_at: "2026-11-03T00:00:00Z",
    gone: false,
    kind: "comment",
    name: COMMENT_BODY,
    ref: `dispatch://CORE-1/comment/${EDITED_ID}`,
  },
  {
    author: ALICE,
    deleted_at: "2026-11-03T00:00:00Z",
    deleted_by: { id: "bob", kind: "user" },
    gone: false,
    kind: "comment",
    name: "",
    ref: `dispatch://CORE-1/comment/${DELETED_ID}`,
  },
  { gone: false, kind: "issue", name: "Replay the mirror", ref: "dispatch://CORE-1" },
];

// The store names a post the page's batched read answered by its citation, from the author,
// the part's type and the document's name the read answers beside it, the author and the actor
// of a delete named as no registry knows them (`NAMES_TEXT`): what every surface under the shell
// reads it by. An edit is no part of the name, which a surface marks after its own cut.
test("the names store names each post the page's batched read answered by its citation", () => {
  const names = namesOf({ issue: issueDetails(), targets: TARGETS });
  expect(Object.fromEntries(names)).toEqual({
    [COMMENT]: "CORE-1 · comment by alice",
    [ASK]: "CORE-1 · question by Release planner",
    [`${ASK}#b-o2`]: "CORE-1 · question by Release planner",
    [`${ASK}#b-a1`]: "CORE-1 · answer by alice",
    [MESSAGE]: "CORE-1 · message by Release planner",
    [`${COMMENT}#b-b2`]: "CORE-1 · block of a comment by alice",
    [`dispatch://CORE/artifact/runbook-md/comment/${DOCUMENT_COMMENT_ID}`]:
      "runbook.md · comment by alice",
    [`dispatch://CORE-1/comment/${EDITED_ID}`]: "CORE-1 · comment by alice",
    [`dispatch://CORE-1/comment/${DELETED_ID}`]: "CORE-1 · comment by alice · Deleted by bob",
    // The page's own issue, by the title its own read holds.
    "dispatch://CORE-1": issueDetails().title,
  });
});

// R8 and R21: an ask the batched read sent no tree of its question is named from the stored-text
// reader's reading of it, which loads lazily. Until it has loaded the page publishes the ask
// neither as named nor as one with nothing to name it by, which a surface would read for itself:
// a surface waits on the page's answer for it, as for every reference the page asked about.
test("an ask target with no tree of its name is neither named nor unnamed until the stored-text reader has loaded", async () => {
  forgetStoredTextReader();
  const name = "Should the mirror **replay** the ledger before the deploy?";
  const targets: ReferenceTarget[] = [
    { author: PLANNER, gone: false, kind: "ask", name, ref: ASK },
  ];
  try {
    const loading = targetNaming({ issue: issueDetails(), targets });
    expect(loading.readings.has(ASK), "named before its question was read").toBe(false);
    expect(loading.unnamed.has(ASK), "published as having no name").toBe(false);
    await loadStoredTextReader();
    const loaded = targetNaming({ issue: issueDetails(), targets });
    expect(loaded.readings.has(ASK)).toBe(true);
    expect(loaded.unnamed.has(ASK)).toBe(false);
  } finally {
    await loadStoredTextReader();
  }
});

// R3 and R8: a block whose words the batched read sent no tree of - a statement a decision shapes,
// answered by a pod of a build that sends no trees - is named from the stored-text reader's
// reading of the excerpt the read sent (`ReferenceTarget.name`), which loads lazily, as an ask's
// question is. Until it has loaded the page publishes the block neither as named nor as one with
// nothing to name it by, so no surface names it by its kind word meanwhile and keeps that word.
test("a block target with no tree of its text is named from its stored excerpt once the stored-text reader has loaded, and neither named nor unnamed before it", async () => {
  forgetStoredTextReader();
  const statement = "dispatch://CORE-1/spec#b-r1";
  const targets: ReferenceTarget[] = [
    {
      gone: false,
      kind: "block",
      name: "Every reading is **level** with the horizon.",
      ref: statement,
    },
  ];
  try {
    const loading = targetNaming({ issue: issueDetails(), targets });
    expect(loading.readings.has(statement), "named before its words were read").toBe(false);
    expect(loading.unnamed.has(statement), "published as having no name").toBe(false);
    await loadStoredTextReader();
    const loaded = targetNaming({ issue: issueDetails(), targets });
    expect(loaded.unnamed.has(statement)).toBe(false);
    expect(namesOf({ issue: issueDetails(), targets }).get(statement)).toBe(
      "Every reading is level with the horizon."
    );
  } finally {
    await loadStoredTextReader();
  }
});

/** A person whose login runs past a chip's room, so a citation naming them is cut where a row
 *  cuts a post's name as a chip, and whole where it draws the citation as it stands. */
const LONG_LOGIN = "release-planner@example.test";

// The issue page's row names a post reference as every other surface does: by its citation,
// whole, as the page names an author, from what the page's batched read answered of the post.
test("the issue page's row draws a post reference by its citation, whole, and an edited one with its mark", async () => {
  const person: Actor = { id: LONG_LOGIN, kind: "user" };
  const edited = `dispatch://CORE-1/comment/${EDITED_ID}`;
  const targets: ReferenceTarget[] = [
    { author: person, gone: false, kind: "comment", name: COMMENT_BODY, ref: COMMENT },
    { author: PLANNER, gone: false, kind: "ask", name: QUESTION, ref: ASK },
    {
      author: ALICE,
      edited_at: "2026-11-03T00:00:00Z",
      gone: false,
      kind: "comment",
      name: COMMENT_BODY,
      ref: edited,
    },
  ];
  const published = {
    ...targetNaming({ issue: issueDetails(), targets }),
    asked: new Set(targets.map((target) => target.ref)),
  };
  const text = `See ${COMMENT}, ${ASK} and ${edited}.`;
  const client = freshClient();
  client.setQueryData(["agents"], []);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <NoTooltips>
          <ReferenceNamesProvider>
            <Publisher published={published} />
            <RowText markdown={text} tree={displayTree(text)} />
          </ReferenceNamesProvider>
        </NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const row = (reference: string): string | null | undefined =>
      view.container.querySelector(`a[data-row-reference="${reference}"]`)?.textContent;
    await waitFor(() => expect(row(COMMENT)).toBe(`CORE-1 · comment by ${LONG_LOGIN}`));
    expect(row(ASK)).toBe("CORE-1 · question by Release planner");
    expect(row(edited)).toBe("CORE-1 · comment by alice · edited");
  } finally {
    view.unmount();
  }
});
