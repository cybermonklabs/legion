import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  jest,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { Comment, CommentRead, DisplayTree, IssueReferenceSummary } from "@legion/contracts";
import type { BroadcastSummary, SearchResult } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the hover sites below arm the reference card's hover-intent timer under a held clock and name the pointer type, which user-event's `hover` cannot send.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ReactNode } from "react";
import { Link, MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { pictureDocument } from "../../__tests__/document-rows";
import { fixture } from "../../__tests__/pmdoc-fixtures";
import { longFilesResponse } from "../../__tests__/search-fixture";
import { ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { AgentThread } from "../agent-view/AgentThread";
import { dispatchMetadata, type KeyedMessage, turnKey } from "../agent-view/dispatch-marks";
import { BroadcastsPage } from "../agents/BroadcastsPage";
import { artifactVersionUrl } from "../artifacts/version-address";
import { Body, openAsk } from "../ask-body/ask-body-fixture";
import { ReplyQuote } from "../conversation/ReplyQuote";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { firstAnswer } from "../inbox/ask-card-fixture";
import { ThreadCard } from "../margin/ThreadCard";
import type { Thread } from "../margin/useMarginItems";
import { searchAnswer } from "../search/search-fixture";
import { ShellSearch } from "../shell/ShellDialogs";
import fixtures from "./__fixtures__/display-trees.json";
import { warmMarkdownRenderer } from "./markdown-engine";
import { closeRefPreview, RefPreviewHost } from "./RefPreview";
import { REF_PREVIEW_OPEN_DELAY_MS } from "./ref-preview-timing";
import { referenceTriggerProps } from "./reference-trigger";
import { Unfurl } from "./Unfurl";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function storedSnippet(name: string): { markdown: string; snippet: DisplayTree } {
  const found = (fixtures as { name: string; markdown: string; snippet?: DisplayTree }[]).find(
    (fixture) => fixture.name === name
  );
  if (found?.snippet === undefined) {
    throw new Error(`no marked snippet named ${name} in the display-tree fixture`);
  }
  return { markdown: found.markdown, snippet: found.snippet };
}

const surfacesFixture = fixture("markdown-surfaces-fixture");
const FIXTURE = surfacesFixture.markdown;

const [OPENING, BODY, FIRST, SECOND] = surfacesFixture.reading.paragraphs.map(
  (paragraph) => paragraph.text
);

function quoted(part: string): string {
  return part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

const [BEFORE_REFERENCE, AFTER_REFERENCE] = BODY.split("dispatch://CORE-1");

const RENDERED = new RegExp(
  [
    quoted(OPENING),
    "Heading",
    `${quoted(BEFORE_REFERENCE.trimEnd())}\\s+CORE-1${quoted(AFTER_REFERENCE)}`,
    quoted(`${FIRST} ${SECOND}`),
  ].join("\\s+")
);

const CORE_1_NAME = "CORE-1, In progress, Design decision";

const CORE_1_DRAWN = `[aria-label="${CORE_1_NAME}"]`;

const LITERAL_SYNTAX = ["##", "**", "`", "[link](", "- first", "dispatch://"];

const issue: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Design decision",
};

const comment: Comment = {
  anchor: null,
  ask_id: null,
  turn: null,
  author: { id: "alice", kind: "user" },
  body: FIXTURE,
  created_at: "2026-09-10T00:00:00Z",
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  ...commentDeliveryFields(),
};

const commentRead: CommentRead = { comment, replies: [] };

function queryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function Providers({ children }: { children: ReactNode }): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient()}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
}

function Transcript({ messages }: { messages: KeyedMessage[] }): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={undefined}
        composer={runtime.thread.composer}
        contentIds={messages.map((message) => turnKey(message.metadata?.custom ?? {}, message.id))}
        empty="Nothing yet."
        front
        held={false}
        initialPlace={null}
        modes={["steer"]}
        notice={undefined}
        onPickMode={() => {}}
        onPlace={() => {}}
        ownSendCount={0}
        placeholder="Message the session…"
        replayCount={0}
        resetKey="session-1"
        sends={NO_SESSION_SENDS}
        sessionId="session-1"
      />
    </AssistantRuntimeProvider>
  );
}

function expectNoSyntax(element: HTMLElement): void {
  const text = element.textContent ?? "";
  for (const syntax of LITERAL_SYNTAX) {
    expect(text).not.toContain(syntax);
  }
  expect(element.querySelector("strong")?.textContent).toBe("Bold");
  expect(element.querySelector("code")?.textContent).toBe("code");
}

function expectBody(element: HTMLElement): void {
  expectNoSyntax(element);
  expect(element.querySelector("a[href='https://example.com/docs']")).not.toBeNull();
}

function drawnLinks(links: Iterable<Element>) {
  return Array.from(links, (link) => ({
    href: link.getAttribute("href"),
    label: link.getAttribute("aria-label"),
    mark: link.querySelector("svg[data-status-glyph]")?.getAttribute("aria-label") ?? null,
    reference: link.getAttribute("data-dispatch-ref"),
    text: link.textContent?.trim(),
  }));
}

function expectFormatted(element: HTMLElement): void {
  expectNoSyntax(element);
  expect(element.textContent ?? "").toMatch(RENDERED);
  expect(element.querySelector("a")).toBeNull();
  expect(drawnLinks(element.querySelectorAll("[data-markdown-link]"))).toEqual([
    { href: null, label: null, mark: null, reference: null, text: "link" },
    {
      href: null,
      label: CORE_1_NAME,
      mark: "In progress",
      reference: "dispatch://CORE-1",
      text: "CORE-1",
    },
  ]);
}

function expectFormattedWithLiveLinks(element: HTMLElement): void {
  expectNoSyntax(element);
  expect(element.textContent ?? "").toMatch(RENDERED);
  expect(element.querySelector("[data-markdown-link]")).toBeNull();
  expect(drawnLinks(element.querySelectorAll("a"))).toEqual([
    { href: "https://example.com/docs", label: null, mark: null, reference: null, text: "link" },
    {
      href: "/issues/CORE-1",
      label: CORE_1_NAME,
      mark: "In progress",
      reference: "dispatch://CORE-1",
      text: "CORE-1",
    },
  ]);
}

function expectOneLine(element: HTMLElement): void {
  expect(element.querySelector("ul, ol, h1, h2, h3, p")).toBeNull();
}

afterEach(() => {
  cleanup();
  jest.useRealTimers();
  closeRefPreview();
});

test("the agent transcript renders assistant and reasoning text as Markdown", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const messages: KeyedMessage[] = [
    {
      content: [
        { text: FIXTURE, type: "reasoning" },
        { text: FIXTURE, type: "text" },
      ],
      createdAt: new Date("2026-09-10T00:00:00Z"),
      id: "a1",
      role: "assistant",
      status: { reason: "stop", type: "complete" },
    },
  ];
  const view = render(
    <Providers>
      <Transcript messages={messages} />
    </Providers>
  );
  try {
    const turn = await within(view.container).findByTestId("agent-message-assistant");
    const reasoning = within(turn).getByTestId("agent-reasoning");
    await waitFor(() => expect(turn.querySelectorAll(CORE_1_DRAWN)).toHaveLength(2));
    expectBody(reasoning);
    expect(turn.querySelectorAll("h2")).toHaveLength(2);
    expect(turn.querySelectorAll("ul")).toHaveLength(2);
    expect(turn.textContent?.replace(/\s+/g, " ")).toContain(
      "Bold then code and a link to CORE-1."
    );
    for (const syntax of LITERAL_SYNTAX) {
      expect(turn.textContent).not.toContain(syntax);
    }
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("the agent transcript renders the viewer's turn, another sender's turn and a Dispatch reply as Markdown", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const messages: KeyedMessage[] = [
    {
      content: [{ text: FIXTURE, type: "text" }],
      createdAt: new Date("2026-09-10T00:00:00Z"),
      id: "u1",
      role: "user",
    },
    {
      content: [{ text: FIXTURE, type: "text" }],
      createdAt: new Date("2026-09-10T00:00:01Z"),
      id: "u2",
      metadata: dispatchMetadata({ author: { actor: { id: "bob", kind: "user" } } }),
      role: "user",
    },
    {
      content: [{ text: FIXTURE, type: "text" }],
      createdAt: new Date("2026-09-10T00:00:02Z"),
      id: "a1",
      metadata: dispatchMetadata({ dispatch: true }),
      role: "assistant",
      status: { reason: "stop", type: "complete" },
    },
  ];
  const view = render(
    <Providers>
      <Transcript messages={messages} />
    </Providers>
  );
  try {
    for (const testId of ["agent-message-user", "agent-message-other", "agent-dispatch-reply"]) {
      const turn = await within(view.container).findByTestId(testId);
      await waitFor(() => expect(turn.querySelector(CORE_1_DRAWN)).not.toBeNull());
      expect(turn.querySelectorAll("h2")).toHaveLength(1);
      expect(turn.querySelectorAll("ul > li")).toHaveLength(2);
      for (const syntax of LITERAL_SYNTAX) {
        expect(turn.textContent).not.toContain(syntax);
      }
    }
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a streaming assistant turn formats what has closed and shows the rest as it stands", async () => {
  const partial: KeyedMessage[] = [
    {
      content: [{ text: "**Bold** so far, and a list:\n\n- first\n- sec", type: "text" }],
      createdAt: new Date("2026-09-10T00:00:00Z"),
      id: "a1",
      role: "assistant",
      status: { type: "running" },
    },
  ];
  const view = render(
    <Providers>
      <Transcript messages={partial} />
    </Providers>
  );
  try {
    const turn = await within(view.container).findByTestId("agent-message-assistant");
    await waitFor(() => expect(turn.querySelector("strong")?.textContent).toBe("Bold"));
    expect(turn.querySelectorAll("li").length).toBe(2);
    expect(turn.textContent).toContain("sec");
    expect(turn.textContent).not.toContain("**");
  } finally {
    view.unmount();
  }
});

test("a transcript turn keeps single newlines as line breaks and still formats blocks", async () => {
  const prose = "First, check the config file.\nThen, verify the credentials.\nFinally, run it.";
  const messages: KeyedMessage[] = [
    {
      content: [{ text: `${prose}\n\n1. one\n2. two\n\n**done**`, type: "text" }],
      createdAt: new Date("2026-09-10T00:00:00Z"),
      id: "a1",
      role: "assistant",
      status: { reason: "stop", type: "complete" },
    },
  ];
  const view = render(
    <Providers>
      <Transcript messages={messages} />
    </Providers>
  );
  try {
    const turn = await within(view.container).findByTestId("agent-message-assistant");
    await waitFor(() => expect(turn.querySelector("strong")?.textContent).toBe("done"));
    const first = turn.querySelector("p");
    if (first === null) throw new Error("the turn rendered no paragraph");
    expect(first.querySelectorAll("br")).toHaveLength(2);
    expect(first.textContent).toBe(prose.replace(/\n/g, ""));
    expect(Array.from(turn.querySelectorAll("ol > li"), (li) => li.textContent)).toEqual([
      "one",
      "two",
    ]);
  } finally {
    view.unmount();
  }
});

test("the reference hover card renders a comment's body and an ask's question formatted", async () => {
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead);
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  jest.useFakeTimers();
  const view = render(
    <Providers>
      <Link
        to="/issues/CORE-1/comments/comment-1"
        {...referenceTriggerProps({ id: "comment-1", key: "CORE-1", kind: "comment" })}
      >
        the comment
      </Link>
      <RefPreviewHost />
    </Providers>
  );
  try {
    // has no form for either.
    fireEvent.pointerOver(screen.getByRole("link", { name: "the comment" }), {
      pointerType: "mouse",
    });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    jest.useRealTimers();
    await waitFor(() => expect(card.querySelector(CORE_1_DRAWN)).not.toBeNull());
    const body = card.querySelector<HTMLElement>("[data-markdown-preview]");
    if (body === null) throw new Error("the hover card body is not a MarkdownPreview");
    expectFormatted(body);
    expectOneLine(body);
  } finally {
    view.unmount();
    getComment.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("the unfurl card under a bare reference renders the target's text formatted and its title without syntax", async () => {
  await warmMarkdownRenderer();
  const long = `${FIXTURE}\n- and a third item, which runs the title past its cut`;
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: { ...comment, body: long, body_tree: displayTree(long) },
    replies: [],
  });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  try {
    const view = render(
      <Providers>
        <Unfurl body="dispatch://CORE-1/comment/comment-1" />
      </Providers>
    );
    try {
      const card = await within(view.container).findByRole("link", {
        name: new RegExp(`^${quoted(OPENING.slice(0, 40))}`),
      });
      await waitFor(() => expect(card.querySelector(CORE_1_DRAWN)).not.toBeNull());
      const body = card.querySelector<HTMLElement>("[data-markdown-preview]");
      if (body === null) throw new Error("the unfurl body is not a MarkdownPreview");
      expectFormatted(body);
      expectOneLine(body);
    } finally {
      view.unmount();
    }

    const head = long.slice(long.indexOf("## "));
    const prefix = `Heading ${BODY.replace("dispatch://CORE-1", "CORE-1")} ${FIRST} ${SECOND}`;
    for (const { answer, read } of [
      {
        answer: "the server's tree",
        read: { ...comment, body: head, body_tree: displayTree(head) },
      },
      { answer: "the body alone", read: { ...comment, body: head } },
    ]) {
      getComment.mockResolvedValue({ comment: read, replies: [] });
      const titled = render(
        <Providers>
          <Unfurl body="dispatch://CORE-1/comment/comment-1" />
        </Providers>
      );
      try {
        const card = await within(titled.container).findByRole("link", { name: /^Heading Bold/ });
        const title = card.firstElementChild?.textContent ?? "";
        expect({ answer, title }).toEqual({
          answer,
          title: expect.stringMatching(new RegExp(`^${quoted(prefix)}.*…$`)),
        });
        expect({
          answer,
          syntax: LITERAL_SYNTAX.filter((syntax) => title.includes(syntax)),
        }).toEqual({ answer, syntax: [] });
      } finally {
        titled.unmount();
      }
    }
  } finally {
    getComment.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("a reply quote renders the quoted parent formatted on one line after the app's own prefix", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const view = render(
    <Providers>
      <ReplyQuote author={undefined} excerpt={FIXTURE} to="/issues/CORE-1/messages/message-1" />
    </Providers>
  );
  try {
    const quote = await within(view.container).findByRole("link", {
      name: /^Replying to a message/,
    });
    await waitFor(() => expect(quote.querySelector(CORE_1_DRAWN)).not.toBeNull());
    expect(quote.textContent?.startsWith("Replying to a message — ")).toBe(true);
    const body = quote.querySelector<HTMLElement>("[data-markdown-preview]");
    if (body === null) throw new Error("the quote is not a MarkdownPreview");
    expectFormatted(body);
    expectOneLine(body);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("the margin's collapsed thread preview renders the root formatted on one line", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const thread: Thread = {
    anchor: null,
    key: comment.id,
    lastReplyAt: undefined,
    replies: [],
    resolved: false,
    root: { comment, kind: "comment" },
  };
  const view = render(
    <Providers>
      <ThreadCard
        actionFailure={undefined}
        artifactSlug="spec"
        editingCommentId={undefined}
        expanded={false}
        hovered={false}
        isClosed={false}
        onAction={() => {}}
        onEdit={async () => undefined}
        onEditingChange={() => {}}
        onRetryAction={() => {}}
        onToggle={() => {}}
        owner={{ key: "CORE-1", kind: "issue" }}
        pendingAction={false}
        savingCommentEditId={undefined}
        thread={thread}
        viewerLogin="alice"
      />
    </Providers>
  );
  try {
    const card = await within(view.container).findByTestId(`margin-comment-${comment.id}`);
    await waitFor(() => expect(card.querySelector(CORE_1_DRAWN)).not.toBeNull());
    const body = card.querySelector<HTMLElement>("[data-markdown-preview]");
    if (body === null) throw new Error("the collapsed preview is not a MarkdownPreview");
    expectFormattedWithLiveLinks(body);
    expectOneLine(body);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a search hit's snippet renders formatted with the matched words still highlighted", async () => {
  const user = userEvent.setup();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const marked = storedSnippet("surfaces-fixture-marked");
  const hit: SearchResult = {
    href: "/issues/CORE-1/comments/comment-1",
    id: "comment-1",
    kind: "comment",
    owner: { key: "CORE-1", kind: "issue", status: "in_progress", title: "Design decision" },
    rank: 1,
    snippet: marked.markdown,
    snippet_tree: marked.snippet,
  };
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([hit]));
  const longFiles = spyOn(api, "searchLongFiles").mockResolvedValue(longFilesResponse());
  const view = render(
    <Providers>
      <KeymapProvider>
        <ShellSearch onClose={() => {}} open />
      </KeymapProvider>
    </Providers>
  );
  try {
    await user.click(screen.getByRole("combobox", { name: "Search" }));
    await user.paste("bold second");
    const option = await screen.findByRole("option");
    await waitFor(() => expect(option.querySelector(CORE_1_DRAWN)).not.toBeNull());
    const body = option.querySelector<HTMLElement>("[data-markdown-preview]");
    if (body === null) throw new Error("the search snippet is not a MarkdownPreview");
    expectFormatted(body);
    expectOneLine(body);
    const marks = Array.from(body.querySelectorAll("mark"), (mark) => mark.textContent);
    expect(marks).toEqual(["Bold", "second"]);
    expect(body.querySelector("strong mark")?.textContent).toBe("Bold");
  } finally {
    view.unmount();
    search.mockRestore();
    longFiles.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("the broadcasts list shows each broadcast's first line formatted", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const sent: BroadcastSummary = {
    author: { id: "alice", kind: "user" },
    body: FIXTURE,
    created_at: "2026-09-10T00:00:00Z",
    delivery: "steer",
    id: "broadcast-1",
    recipients: 2,
    replies: 1,
  };
  const listBroadcasts = spyOn(api, "listBroadcasts").mockResolvedValue([sent]);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = render(
    <Providers>
      <BroadcastsPage />
    </Providers>
  );
  try {
    const row = await within(view.container).findByRole("link", { name: /answered/ });
    await waitFor(() => expect(row.querySelector(CORE_1_DRAWN)).not.toBeNull());
    const body = row.querySelector<HTMLElement>("[data-markdown-preview]");
    if (body === null) throw new Error("the broadcast row is not a MarkdownPreview");
    expectFormatted(body);
    expectOneLine(body);
  } finally {
    view.unmount();
    listBroadcasts.mockRestore();
    listAgents.mockRestore();
    getIssueSummary.mockRestore();
  }
});

const PICTURE = "The broken layout: ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";

const PICTURE_SRC = "/api/v2/artifacts/artifact-shot-png/versions/1";

const PICTURE_WORDS = "The broken layout: shot.png";

const PICTURE_SYNTAX = ["![", "](", "dispatch://"];

function words(element: HTMLElement): string {
  return (element.textContent ?? "").replace(/\s+/g, " ").trim();
}

async function expectBlockPicture(element: HTMLElement): Promise<void> {
  const picture = await within(element).findByRole("img", { name: "shot.png" });
  expect(picture.getAttribute("src")).toBe(PICTURE_SRC);
  const classes = picture.className.split(" ");
  expect(classes).toEqual(expect.arrayContaining(["max-w-full", "object-contain"]));
  expect(classes.some((name) => name.startsWith("max-h-"))).toBe(false);
  expect(classes).not.toContain("h-10");
  for (const syntax of PICTURE_SYNTAX) {
    expect(element.textContent).not.toContain(syntax);
  }
}

async function expectThumbnail(
  element: HTMLElement,
  links: "inert" | "live",
  text = PICTURE_WORDS
): Promise<void> {
  const thumbnail = await waitFor(() => {
    const image = element.querySelector("img");
    if (image === null) throw new Error("the preview shows no picture");
    return image;
  });
  expect(thumbnail.getAttribute("src")).toBe(PICTURE_SRC);
  expect(thumbnail.getAttribute("alt")).toBe("");
  expect(thumbnail.className.split(" ")).toEqual(
    expect.arrayContaining(["h-10", "w-10", "object-cover"])
  );
  const placeholder = thumbnail.closest<HTMLElement>("[data-dispatch-picture]");
  if (placeholder === null) throw new Error("the thumbnail is not in the picture's placeholder");
  expect(words(placeholder)).toBe("shot.png");
  expect(words(element)).toBe(text);
  if (links === "inert") {
    expect(placeholder.tagName).toBe("SPAN");
    expect(element.querySelector("a")).toBeNull();
  } else {
    expect(placeholder.tagName).toBe("A");
    expect(placeholder.getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png?v=1");
  }
}

const STORED_ID = "3f0c6f3e-6f0a-4f43-9d7c-0d5c6f1c2b7a";

const OLD_ADDRESS = "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1";

const OLD_ADDRESSES = [
  `![by slug](${OLD_ADDRESS}) and ![by id](/api/v2/artifacts/${STORED_ID}/versions/2)`,
  `[the page](${OLD_ADDRESS}) and [the bytes](/api/v2/artifacts/${STORED_ID}/versions/2)`,
].join("\n\n");

const OLD_ADDRESS_TEXTS: readonly (readonly [string, ReactNode])[] = [
  [
    "a message",
    <Transcript
      key="message"
      messages={[
        {
          content: [{ text: OLD_ADDRESSES, type: "text" }],
          createdAt: new Date("2026-09-10T00:00:00Z"),
          id: "u2",
          metadata: dispatchMetadata({ author: { actor: { id: "bob", kind: "user" } } }),
          role: "user",
        },
      ]}
    />,
  ],
  [
    "a comment",
    <ThreadCard
      actionFailure={undefined}
      artifactSlug="spec"
      editingCommentId={undefined}
      expanded
      hovered={false}
      isClosed={false}
      key="comment"
      onAction={() => {}}
      onEdit={async () => undefined}
      onEditingChange={() => {}}
      onRetryAction={() => {}}
      onToggle={() => {}}
      owner={{ key: "CORE-1", kind: "issue" }}
      pendingAction={false}
      savingCommentEditId={undefined}
      thread={{
        anchor: null,
        key: comment.id,
        lastReplyAt: undefined,
        replies: [],
        resolved: false,
        root: { comment: { ...comment, body: OLD_ADDRESSES }, kind: "comment" },
      }}
      viewerLogin="alice"
    />,
  ],
  ["a question", <Body ask={openAsk({ question: OLD_ADDRESSES })} framed key="question" />],
  [
    "an answer",
    <Body
      ask={openAsk({
        answer: { ...firstAnswer, selected: [], text: OLD_ADDRESSES },
        state: "answered",
      })}
      framed
      key="answer"
    />,
  ],
];

describe("a Dispatch picture on every surface", () => {
  const testWindow = window as unknown as HappyDOMWindow;
  let pageBefore = "about:blank";
  let getIssueSummary: Mock<typeof api.getIssueSummary>;
  let whoAmI: Mock<typeof api.whoAmI>;

  beforeEach(() => {
    pageBefore = window.location.href;
    testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/conversation");
    getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
      ...issue,
      documents: [pictureDocument("shot-png")],
    });
    whoAmI = spyOn(api, "whoAmI").mockRejectedValue(
      new ApiError(401, { code: "NO_IDENTITY", error: "no identity" })
    );
  });

  afterEach(() => {
    getIssueSummary.mockRestore();
    whoAmI.mockRestore();
    testWindow.happyDOM.setURL(pageBefore);
  });

  // If this test fails because it is brittle, delete it.
  test("every kind of transcript turn shows it at the column's width", async () => {
    const messages: KeyedMessage[] = [
      {
        content: [
          { text: PICTURE, type: "reasoning" },
          { text: PICTURE, type: "text" },
        ],
        createdAt: new Date("2026-09-10T00:00:00Z"),
        id: "a1",
        role: "assistant",
        status: { reason: "stop", type: "complete" },
      },
      {
        content: [{ text: PICTURE, type: "text" }],
        createdAt: new Date("2026-09-10T00:00:01Z"),
        id: "u1",
        role: "user",
      },
      {
        content: [{ text: PICTURE, type: "text" }],
        createdAt: new Date("2026-09-10T00:00:02Z"),
        id: "u2",
        metadata: dispatchMetadata({ author: { actor: { id: "bob", kind: "user" } } }),
        role: "user",
      },
      {
        content: [{ text: PICTURE, type: "text" }],
        createdAt: new Date("2026-09-10T00:00:03Z"),
        id: "a2",
        metadata: dispatchMetadata({ dispatch: true }),
        role: "assistant",
        status: { reason: "stop", type: "complete" },
      },
    ];
    const view = render(
      <Providers>
        <Transcript messages={messages} />
      </Providers>
    );
    try {
      const assistant = await within(view.container).findByTestId("agent-message-assistant");
      const reasoning = within(assistant).getByTestId("agent-reasoning");
      await expectBlockPicture(reasoning);
      expect(within(assistant).getAllByRole("img", { name: "shot.png" })).toHaveLength(2);
      for (const testId of ["agent-message-user", "agent-message-other", "agent-dispatch-reply"]) {
        await expectBlockPicture(await within(view.container).findByTestId(testId));
      }
    } finally {
      view.unmount();
    }
  });

  for (const [kind, text] of OLD_ADDRESS_TEXTS) {
    test(`${kind} draws a picture and a link at an old file address by the page's own address`, async () => {
      const view = render(<Providers>{text}</Providers>);
      try {
        const drawn = within(view.container);
        const bySlug = await drawn.findByRole("img", { name: "by slug" });
        expect(bySlug.closest("[data-dispatch-picture]")).toHaveAttribute(
          "data-dispatch-picture",
          "dispatch://CORE-1/artifact/shot-png@v1"
        );
        const byId = artifactVersionUrl(STORED_ID, 2);
        expect(await drawn.findByRole("img", { name: "by id" })).toHaveAttribute("src", byId);
        expect(drawn.getByRole("link", { name: "the page" })).toHaveAttribute(
          "href",
          "/issues/CORE-1/artifacts/shot-png?v=1"
        );
        expect(drawn.getByRole("link", { name: "the bytes" })).toHaveAttribute("href", byId);
      } finally {
        view.unmount();
      }
    });
  }

  // If this test fails because it is brittle, delete it.
  test("a streaming assistant turn shows it at the column's width", async () => {
    const partial: KeyedMessage[] = [
      {
        content: [{ text: `${PICTURE}\n\n- first\n- sec`, type: "text" }],
        createdAt: new Date("2026-09-10T00:00:00Z"),
        id: "a1",
        role: "assistant",
        status: { type: "running" },
      },
    ];
    const view = render(
      <Providers>
        <Transcript messages={partial} />
      </Providers>
    );
    try {
      await expectBlockPicture(
        await within(view.container).findByTestId("agent-message-assistant")
      );
    } finally {
      view.unmount();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("the reference hover card shows it in a comment's body as a thumbnail beside its caption", async () => {
    const getComment = spyOn(api, "getComment").mockResolvedValue({
      comment: { ...comment, body: PICTURE },
      replies: [],
    });
    jest.useFakeTimers();
    const view = render(
      <Providers>
        <Link
          to="/issues/CORE-1/comments/comment-1"
          {...referenceTriggerProps({ id: "comment-1", key: "CORE-1", kind: "comment" })}
        >
          the comment
        </Link>
        <RefPreviewHost />
      </Providers>
    );
    try {
      // has no form for either.
      fireEvent.pointerOver(screen.getByRole("link", { name: "the comment" }), {
        pointerType: "mouse",
      });
      act(() => {
        jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
      });
      const card = screen.getByRole("tooltip");
      jest.useRealTimers();
      const body = await waitFor(() => {
        const preview = card.querySelector<HTMLElement>("[data-markdown-preview]");
        if (preview === null) throw new Error("the hover card body is not a MarkdownPreview");
        return preview;
      });
      await expectThumbnail(body, "inert");
      expectOneLine(body);
    } finally {
      view.unmount();
      getComment.mockRestore();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("the unfurl card shows it in the target's text as a thumbnail beside its caption", async () => {
    await warmMarkdownRenderer();
    const prose = "After the deploy every column on the board was drawn twice.";
    const long = `${prose} ${PICTURE}`;
    const getComment = spyOn(api, "getComment").mockResolvedValue({
      comment: { ...comment, body: long, body_tree: displayTree(long) },
      replies: [],
    });
    const view = render(
      <Providers>
        <Unfurl body="dispatch://CORE-1/comment/comment-1" />
      </Providers>
    );
    try {
      const card = await within(view.container).findByRole("link", { name: /^After the deploy/ });
      const body = card.querySelector<HTMLElement>("[data-markdown-preview]");
      if (body === null) throw new Error("the unfurl body is not a MarkdownPreview");
      await expectThumbnail(body, "inert", `${prose} ${PICTURE_WORDS}`);
      expectOneLine(body);
    } finally {
      view.unmount();
      getComment.mockRestore();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a reply quote shows it in the quoted parent as a thumbnail beside its caption", async () => {
    const view = render(
      <Providers>
        <ReplyQuote author={undefined} excerpt={PICTURE} to="/issues/CORE-1/messages/message-1" />
      </Providers>
    );
    try {
      const quote = await within(view.container).findByRole("link", {
        name: /^Replying to a message/,
      });
      const body = quote.querySelector<HTMLElement>("[data-markdown-preview]");
      if (body === null) throw new Error("the quote is not a MarkdownPreview");
      await expectThumbnail(body, "inert", `Replying to a message — ${PICTURE_WORDS}`);
      expectOneLine(body);
    } finally {
      view.unmount();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("the margin's collapsed thread preview shows it as a thumbnail linked to the picture's page", async () => {
    const thread: Thread = {
      anchor: null,
      key: comment.id,
      lastReplyAt: undefined,
      replies: [],
      resolved: false,
      root: { comment: { ...comment, body: PICTURE }, kind: "comment" },
    };
    const view = render(
      <Providers>
        <ThreadCard
          actionFailure={undefined}
          artifactSlug="spec"
          editingCommentId={undefined}
          expanded={false}
          hovered={false}
          isClosed={false}
          onAction={() => {}}
          onEdit={async () => undefined}
          onEditingChange={() => {}}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          savingCommentEditId={undefined}
          thread={thread}
          viewerLogin="alice"
        />
      </Providers>
    );
    try {
      const card = await within(view.container).findByTestId(`margin-comment-${comment.id}`);
      const body = card.querySelector<HTMLElement>("[data-markdown-preview]");
      if (body === null) throw new Error("the collapsed preview is not a MarkdownPreview");
      await expectThumbnail(body, "live");
      expectOneLine(body);
    } finally {
      view.unmount();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a search hit's snippet shows it as a thumbnail beside its caption, the matched word still highlighted", async () => {
    const marked = storedSnippet("surfaces-picture-marked");
    const user = userEvent.setup();
    const hit: SearchResult = {
      href: "/issues/CORE-1/comments/comment-1",
      id: "comment-1",
      kind: "comment",
      owner: { key: "CORE-1", kind: "issue", status: "in_progress", title: "Design decision" },
      rank: 1,
      snippet: marked.markdown,
      snippet_tree: marked.snippet,
    };
    const search = spyOn(api, "search").mockResolvedValue(searchAnswer([hit]));
    const longFiles = spyOn(api, "searchLongFiles").mockResolvedValue(longFilesResponse());
    const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
    const view = render(
      <Providers>
        <KeymapProvider>
          <ShellSearch onClose={() => {}} open />
        </KeymapProvider>
      </Providers>
    );
    try {
      await user.click(screen.getByRole("combobox", { name: "Search" }));
      await user.paste("layout");
      const option = await screen.findByRole("option");
      const body = option.querySelector<HTMLElement>("[data-markdown-preview]");
      if (body === null) throw new Error("the search snippet is not a MarkdownPreview");
      await expectThumbnail(body, "inert");
      expectOneLine(body);
      expect(Array.from(body.querySelectorAll("mark"), (mark) => mark.textContent)).toEqual([
        "layout",
      ]);
    } finally {
      view.unmount();
      search.mockRestore();
      longFiles.mockRestore();
      listProjects.mockRestore();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("the broadcasts list shows it in a broadcast's first line as a thumbnail beside its caption", async () => {
    const sent: BroadcastSummary = {
      author: { id: "alice", kind: "user" },
      body: PICTURE,
      created_at: "2026-09-10T00:00:00Z",
      delivery: "steer",
      id: "broadcast-1",
      recipients: 2,
      replies: 1,
    };
    const listBroadcasts = spyOn(api, "listBroadcasts").mockResolvedValue([sent]);
    const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
    const view = render(
      <Providers>
        <BroadcastsPage />
      </Providers>
    );
    try {
      const row = await within(view.container).findByRole("link", { name: /answered/ });
      const body = row.querySelector<HTMLElement>("[data-markdown-preview]");
      if (body === null) throw new Error("the broadcast row is not a MarkdownPreview");
      await expectThumbnail(body, "inert");
      expectOneLine(body);
    } finally {
      view.unmount();
      listBroadcasts.mockRestore();
      listAgents.mockRestore();
    }
  });
});
