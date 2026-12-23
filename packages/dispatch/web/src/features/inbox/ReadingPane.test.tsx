import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import type { ChangeDecorations } from "@legion/proof-editor";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  notifyManager,
  type Query,
  QueryClient,
  QueryClientProvider,
  type QueryObserverOptions,
  useQuery,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a file pasted, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Profiler, type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { correction, correctionFeed } from "../../__tests__/correction-feed";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import { pickIn } from "../../__tests__/issue-picks";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { installResizeObserver } from "../../__tests__/scroll-box";
import {
  answerAskAnswers,
  answerAskDeclines,
  answerAskHandOns,
  answerAskSnoozes,
} from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { markAskThreadsSeededByAnInFlightInbox, useEventFeed } from "../../api/event-feed";
import { askThreadsIssue, eventRefreshTargets } from "../../api/event-refresh";
import { type EventsHandlers, liveSocketFor } from "../../api/live-socket";
import { inboxQuery, inboxThreadsQuery, issueQuery, myAsksKey } from "../../api/queries";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type {
  Agent,
  Anchor,
  Artifact,
  ArtifactVersionText,
  Ask,
  AskAnchorArtifact,
  AskSnooze,
  Comment,
  DispatchEvent,
  DisplayTree,
  InboxRow,
  IssueDetails,
  Message,
  MessageRead,
  MyRepliesResponse,
  MyReplyRow,
  MyReplyThreadRow,
  Version,
} from "../../api/types";
import type { ElementPaint } from "../../lib/browser-timing-draws";
import {
  beginNamedPress,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../lib/browser-timings";
import { INBOX_OPEN_PAINTED_HOLDERS, inboxOpenPrefix } from "../../lib/inbox-open-end";
import type { rumMark } from "../../lib/rum";
import { INBOX_OPEN_NAMING_ATTRIBUTE } from "../../lib/timing-contract";
import { CHANGED_BLOCK_CLASS, type ChangeBaseline, changeMarksAgainst } from "../doc/change-marks";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { agentStatesQuery } from "../refs/agent-registry";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { agentRow, plannerAgentRow } from "../threads/replies-fixture";
import { SendStoppedError } from "../writes/keyed-write";
import { startRequestDocumentReads } from "./ApprovalRequestReview";
import { AskAssignWritesProvider } from "./AssignToMe";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { decisionReadinessQuery } from "./decision-readiness";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
} from "./inbox-fixture";
import { type InboxOpenTiming, inboxOpenResultSelector } from "./inbox-open-timing";
import { startInboxRowRead } from "./inbox-row-reads";
import type { InboxListRow } from "./list-row";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";
import { artifactQueryOptions, EARLY_READ_GRACE_MS, FIRST_DRAW_WAIT_MS } from "./PaneDocument";
import { ReadingPane } from "./ReadingPane";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

let getArtifact: Mock<typeof api.getArtifact>;
let defaultGetArtifactVersion: Mock<typeof api.getArtifactVersion>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getArtifactTextWithBlocks: Mock<typeof api.getArtifactTextWithBlocks>;
let getIssue: Mock<typeof api.getIssue>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockRejectedValue(new Error("no document seeded"));
  defaultGetArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(
    new Error("no version seeded")
  );
  getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    version: null,
    unsettled: true,
  });
  // A decision block's card drawn in the column's place reads the block's own question from its
  // document (`block-question.ts`); with no document seeded it draws the ask's question.
  getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("no document seeded")
  );
  // The pane reads one field of the issue: whether it is closed, which it hands the document.
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
});

afterEach(() => {
  getArtifact.mockRestore();
  defaultGetArtifactVersion.mockRestore();
  getArtifactText.mockRestore();
  getArtifactTextWithBlocks.mockRestore();
  getIssue.mockRestore();
});

function version(number: number): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-10-02T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

function document(overrides: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec",
    session_id: null,
    slug: "spec",
    versions: [],
    ...overrides,
  };
}

/** The issue's second document, beside its spec (`document()`). */
function talkDocument(): Artifact {
  return document({
    id: "artifact-2",
    name: "talk.md",
    primary: false,
    ref_key: "CORE-1/talk-md",
    slug: "talk-md",
  });
}

function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

/** Every read the pane and the document make of one artifact, answered from the cache under the
 *  document page's own keys, so a test's render reaches the network for nothing. */
function seedDocument(
  client: QueryClient,
  artifact: Artifact,
  versions: Readonly<Record<number, string>> = {}
): void {
  client.setQueryData(["artifact", artifact.id], artifact);
  client.setQueryData(["artifact", artifact.id, "text"], {
    markdown: "",
    version: null,
    unsettled: true,
  });
  client.setQueryData(["artifact", artifact.id, "blocks"], []);
  client.setQueryData(["artifact", artifact.id, "asks"], []);
  if (artifact.issue_key !== null) {
    client.setQueryData(["asks", artifact.issue_key], []);
  }
  for (const [number, markdown] of Object.entries(versions)) {
    client.setQueryData(
      ["artifact", artifact.id, "version", Number(number)],
      versionText(Number(number), markdown)
    );
  }
}

/** The document the headless engine builds for `markdown`: what the editor would hold, which is
 *  what the version marks its baseline against. */
function renderedDocument(markdown: string): ProseMirrorNode {
  const parsed = loadedEngine()?.parse(markdown);
  if (parsed === undefined) throw new Error(`the engine rendered nothing for "${markdown}"`);
  return parsed;
}

/** The reading of `markdown` the server sends beside it, which is what the pane marks against
 *  and what the version view draws rather than parsing the markdown again. */
function treeOf(markdown: string): DisplayTree {
  return renderedDocument(markdown).toJSON() as DisplayTree;
}

/** The baseline the pane carries into the version it draws: the approved version's own stored
 *  text, with the reading the server sent of it. */
function baselineOf(markdown: string): ChangeBaseline {
  return { markdown, tree: treeOf(markdown) };
}

/** The same baseline as a pod of the build before this one answers it: the stored text, and no
 *  reading at all. */
function baselineWithoutTree(markdown: string): ChangeBaseline {
  return { markdown, tree: undefined };
}

/** The first question block of `markdown`, as the engine parses it: the node the editor's own
 *  `ask` node view is constructed from. */
function askNodeOf(markdown: string): ProseMirrorNode {
  let found: ProseMirrorNode | undefined;
  renderedDocument(markdown).descendants((node) => {
    if (found === undefined && node.type.name === "ask") {
      found = node;
    }
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the engine parsed no question block in "${markdown}"`);
  return found;
}

/** Draws the question block of `markdown` in the version's editor, as the real editor draws one
 *  for every `ask` node of the text it holds: the fake editor installs the host's node views but
 *  constructs none itself, so the test constructs the one the version needs (`Inbox.test.tsx`
 *  does the same for a live document). The block is appended as the text lands, under whichever
 *  write puts it there: a version draws the reading the server sent (`setDocumentJSON`), and one
 *  that arrived with no reading writes its own markdown instead (`setMarkdown`), which is the
 *  fallback this change gives the version view. Either replaces everything in the editor's
 *  root. `serverAttrs` are the server-owned attributes the block's opening line holds in the
 *  version, which the server's reading carries and the read-only parse of the markdown drops. */
function drawAskBlock(
  markdown: string,
  serverAttrs: Readonly<Record<string, unknown>> = {}
): (inner: CreateEditor) => CreateEditor {
  const drawnNode = (): ProseMirrorNode => {
    const node = askNodeOf(markdown);
    return node.type.create({ ...node.attrs, ...serverAttrs }, node.content, node.marks);
  };
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const nodeViews = handle.view.props.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement; destroy(): void }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    const writtenMarkdown = handle.setMarkdown;
    handle.setMarkdown = (text: string) => {
      writtenMarkdown(text);
      root.append(construct(drawnNode()).dom);
    };
    const writtenDocument = handle.setDocumentJSON;
    handle.setDocumentJSON = (json) => {
      writtenDocument(json);
      root.append(construct(drawnNode()).dom);
    };
    return handle;
  };
}

/** Records what the version draws over its rendered document, and gives the fake handle the
 *  document the real editor would hold: the fake view's state carries none (`VersionView.test`).
 *  With `paintMarks`, it also puts a marked block into the editor's root where the version drew
 *  any, as the real editor's decorations would: the head reads the drawn document to decide
 *  whether there is a change to step to. */
function recordMarks(
  markdown: string,
  drawn: ChangeDecorations[],
  { paintMarks = false }: { paintMarks?: boolean } = {}
): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const state = handle.view.state as unknown as { doc: ProseMirrorNode };
    state.doc = renderedDocument(markdown);
    handle.setChangeDecorations = (decorations) => {
      drawn.push(decorations);
      if (!paintMarks || decorations.text.length === 0) return;
      const block = globalThis.document.createElement("p");
      block.className = CHANGED_BLOCK_CLASS;
      block.textContent = "The plan ships behind a canary today.";
      root.append(block);
    };
    return handle;
  };
}

/** Gives the fake editor the blocks a real one would draw, each stamped with its block id as
 *  `@legion/proof-editor` stamps them: the pane reads its section off the drawn document. */
function drawBlocks(blocks: string): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    root.innerHTML = blocks;
    return handle;
  };
}

/** The decision block `ship_it` under the heading `rollout`, as the editor draws them. */
const SHIP_IT_UNDER_ROLLOUT =
  '<h2 data-block-id="rollout">Rollout</h2>' +
  '<section data-block-id="ship_it">Ship behind a flag?</section>';

/** The decision block `ship_it` before any heading, as the editor draws it. */
const SHIP_IT_BEFORE_ANY_HEADING =
  '<p data-block-id="context">How it goes out.</p>' +
  '<section data-block-id="ship_it">Ship behind a flag?</section>' +
  '<h2 data-block-id="rollout">Rollout</h2>';

/** The fake's runtime, with its editor wrapped in `createEditor` where a row gives one. */
function runtimeWith(
  fake: FakeDocumentRuntime,
  createEditor: ((inner: CreateEditor) => CreateEditor) | undefined
) {
  return {
    ...fake.runtime,
    createEditor:
      createEditor === undefined
        ? fake.runtime.createEditor
        : createEditor(fake.runtime.createEditor),
  };
}

/** Provides the Inbox's hand-on writes and reports each set of pending ask IDs to `onOut`. */
function HandOnWrites({
  children,
  onOut,
}: {
  children: ReactNode;
  onOut: (out: ReadonlySet<string>) => void;
}): ReactNode {
  const writes = useAskHandOnWrites();
  useEffect(() => {
    onOut(writes.out);
  }, [onOut, writes.out]);
  return <AskHandOnWritesContext value={writes}>{children}</AskHandOnWritesContext>;
}

function AnswerWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

/** Portal targets for the phone's strip and More, kept outside the pane as in the reading view. */
function PhoneSlots({
  children,
  slots,
}: {
  children: ReactNode;
  slots: { mark: HTMLElement; menu: HTMLElement };
}) {
  const { mark, menu } = slots;
  useEffect(() => {
    globalThis.document.body.append(mark, menu);
    return () => {
      mark.remove();
      menu.remove();
    };
  }, [mark, menu]);
  return (
    <ReadingViewSlotsContext
      value={{ closeMenu: () => {}, holdPanels: () => () => {}, mark, menu }}
    >
      {children}
    </ReadingViewSlotsContext>
  );
}

function renderPane({
  ask,
  atCommitEnd = () => {},
  createEditor,
  openTiming,
  seed = () => {},
  slots = false,
}: {
  ask: InboxRow;
  /** Reads the page at the end of each commit that draws the column: from its `Profiler`'s
   *  `onRender`, which React calls once every layout effect of that commit has run, so it reads
   *  what the browser paints for that commit, which it paints no sooner, while a passive effect
   *  can run after that paint. */
  atCommitEnd?: () => void;
  createEditor?: (inner: CreateEditor) => CreateEditor;
  /** The open of the question the column draws, where a press timed one. */
  openTiming?: InboxOpenTiming;
  seed?: (client: QueryClient) => void;
  slots?: boolean;
}) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  /** Each document the column opened a room for, in the order it opened them. */
  const opened: string[] = [];
  const runtime = {
    ...runtimeWith(fake, createEditor),
    loadTransport: async () => {
      const connect = await fake.runtime.loadTransport();
      return (artifactId: string, callbacks: Parameters<typeof connect>[1]) => {
        opened.push(artifactId);
        return connect(artifactId, callbacks);
      };
    },
  };
  const client = createQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(client);
  const answered: string[] = [];
  /** The commits that drew anything in the column. */
  const commits = { count: 0 };
  // Record the sets of pending ask IDs in the order each provider reports them.
  const snoozesOut: string[][] = [];
  const handOnsOut: string[][] = [];
  const recordOut = (out: ReadonlySet<string>) => {
    snoozesOut.push([...out]);
  };
  const recordHandOnsOut = (out: ReadonlySet<string>) => {
    handOnsOut.push([...out]);
  };
  const targets = slots
    ? {
        mark: globalThis.document.createElement("span"),
        menu: globalThis.document.createElement("div"),
      }
    : undefined;
  const tree = (row: InboxRow, open: InboxOpenTiming | undefined) => {
    const pane = (
      <Profiler
        id="reading-pane"
        onRender={() => {
          commits.count++;
          atCommitEnd();
        }}
      >
        <ReadingPane
          onAnswered={(id) => answered.push(id)}
          openTiming={open}
          row={{ ask: row, kind: "ask" }}
          viewer="alice"
        />
      </Profiler>
    );
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <AnswerWrites>
                <HandOnWrites onOut={recordHandOnsOut}>
                  <SnoozeWrites onOut={recordOut}>
                    {/* The head reads the Inbox's Assign to me state for the ask. */}
                    <AskAssignWritesProvider>
                      {targets === undefined ? (
                        pane
                      ) : (
                        <PhoneSlots slots={targets}>{pane}</PhoneSlots>
                      )}
                    </AskAssignWritesProvider>
                  </SnoozeWrites>
                </HandOnWrites>
              </AnswerWrites>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  const view = render(tree(ask, openTiming));
  return {
    answered,
    client,
    commits,
    handOnsOut,
    opened,
    /** Draws the column on `row`, under `open` where a press timed one. */
    rerender: (row: InboxRow, open = openTiming) => view.rerender(tree(row, open)),
    runtime: fake,
    snoozesOut,
    targets,
    view,
  };
}

function decisionAsk(overrides: Partial<InboxRow> = {}): InboxRow {
  return issueAsk({
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: "ship_it",
    question: "Ship behind a flag?",
    ...overrides,
  });
}

/** The approval request for `spec.md` at version 4; `approved` is the approval it follows, which
 *  a first request has none of, and `overrides` tells two requests on one document apart. */
function approvalAsk(
  approved?: NonNullable<InboxRow["approval"]>["approved"],
  overrides: Partial<InboxRow> = {}
): InboxRow {
  return issueAsk({
    approval: {
      approved,
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    kind: "approval",
    question: "Approve spec.md at version 4?",
    ...overrides,
  });
}

const EARLIER_APPROVAL = {
  at: "2026-10-01T00:00:00Z",
  by: { id: "alice", kind: "user" },
  carries_version: null,
  version: 3,
} satisfies NonNullable<NonNullable<InboxRow["approval"]>["approved"]>;

test("a decision block draws the document in pane mode, with Skip to the answer at the head", async () => {
  const { opened, runtime, view } = renderPane({
    ask: decisionAsk(),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(opened).toEqual(["artifact-1"]);
    runtime.sync();
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    // What `surface="pane"` means where the editor is built: no presence, and no edits.
    expect(runtime.editors[0]?.options).toMatchObject({ access: "read", awareness: null });
    expect(await screen.findByRole("button", { name: "Skip to the answer" })).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("a decision block's column marks the section from its heading down to the block", async () => {
  const { runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(
      '<h1 data-block-id="title">Plan</h1><h2 data-block-id="rollout">Rollout</h2>' +
        '<p data-block-id="context">How it goes out.</p>' +
        '<section data-block-id="ship_it">Ship behind a flag?</section>'
    ),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    expect(await screen.findByTestId("pane-section-bar")).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("a decision block before any heading sits in no section, so no bar is drawn", async () => {
  const { runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(SHIP_IT_BEFORE_ANY_HEADING),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    await waitFor(() =>
      expect(screen.getByTestId("inbox-pane")).toHaveTextContent("Ship behind a flag?")
    );
    expect(screen.queryByTestId("pane-section-bar")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an approval draws the latest version marked against the version it follows", async () => {
  await warmMarkdownRenderer();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe old note.\n";
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    createEditor: recordMarks(latest, drawn),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting", version: 3 },
          versions: [version(3), version(4)],
        }),
        { 3: baseline, 4: latest }
      ),
  });

  try {
    expect(await screen.findByRole("button", { name: "Approve" })).toBeDefined();
    expect(screen.getByRole("button", { name: "Request changes" })).toBeDefined();
    // The latest version, which is the version Approve approves.
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(drawn).toHaveLength(1));
    const marks = changeMarksAgainst(baselineOf(baseline), renderedDocument(latest));
    expect(marks.text.length).toBeGreaterThan(0);
    expect(drawn[0]).toEqual(marks);
  } finally {
    view.unmount();
  }
});

// A pod of the build before this one answers the baseline version with its markdown and no
// reading, for as long as a rollout takes, and the server builds no tree for an empty text at
// all. Read as a tree alone, such an answer left the approver with an unmarked document and a
// "Next change" control with nothing to step to: the text is the baseline either way.
test("an approval marks the version against a baseline answered with no reading", async () => {
  await warmMarkdownRenderer();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe old note.\n";
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    createEditor: recordMarks(latest, drawn, { paintMarks: true }),
    seed: (client) => {
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting", version: 3 },
          versions: [version(3), version(4)],
        }),
        { 4: latest }
      );
      client.setQueryData(
        ["artifact", "artifact-1", "version", 3],
        versionTextWithoutTree(3, baseline)
      );
    },
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(drawn).toHaveLength(1));
    const marks = changeMarksAgainst(baselineWithoutTree(baseline), renderedDocument(latest));
    expect(marks.text.length).toBeGreaterThan(0);
    expect(drawn[0]).toEqual(marks);
    // The marked blocks are what the head offers to step through.
    expect(await screen.findByRole("button", { name: "Next change" })).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("an approval of a document nobody has approved marks nothing and offers no Next change", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderPane({
    ask: approvalAsk(),
    createEditor: recordMarks(latest, drawn),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(screen.queryByText("Loading version…")).not.toBeInTheDocument());
    expect(drawn).toEqual([]);
    expect(screen.queryByRole("button", { name: "Next change" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// "Next change" steps the blocks the version marked. The marks are drawn only once the headless
// markdown engine has warmed; an engine that never warms, or one that refuses the baseline,
// leaves `changeMarksAgainst` marking nothing (`change-marks.ts`), and the button then had
// nothing to step and did nothing. These two rows pin the offer on the marks that were drawn
// rather than on a baseline that merely loaded.
test("an approval whose version drew marks offers Next change", async () => {
  await warmMarkdownRenderer();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    createEditor: recordMarks(latest, drawn, { paintMarks: true }),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting", version: 3 },
          versions: [version(3), version(4)],
        }),
        { 3: baseline, 4: latest }
      ),
  });

  try {
    expect(await screen.findByRole("button", { name: "Next change" })).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("an approval whose baseline loaded but whose marks never drew offers no Next change", async () => {
  await warmMarkdownRenderer();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    // The marks are computed and handed over, and nothing of them reaches the drawn document.
    createEditor: recordMarks(latest, drawn),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting", version: 3 },
          versions: [version(3), version(4)],
        }),
        { 3: baseline, 4: latest }
      ),
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(drawn).toHaveLength(1));
    expect(drawn[0]?.text.length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "Next change" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an approved document shows the approval it follows in place of the actions, and its version", async () => {
  await warmMarkdownRenderer();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    createEditor: recordMarks(latest, drawn),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "approved", version: 4 },
          versions: [version(3), version(4)],
        }),
        { 3: baseline, 4: latest }
      ),
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
    expect(screen.getByText(/Approved at version 3 on/)).toBeDefined();
  } finally {
    view.unmount();
  }
});

/** The issue's Verification document, beside its spec (`document()`). */
function verificationDocument(overrides: Partial<Artifact> = {}): Artifact {
  return document({
    id: "artifact-v",
    name: "verification.md",
    primary: false,
    ref_key: "CORE-1/verification-md",
    role: "verification",
    slug: "verification-md",
    ...overrides,
  });
}

/** The Verification document's new version moves the request from version 1 to version 2
 *  and stamps its revision. */
function twoDocumentApproval(
  approved?: NonNullable<InboxRow["approval"]>["approved"],
  specVersion = 4
): InboxRow {
  return approvalAsk(undefined, {
    approval: {
      approved,
      artifact_id: "artifact-1",
      documents: [
        {
          artifact_id: "artifact-1",
          name: "spec.md",
          requested_version: specVersion,
          version: specVersion,
        },
        { artifact_id: "artifact-v", name: "verification.md", requested_version: 1, version: 2 },
      ],
      name: "spec.md",
      requested_version: specVersion,
      version: specVersion,
    },
    edited_at: "2026-10-02T09:00:00Z",
    question: `Approve spec.md (version ${specVersion}) and verification.md (version 1)?`,
  });
}

/** The spec is approved and the Verification document is waiting at version 2. */
function seedTwoDocuments(client: QueryClient, specVersion = 4): void {
  seedDocument(
    client,
    document({
      approval: {
        carries_version: null,
        latest_version: specVersion,
        state: "approved",
        version: specVersion,
      },
      versions: [version(specVersion)],
    }),
    { [specVersion]: "# Spec\n\nThe spec.\n" }
  );
  seedDocument(
    client,
    verificationDocument({
      approval: { ask_id: "ask-1", carries_version: null, latest_version: 2, state: "awaiting" },
      versions: [version(1), version(2)],
    })
  );
}

function renderPhonePane(options: Omit<Parameters<typeof renderPane>[0], "slots">) {
  const pane = renderPane({ ...options, slots: true });
  if (pane.targets === undefined) throw new Error("the phone slots were not created");
  return { ...pane, ...pane.targets };
}

function phoneSpec(state: "approved" | "awaiting"): Artifact {
  return document({
    approval:
      state === "approved"
        ? { carries_version: null, latest_version: 4, state, version: 4 }
        : { carries_version: null, latest_version: 4, state },
    versions: [version(4)],
  });
}

function seedPhoneSpec(client: QueryClient, state: "approved" | "awaiting"): void {
  seedDocument(client, phoneSpec(state), { 3: "# Earlier spec\n", 4: "# Spec\n" });
}

function expectMore(
  menu: HTMLElement,
  { approve, earlier }: { approve: boolean; earlier: boolean }
) {
  expect(within(menu).queryAllByRole("button", { name: "Approve" })).toHaveLength(approve ? 1 : 0);
  expect(within(menu).queryAllByText(/^Approved at version 3 on/)).toHaveLength(earlier ? 1 : 0);
}

function expectApprovedSpecChip(container: HTMLElement, version = 4): void {
  const chip = within(container).getByRole("button", { name: `Approved v${version}` });
  expect(chip).toHaveAttribute("aria-haspopup", "dialog");
}

/** The box under the request's question and its replies that holds the request's state and the
 *  document (`FloorHeld`, `[data-approval-held]`). */
function approvalItem(): HTMLElement {
  const item = screen.getByTestId("inbox-pane").querySelector<HTMLElement>("[data-approval-held]");
  if (item === null) throw new Error("the question has no box under it");
  return item;
}

function expectNoApprovalState(container: HTMLElement): void {
  expect(container.querySelector("[data-request-awaits]")).toBeNull();
  expect(container.querySelector('button[aria-haspopup="dialog"]')).toBeNull();
}

function expectWaitingState(item: HTMLElement, label: string, readOut = label): HTMLElement {
  const pill = within(item).getByText(label);
  expect(pill).toHaveAttribute("data-request-awaits");
  expect(pill).toHaveAttribute("title", readOut);
  expect(pill.textContent).toBe(readOut);
  expect(item.querySelector('button[aria-haspopup="dialog"]')).toBeNull();
  return pill;
}

function expectUnknownSecondDocument(menu: HTMLElement): void {
  const list = within(menu).getByRole("list", { name: "Documents of this request" });
  expect(
    within(list)
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["spec.md v4 · Approved", "verification.md v2"]);
}

test("on a phone the item shows no approval state until its document is read", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifact.mockReturnValue(read.promise);
  const { mark, menu, view } = renderPhonePane({
    ask: approvalAsk(EARLIER_APPROVAL),
    seed: (client) => {
      client.setQueryData(["artifact", "artifact-1", "version", 3], versionText(3, "# Earlier"));
      client.setQueryData(["artifact", "artifact-1", "version", 4], versionText(4, "# Spec"));
    },
  });
  try {
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-1"));
    const item = approvalItem();
    expectNoApprovalState(item);
    expectNoApprovalState(mark);
    expectMore(menu, { approve: false, earlier: false });
    expect(within(menu).queryByRole("list", { name: "Documents of this request" })).toBeNull();
    expect(menu.querySelector('button[aria-haspopup="dialog"]')).toBeNull();
    await act(async () => read.resolve(phoneSpec("approved")));
    await within(item).findByRole("button", { name: "Approved v4" });
    expectNoApprovalState(mark);
  } finally {
    view.unmount();
    read.resolve(phoneSpec("approved"));
  }
});

test("on a phone the item of a one-document request shows a chip that opens the document's reviews", async () => {
  const { mark, menu, view } = renderPhonePane({
    ask: approvalAsk(EARLIER_APPROVAL),
    seed: (client) => {
      seedPhoneSpec(client, "awaiting");
      client.setQueryData(["artifact-reviews", "artifact-1"], []);
    },
  });
  try {
    expectMore(menu, { approve: true, earlier: false });
    const headerChip = within(menu).getByRole("button", { name: "Awaiting approval" });
    expect(headerChip).toHaveAttribute("aria-haspopup", "dialog");
    expect(headerChip).not.toHaveAttribute("title");
    const item = approvalItem();
    const chip = await within(item).findByRole("button", { name: "Awaiting approval" });
    expect(chip).toHaveAttribute("aria-haspopup", "dialog");
    expect(chip).not.toHaveAttribute("title");
    expect(item.querySelector("[data-request-awaits]")).toBeNull();
    expectNoApprovalState(mark);
    await userEvent.setup().click(chip);
    expect(screen.getByRole("dialog", { name: "Reviews" })).toHaveTextContent("No reviews yet.");
  } finally {
    view.unmount();
  }
});

test("on a phone the item of an approved one-document request shows its chip", async () => {
  const { mark, menu, view } = renderPhonePane({
    ask: approvalAsk(EARLIER_APPROVAL),
    seed: (client) => seedPhoneSpec(client, "approved"),
  });
  try {
    const item = approvalItem();
    await within(item).findByRole("button", { name: "Approved v4" });
    expectApprovedSpecChip(item);
    expectNoApprovalState(mark);
    expectMore(menu, { approve: false, earlier: true });
  } finally {
    view.unmount();
  }
});

test("on a phone the item shows no approval state while the second document is still being read", async () => {
  const read = Promise.withResolvers<Artifact>();
  const verification = verificationDocument({
    approval: { carries_version: null, latest_version: 2, state: "awaiting" },
    versions: [version(2)],
  });
  getArtifact.mockReturnValue(read.promise);
  const { mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(EARLIER_APPROVAL),
    seed: (client) => seedPhoneSpec(client, "approved"),
  });
  try {
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-v"));
    const item = approvalItem();
    await within(item).findByLabelText("Document version 4");
    expectUnknownSecondDocument(menu);
    expectNoApprovalState(item);
    expectNoApprovalState(mark);
    expectMore(menu, { approve: false, earlier: false });

    await act(async () => read.resolve(verification));
    await within(item).findByText("Verification v2");
    expectWaitingState(item, "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expectMore(menu, { approve: true, earlier: false });
    expectApprovedSpecChip(menu);
  } finally {
    view.unmount();
    read.resolve(verification);
  }
});

test("on a phone the item names the waiting lead document while the second is still being read", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifact.mockReturnValue(read.promise);
  const { mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(EARLIER_APPROVAL),
    seed: (client) => seedPhoneSpec(client, "awaiting"),
  });
  try {
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-v"));
    const item = approvalItem();
    await within(item).findByText("Spec v4");
    expectWaitingState(item, "Spec v4", "Spec v4 awaits you");
    expectNoApprovalState(mark);
    expectMore(menu, { approve: true, earlier: false });
  } finally {
    view.unmount();
    read.resolve(verificationDocument());
  }
});

test("on a phone the item shows Verification v2, not Approved, when the spec is approved at v1", async () => {
  const { mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(undefined, 1),
    seed: (client) => seedTwoDocuments(client, 1),
  });
  try {
    const item = approvalItem();
    expect(screen.getByTestId("pane-approval-question")).toHaveTextContent(
      "Approve spec.md (version 1) and verification.md (version 1)?"
    );
    const drawn = await within(item).findByLabelText("Document version 1");
    const pill = expectWaitingState(item, "Verification v2", "Verification v2 awaits you");
    expect(pill.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING).toBeGreaterThan(
      0
    );
    expect(item).not.toHaveTextContent("Approved");
    expectNoApprovalState(mark);
    expectMore(menu, { approve: true, earlier: false });
    expectApprovedSpecChip(menu, 1);
  } finally {
    view.unmount();
  }
});

test("on a phone the item counts the documents that wait", async () => {
  const { mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(EARLIER_APPROVAL),
    seed: (client) => {
      seedTwoDocuments(client);
      seedPhoneSpec(client, "awaiting");
    },
  });
  try {
    const item = approvalItem();
    await within(item).findByText("2 await you");
    expectWaitingState(item, "2 await you");
    expectNoApprovalState(mark);
    expectMore(menu, { approve: true, earlier: false });
  } finally {
    view.unmount();
  }
});

test("on a phone the item shows the lead chip when all documents are approved", async () => {
  const { mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(EARLIER_APPROVAL),
    seed: (client) => {
      seedPhoneSpec(client, "approved");
      seedDocument(
        client,
        verificationDocument({
          approval: { carries_version: null, latest_version: 2, state: "approved", version: 2 },
        })
      );
    },
  });
  try {
    const item = approvalItem();
    await within(item).findByRole("button", { name: "Approved v4" });
    expectApprovedSpecChip(item);
    expect(item.querySelector("[data-request-awaits]")).toBeNull();
    expectNoApprovalState(mark);
    expectMore(menu, { approve: false, earlier: true });
  } finally {
    view.unmount();
  }
});

test("on a phone the item shows no approval state when the second read fails, but More offers Approve", async () => {
  const quiet = quietConsoleError();
  getArtifact.mockRejectedValue(new Error("Verification could not be read"));
  const { client, mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(EARLIER_APPROVAL),
    seed: (client) => seedPhoneSpec(client, "approved"),
  });
  try {
    await waitFor(() =>
      expect(client.getQueryState(["artifact", "artifact-v"])?.status).toBe("error")
    );
    expectUnknownSecondDocument(menu);
    const item = approvalItem();
    await within(item).findByLabelText("Document version 4");
    expectNoApprovalState(item);
    expect(item).not.toHaveTextContent("Approved");
    expectNoApprovalState(mark);
    await within(menu).findByRole("button", { name: "Approve" });
    expectMore(menu, { approve: true, earlier: false });
  } finally {
    view.unmount();
    quiet.mockRestore();
  }
});

test("on a phone the item keeps its waiting state while an edited approval is read again", async () => {
  const refusal = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(refusal.promise);
  const spec = Promise.withResolvers<Artifact>();
  const verification = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation((id) =>
    id === "artifact-1" ? spec.promise : verification.promise
  );
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue(
    versionText(4, "# Spec")
  );
  const { client, mark, menu, view } = renderPhonePane({
    ask: twoDocumentApproval(),
    seed: seedTwoDocuments,
  });
  try {
    const item = approvalItem();
    await within(item).findByText("Verification v2");
    expectWaitingState(item, "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expectMore(menu, { approve: true, earlier: false });
    await userEvent.setup().click(within(menu).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      refusal.reject(new ApiError(409, { code: "ASK_EDITED", error: "Approval request edited" }));
    });
    const alert = await within(menu).findByRole("alert");
    expect(alert).toHaveTextContent(
      "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again."
    );
    for (const id of ["artifact-1", "artifact-v"]) {
      expect(getArtifact).toHaveBeenCalledWith(id);
      expect(client.getQueryState(["artifact", id])?.fetchStatus).toBe("fetching");
    }
    expectWaitingState(item, "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expectMore(menu, { approve: true, earlier: false });
  } finally {
    view.unmount();
    spec.resolve(phoneSpec("approved"));
    verification.resolve(verificationDocument());
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
  }
});

/** A press's open of the column's question, timed and watched as the Inbox page's. */
interface WatchedOpen {
  /** Catches the open's mark. */
  readonly mark: Mock<typeof rumMark>;
  readonly open: InboxOpenTiming;
  /** Hands the open's watch the paints it reads. */
  readonly paint: (entries: readonly Partial<ElementPaint>[]) => void;
  readonly restore: () => void;
}

/** A `WatchedOpen` whose page's Element Timing observer stands in (`elementTimingObserver`). */
function watchedOpen(): WatchedOpen {
  const url = location.href;
  const visibility = elementTimingObserver();
  visibility.observe("/", observeBrowserTimings);
  const rum = spyOnRum("changed");
  startBrowserVisit("/", "/", "inbox", undefined);
  const press = beginNamedPress("dispatch.inbox.open", {
    isTrusted: true,
    target: globalThis.document.body,
    timeStamp: performance.now(),
    type: "click",
  });
  if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
  return {
    mark: rum.mark,
    open: { canTimeRead: () => false, isCurrent: () => true, press, ready: 0 },
    paint: visibility.emit,
    restore() {
      identifyBrowserUser(undefined);
      history.replaceState(null, "", url);
      visibility.restore();
      rum.mockRestore();
    },
  };
}

/** The elements in the pane that `ask`'s open tagged, each laid out in view in the column with
 *  the body around it, once a real millisecond has passed since they were put in, so a paint
 *  dated now comes after their insertion. */
async function taggedInView(ask: InboxRow): Promise<HTMLElement[]> {
  const passed = Promise.withResolvers<void>();
  setTimeout(passed.resolve, 2);
  await passed.promise;
  screen.getByTestId("inbox-pane-scroller").getBoundingClientRect = () =>
    new DOMRect(0, 0, 400, 600);
  const tagged = [
    ...screen
      .getByTestId("inbox-pane")
      .querySelectorAll<HTMLElement>(`[elementtiming^="${inboxOpenPrefix("0", ask.id)}"]`),
  ];
  for (const element of tagged) {
    element.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
    const body = element.closest<HTMLElement>("[data-inbox-open-body]");
    if (body !== null) body.getBoundingClientRect = () => new DOMRect(0, 0, 200, 20);
  }
  return tagged;
}

/** The request's question drawn and tagged in the column. */
async function questionDrawn(ask: InboxRow): Promise<void> {
  await waitFor(() =>
    expect(
      screen
        .getByTestId("pane-approval-question")
        .querySelector(`[elementtiming^="${inboxOpenPrefix("0", ask.id)}"]`)
    ).not.toBeNull()
  );
}

/** That `watched`'s open was marked once, at `paintedAt`, by a paint of its result. The spy
 *  catches every mark of the page, so a press an earlier row left out can add one of its own. */
function expectMarkedAt(watched: WatchedOpen, paintedAt: number): void {
  const duration = paintedAt - watched.open.press.started;
  expect(
    watched.mark.mock.calls.filter(([name, context]) => {
      const fields: Readonly<Record<string, unknown>> = { ...context };
      return (
        name === "dispatch.inbox.open" &&
        fields.duration_ms === duration &&
        fields.render_source === "element"
      );
    })
  ).toHaveLength(1);
}

/** The spec's version texts the request's column reads. */
function seedSpecVersions(client: QueryClient): void {
  client.setQueryData(["artifact", "artifact-1", "version", 3], versionText(3, "# Earlier"));
  client.setQueryData(["artifact", "artifact-1", "version", 4], versionText(4, "# Spec"));
}

// A request whose documents all stand approved draws no Approve: its state is its documents'
// states, the document's chip and the approval it follows, all drawn from the reads the open
// waits for, after the question has painted.
test("an approval request whose documents all stand approved ends its open at the paint of its state, read after its question painted", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifact.mockReturnValue(read.promise);
  const ask = approvalAsk(EARLIER_APPROVAL);
  const watched = watchedOpen();
  const { view } = renderPane({ ask, openTiming: watched.open, seed: seedSpecVersions });
  // The open's watch reads the page's main region, which the pane's container stands for.
  view.container.id = "main-content";
  try {
    await questionDrawn(ask);
    const question = await taggedInView(ask);
    const questionPaints = question.map((element) => elementPaint(element, performance.now()));
    await act(async () => read.resolve(phoneSpec("approved")));
    await screen.findByRole("button", { name: "Approved v4" });
    await screen.findByText(/^Approved at version 3 on/);
    const state = (await taggedInView(ask)).filter((element) => !question.includes(element));
    act(() => watched.paint(questionPaints));
    expect(watched.mark).not.toHaveBeenCalled();
    const statePaintedAt = performance.now();
    act(() => watched.paint(state.map((element) => elementPaint(element, statePaintedAt))));
    expectMarkedAt(watched, statePaintedAt);
  } finally {
    view.unmount();
    watched.restore();
  }
});

test("an approval request whose second document's state is read after Approve painted ends its open at that state's paint", async () => {
  const spec = Promise.withResolvers<Artifact>();
  const verification = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation((id) =>
    id === "artifact-1" ? spec.promise : verification.promise
  );
  const ask = twoDocumentApproval();
  const watched = watchedOpen();
  const { view } = renderPane({ ask, openTiming: watched.open });
  view.container.id = "main-content";
  try {
    await questionDrawn(ask);
    await act(async () => spec.resolve(phoneSpec("awaiting")));
    await screen.findByRole("button", { name: "Approve" });
    const first = await taggedInView(ask);
    const firstPaints = first.map((element) => elementPaint(element, performance.now()));
    await act(async () =>
      verification.resolve(
        verificationDocument({
          approval: { carries_version: null, latest_version: 2, state: "approved", version: 2 },
          versions: [version(1), version(2)],
        })
      )
    );
    await waitFor(() =>
      expect(
        within(screen.getByRole("list", { name: "Documents of this request" }))
          .getAllByRole("listitem")
          .map((item) => item.textContent)
      ).toEqual(["spec.md v4 · Awaiting approval", "verification.md v2 · Approved"])
    );
    const late = (await taggedInView(ask)).filter((element) => !first.includes(element));
    act(() => watched.paint(firstPaints));
    expect(watched.mark).not.toHaveBeenCalled();
    const latePaintedAt = performance.now();
    act(() => watched.paint(late.map((element) => elementPaint(element, latePaintedAt))));
    expectMarkedAt(watched, latePaintedAt);
  } finally {
    view.unmount();
    watched.restore();
  }
});

// A phone's head stands in More, outside the column: the request's state is drawn under the
// replies, as part of the request's result.
test("on a phone an approval request's open ends at the paint of its state under the replies, read after its question painted", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifact.mockReturnValue(read.promise);
  const ask = approvalAsk(EARLIER_APPROVAL);
  const watched = watchedOpen();
  const { view } = renderPhonePane({ ask, openTiming: watched.open, seed: seedSpecVersions });
  view.container.id = "main-content";
  try {
    await questionDrawn(ask);
    const question = await taggedInView(ask);
    const questionPaints = question.map((element) => elementPaint(element, performance.now()));
    await act(async () => read.resolve(phoneSpec("approved")));
    await within(approvalItem()).findByRole("button", { name: "Approved v4" });
    const state = (await taggedInView(ask)).filter((element) => !question.includes(element));
    act(() => watched.paint(questionPaints));
    expect(watched.mark).not.toHaveBeenCalled();
    const statePaintedAt = performance.now();
    act(() => watched.paint(state.map((element) => elementPaint(element, statePaintedAt))));
    expectMarkedAt(watched, statePaintedAt);
  } finally {
    view.unmount();
    watched.restore();
  }
});

// The spec, the request's first document, stays approved while its Verification document waits.
test("an approval of two documents whose spec stays approved draws Approve", async () => {
  await warmMarkdownRenderer();
  const { view } = renderPane({ ask: twoDocumentApproval(), seed: seedTwoDocuments });

  try {
    // Approve first: a head that read the spec alone drew none for this request.
    expect(await screen.findByRole("button", { name: "Approve" })).toBeDefined();
    expect(screen.getAllByRole("button", { name: "Approve" })).toHaveLength(1);
    const documents = screen.getByRole("list", { name: "Documents of this request" });
    await waitFor(() =>
      expect(
        within(documents)
          .getAllByRole("listitem")
          .map((item) => item.textContent)
      ).toEqual(["spec.md v4 · Approved", "verification.md v2 · Awaiting approval"])
    );
  } finally {
    view.unmount();
  }
});

test("an approval request's documents read at its selection are the column's own queries: one request each, under the column's key and in its cache, joined by the column and drawn from their answers", async () => {
  await warmMarkdownRenderer();
  const ask = twoDocumentApproval();
  const ids = ["artifact-1", "artifact-v"];
  const reads = new Map<
    string,
    { resolve: (value: Artifact) => void; reject: (reason: Error) => void }
  >();
  getArtifact.mockImplementation((id) => {
    const read = Promise.withResolvers<Artifact>();
    reads.set(id, read);
    return read.promise;
  });
  let documents: (Artifact | undefined)[] = [];
  let sent: (Query | undefined)[] = [];
  const { client, view } = renderPane({
    ask,
    seed: (client) => {
      seedTwoDocuments(client);
      documents = ids.map((id) => client.getQueryData<Artifact>(["artifact", id]));
      for (const id of ids) client.removeQueries({ exact: true, queryKey: ["artifact", id] });
      startRequestDocumentReads(client, ask.approval);
      sent = ids.map((id) =>
        client.getQueryCache().find({ exact: true, queryKey: artifactQueryOptions(id).queryKey })
      );
    },
  });
  const cached = () =>
    ids.map((id) => client.getQueryCache().find({ exact: true, queryKey: ["artifact", id] }));
  try {
    expect(getArtifact.mock.calls, "the reads the selection sent").toEqual([
      ["artifact-1"],
      ["artifact-v"],
    ]);
    expect(sent.map((query) => query?.state.fetchStatus)).toEqual(["fetching", "fetching"]);
    const settings = (query: Query | undefined) => {
      const options = query?.options as QueryObserverOptions | undefined;
      return [options?.retry, options?.staleTime];
    };
    const options = sent.map(settings);
    await waitFor(() =>
      expect(cached().every((query) => (query?.getObserversCount() ?? 0) > 0)).toBe(true)
    );
    expect(
      cached().map((query, index) => query === sent[index]),
      "the column's queries, against those the selection's reads built"
    ).toEqual([true, true]);
    expect(cached().map(settings)).toEqual(options);
    expect(getArtifact, "the reads once the column joined them").toHaveBeenCalledTimes(2);
    await act(async () => {
      ids.forEach((id, index) => {
        const answer = documents[index];
        if (answer !== undefined) reads.get(id)?.resolve(answer);
      });
    });
    const list = await screen.findByRole("list", { name: "Documents of this request" });
    await waitFor(() =>
      expect(
        within(list)
          .getAllByRole("listitem")
          .map((item) => item.textContent)
      ).toEqual(["spec.md v4 · Approved", "verification.md v2 · Awaiting approval"])
    );
    expect(getArtifact, "the reads once their answers drew the request").toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    for (const read of reads.values()) read.reject(new Error("the row ended"));
  }
});

test("an approval of two documents answers the ask at the revision shown", async () => {
  await warmMarkdownRenderer();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  // The approval's refresh reads the open document's version again: it answers the seeded text.
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
  const ask = twoDocumentApproval();
  const { answered, client, view } = renderPane({ ask, seed: seedTwoDocuments });
  const invalidateQueries = spyOn(client, "invalidateQueries");

  try {
    const approve = await screen.findByRole("button", { name: "Approve" });
    await userEvent.setup().click(approve);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    // The request's own answer, as Dashboard sends it: one write for both documents, at the
    // revision the column drew, which a new version of either document would have moved.
    expect(answerAsk.mock.calls[0]?.[0]).toBe(ask.id);
    expect(answerAsk.mock.calls[0]?.[1]).toEqual({
      expected_edited_at: "2026-10-02T09:00:00Z",
      selected: ["Approve"],
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    // The refresh's reads land before the stubs go, so none reaches the network.
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const keys = invalidateQueries.mock.calls.map(([filters]) => filters?.queryKey);
    const expected = [
      myAsksKey,
      ["inbox"],
      ["asks", "CORE-1"],
      ["issue", "CORE-1"],
      ["issues"],
      ["artifacts", "CORE-1"],
      ["artifact", "artifact-1"],
      ["artifact", "artifact-v"],
      ["artifact-reviews", "artifact-1"],
      ["artifact-reviews", "artifact-v"],
    ];
    expect(keys).toHaveLength(expected.length);
    expect(keys).toEqual(expect.arrayContaining(expected));
  } finally {
    // The view goes before the stubs: a refresh it starts after `isFetching` read 0 then has no
    // observer to run for, where with the stubs gone first it read the version from the network.
    view.unmount();
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
    invalidateQueries.mockRestore();
  }
});

test("an Inbox approval refreshes the project document list and reference card", async () => {
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  // The approval's refresh reads the open document's version again: it answers the seeded text.
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
  const spec = document({
    approval: { carries_version: null, latest_version: 4, state: "approved", version: 4 },
    issue_key: null,
    ref_key: "CORE/spec",
    versions: [version(4)],
  });
  const verification = verificationDocument({
    approval: { ask_id: "ask-1", carries_version: null, latest_version: 2, state: "awaiting" },
    issue_key: null,
    ref_key: "CORE/verification-md",
    versions: [version(1), version(2)],
  });
  const ask = {
    ...twoDocumentApproval(),
    artifact_id: spec.id,
    document: { name: spec.name, project: spec.project, slug: spec.slug },
    issue: undefined,
    issue_key: null,
  };
  const projectList = ["project", spec.project, "artifacts"];
  const referenceCard = ["artifact-ref", spec.ref_key];
  const { answered, client, view } = renderPane({
    ask,
    seed: (client) => {
      seedDocument(client, spec, { 4: "# Spec\n\nThe spec.\n" });
      seedDocument(client, verification);
      client.setQueryData(projectList, [spec, verification]);
      client.setQueryData(referenceCard, spec);
    },
  });
  const invalidateQueries = spyOn(client, "invalidateQueries");

  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answered).toEqual([ask.id]));
    // The refresh's reads land before the stubs go, so none reaches the network.
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect({
      projectList: client.getQueryState(projectList)?.isInvalidated,
      referenceCard: client.getQueryState(referenceCard)?.isInvalidated,
    }).toEqual({ projectList: true, referenceCard: true });
    const keys = invalidateQueries.mock.calls.map(([filters]) => filters?.queryKey);
    const expected = [
      myAsksKey,
      ["inbox"],
      ["projects"],
      projectList,
      referenceCard,
      ["artifact-ref", verification.ref_key],
      ["artifact", spec.id],
      ["artifact", verification.id],
      ["artifact-reviews", spec.id],
      ["artifact-reviews", verification.id],
    ];
    expect(keys).toHaveLength(expected.length);
    expect(keys).toEqual(expect.arrayContaining(expected));
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
    invalidateQueries.mockRestore();
  }
});

test("a form refusal is shown once when the lead document has an older copy of the request", async () => {
  const words = "Verification is missing a check for the approval rule.";
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(409, { code: "SPEC_FORM", error: words })
  );
  const ask = twoDocumentApproval();
  const { view } = renderPane({
    ask,
    seed: (client) => {
      seedTwoDocuments(client);
      seedDocument(
        client,
        document({
          approval: {
            ask_id: ask.id,
            carries_version: null,
            documents: [
              { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
              {
                artifact_id: "artifact-v",
                name: "verification.md",
                requested_version: 1,
                version: 1,
              },
            ],
            latest_version: 4,
            state: "awaiting",
          },
          versions: [version(4)],
        }),
        { 4: "# Spec\n\nThe spec.\n" }
      );
    },
  });

  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(words);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a stopped approval says it may have been recorded", async () => {
  const answerAsk = answerAskAnswers().mockRejectedValue(new SendStoppedError());
  const { view } = renderPane({ ask: twoDocumentApproval(), seed: seedTwoDocuments });

  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Approve" }));
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed your approval: it may have been recorded. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be recorded twice."
    );
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(screen.queryByText("Could not send your approval.")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a same-tick double click on Approve sends only one answer", async () => {
  const answer = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(answer.promise);
  // The approval's refresh reads the open document's version again: it answers the seeded text.
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
  const ask = twoDocumentApproval();
  const { answered, client, view } = renderPane({ ask, seed: seedTwoDocuments });

  try {
    const approve = await screen.findByRole("button", { name: "Approve" });
    await act(async () => {
      approve.click();
      approve.click();
    });
    await act(async () => answer.resolve({} as Ask));
    await waitFor(() => expect(answered).toContain(ask.id));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(answerAsk).toHaveBeenCalledTimes(1);
    // The approval's refresh reads the open document's version again some time after the answer
    // lands; the row waits for that read and for every read to settle before the stubs go, so
    // none reaches the network.
    await waitFor(() => expect(getArtifactVersion).toHaveBeenCalled());
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    view.unmount();
    answer.resolve({} as Ask);
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
  }
});

test("a whole-request approval stays pending when the reader leaves its pane and comes back", async () => {
  const answer = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(answer.promise);
  const ask = twoDocumentApproval();
  const next = approvalAsk(undefined, SECOND_REQUEST);
  const { answered, client, rerender, view } = renderPane({
    ask,
    seed: (client) => {
      seedTwoDocuments(client);
      client.setQueryData(["inbox"], [ask, next]);
    },
  });

  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(client.getQueryData<InboxRow[]>(["inbox"])).toEqual([next]);

    rerender(next);
    expect(screen.queryByRole("button", { name: "Approving…" })).not.toBeInTheDocument();
    rerender(ask);
    expect(await screen.findByRole("button", { name: "Approving…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await act(async () => {
      answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "Not a reviewer." }));
    });
    expect(await screen.findByRole("alert")).toHaveTextContent("Not a reviewer.");
    expect(client.getQueryData<InboxRow[]>(["inbox"])).toEqual([ask, next]);
    expect(answered).toEqual([]);
  } finally {
    view.unmount();
    answer.resolve(ask);
    answerAsk.mockRestore();
  }
});

test("an approval draws the request's own question above the document, inside the scroller", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const { view } = renderPane({
    ask: approvalAsk(),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });

  try {
    // The block is drawn before the document's own reads land, so it is on screen beside the
    // skeleton as well as beside the version.
    const block = await screen.findByTestId("pane-approval-question");
    expect(block).toHaveTextContent("Approve spec.md at version 4?");
    const drawn = await screen.findByLabelText("Document version 4");
    expect(block.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING).toBeGreaterThan(
      0
    );
    // Inside the one scroller, so the document holds the whole column again once the reader
    // has scrolled past the question.
    expect(screen.getByTestId("inbox-pane-scroller").contains(block)).toBe(true);
  } finally {
    view.unmount();
  }
});

/** A reply on the approval request's own ask, as the Inbox row's thread carries it. */
function approvalReply(id: string, author: InboxRow["author"], body: string, at: string) {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: "ask-a",
    author,
    body,
    created_at: at,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

const PERSON_REPLY = "Does the canary hold the old flag for a day?";
const AGENT_REPLY = "It does: the flag stays on until the canary has run a full day.";

test("an approval draws the replies on its ask from the row's own thread, with its reply box and no read of its own", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  // The row carries the ask's thread, as the Inbox's one list read hydrates every row's: the
  // column draws it from there, and a read of the ask's thread is a request it never makes.
  const getAsk = spyOn(api, "getAsk").mockRejectedValue(new Error("the column read the thread"));
  const row = approvalAsk();
  const { view } = renderPane({
    ask: {
      ...row,
      thread: {
        ...row.thread,
        replies: [
          approvalReply(
            "reply-person",
            { id: "bob", kind: "user" },
            PERSON_REPLY,
            "2026-09-11T01:00:00Z"
          ),
          approvalReply(
            "reply-agent",
            { id: "session-1", kind: "session" },
            AGENT_REPLY,
            "2026-09-11T02:00:00Z"
          ),
        ],
      },
    },
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });

  try {
    const question = await screen.findByTestId("pane-approval-question");
    const thread = await screen.findByTestId("thread-ask-a");
    expect(await within(thread).findByText(PERSON_REPLY)).toBeDefined();
    expect(await within(thread).findByText(AGENT_REPLY)).toBeDefined();
    // The box a reply is written in, with the button that sends it, under the replies.
    expect(within(thread).getByRole("textbox", { name: "Reply" })).toBeDefined();
    expect(within(thread).getByRole("button", { name: "Reply" })).toBeDefined();
    // Under the question, and above the version the request asks about, in the one scroller.
    expect(
      question.compareDocumentPosition(thread) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeGreaterThan(0);
    const drawn = await screen.findByLabelText("Document version 4");
    expect(
      thread.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeGreaterThan(0);
    expect(screen.getByTestId("inbox-pane-scroller").contains(thread)).toBe(true);
    // The question is the column's own block, and the card's parts draw it nowhere else.
    expect(screen.getAllByText("Approve spec.md at version 4?")).toHaveLength(1);
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("an approval that falls back to the card draws the question once, as the card's own", async () => {
  // The question is Markdown (`MarkdownBody`), empty until the lazy Markdown engine loads.
  await warmMarkdownRenderer();
  const { view } = renderPane({ ask: approvalAsk() });

  try {
    // `getArtifact` is refused by default, so the column never reads a version to show.
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(screen.queryByTestId("pane-approval-question")).not.toBeInTheDocument();
    expect(screen.getAllByText("Approve spec.md at version 4?")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// The one scroller is the column's, not the row's: it outlives every question the reader steps
// through. These four rows pin where an approval request leaves it.

const SECOND_REQUEST: Partial<InboxRow> = {
  id: "ask-b",
  question: "Approve spec.md at version 4, after the rewrite?",
};

test("a second approval request opens the column at its own start, wherever the first was left", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  // Both requests are about this one document at this one version, so the column keeps the
  // version it drew and only the question above it changes.
  const { rerender, view } = renderPane({
    ask: approvalAsk(),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");
    // Where this reader read down to, which the next question would otherwise open at.
    scroller.scrollTop = 240;
    expect(scroller.scrollTop).toBe(240);

    rerender(approvalAsk(undefined, SECOND_REQUEST));

    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    expect(await screen.findByTestId("pane-approval-question")).toHaveTextContent(
      "Approve spec.md at version 4, after the rewrite?"
    );
    // The same element throughout: the column was scrolled, not rebuilt.
    expect(screen.getByTestId("inbox-pane-scroller")).toBe(scroller);
  } finally {
    view.unmount();
  }
});

// The start is written in the commit that draws the next request's version, so the browser never
// paints that version at the offset the first request left: what Chromium paints out of view, it
// times as painted out of view.
test("a second approval request's column is at its start in the commit that draws it, before the browser paints it", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  /** Where the column stood at the end of each commit that drew the second request. */
  const painted: number[] = [];
  const { rerender, view } = renderPane({
    ask: approvalAsk(),
    atCommitEnd: () => {
      const question = globalThis.document.querySelector('[data-testid="pane-approval-question"]');
      const scroller = globalThis.document.querySelector('[data-testid="inbox-pane-scroller"]');
      if (question?.getAttribute("data-inbox-approval-question") === SECOND_REQUEST.id) {
        painted.push(scroller?.scrollTop ?? Number.NaN);
      }
    },
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });
  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    screen.getByTestId("inbox-pane-scroller").scrollTop = 240;

    rerender(approvalAsk(undefined, SECOND_REQUEST));

    await waitFor(() => expect(painted.length).toBeGreaterThan(0));
    expect(painted[0]).toBe(0);
  } finally {
    view.unmount();
  }
});

/** A request on a document this harness cannot read, so the column falls back to its card and
 *  writes nothing: what the reader steps through on the way back to the first request. */
const UNREADABLE_REQUEST: Partial<InboxRow> = {
  approval: {
    approved: undefined,
    artifact_id: "artifact-2",
    documents: null,
    name: "runbook.md",
    requested_version: 1,
    version: 1,
  },
  approval_artifact: { name: "runbook.md", primary: false, project: "CORE", slug: "runbook" },
  id: "ask-b",
  question: "Approve runbook.md at version 1?",
};

test("a request the reader comes back to opens at the start of the column again", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const first = approvalAsk();
  const { rerender, view } = renderPane({
    ask: first,
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");

    // A request between the two that the column cannot draw: it falls back to the card and
    // writes nothing, and the reader reads down that card.
    rerender(approvalAsk(undefined, UNREADABLE_REQUEST));
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    scroller.scrollTop = 240;

    // The first request again is a request the pane shows anew, so its version is drawn from
    // the start of the column rather than at the offset the card between them left.
    rerender(first);
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    expect(screen.getByTestId("inbox-pane-scroller")).toBe(scroller);
  } finally {
    view.unmount();
  }
});

test("a later version of the document under approval leaves the column where the reader is", async () => {
  await warmMarkdownRenderer();
  const four = "# Plan\n\nThe plan ships behind a canary today.\n";
  const five = "# Plan\n\nThe plan ships behind a canary today, and the flag is gone.\n";
  // The version read is answered here rather than seeded, so version 5 is pending for a render
  // and the request's own answer goes and lands again, which is what moves the write's key.
  const landing = Promise.withResolvers<void>();
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => {
      if (number === 5) {
        await landing.promise;
      }
      return versionText(number, number === 5 ? five : four);
    }
  );
  const { client, view } = renderPane({
    ask: approvalAsk(),
    seed: (seeded) =>
      seedDocument(
        seeded,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        })
      ),
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
    // Where this reader has read down to in the version the request is about.
    scroller.scrollTop = 240;

    // A new version of the document under approval: the version read moves to another key, so
    // its answer is undefined for a render and lands again, for the one request. The column is
    // written when the request changes and not when the version does (R2), so it is written
    // once and the reader keeps the text they were on.
    act(() => {
      client.setQueryData(
        ["artifact", "artifact-1"],
        document({
          approval: { carries_version: null, latest_version: 5, state: "awaiting" },
          versions: [version(4), version(5)],
        })
      );
    });
    landing.resolve();

    expect(await screen.findByLabelText("Document version 5")).toBeDefined();
    expect(scroller.scrollTop).toBe(240);
    // The same element throughout: nothing rebuilt the column under the reader.
    expect(screen.getByTestId("inbox-pane-scroller")).toBe(scroller);
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("an approval on a document that cannot be read leaves the column where the reader left it", async () => {
  // `getArtifact` is refused by default, so the column reads no version and falls back to the
  // card: there is no version drawn to put the reader at the start of.
  const { rerender, view } = renderPane({ ask: approvalAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;

    rerender(approvalAsk(undefined, SECOND_REQUEST));

    await screen.findByText("Approve spec.md at version 4, after the rewrite?");
    expect(scroller.scrollTop).toBe(240);
  } finally {
    view.unmount();
  }
});

test("an approval whose document read fails and then lands holds the box it then draws", async () => {
  // `getArtifact` is refused by default, so the column first falls back to the card and draws no
  // box under the question; the box mounts only when the document lands on a later read.
  const resizing = installResizeObserver();
  let client: QueryClient | undefined;
  const { view } = renderPane({
    ask: approvalAsk(),
    seed: (seeded) => {
      client = seeded;
    },
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    const landing = client;
    if (landing === undefined) throw new Error("renderPane seeded no query client");
    act(() =>
      seedDocument(
        landing,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: "# Plan\n\nThe plan ships behind a canary today.\n" }
      )
    );
    const box = await waitFor(() => {
      const held = screen.getByTestId("inbox-pane").querySelector("[data-approval-held]");
      if (held === null) throw new Error("the question has no box under it");
      return held;
    });
    // The replies and their reply box stand between the question and the held box, outside it.
    const under = screen.getByTestId("pane-approval-question").nextElementSibling;
    expect(under).not.toBe(box);
    expect(under?.contains(await screen.findByRole("textbox", { name: "Reply" }))).toBe(true);
    await waitFor(() =>
      expect(resizing.observed().some((watched) => box.contains(watched))).toBe(true)
    );
  } finally {
    view.unmount();
    resizing.restore();
  }
});

test("an approval's floor rises inside its observer's notification and comes down only on the next frame", async () => {
  // A floor raised to what the block draws changes no size, so it lands at once, before anything
  // can lay out a shorter box. A floor lowered after a width the reader set shrinks the box,
  // which can take the column's scrollbar away and widen the watched block; written inside the
  // notification, that can end the browser's observer loop with an error on the window. The
  // browser layers run with scrollbars that take no room, so this row holds the timing itself:
  // it says what the block draws, and it holds the frames the pane asks for until it lets them go.
  const resizing = installResizeObserver();
  const { view } = renderPane({
    ask: approvalAsk(),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: "# Plan\n\nThe plan ships behind a canary today.\n" }
      ),
  });
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const requestFrame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    nextFrame += 1;
    frames.set(nextFrame, callback);
    return nextFrame;
  });
  const cancelFrame = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });

  try {
    const box = await waitFor(() => {
      const held = screen
        .getByTestId("inbox-pane")
        .querySelector<HTMLElement>("[data-approval-held]");
      if (held === null) throw new Error("the question has no box under it");
      return held;
    });
    const drawn = box.firstElementChild;
    if (drawn === null) throw new Error("the box holds no block");
    await waitFor(() => expect(resizing.observed()).toContain(drawn));
    let size = new DOMRect(0, 0, 300, 500);
    spyOn(drawn, "getBoundingClientRect").mockImplementation(() => size);

    resizing.resize(drawn);
    expect(box.style.minHeight).toBe("500px");

    // The reader widens the column: the block draws shorter at the new width.
    size = new DOMRect(0, 0, 400, 200);
    resizing.resize(drawn);
    await Promise.resolve();
    expect(box.style.minHeight).toBe("500px");
    // A newer reading before the frame replaces the lowering it had asked for.
    size = new DOMRect(0, 0, 400, 260);
    resizing.resize(drawn);
    await Promise.resolve();
    expect(box.style.minHeight).toBe("500px");
    expect(frames.size).toBe(1);

    act(() => {
      for (const callback of [...frames.values()]) callback(0);
      frames.clear();
    });
    expect(box.style.minHeight).toBe("260px");
  } finally {
    view.unmount();
    requestFrame.mockRestore();
    cancelFrame.mockRestore();
    resizing.restore();
  }
});

test("an approval whose version cannot be read leaves the column where the reader left it", async () => {
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(
    new Error("VERSION_UNREADABLE")
  );
  // The document reads, and the version it names does not: nothing is seeded under the version
  // key, so both readers of it take the refusal.
  const { rerender, view } = renderPane({
    ask: approvalAsk(),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        })
      ),
  });

  try {
    expect(await screen.findByText("Could not load this document version.")).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;

    rerender(approvalAsk(undefined, SECOND_REQUEST));

    await screen.findByText("Approve spec.md at version 4, after the rewrite?");
    expect(scroller.scrollTop).toBe(240);
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

/** The version text the read answers with, as the server answers it: the markdown and the
 *  reading the server made of it, which is what the version view draws rather than parsing the
 *  markdown again. The page's own reading of that text is the same document, so a row that
 *  needs no reading of its own takes this one. */
function versionText(number: number, markdown: string): ArtifactVersionText {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-10-02T00:00:00Z",
    markdown,
    markdown_tree: treeOf(markdown),
    named: false,
    number,
    summary: null,
  };
}

/** The same answer from a pod of the build before this one: the version's markdown, and no
 *  reading of it at all. The server leaves `markdown_tree` out for a caller it does not read
 *  trees for and for a text it builds none of (`text_trees.go`), so a reader on either side of
 *  a rollout can be answered this way. */
function versionTextWithoutTree(number: number, markdown: string): ArtifactVersionText {
  return { ...versionText(number, markdown), markdown_tree: undefined };
}

/** An approval request whose version read is held, so a row decides when the column can be
 *  written: the question is drawn from the first frame, and the document settles and its own
 *  reads land before the version does. */
async function openingApproval(landing: Promise<void>) {
  // The version's reading (`treeOf`) throws until the lazy Markdown engine loads.
  await warmMarkdownRenderer();
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(async () => {
    await landing;
    return versionText(4, "# Plan\n\nThe plan ships behind a canary today.\n");
  });
  const pane = renderPane({
    ask: approvalAsk(),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        })
      ),
  });
  return { ...pane, getArtifactVersion };
}

test("an approval request the reader scrolls while it opens keeps the place they moved to", async () => {
  const landing = Promise.withResolvers<void>();
  const { getArtifactVersion, view } = await openingApproval(landing.promise);

  try {
    // The request's own question stands while the version is read, so there is text to scroll.
    expect(await screen.findByTestId("pane-approval-question")).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;
    // The reader's own wheel in the column, dispatched rather than driven: user-event has no
    // form for a wheel, and what the hold reads is the event reaching the column.
    scroller.dispatchEvent(new Event("wheel", { bubbles: true }));

    landing.resolve();
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    expect(scroller.scrollTop).toBe(240);
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("an approval request nobody has scrolled opens at the start of the column", async () => {
  const landing = Promise.withResolvers<void>();
  const { getArtifactVersion, view } = await openingApproval(landing.promise);

  try {
    expect(await screen.findByTestId("pane-approval-question")).toBeDefined();
    const scroller = screen.getByTestId("inbox-pane-scroller");
    scroller.scrollTop = 240;

    landing.resolve();
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(scroller.scrollTop).toBe(0));
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("an approval draws the ask card of a question block in the version it shows", async () => {
  await warmMarkdownRenderer();
  const latest = '# Plan\n\n:::ask{urgency="high"}\nShip behind a flag?\n:::\n';
  const { view } = renderPane({
    ask: approvalAsk(),
    createEditor: drawAskBlock(latest),
    seed: (client) =>
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      ),
  });

  try {
    const drawn = await screen.findByLabelText("Document version 4");
    // The card the block's own node view hosts, drawn as a stored version draws it: the urgency
    // the block carries, with no composer under it.
    expect(await within(drawn).findByText("Decision")).toBeDefined();
    expect(drawn.querySelector('[data-dispatch-ask-pill="high"]')).not.toBeNull();
  } finally {
    view.unmount();
  }
});

// A version this build writes of an answered ask keeps on the block's opening line its state and
// who answered it when, and never the words or the options chosen (the server's `keptAskState`).
// The approver reads the decided ask in the pane before approving, so the card draws the answer
// from the server's read of the ask, as the document page's version view does
// (`ProofDocument.decisions.test.tsx`, "a saved version of an answered ask draws who answered and
// the answer"). A line elsewhere in the version that quotes the block's opener in fenced code is
// the document's own text, not a record of the answer, and changes nothing of that.
const answeredVersion =
  '# Plan\n\n:::ask{#b-1 urgency="high" multiple="false" state="answered" answered_by="bob" answered_at="2026-11-16T09:00:00Z"}\nShould we ship?\n\n- Ship: Release it\n- Hold\n:::\n';
test.each([
  { markdown: answeredVersion, suffix: "" },
  {
    markdown: `${answeredVersion}\nAn opener, quoted:\n\n\`\`\`\n:::ask{#b-1 state="open"}\n\`\`\`\n`,
    suffix: ", beside a fenced code block that quotes its opener",
  },
])(
  "an approval draws the answer of an answered ask in a version this build wrote$suffix",
  async ({ markdown: latest }) => {
    await warmMarkdownRenderer();
    const answered: Ask = {
      anchor: null,
      answer: {
        at: "2026-11-16T09:00:00Z",
        selected: ["Ship"],
        text: "Ship on Friday.",
        user: "bob",
      },
      author: {
        id: "01a086ad",
        kind: "session",
        origin: { session_title: "Architect for CORE-1" },
      },
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
      block_id: "b-1",
      created_at: "2026-11-16T08:00:00Z",
      edited_at: null,
      id: "ask-b-1",
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
      question: "Should we ship?",
      state: "answered",
      urgency: "high",
    };
    // The server's read of the ask, cached under the document page's keys and answered by the
    // network too, whichever of the owner's reads the pane takes it from.
    const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([
      { ...answered, last_reply: null },
    ]);
    const listArtifactAsks = spyOn(api, "listArtifactAsks").mockResolvedValue([answered]);
    const { view } = renderPane({
      ask: approvalAsk(),
      createEditor: drawAskBlock(latest, {
        answered_at: "2026-11-16T09:00:00Z",
        answered_by: "bob",
        state: "answered",
      }),
      seed: (client) => {
        seedDocument(
          client,
          document({
            approval: { carries_version: null, latest_version: 4, state: "awaiting" },
            versions: [version(4)],
          }),
          { 4: latest }
        );
        client.setQueryData(["asks", "CORE-1"], [answered]);
        client.setQueryData(["artifact", "artifact-1", "asks"], [answered]);
      },
    });

    try {
      const drawn = await screen.findByLabelText("Document version 4");
      expect(await within(drawn).findByText("Answered by bob")).toBeDefined();
      await waitFor(() =>
        expect(drawn.querySelector("[data-dispatch-ask-answer]")?.textContent).toBe(
          "Ship on Friday."
        )
      );
    } finally {
      view.unmount();
      listIssueAsks.mockRestore();
      listArtifactAsks.mockRestore();
    }
  }
);

// The same version as the row above, answered the way a pod of the build before this one
// answers it: its markdown, and no reading. The column draws it by parsing that text
// (`VersionView`), and the question block in it is hosted and carded as it is for a drawn
// reading, so an approver mid-rollout reads the decision rather than a message about a document
// the answer carried.
test("an approval draws the ask card of a version answered with no reading", async () => {
  await warmMarkdownRenderer();
  const latest = '# Plan\n\n:::ask{urgency="high"}\nShip behind a flag?\n:::\n';
  const { view } = renderPane({
    ask: approvalAsk(),
    createEditor: drawAskBlock(latest),
    seed: (client) => {
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        })
      );
      client.setQueryData(
        ["artifact", "artifact-1", "version", 4],
        versionTextWithoutTree(4, latest)
      );
    },
  });

  try {
    const drawn = await screen.findByLabelText("Document version 4");
    expect(await within(drawn).findByText("Decision")).toBeDefined();
    expect(drawn.querySelector('[data-dispatch-ask-pill="high"]')).not.toBeNull();
    expect(screen.queryByText("Could not load this document version.")).toBeNull();
  } finally {
    view.unmount();
  }
});

// The pane reads the server's read of a version's asks, the owner's asks and the live text, only
// for a version that holds an ask block, by the server's test of a text (pmdoc.HoldsWaitingOpener,
// which looks for the opener mark of each type that waits on a person): it holds `:ask{` under the
// shipped manifest. A plan document's version holds `:::plan_task{`, whose `ask{` opens no ask
// block, so an approval of one starts neither read.
test("an approval of a plan document's version starts neither the owner's asks read nor the live text read", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\n:::plan_task{#t1}\nRead the version.\n:::\n";
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const { view } = renderPane({
    ask: approvalAsk(),
    seed: (client) => {
      seedDocument(
        client,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          versions: [version(4)],
        }),
        { 4: latest }
      );
      // Neither read is answered from the cache, so one that starts reaches the network, where
      // the spies see it.
      client.removeQueries({ exact: true, queryKey: ["asks", "CORE-1"] });
      client.removeQueries({ exact: true, queryKey: ["artifact", "artifact-1", "text"] });
    },
  });

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    expect(listIssueAsks).not.toHaveBeenCalled();
    expect(getArtifactText).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listIssueAsks.mockRestore();
  }
});

test("an anchored question is today's card", async () => {
  const { opened, view } = renderPane({
    ask: issueAsk({
      anchor: {
        artifact_id: "artifact-1",
        block_id: "ship_it",
        mark_id: "mark-1",
        orphaned: false,
        quote: "behind a flag",
        version: 4,
      },
      anchor_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    }),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(opened).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a question in no document is today's card", async () => {
  const { opened, view } = renderPane({ ask: issueAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(opened).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("the head's Snooze writes through the list's snooze writes, so the list keeps the row the column is on", async () => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<AskSnooze>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => held.promise);
  const { snoozesOut, view } = renderPane({ ask: issueAsk() });

  try {
    const snooze = await screen.findByLabelText("Snooze CORE-1: Which approach?");
    await pickIn(user, () => snooze, "Tomorrow");
    // The optimistic snooze folds the row into Snoozed and the column follows the list, so the
    // head goes with the row it wrote about. The list holds the write, and keeps the row while
    // the write is out.
    await waitFor(() => expect(snoozesOut.at(-1)).toEqual(["ask-a"]));
  } finally {
    held.resolve({ snoozed_until: "2026-10-31T09:00:00Z" });
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

test("the column's card hands on through the list's hand-on writes, so the list keeps the row the column is on", async () => {
  const user = userEvent.setup();
  // Handed to alice on an issue bob holds, so handing it back to bob takes it out of her list.
  const row = issueAsk({
    asked_of: "alice",
    issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
  });
  const held = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns().mockImplementation(() => held.promise);
  // The picker reads the people as it opens, bob among them.
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const { handOnsOut, view } = renderPane({ ask: row });

  try {
    // The card's menu holds Hand this question to…, which opens the people picker.
    await user.click(await screen.findByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Hand this question to…" }));
    const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
    await user.click(await within(picker).findByRole("button", { name: /^bob/ }));
    await waitFor(() => expect(handAskTo).toHaveBeenCalled());
    // The control sits in the card, not in the head, so the write reaches the list through the
    // context the Inbox provides rather than through a prop of this column's: the optimistic
    // `waiting_on_person` takes the row out of that list as the write starts, and the list
    // holds the write, and keeps the row while it is out.
    await waitFor(() => expect(handOnsOut.at(-1)).toEqual(["ask-a"]));
  } finally {
    held.resolve({ ...row, asked_of: null, waiting_on_person: "bob" });
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
  }
});

test("a project document's head names the project and the document, and opens it at the section", async () => {
  const { runtime, view } = renderPane({
    ask: decisionAsk({
      document: { name: "Design notes", project: "CORE", slug: "design-notes" },
      issue: undefined,
      issue_key: null,
    }),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) =>
      seedDocument(
        client,
        document({ issue_key: null, name: "Design notes", primary: false, slug: "design-notes" })
      ),
  });

  try {
    expect(await screen.findByText("CORE · Design notes")).toBeDefined();
    // Neither applies to a project document: it has no priority and nobody is assigned to it.
    expect(screen.queryByRole("button", { name: /^Priority of / })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Assign / })).not.toBeInTheDocument();
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await waitFor(() =>
      expect(screen.getByRole("link", { name: "Open page" })).toHaveAttribute(
        "href",
        "/projects/CORE/documents/design-notes#b-rollout"
      )
    );
  } finally {
    view.unmount();
  }
});

// ---------------------------------------------------------------------------------------------
// Where the head's Open page goes: one row for each kind of question the column draws, and for
// each kind of Reply thread.
// ---------------------------------------------------------------------------------------------

/** The head's **Open page**, in the column. */
function openPage(): HTMLElement {
  return within(screen.getByTestId("inbox-pane")).getByRole("link", { name: "Open page" });
}

/** `talk.md` as an ask row names the document its quote or its approval is of. */
const TALK_NAMED: AskAnchorArtifact = {
  name: "talk.md",
  primary: false,
  project: "CORE",
  slug: "talk-md",
};

/** The project document `design-notes` as an ask row names it. */
const DESIGN_NOTES_NAMED: AskAnchorArtifact = {
  name: "Design notes",
  primary: false,
  project: "CORE",
  slug: "design-notes",
};

/** A question in the project document `design-notes`: it has no issue, and `askIssueKey` reads
 *  `issue` before `issue_key`, so both go. */
const IN_DESIGN_NOTES: Partial<InboxRow> = {
  document: { name: "Design notes", project: "CORE", slug: "design-notes" },
  issue: undefined,
  issue_key: null,
};

/** The decision block `ship_it` in `talk.md`. */
function talkDecisionAsk(): InboxRow {
  return decisionAsk({ block_artifact: { id: "artifact-2", primary: false, slug: "talk-md" } });
}

/** An approval request for the document `artifactId` at version 4: `approval` and
 *  `approval_artifact` name the same document, as the server sends them. */
function documentApprovalAsk(
  artifactId: string,
  named: AskAnchorArtifact,
  overrides: Partial<InboxRow> = {}
): InboxRow {
  return approvalAsk(undefined, {
    approval: {
      artifact_id: artifactId,
      documents: null,
      name: named.name,
      requested_version: 4,
      version: 4,
    },
    approval_artifact: named,
    ...overrides,
  });
}

/** The Reply row of `ask`'s thread on `CORE-1`. */
function askThread(ask: InboxRow): MyReplyThreadRow {
  return threadRow({
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "ask",
    ref: `/issues/CORE-1/asks/${ask.id}`,
    thread_id: ask.id,
  });
}

/** Syncs the room the column opened and waits for the editor to draw `blockId` in it. */
async function drawnAt(runtime: FakeDocumentRuntime, blockId: string): Promise<void> {
  await waitFor(() => expect(runtime.connections).toHaveLength(1));
  runtime.sync();
  await waitFor(() =>
    expect(
      screen.getByTestId("inbox-pane").querySelector(`[data-block-id="${blockId}"]`)
    ).not.toBeNull()
  );
}

test("Open page of a decision block in a second document opens that document at its section heading", async () => {
  const { runtime, view } = renderPane({
    ask: talkDecisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    await waitFor(() =>
      expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-rollout")
    );
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block in a second document opens that document at the block while the editor has drawn nothing", async () => {
  const { runtime, view } = renderPane({
    ask: talkDecisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    // The document is read and its room is open; the room has not synced, so the editor has
    // drawn no block and the heading above `ship_it` is not found yet.
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-ship%5Fit");
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block in a second document opens that document at the block before the column settles on it", () => {
  const { opened, view } = renderPane({
    ask: talkDecisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    // The first draw, before the settle: the column has opened no room yet.
    expect(opened).toEqual([]);
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-ship%5Fit");
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block in the spec opens the spec at its section heading", async () => {
  const { runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    await waitFor(() =>
      expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/spec#b-rollout")
    );
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block with no heading above it in a second document opens that document at the block", async () => {
  const { runtime, view } = renderPane({
    ask: talkDecisionAsk(),
    createEditor: drawBlocks(SHIP_IT_BEFORE_ANY_HEADING),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-ship%5Fit");
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block in a second document the column cannot read opens that document at the block", async () => {
  getArtifact.mockRejectedValue(new Error("DOCUMENT_UNLOADABLE"));
  const { view } = renderPane({ ask: talkDecisionAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-ship%5Fit");
  } finally {
    view.unmount();
  }
});

test("Open page of an approval request for a second document opens that document, with no fragment", async () => {
  const { view } = renderPane({ ask: documentApprovalAsk("artifact-2", TALK_NAMED) });

  try {
    await screen.findByTestId("inbox-pane");
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md");
  } finally {
    view.unmount();
  }
});

test("Open page of an approval request for the spec opens the spec, with no fragment", async () => {
  const { view } = renderPane({ ask: approvalAsk() });

  try {
    await screen.findByTestId("inbox-pane");
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/spec");
  } finally {
    view.unmount();
  }
});

test("Open page of a question on text quoted from a second document opens that document at the quote's block", async () => {
  const { view } = renderPane({
    ask: issueAsk({
      anchor: anchor({ artifact_id: "artifact-2", block_id: "quoted" }),
      anchor_artifact: TALK_NAMED,
    }),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-quoted");
  } finally {
    view.unmount();
  }
});

test("Open page of a question on text quoted from the spec opens the spec at the quote's block", async () => {
  const { view } = renderPane({
    ask: issueAsk({
      anchor: anchor({ block_id: "quoted" }),
      anchor_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    }),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/spec#b-quoted");
  } finally {
    view.unmount();
  }
});

test("Open page of a question on a quote that names no block opens the quoted document, with no fragment", async () => {
  const { view } = renderPane({
    ask: issueAsk({
      anchor: anchor({ artifact_id: "artifact-2", block_id: null }),
      anchor_artifact: TALK_NAMED,
    }),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md");
  } finally {
    view.unmount();
  }
});

test("Open page of a question in no document opens the issue page", async () => {
  const { view } = renderPane({ ask: issueAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1");
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block whose row names no document opens the issue page", async () => {
  const { view } = renderPane({ ask: issueAsk({ block_id: "ship_it" }) });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1");
  } finally {
    view.unmount();
  }
});

test("Open page of a question on quoted text whose row names no document opens the issue page", async () => {
  const { view } = renderPane({ ask: issueAsk({ anchor: anchor({ block_id: "quoted" }) }) });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1");
  } finally {
    view.unmount();
  }
});

test("Open page of an approval request whose row names no document opens the issue page", async () => {
  const { view } = renderPane({ ask: approvalAsk(undefined, { approval_artifact: undefined }) });

  try {
    // `getArtifact` is refused by default, so the column falls back to the card.
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1");
  } finally {
    view.unmount();
  }
});

test("Open page of an approval request for a project document opens the document, with no fragment", async () => {
  const { view } = renderPane({
    ask: documentApprovalAsk("artifact-1", DESIGN_NOTES_NAMED, IN_DESIGN_NOTES),
  });

  try {
    await screen.findByTestId("inbox-pane");
    expect(openPage()).toHaveAttribute("href", "/projects/CORE/documents/design-notes");
  } finally {
    view.unmount();
  }
});

test("Open page of a question on text quoted from a project document opens the document at the quote's block", async () => {
  const { view } = renderPane({
    ask: issueAsk({
      ...IN_DESIGN_NOTES,
      anchor: anchor({ block_id: "quoted" }),
      anchor_artifact: DESIGN_NOTES_NAMED,
    }),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/projects/CORE/documents/design-notes#b-quoted");
  } finally {
    view.unmount();
  }
});

test("Open page of a question in a project document with no block and no quote opens the document", async () => {
  const { view } = renderPane({ ask: issueAsk({ ...IN_DESIGN_NOTES, artifact_id: "artifact-1" }) });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", "/projects/CORE/documents/design-notes");
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block's Reply thread in a second document opens that document at its section heading, as o does", async () => {
  const ask = talkDecisionAsk();
  const getAsk = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    await waitFor(() =>
      expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-rollout")
    );
    // The link `o` follows on a thread row (`Inbox.tsx`).
    expect(openPage()).toHaveAttribute("data-inbox-owner");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread in the spec opens the spec at its section heading", async () => {
  const ask = decisionAsk();
  const getAsk = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    await waitFor(() =>
      expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/spec#b-rollout")
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread with no heading above it in a second document opens that document at the block", async () => {
  const ask = talkDecisionAsk();
  const getAsk = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_BEFORE_ANY_HEADING),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-ship%5Fit");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread opens its document at the block once the document is read and before the editor draws it", async () => {
  const ask = talkDecisionAsk();
  const getAsk = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    // The room is open and has not synced, so the editor has drawn no block.
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/artifacts/talk-md#b-ship%5Fit");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread whose document cannot be read opens the thread's own page", async () => {
  getArtifact.mockRejectedValue(new Error("DOCUMENT_UNLOADABLE"));
  const ask = talkDecisionAsk();
  const getAsk = mockAskReads([ask]);
  const { view } = renderThread(askThread(ask));

  try {
    await waitFor(() =>
      expect(
        screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]")
      ).not.toBeNull()
    );
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread opens the thread's own page while its document is being read", async () => {
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const ask = talkDecisionAsk();
  const getAsk = mockAskReads([ask]);
  const { view } = renderThread(askThread(ask));

  try {
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-2"));
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread opens the thread's own page while its ask is being read", async () => {
  const getAsk = spyOn(api, "getAsk").mockImplementation(() => new Promise(() => {}));
  const { view } = renderThread(askThread(talkDecisionAsk()));

  try {
    await waitFor(() => expect(getAsk.mock.calls.map(([id]) => id)).toContain("ask-a"));
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a decision block's Reply thread in a project document opens the thread's own page at its section heading", async () => {
  const notes = document({
    issue_key: null,
    name: "Design notes",
    primary: false,
    slug: "design-notes",
  });
  const ask = decisionAsk({
    ...IN_DESIGN_NOTES,
    block_artifact: { id: notes.id, primary: false, slug: "design-notes" },
  });
  const getAsk = mockAskReads([ask]);
  const thread = threadRow({
    document: { name: "Design notes", project: "CORE", slug: "design-notes" },
    kind: "ask",
    ref: "/projects/CORE/documents/design-notes?ask=ask-a",
    thread_id: "ask-a",
  });
  const { runtime, view } = renderThread(thread, {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => {
      seedDocument(client, notes);
      // The thread's own body reads a thread in a project document under the document's id,
      // which it finds by `project/slug`.
      client.setQueryData(["artifact-ref", "CORE/design-notes"], notes);
    },
  });

  try {
    await drawnAt(runtime, "ship_it");
    await waitFor(() =>
      expect(openPage()).toHaveAttribute(
        "href",
        "/projects/CORE/documents/design-notes?ask=ask-a#b-rollout"
      )
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of an approval request's Reply thread opens the thread's own page", async () => {
  const ask = approvalAsk();
  const getAsk = mockAskReads([ask]);
  const { view } = renderThread(askThread(ask));

  try {
    await waitFor(() => expect(screen.getByTestId("ask-ask-a")).toBeTruthy());
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of the Reply thread of a question on quoted text opens the thread's own page", async () => {
  const ask = issueAsk({
    anchor: anchor({ artifact_id: "artifact-2", block_id: "quoted" }),
    anchor_artifact: TALK_NAMED,
  });
  const getAsk = mockAskReads([ask]);
  const { view } = renderThread(askThread(ask));

  try {
    await waitFor(() => expect(screen.getByTestId("ask-ask-a")).toBeTruthy());
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of the Reply thread of a question in no document opens the thread's own page", async () => {
  const ask = issueAsk();
  const getAsk = mockAskReads([ask]);
  const { view } = renderThread(askThread(ask));

  try {
    await waitFor(() => expect(screen.getByTestId("ask-ask-a")).toBeTruthy());
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1/asks/ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Open page of a comment thread anchored in a project document opens the thread's own page at its section heading", async () => {
  const getComment = mockCommentThreadReads([]);
  const thread = threadRow({
    anchor: anchor(),
    document: { name: "spec.md", project: "CORE", slug: "spec" },
    ref: "/projects/CORE/documents/spec?comment=comment-1",
  });
  const { runtime, view } = renderThread(thread, {
    // The fake editor's view has no schema to install the thread's anchored block views over
    // (`installTypedBlocks`), and it draws the blocks as HTML rather than through node views, so
    // it is built without the anchored block.
    createEditor: (inner) =>
      drawBlocks(
        '<h2 data-block-id="rollout">Rollout</h2>' +
          '<p data-block-id="b-1">Three attempts, then stop.</p>'
      )((root, options) => inner(root, { ...options, anchoredBlock: undefined })),
    seed: (client) => seedDocument(client, document({ issue_key: null, versions: [version(1)] })),
  });

  try {
    await drawnAt(runtime, "b-1");
    await waitFor(() =>
      expect(openPage()).toHaveAttribute(
        "href",
        "/projects/CORE/documents/spec?comment=comment-1#b-rollout"
      )
    );
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});

test("a document that cannot be read falls back to the card, with Open page at the head", async () => {
  getArtifact.mockRejectedValue(new Error("DOCUMENT_UNLOADABLE"));
  const { opened, view } = renderPane({ ask: decisionAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(screen.getByRole("link", { name: "Open page" })).toBeDefined();
    // Never the document page's own repair or rebuild prompt: the column opened no document.
    expect(opened).toEqual([]);
    expect(screen.queryByText(/Rebuild from the latest version/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a document the editor is refused admission to leaves the column on the card, with no prompt", async () => {
  // The column's own read of the text was answered from the cache (seeded below) and the read
  // the document makes for its own admission is the one the server refuses. Two things then say
  // the document cannot be opened: the document's report (`onUnavailable`, which
  // `ProofDocument.admission.test.tsx` covers on its own) and the error that refusal leaves on
  // the text query both columns share. Either way the column ends on the card and draws neither
  // of the page's prompts, which is what this test pins.
  getArtifactText.mockRejectedValue(
    new ApiError(409, { code: "DOC_SCHEMA", error: "This document is outside the Proof schema." })
  );
  const { opened, view } = renderPane({
    ask: decisionAsk(),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(screen.getByRole("link", { name: "Open page" })).toBeDefined();
    expect(
      screen.queryByText(/Upload markdown to replace and repair this document/)
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/Rebuild from the latest version/)).not.toBeInTheDocument();
    expect(screen.queryByText(/This document is outside the Proof schema/)).not.toBeInTheDocument();
    // The refusal is what closed the editor: no room was ever opened.
    expect(opened).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a selection changed twice inside the settle opens the second document alone", async () => {
  // On the fake clock from the first render, so the settle of the first selection is a timer this
  // test moves the clock past rather than a wait of its own.
  jest.useFakeTimers();
  const { opened, rerender, runtime, view } = renderPane({
    ask: decisionAsk({ id: "ask-1" }),
    seed: (client) => {
      seedDocument(client, document());
      seedDocument(client, document({ id: "artifact-2", name: "notes.md", slug: "notes" }));
    },
  });

  try {
    rerender(
      decisionAsk({
        block_artifact: { id: "artifact-2", primary: false, slug: "notes" },
        block_id: "later",
        id: "ask-2",
      })
    );
    await waitFor(() => expect(opened).toEqual(["artifact-2"]));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    // Long past the settle, the first selection has still opened nothing.
    await tick(DOCUMENT_SETTLE_MS * 2);
    expect(opened).toEqual(["artifact-2"]);
  } finally {
    realClock();
    view.unmount();
  }
});

// ---------------------------------------------------------------------------------------------
// The four thread bodies: what the column shows for a Reply or an Agent row.
// ---------------------------------------------------------------------------------------------

function threadRow(overrides: Partial<MyReplyThreadRow>): MyReplyThreadRow {
  return {
    kind: "comment",
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1?comment=comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    subject: "The retry budget",
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
}

/** The anchor a comment thread in a project document carries. */
function anchor(overrides: Partial<Anchor> = {}): Anchor {
  return {
    artifact_id: "artifact-1",
    block_id: "b-1",
    mark_id: "mark-1",
    orphaned: false,
    quote: "three attempts",
    version: 2,
    ...overrides,
  };
}

function renderThread(
  thread: MyReplyRow,
  {
    createEditor,
    openTiming,
    seed = () => {},
  }: {
    createEditor?: (inner: CreateEditor) => CreateEditor;
    /** The open of the thread the column draws, where a press timed one. */
    openTiming?: InboxOpenTiming;
    seed?: (client: QueryClient) => void;
  } = {}
) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const runtime = runtimeWith(fake, createEditor);
  const client = createQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(client);
  /** The commits that drew anything in the column. */
  const commits = { count: 0 };
  const tree = (row: MyReplyRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <Profiler id="reading-pane" onRender={() => commits.count++}>
              <ReadingPane
                onAnswered={() => {}}
                openTiming={openTiming}
                row={{ kind: "thread", thread: row }}
                viewer="alice"
              />
            </Profiler>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread));
  return {
    client,
    commits,
    /** The column moved to another row, as the Inbox moves it: the same column, drawn again. */
    rerender: (row: MyReplyRow) => view.rerender(tree(row)),
    runtime: fake,
    view,
  };
}

/** Which of the column's four thread bodies is drawn. */
async function paneBody(): Promise<HTMLElement> {
  const pane = await screen.findByTestId("inbox-pane");
  const body = pane.querySelector<HTMLElement>("[data-inbox-pane-body]");
  if (body === null) throw new Error("the column drew no thread body");
  return body;
}

test("a comment thread on an issue shows the issue and the thread, with no document", async () => {
  const getComment = mockCommentThreadReads([]);
  const { view } = renderThread(threadRow({ issue: { key: "CORE-1", title: "Fix the thing" } }));
  try {
    const body = await paneBody();
    expect(body).toHaveAttribute("data-inbox-pane-body", "issue");
    // The head names the owner and opens the thread's own page.
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByText("CORE-1")).toBeTruthy();
    expect(within(pane).getByRole("link", { name: "Open page" })).toHaveAttribute(
      "href",
      "/issues/CORE-1?comment=comment-1"
    );
    await waitFor(() => expect(getComment.mock.calls.map(([id]) => id)).toEqual(["comment-1"]));
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});

// The column's subject line prints the thread's root in one line: a root its author deleted has
// no subject left and reads as the deleted line, an edited one carries ` · edited`, and one that
// stands unedited carries neither.
test("a thread's subject line reads as deleted for a deleted root and marks an edited one", async () => {
  const getComment = mockCommentThreadReads([]);
  const subject = async (overrides: Partial<MyReplyThreadRow>) => {
    const { view } = renderThread(
      threadRow({ issue: { key: "CORE-1", title: "Fix the thing" }, ...overrides })
    );
    try {
      const body = await paneBody();
      return body.querySelector("[data-inbox-thread-subject]")?.textContent;
    } finally {
      view.unmount();
    }
  };
  try {
    expect(await subject({ edited_at: "2026-10-12T00:20:00Z" })).toBe("The retry budget · edited");
    expect(await subject({})).toBe("The retry budget");
    // The deleted root was edited first, so ` · edited` can be drawn, and only the column's own
    // reading of the delete keeps it off.
    const deleted = await subject({
      deleted_at: "2026-10-12T00:40:00Z",
      deleted_by: { id: "alice", kind: "user" },
      edited_at: "2026-10-12T00:20:00Z",
      subject: "",
    });
    expect(deleted).toContain("Deleted by alice");
    expect(deleted).not.toContain("edited");
  } finally {
    getComment.mockRestore();
  }
});

test("an issue message conversation reads its focused message", async () => {
  const getMessage = spyOn(api, "getMessage").mockRejectedValue(
    new ApiError(404, { error: "no message seeded" })
  );
  const { view } = renderThread(
    threadRow({
      issue: { key: "CORE-1", title: "Fix the thing" },
      kind: "message",
      thread_id: "message-1",
    })
  );
  try {
    expect(await paneBody()).toHaveAttribute("data-inbox-pane-body", "issue");
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1?comment=comment-1");
    await waitFor(() =>
      expect(getMessage).toHaveBeenCalledWith(
        "CORE-1",
        "message-1",
        undefined,
        expect.any(AbortSignal)
      )
    );
  } finally {
    view.unmount();
    getMessage.mockRestore();
  }
});

test("an Agent row shows the session's name and reads that session's messages", async () => {
  const listAgentMessages = spyOn(api, "listAgentMessages").mockResolvedValue([]);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const { view } = renderThread(plannerAgentRow());
  try {
    expect(await paneBody()).toHaveAttribute("data-inbox-pane-body", "agent");
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByText("Planner")).toBeTruthy();
    // An Agent row has no reference, so the head draws no copy control at all.
    expect(pane.querySelector("[data-copy-ref]")).toBeNull();
    expect(within(pane).getByRole("link", { name: "Open page" })).toHaveAttribute(
      "href",
      "/agents/planner/live"
    );
    await waitFor(() =>
      expect(listAgentMessages.mock.calls.map(([id]) => id)).toContain("planner")
    );
  } finally {
    view.unmount();
    listAgentMessages.mockRestore();
    listAgents.mockRestore();
  }
});

test("an ask's thread shows the ask's own card", async () => {
  const row = issueAsk({ id: "ask-a" });
  const getAsk = mockAskReads([row]);
  const { view } = renderThread(
    threadRow({
      issue: { key: "CORE-1", title: "Fix the thing" },
      kind: "ask",
      ref: "/issues/CORE-1/asks/ask-a",
      thread_id: "ask-a",
    })
  );
  try {
    expect(await paneBody()).toHaveAttribute("data-inbox-pane-body", "ask");
    await waitFor(() => expect(screen.getByTestId("ask-ask-a")).toBeTruthy());
    expect(getAsk.mock.calls.map(([id]) => id)).toContain("ask-a");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("a comment thread in a document opens that document at its block", async () => {
  const getComment = mockCommentThreadReads([]);
  const thread = threadRow({
    anchor: anchor(),
    document: { name: "spec.md", project: "CORE", slug: "spec" },
    ref: "/projects/CORE/documents/spec?comment=comment-1",
  });
  const { runtime, view } = renderThread(thread, {
    seed: (client) => seedDocument(client, document({ issue_key: null, versions: [version(1)] })),
  });
  try {
    expect(await paneBody()).toHaveAttribute("data-inbox-pane-body", "document");
    // The live document is opened, not a card: the column connects a room for it.
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]")).toBeNull();
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});

test("an orphaned anchor falls back to the thread alone, with its quote", async () => {
  // On the fake clock from before the first render, so the settle the pane starts there is a
  // timer this test moves the clock past rather than a wait of its own.
  jest.useFakeTimers();
  const getComment = mockCommentThreadReads([]);
  const thread = threadRow({
    anchor: anchor({ orphaned: true }),
    document: { name: "spec.md", project: "CORE", slug: "spec" },
    ref: "/projects/CORE/documents/spec?comment=comment-1",
  });
  const { runtime, view } = renderThread(thread, {
    seed: (client) => seedDocument(client, document({ issue_key: null, versions: [version(1)] })),
  });
  try {
    await tick(DOCUMENT_SETTLE_MS * 2);
    const body = await paneBody();
    expect(body).toHaveAttribute("data-inbox-pane-body", "document");
    expect(body.hasAttribute("data-inbox-pane-fallback")).toBe(true);
    expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
    expect(openPage()).toHaveAttribute("href", "/projects/CORE/documents/spec?comment=comment-1");
    // Nothing opened the document: an anchor nothing can be placed at opens no room.
    expect(runtime.connections).toHaveLength(0);
  } finally {
    realClock();
    view.unmount();
    getComment.mockRestore();
  }
});

test("a comment thread in a document does not fall back while earlier batches are drawn without its block, and falls back once the whole build finishes without it", async () => {
  const getComment = mockCommentThreadReads([]);
  const thread = threadRow({
    anchor: anchor(),
    document: { name: "spec.md", project: "CORE", slug: "spec" },
    ref: "/projects/CORE/documents/spec?comment=comment-1",
  });
  const build = Promise.withResolvers<void>();
  const { runtime, view } = renderThread(thread, {
    createEditor: (inner) => async (root, options) => {
      const handle: EditorHandle = await inner(root, { ...options, anchoredBlock: undefined });
      // First batch: earlier blocks stand in the column while the build has not reached `b-1` yet
      // and `createEditor` has not resolved its handle.
      root.innerHTML =
        '<h2 data-block-id="intro">Intro</h2><p data-block-id="b-0">Earlier batch.</p>';
      await build.promise;
      return handle;
    },
    seed: (client) => seedDocument(client, document({ issue_key: null, versions: [version(1)] })),
  });
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await waitFor(() =>
      expect(screen.getByTestId("inbox-pane").querySelector('[data-block-id="b-0"]')).not.toBeNull()
    );
    // Flush microtasks/renders so a premature fallback would have committed by now.
    await act(async () => {});
    expect(
      screen.getByTestId("inbox-pane").querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)
    ).toBeNull();
    expect(screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]")).toBeNull();

    // Once the whole build finishes without `b-1`, the document is marked drawn and the column
    // falls back to the thread alone.
    build.resolve();
    const fallback = await waitFor(() => {
      const el = screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]");
      expect(el).not.toBeNull();
      return el;
    });
    expect(fallback?.querySelector("[data-inbox-thread-quote]")?.textContent).toBe(
      "three attempts"
    );
  } finally {
    build.resolve();
    view.unmount();
    getComment.mockRestore();
  }
});

// ---------------------------------------------------------------------------------------------
// One column for one thread after another: a write made in one thread's body is that thread's,
// and the next thread is drawn with none of it.
// ---------------------------------------------------------------------------------------------

// The column draws a card for one ask's thread after another. An answer Dispatch refused on the
// first is that ask's: the next ask's card, drawn at once from the thread read it already holds,
// shows no refusal of it, so no Retry that would answer the first ask from the second's screen,
// and the Retry it does show is of its own answer, to its own ask.
test("the next ask's card shows no answer refused on the ask before it, and its Retry answers its own ask", async () => {
  const first = issueAsk({ id: "ask-x" });
  const next = issueAsk({
    id: "ask-y",
    issue: { assignee: "alice", key: "CORE-2", title: "Other issue" },
    issue_key: "CORE-2",
    question: "Which format?",
  });
  const getAsk = mockAskReads([first, next]);
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(400, { error: "Dispatch refused this answer." })
  );
  const user = userEvent.setup();
  const { rerender, view } = renderThread(
    threadRow({
      issue: { key: "CORE-1", title: "Fix the thing" },
      kind: "ask",
      ref: "/issues/CORE-1/asks/ask-x",
      thread_id: "ask-x",
      unread: false,
    }),
    {
      // The second ask's thread is read already, as it is once the reader has been on its row,
      // so the column draws its card at once, with no skeleton between the two.
      seed: (client) => client.setQueryData(["ask-thread", next.id], { ask: next, ...next.thread }),
    }
  );
  try {
    const card = await screen.findByTestId("ask-ask-x");
    await user.click(within(card).getByLabelText("Your answer"));
    await user.paste("JSON");
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    expect((await within(card).findByRole("alert")).textContent).toContain(
      "Could not save your answer."
    );

    rerender(
      threadRow({
        issue: { key: "CORE-2", title: "Other issue" },
        kind: "ask",
        ref: "/issues/CORE-2/asks/ask-y",
        thread_id: "ask-y",
        unread: false,
      })
    );
    const nextCard = screen.getByTestId("ask-ask-y");
    expect(within(nextCard).queryByRole("alert")).toBeNull();

    await user.click(within(nextCard).getByLabelText("Your answer"));
    await user.paste("YAML");
    await user.click(within(nextCard).getByRole("button", { name: "Answer" }));
    await user.click(await within(nextCard).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(3));
    expect(answerAsk.mock.calls.map(([askId]) => askId)).toEqual(["ask-x", "ask-y", "ask-y"]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
  }
});

/** A thread's root comment on `issueKey`, as the comment read answers it. */
function rootComment(id: string, issueKey: string): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: "The retry budget is too small.",
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id,
    issue_key: issueKey,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** A picture pasted into a reply. */
const shot = new File(["bytes"], "shot.png", { type: "image/png" });

// The column draws a reply box for one comment thread after another. An upload Dispatch refused
// in the first thread's box is that thread's: the next thread's box, drawn at once from the
// comments already read, shows no refusal of it, so no Retry that would upload the file to the
// first thread's issue, and the Retry it does show is of its own upload, to its own issue.
test("the next thread's reply box shows no upload refused in the thread before it, and its Retry uploads to its own issue", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(413, { code: "FILE_TOO_LARGE", error: "That file is too large." })
  );
  const { rerender, view } = renderThread(
    threadRow({ issue: { key: "CORE-1", title: "Fix the thing" }, unread: false }),
    {
      seed: (client) => {
        client.setQueryData(["comment", "comment-1"], {
          comment: rootComment("comment-1", "CORE-1"),
          replies: [],
        });
        // The second thread's comments are read already, as they are once the reader has been
        // on its row, so the column draws its box at once, with no skeleton between the two.
        client.setQueryData(["comment", "comment-9"], {
          comment: rootComment("comment-9", "CORE-2"),
          replies: [],
        });
      },
    }
  );
  try {
    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(await screen.findByRole("textbox", { name: "Reply" }), {
      clipboardData: { files: [shot] },
    });
    await within(screen.getByTestId("inbox-pane")).findByRole("alert");

    rerender(
      threadRow({
        issue: { key: "CORE-2", title: "Other issue" },
        ref: "/issues/CORE-2?comment=comment-9",
        thread_id: "comment-9",
        unread: false,
      })
    );
    const pane = screen.getByTestId("inbox-pane");
    expect(pane.querySelector('[data-inbox-thread="comment-9"]')).not.toBeNull();
    expect(within(pane).queryByRole("alert")).toBeNull();

    // user-event's paste carries text, never the file this field uploads.
    fireEvent.paste(within(pane).getByRole("textbox", { name: "Reply" }), {
      clipboardData: { files: [shot] },
    });
    await userEvent.setup().click(await within(pane).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(3));
    expect(uploadArtifact.mock.calls.map(([owner]) => owner)).toEqual([
      { issue: "CORE-1" },
      { issue: "CORE-2" },
      { issue: "CORE-2" },
    ]);
  } finally {
    view.unmount();
    listAgents.mockRestore();
    uploadArtifact.mockRestore();
  }
});

// Text typed in a thread's reply box and not sent is that thread's. The column draws the next
// thread's box without it, and back on the first thread its box holds the text again.
test("text typed and not sent in a thread's reply box waits there for the reader's return, and never shows in another thread's", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const first = threadRow({ issue: { key: "CORE-1", title: "Fix the thing" }, unread: false });
  const { rerender, view } = renderThread(first, {
    seed: (client) => {
      client.setQueryData(["comment", "comment-1"], {
        comment: rootComment("comment-1", "CORE-1"),
        replies: [],
      });
      // The second thread's comments are read already, as they are once the reader has been on
      // its row, so the column draws its box at once, with no skeleton between the two.
      client.setQueryData(["comment", "comment-9"], {
        comment: rootComment("comment-9", "CORE-2"),
        replies: [],
      });
    },
  });
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("textbox", { name: "Reply" }));
    await user.paste("Half a reply");

    rerender(
      threadRow({
        issue: { key: "CORE-2", title: "Other issue" },
        ref: "/issues/CORE-2?comment=comment-9",
        thread_id: "comment-9",
        unread: false,
      })
    );
    const pane = screen.getByTestId("inbox-pane");
    expect(pane.querySelector('[data-inbox-thread="comment-9"]')).not.toBeNull();
    expect(within(pane).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value).toBe(
      ""
    );

    rerender(first);
    expect(pane.querySelector('[data-inbox-thread="comment-1"]')).not.toBeNull();
    expect(within(pane).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value).toBe(
      "Half a reply"
    );
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

/** The Planner session, live, which takes a Send. */
const planner: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

/** A message `id` the reader sent the Planner, answered by the session's `reply`. */
function plannerExchange(id: string, reply: string): MessageRead {
  const sent: Message = {
    author: { id: "alice", kind: "user" },
    body: `Question ${id}`,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
  };
  return {
    message: sent,
    replies: [
      {
        ...sent,
        author: { id: "planner", kind: "session" },
        body: `Answer ${reply}`,
        created_at: "2026-10-12T01:00:00Z",
        id: reply,
        in_reply_to: id,
      },
    ],
  };
}

// The column draws an Agent row's thread box for one thread after another, and two threads can be
// one session's. A reply Dispatch refused in the first is that thread's: the next thread's box
// shows none of it - no draft, no refusal, no pending turn, no Retry that would send it as a reply
// there - and what that box sends is its own reply, under its own thread's newest message.
test("the next Agent thread of a session shows nothing of a reply refused in the thread before it", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([planner]));
  const listAgentMessages = spyOn(api, "listAgentMessages").mockResolvedValue([
    plannerExchange("message-1", "reply-1"),
    plannerExchange("message-2", "reply-2"),
  ]);
  const createAgentMessage = spyOn(api, "createAgentMessage")
    .mockRejectedValueOnce(
      new ApiError(400, { code: "MESSAGE_INPUT", error: "Dispatch refused the message" })
    )
    .mockResolvedValue({} as never);
  const first = plannerAgentRow();
  const { rerender, view } = renderThread(first);
  try {
    const user = userEvent.setup();
    const pane = await screen.findByTestId("inbox-pane");
    await user.click(await within(pane).findByRole("textbox", { name: "Comment" }));
    await user.paste("Reply meant for the first");
    await user.click(within(pane).getByRole("button", { name: "Send" }));
    await within(pane).findByText("Couldn't send — Dispatch refused the message");

    rerender(
      agentRow("message-2", {
        ...first,
        reply: { ...first.reply, id: "reply-2" },
        thread_id: "message-2",
        unread_reply_ids: ["reply-2"],
      })
    );
    expect(pane.querySelector('[data-inbox-thread="message-2"]')).not.toBeNull();
    const next = within(pane).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    expect(next.value).toBe("");
    expect(within(pane).queryByRole("alert")).toBeNull();
    expect(within(pane).queryByTestId("agent-send-held")).toBeNull();

    await user.click(next);
    await user.paste("Reply for the second");
    await user.click(within(pane).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createAgentMessage).toHaveBeenCalledTimes(2));
    expect(
      createAgentMessage.mock.calls.map(([sessionId, input]) => [
        sessionId,
        input.in_reply_to,
        input.body,
      ])
    ).toEqual([
      ["planner", "reply-1", "Reply meant for the first"],
      ["planner", "reply-2", "Reply for the second"],
    ]);
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    listAgentMessages.mockRestore();
    createAgentMessage.mockRestore();
  }
});

/** The column over any row, a question's or a thread's, as the Inbox draws it: one column,
 *  drawn again for each row the reader moves to, over a document whose editor draws `blocks`. */
function renderColumn(row: InboxListRow, blocks: string, seed: (client: QueryClient) => void) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const runtime = runtimeWith(fake, drawBlocks(blocks));
  const client = createQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(client);
  const tree = (shown: InboxListRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <AnswerWrites>
              <HandOnWrites onOut={() => {}}>
                <SnoozeWrites onOut={() => {}}>
                  <AskAssignWritesProvider>
                    <ReadingPane onAnswered={() => {}} row={shown} viewer="alice" />
                  </AskAssignWritesProvider>
                </SnoozeWrites>
              </HandOnWrites>
            </AnswerWrites>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(row));
  return { rerender: (shown: InboxListRow) => view.rerender(tree(shown)), runtime: fake, view };
}

test("a comment thread, a decision block and another block's thread of one document keep its one editor", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const getComment = spyOn(api, "getComment").mockImplementation(async (id) => ({
    comment: rootComment(id, "CORE-1"),
    replies: [],
  }));
  const issue = { key: "CORE-1", title: "Fix the thing" };
  const first = threadRow({ anchor: anchor({ block_id: "b-1" }), issue });
  const other = threadRow({
    anchor: anchor({ block_id: "b-2", mark_id: "mark-2" }),
    issue,
    ref: "/issues/CORE-1?comment=comment-3",
    thread_id: "comment-3",
  });
  const { rerender, runtime, view } = renderColumn(
    { kind: "thread", thread: first },
    '<h2 data-block-id="rollout">Rollout</h2><p data-block-id="b-1">Three attempts.</p>' +
      '<p data-block-id="b-2">One lease.</p><section data-block-id="ship_it">Ship?</section>',
    (client) => seedDocument(client, document())
  );
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    await waitFor(() =>
      expect(screen.getByTestId("inbox-pane").querySelector('[data-block-id="b-1"]')).not.toBeNull()
    );
    expect(runtime.connections[0]?.destroyed).toBe(false);
    for (const row of [
      { ask: decisionAsk(), kind: "ask" },
      { kind: "thread", thread: other },
    ] satisfies InboxListRow[]) {
      rerender(row);
      await act(async () => {});
      expect(runtime.connections).toHaveLength(1);
      expect(runtime.connections[0]?.destroyed).toBe(false);
      expect(runtime.editors).toHaveLength(1);
      expect(runtime.editors[0]?.destroyed).toBe(false);
    }
  } finally {
    view.unmount();
    getComment.mockRestore();
    listAgents.mockRestore();
  }
});

/** The decision block `ship_it` as its document holds it. */
const SHIP_IT_BLOCK = ":::ask{#ship_it}\nShip behind a flag?\n\n- Ship: Release it\n- Hold\n:::\n";

/** What the readiness read answers for `markdown`'s block, with `admission` and the block's
 *  server-owned `serverAttrs`, such as an `invalid` settlement wrote. */
function readinessOf(
  admission: BlockReadiness["admission"],
  serverAttrs: Readonly<Record<string, unknown>> = {},
  markdown = SHIP_IT_BLOCK
): BlockReadiness {
  const node = askNodeOf(markdown);
  return {
    admission,
    ask: null,
    document: `sha256:${"a".repeat(64)}`,
    node: node.type.create({ ...node.attrs, ...serverAttrs }, node.content).toJSON(),
  };
}

/** The decision's early form in the column, once it has drawn. */
async function earlyDecision(container: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const early = container.querySelector<HTMLElement>(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early === null) throw new Error("the column drew no early decision");
    return early;
  });
}

/** Decision `askId`'s footer once a block of its document holds it: a block of the live editor,
 *  or of a retired document's current text. */
function placedFooter(askId: string): string {
  return `[data-dispatch-ask-footer] [data-inbox-decision-footer="${askId}"]`;
}

/** The answer box of a decision's hosted card, by the name it has in either mode. */
const ANSWER_BOX = { name: /^(Your answer|Ask a question back)$/ };

test("a decision draws no question, controls or footer while its readiness is held, then all of it at once before its document", async () => {
  const ask = decisionAsk();
  const held = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => held.promise);
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { runtime, view } = renderPane({ ask });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalled());
    expect(readiness.mock.calls[0]?.slice(0, 2)).toEqual(["artifact-1", "ship_it"]);
    expect(screen.queryByRole("textbox", ANSWER_BOX)).toBeNull();
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(view.container.querySelector("[data-ask-card]")).toBeNull();

    await act(async () => held.resolve(readinessOf({ state: "writable" })));
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("Decision");
    expect(early).toHaveTextContent("Ship behind a flag?");
    expect(await within(early).findByRole("textbox", ANSWER_BOX)).toBeVisible();
    expect(runtime.connections).toHaveLength(0);
    expect(runtime.editors).toHaveLength(0);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision waits for its owner's closed state as well as its readiness, in either order", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const owner = Promise.withResolvers<IssueDetails>();
  getIssue.mockImplementation(() => owner.promise);
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { view } = renderPane({ ask });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalled());
    await act(async () => {});
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(screen.queryByRole("textbox", ANSWER_BOX)).toBeNull();
    await act(async () => owner.resolve({ closed_at: null } as unknown as IssueDetails));
    expect(
      await within(await earlyDecision(view.container)).findByRole("textbox", ANSWER_BOX)
    ).toBeVisible();
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A decision's Reply row learns which block it is of from its ask's own read, so nothing of the
// decision draws while that read is out, however the readiness and the owner answered.
test("a decision's Reply row draws nothing of its own until its ask read answers, its readiness and owner already in", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const held = Promise.withResolvers<void>();
  const asks = mockAskReads([ask]);
  const answered = asks.getMockImplementation();
  if (answered === undefined) throw new Error("the ask read has no fixture");
  asks.mockImplementation(async (...read) => {
    await held.promise;
    return answered(...read);
  });
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { view } = renderThread(askThread(ask), {
    seed: (client) => {
      void client.prefetchQuery(decisionReadinessQuery("artifact-1", "ship_it"));
      void client.prefetchQuery(issueQuery("CORE-1"));
    },
  });
  try {
    await waitFor(() => expect(asks).toHaveBeenCalled());
    await act(async () => {});
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(view.container.querySelector("[data-ask-card]")).toBeNull();
    expect(within(screen.getByTestId("inbox-pane")).queryAllByRole("radio")).toEqual([]);
    await act(async () => held.resolve());
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship behind a flag?");
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A question row comes with its ask's facts in the row (`startInboxRowRead` sends no ask read for
// it), so its early form waits on the readiness and the owner alone.
test("a decision's question row draws its early form from its row while an ask read is held", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = spyOn(api, "getAsk").mockImplementation(() => new Promise(() => {}));
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { view } = renderPane({ ask });
  try {
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("Ship behind a flag?");
    expect(await within(early).findByRole("textbox", ANSWER_BOX)).toBeVisible();
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision the document admits read-only draws its record and nothing to answer", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "read_only" })
  );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { view } = renderPane({ ask });
  try {
    const early = await earlyDecision(view.container);
    expect(within(early).getByRole("list", { name: "Options" })).toBeVisible();
    expect(within(early).queryByRole("textbox", ANSWER_BOX)).toBeNull();
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision settlement marked invalid draws its reason and no card, though its ask is open", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" }, { invalid: "The question is longer than a decision holds." })
  );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { view } = renderPane({ ask });
  try {
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("The question is longer than a decision holds.");
    expect(early).toHaveTextContent(
      "Fix the block text; the decision re-activates once it parses."
    );
    expect(within(early).queryByRole("textbox", ANSWER_BOX)).toBeNull();
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The watcher ends an open only on a paint of each body in view, so the malformed block's own
// content, which its early form draws in a body of its own, builds every text holder tagged.
test("a malformed decision's early form builds each text holder of its block's content tagged as its open's result", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" }, { invalid: "The question is longer than a decision holds." })
  );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { view } = renderPane({ ask });
  const prefix = inboxOpenPrefix("0", ask.id);
  try {
    const early = await earlyDecision(view.container);
    await waitFor(() => expect(early).toHaveTextContent("Release it"));
    const content = early.querySelector<HTMLElement>(".dispatch-markdown[data-inbox-open-body]");
    if (content === null) throw new Error("the early form drew no block content");
    const holders = [...content.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)];
    expect(holders.map((holder) => holder.textContent)).toContain("Ship behind a flag?");
    for (const holder of holders) {
      expect(holder.getAttribute("elementtiming") ?? "").toStartWith(prefix);
    }
    // A body holds a tagged element as the watch reads it (`Node.contains`): one inside it, or
    // the body itself where it is a text box of its own, as the block's malformed reason is.
    const tagged = `[elementtiming^="${prefix}"]`;
    for (const body of early.querySelectorAll("[data-inbox-open-body]")) {
      expect(body.matches(tagged) || body.querySelector(tagged) !== null).toBe(true);
    }
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

/** Draws `markdown`'s decision block in the live document's editor, as the real editor draws it
 *  once its build reaches the block. */
function drawLiveAskBlock(markdown: string): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const nodeViews = handle.view.props.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    root.replaceChildren(construct(askNodeOf(markdown)).dom);
    return handle;
  };
}

test("a decision's shared thread still refreshes after its document pane rerenders", async () => {
  const ask = decisionAsk();
  const rows = [ask];
  const asks = mockAskReads(rows);
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const row = askThread(ask);
  const { client, rerender, view } = renderThread(row, {
    seed: (seeded) =>
      seeded.setDefaultOptions({
        queries: { retry: 1, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
      }),
  });
  try {
    const early = await earlyDecision(view.container);
    expect(await within(early).findByRole("article", { name: "Urgency: Medium" })).toBeVisible();
    rerender({ ...row });
    rows[0] = { ...ask, urgency: "high" };
    asks.mockRejectedValueOnce(new ApiError(500, { error: "Thread temporarily unavailable" }));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
    });
    expect(await within(early).findByRole("article", { name: "Urgency: High" })).toBeVisible();
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("placement moves the early footer under its block: one card, the same answer box, its draft and caret", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => seedDocument(client, document()),
  });
  try {
    const early = await earlyDecision(view.container);
    const box = await within(early).findByRole<HTMLTextAreaElement>("textbox", ANSWER_BOX);
    const user = userEvent.setup();
    await user.click(box);
    await user.paste("Ship it after the fix");
    act(() => box.setSelectionRange(5, 7));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(view.container.querySelector(placedFooter(ask.id))).not.toBeNull());
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(screen.getByRole("textbox", ANSWER_BOX)).toBe(box);
    expect(box.value).toBe("Ship it after the fix");
    expect(globalThis.document.activeElement).toBe(box);
    expect([box.selectionStart, box.selectionEnd]).toEqual([5, 7]);
    expect(view.container.querySelectorAll("[data-ask-card]")).toHaveLength(1);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// happy-dom lays nothing out, so the column is laid out here: its box 300 px tall at the top of
// the window; the early form's question at the top of its content and its footer 60 px down, with
// the answer box 140 px into the footer; and, once placed, the block's question 500 px down the
// content with its footer 120 px under it, each moved by the column's scroll. A reader who has
// scrolled the early question out of view reads the footer, whose answer box they type in, and
// placement keeps that box where it stood, not the question they left.
test("a reader who scrolled the early question out of view and typed in the answer box keeps the box where it stood through placement", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    const footerTop = (inFooter: Element) =>
      (inFooter.closest("[data-dispatch-ask-block]") === null ? 60 : 620) - scrolled;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches("[data-inbox-pane-early] [data-ask-question]")) {
      return new DOMRect(0, -scrolled, 400, 40);
    }
    if (this.matches("[data-dispatch-ask-block] > [data-proof-block-content] > :first-child")) {
      return new DOMRect(0, 500 - scrolled, 400, 40);
    }
    if (this.matches("[data-inbox-decision-footer]"))
      return new DOMRect(0, footerTop(this), 400, 300);
    if (this.matches("[data-inbox-decision-footer] textarea")) {
      return new DOMRect(0, footerTop(this) + 140, 400, 60);
    }
    return real.call(this);
  });
  // The fake editor fills no content hole, so the block's question is drawn into it here, as the
  // editor draws it.
  const drawWithQuestion: (inner: CreateEditor) => CreateEditor =
    (inner) => async (root, options) => {
      const handle = await drawLiveAskBlock(SHIP_IT_BLOCK)(inner)(root, options);
      const question = globalThis.document.createElement("p");
      question.textContent = "Ship behind a flag?";
      root
        .querySelector("[data-dispatch-ask-block] > [data-proof-block-content]")
        ?.append(question);
      return handle;
    };
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawWithQuestion,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    const early = await earlyDecision(view.container);
    const box = await within(early).findByRole<HTMLTextAreaElement>("textbox", ANSWER_BOX);
    const scroller = screen.getByTestId("inbox-pane-scroller");
    const user = userEvent.setup();
    await user.click(box);
    act(() => {
      scroller.scrollTop = 100;
    });
    await user.paste("Ship it after the fix");
    const before = box.getBoundingClientRect().top;
    expect(before).toBe(100);
    await placeDecision({ runtime, view }, ask.id);
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(screen.getByRole("textbox", ANSWER_BOX)).toBe(box);
    expect(Math.abs(box.getBoundingClientRect().top - before)).toBeLessThanOrEqual(1);
    expect(box.value).toBe("Ship it after the fix");
    expect(globalThis.document.activeElement).toBe(box);
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

/** The Inbox's read of `ask`'s thread, which holds no reply. */
function threadReadOf(ask: InboxRow) {
  return {
    ask,
    answers: [],
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

/** Builds the decision's document and waits until its footer stands under its block. */
async function placeDecision(
  { runtime, view }: { runtime: FakeDocumentRuntime; view: { container: HTMLElement } },
  askId: string
): Promise<void> {
  await waitFor(() => expect(runtime.connections).toHaveLength(1));
  act(() => runtime.sync());
  await waitFor(() => expect(view.container.querySelector(placedFooter(askId))).not.toBeNull());
  await act(async () => {});
}

test("a placed decision's footer says whose turn it is from its block's own ask row, as the base's card does, while its early form says it from the Inbox's read", async () => {
  const ask = decisionAsk();
  // A reply has moved the turn: the Inbox's own read of the thread holds it, and the issue's ask
  // list, read again only at its next refresh, does not yet.
  const replied: InboxRow = { ...ask, waiting_on: "agent" };
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([replied]);
  const pane = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (seeded) => {
      seedDocument(seeded, document());
      seeded.setQueryData(["asks", "CORE-1"], [ask]);
      seeded.setQueryData(["ask-thread", ask.id], threadReadOf(replied));
    },
  });
  const card = (): HTMLElement => {
    const cards = pane.view.container.querySelectorAll<HTMLElement>("[data-ask-card]");
    if (cards.length !== 1) throw new Error(`the column drew ${cards.length} cards, not one`);
    return cards[0] as HTMLElement;
  };
  try {
    const early = await earlyDecision(pane.view.container);
    await waitFor(() => expect(early).toHaveTextContent("Waiting on"));
    await placeDecision(pane, ask.id);
    expect(card()).not.toHaveTextContent("Waiting on");
    act(() => pane.client.setQueryData(["asks", "CORE-1"], [replied]));
    await waitFor(() => expect(card()).toHaveTextContent("Waiting on"));
  } finally {
    pane.view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

/** A decision with two options, and the same decision after an edit that adds a third. */
function editedDecision(): { ask: InboxRow; edited: InboxRow } {
  const options = [{ description: "Release it", label: "Ship" }, { label: "Hold" }];
  const ask = decisionAsk({ options, revision: 1 });
  return {
    ask,
    edited: {
      ...ask,
      edited_at: "2026-12-15T00:00:00Z",
      options: [...options, { label: "Canary" }],
      revision: 2,
    },
  };
}

test("a decision edited during its early form keeps, once placed, the Inbox's read and the reader's pick of the option the edit added, over its block's older ask row", async () => {
  const { ask, edited } = editedDecision();
  const rows = [ask];
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads(rows);
  // The issue's ask list was read before the edit, and nothing reads it again while the early
  // form stands.
  const pane = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (seeded) => {
      seedDocument(seeded, document());
      seeded.setQueryData(["asks", "CORE-1"], [ask]);
      seeded.setQueryData(["ask-thread", ask.id], threadReadOf(ask));
    },
  });
  try {
    const early = await earlyDecision(pane.view.container);
    expect(await within(early).findByRole("radio", { name: "Hold" })).toBeVisible();
    rows[0] = edited;
    act(() => pane.client.setQueryData(["ask-thread", ask.id], threadReadOf(edited)));
    const canary = await within(early).findByRole<HTMLInputElement>("radio", { name: "Canary" });
    await userEvent.setup().click(canary);
    expect(canary.checked).toBe(true);
    await placeDecision(pane, ask.id);
    expect(screen.getByRole<HTMLInputElement>("radio", { name: "Canary" }).checked).toBe(true);
  } finally {
    pane.view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a placed decision draws its block's ask row where the list read an edit the Inbox's read has not", async () => {
  const { ask, edited } = editedDecision();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const pane = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (seeded) => {
      seedDocument(seeded, document());
      seeded.setQueryData(["asks", "CORE-1"], [edited]);
      seeded.setQueryData(["ask-thread", ask.id], threadReadOf(ask));
    },
  });
  try {
    const early = await earlyDecision(pane.view.container);
    expect(await within(early).findByRole("radio", { name: "Hold" })).toBeVisible();
    expect(within(early).queryByRole("radio", { name: "Canary" })).toBeNull();
    await placeDecision(pane, ask.id);
    expect(await screen.findByRole("radio", { name: "Canary" })).toBeVisible();
  } finally {
    pane.view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// happy-dom lays nothing out, so the column is laid out here: its box 300 px tall at the top of
// the window, the section's heading 1000 px and the decision's card 2000 px down its content,
// each moved by the column's scroll.
test("a decision far below its section's heading is placed with its heading at the top and its card brought up to the column's foot", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 100);
    }
    return real.call(this);
  });
  const drawUnderHeading: (inner: CreateEditor) => CreateEditor =
    (inner) => async (root, options) => {
      const handle = await drawLiveAskBlock(SHIP_IT_BLOCK)(inner)(root, options);
      const heading = globalThis.document.createElement("h2");
      heading.dataset.blockId = "rollout";
      heading.textContent = "Rollout";
      root.prepend(heading);
      return handle;
    };
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawUnderHeading,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(view.container.querySelector(placedFooter(ask.id))).not.toBeNull());
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(1800));
    const card = view.container.querySelector(
      `[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`
    );
    if (card === null) throw new Error("the placed block draws no card");
    const box = card.getBoundingClientRect();
    expect(box.top).toBeGreaterThanOrEqual(0);
    expect(box.bottom).toBeLessThanOrEqual(300);
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The decision is the second block of its section: the section's first block stands between its
// heading and the decision, so with the heading at the column's top the card stands below the
// column's foot. Laid out as above, with the heading 1000 px down the content, the first block
// 600 px tall under it, and the card under that.
test("a decision that is the second block of its section, below the column's foot once the section's heading is at its top, is placed with its card, the open's result, in the column's view", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const timed = timedOpen();
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches('[data-block-id="why"]')) return new DOMRect(0, 1024 - scrolled, 400, 600);
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 1624 - scrolled, 400, 100);
    }
    return real.call(this);
  });
  const drawSecondOfSection: (inner: CreateEditor) => CreateEditor =
    (inner) => async (root, options) => {
      const handle = await drawLiveAskBlock(SHIP_IT_BLOCK)(inner)(root, options);
      const heading = globalThis.document.createElement("h2");
      heading.dataset.blockId = "rollout";
      heading.textContent = "Rollout";
      const first = globalThis.document.createElement("p");
      first.dataset.blockId = "why";
      first.textContent = "The flag turns the release off without a deploy.";
      root.prepend(heading, first);
      return handle;
    };
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawSecondOfSection,
    openTiming: timed.open,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await placeDecision({ runtime, view }, ask.id);
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBeGreaterThanOrEqual(1000));
    await waitFor(() => expect(scroller.style.getPropertyValue("overflow-anchor")).toBe(""));
    const card = view.container.querySelector(
      `[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`
    );
    if (card === null) throw new Error("the placed block draws no card");
    expect(card.closest(inboxOpenResultSelector(ask.id, "ask"))).not.toBeNull();
    expect(timed.open.ready).toBeGreaterThan(0);
    const box = card.getBoundingClientRect();
    expect(box.top).toBeGreaterThanOrEqual(0);
    expect(box.bottom).toBeLessThanOrEqual(300);
  } finally {
    view.unmount();
    timed.restore();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

/** Draws the decision block under its section's heading, `rollout`, with the block's question as
 *  the first block of its content, as the editor draws it: the fake editor fills no content hole. */
function drawQuestionUnderHeading(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const handle = await drawLiveAskBlock(SHIP_IT_BLOCK)(inner)(root, options);
    const heading = globalThis.document.createElement("h2");
    heading.dataset.blockId = "rollout";
    heading.textContent = "Rollout";
    root.prepend(heading);
    const question = globalThis.document.createElement("p");
    question.textContent = "Ship behind a flag?";
    root.querySelector("[data-dispatch-ask-block] > [data-proof-block-content]")?.append(question);
    return handle;
  };
}

// A decision card taller than the column's visible box comes in with its block's question, which
// stands above the card, at the box's top: brought in by its own top, the card would leave the
// question just above the view. Laid out as the first of these rows, with the card 400 px tall and
// the block's question, its content's first block, 24 px tall and 40 px above the card.
test("a placed decision whose card is taller than the column is brought in with its question at the column's top, not its card's", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches("[data-dispatch-ask-block] > [data-proof-block-content] > :first-child")) {
      return new DOMRect(0, 1960 - scrolled, 400, 24);
    }
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 400);
    }
    return real.call(this);
  });
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawQuestionUnderHeading,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await placeDecision({ runtime, view }, ask.id);
    const question = view.container.querySelector(
      "[data-dispatch-ask-block] > [data-proof-block-content] > :first-child"
    );
    if (question === null) throw new Error("the placed block draws no question");
    await waitFor(() => expect(question.getBoundingClientRect().top).toBe(0));
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A retired document's current text hides the block's content and draws the pane's question in
// the block's header slot, above the card: a card taller than the visible box comes in with that
// question at the box's top. Laid out as above, with the header's question 40 px above the card.
test("a decision in a retired document whose card is taller than the column is brought in with the question its header draws at the column's top", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(
    retiredText(`# Plan\n\n${SHIP_IT_BLOCK}`)
  );
  const asks = mockAskReads([ask]);
  const headerQuestion = "[data-inbox-decision] > [data-dispatch-ask-header] [data-ask-question]";
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches(headerQuestion)) return new DOMRect(0, 1960 - scrolled, 400, 24);
    if (this.matches(`[data-ask-card="${ask.id}"], [data-ask-record="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 400);
    }
    return real.call(this);
  });
  const { view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector(
          `[data-inbox-retired-context] [data-block-id="ship_it"] [data-inbox-decision-footer="${ask.id}"]`
        )
      ).not.toBeNull()
    );
    const question = view.container.querySelector(headerQuestion);
    if (question === null) throw new Error("the retired block's header draws no question");
    await waitFor(() => expect(question.getBoundingClientRect().top).toBe(0));
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

// On a phone the column keeps the strip's band clear at its top as scroll padding: a decision card
// taller than the column's visible box comes in with its question at the band's foot rather than
// behind the strip. Laid out as above, with a band of 44 px.
test("in a column that keeps a band clear at its top, a decision card taller than the visible box is brought in with its question at the band's foot", async () => {
  const band = 44;
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches("[data-dispatch-ask-block] > [data-proof-block-content] > :first-child")) {
      return new DOMRect(0, 1960 - scrolled, 400, 24);
    }
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 400);
    }
    return real.call(this);
  });
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawQuestionUnderHeading,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    screen.getByTestId("inbox-pane-scroller").style.scrollPaddingTop = `${band}px`;
    await earlyDecision(view.container);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(view.container.querySelector(placedFooter(ask.id))).not.toBeNull());
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(1960 - band));
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A question as long as the column is tall stands that far above its card: brought in with that
// question at the column's top, a card taller than the column would stand wholly below its foot.
// Laid out as the first of these rows, with the block's question 280 px tall and its top 300 px,
// the column's height, above the card's.
test("a placed decision whose card is taller than the column and whose question's top stands the column's height above the card's is brought in with its card's top at the column's top", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches("[data-dispatch-ask-block] > [data-proof-block-content] > :first-child")) {
      return new DOMRect(0, 1700 - scrolled, 400, 280);
    }
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 400);
    }
    return real.call(this);
  });
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawQuestionUnderHeading,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await placeDecision({ runtime, view }, ask.id);
    const card = view.container.querySelector(
      `[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`
    );
    if (card === null) throw new Error("the placed block draws no card");
    await waitFor(() => expect(card.getBoundingClientRect().top).toBe(0));
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A card that draws its own wording holds the question itself and marks its block's frame
// `data-ask-original`, which leaves the frame's content, the document's question in it, undrawn
// (`styles.css`): a browser reads the box of what is undrawn as empty, at the window's top, so the
// card comes in by its own top. Laid out as the first of these rows, with that question undrawn.
test("a placed decision whose card is taller than the column and draws its own wording is brought in with its card's top at the column's top", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches("[data-ask-original] > [data-proof-block-content] *")) {
      return new DOMRect(0, 0, 0, 0);
    }
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 400);
    }
    return real.call(this);
  });
  const drawOwnWording: (inner: CreateEditor) => CreateEditor =
    (inner) => async (root, options) => {
      const handle = await drawQuestionUnderHeading(inner)(root, options);
      root.querySelector("[data-dispatch-ask-block]")?.setAttribute("data-ask-original", "");
      return handle;
    };
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawOwnWording,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await placeDecision({ runtime, view }, ask.id);
    const card = view.container.querySelector(
      `[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`
    );
    if (card === null) throw new Error("the placed block draws no card");
    await waitFor(() => expect(card.getBoundingClientRect().top).toBe(0));
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

/** A retired document's admission: its room refused, with the disposition apart from
 *  retirement, which an answer can leave out. */
function retired(otherwise?: "writable" | "read_only"): BlockReadiness["admission"] {
  return (
    otherwise === undefined
      ? { code: "DOCUMENT_RETIRED", state: "refused" }
      : { code: "DOCUMENT_RETIRED", otherwise, state: "refused" }
  ) as BlockReadiness["admission"];
}

/** The decision's early form in the column, once it has drawn on the fake clock: waited for on
 *  real turns, which move no clock. */
async function earlyDecisionOnRealTurns(container: HTMLElement): Promise<HTMLElement> {
  const early = () =>
    container.querySelector<HTMLElement>('[data-inbox-pane-early] section[aria-label="Decision"]');
  await onRealTurns(() => early() !== null, "the column's early decision");
  const drawn = early();
  if (drawn === null) throw new Error("the column drew no early decision");
  return drawn;
}

/** Runs the fake clock past the build's wait (`FIRST_DRAW_WAIT_MS`), by which the column has built
 *  its document whatever its early stage did, and finds no room built: none for a retired
 *  document. */
async function settleWithNoRoom(runtime: { connections: unknown[]; editors: unknown[] }) {
  await tick(FIRST_DRAW_WAIT_MS + DOCUMENT_SETTLE_MS);
  expect(runtime.connections).toHaveLength(0);
  expect(runtime.editors).toHaveLength(0);
}

/** The retired document's current text as the text read answers it, holding `markdown`. */
function retiredText(markdown: string) {
  return {
    markdown,
    markdown_tree: renderedDocument(markdown).toJSON(),
    token: "token-1",
    unsettled: true,
    version: 3,
  } as unknown as Awaited<ReturnType<typeof api.getArtifactTextWithBlocks>>;
}

test("a decision in a retired document draws the notice, its question and the card its other disposition allows, with no Rewrite and no room", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    const early = await earlyDecisionOnRealTurns(view.container);
    expect(early).toHaveTextContent("This document is retired.");
    expect(early).toHaveTextContent("Ship behind a flag?");
    await onRealTurns(
      () => early.querySelector('input[type="radio"]') !== null,
      "the card's options to pick"
    );
    expect(within(early).getByRole("radio", { name: "Ship" })).toBeVisible();
    await userOnFakeClock().click(within(early).getByRole("button", { name: "More actions" }));
    await onRealTurns(
      () => globalThis.document.querySelector('[role="menuitem"]') !== null,
      "the card's More actions menu"
    );
    const items = within(globalThis.document.body).getAllByRole("menuitem");
    const names = items.map((item) => item.firstElementChild?.textContent ?? "");
    expect(names).not.toContain("Rewrite");
    expect(names).toContain("Decline to answer");
    await settleWithNoRoom(runtime);
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

test("a decision in a retired document that is otherwise read-only draws its record and nothing to answer", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("read_only"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    const early = await earlyDecisionOnRealTurns(view.container);
    expect(early).toHaveTextContent("This document is retired.");
    expect(within(early).getByRole("list", { name: "Options" })).toBeVisible();
    expect(within(early).queryByRole("textbox", ANSWER_BOX)).toBeNull();
    expect(within(early).queryByRole("radio")).toBeNull();
    await settleWithNoRoom(runtime);
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

/** What the column shows for a decision whose retired document's facts could not be read: the
 *  base's fall-back content with nothing that needs those facts, and no room or result. */
async function expectUnreadable(
  view: { container: HTMLElement },
  runtime: { connections: unknown[]; editors: unknown[] },
  ask: InboxRow
) {
  await onRealTurns(
    () => view.container.textContent?.includes("This question's facts could not be read.") === true,
    "the column saying the question's facts could not be read"
  );
  expect(screen.getByText("This question's facts could not be read.")).toBeVisible();
  const fallback = view.container.querySelector<HTMLElement>("[data-inbox-pane-fallback]");
  if (fallback === null) throw new Error("the column draws no fall-back");
  expect(fallback).toHaveTextContent("This document is retired.");
  expect(fallback).toHaveTextContent("Ship behind a flag?");
  for (const role of ["textbox", "radio", "checkbox"] as const) {
    expect(within(fallback).queryByRole(role)).toBeNull();
  }
  for (const name of [
    /Answer/,
    /Change answer/,
    /Ask back/,
    /Decline/,
    /Hand/,
    /Rewrite/,
    /More actions/,
    /Reply/,
    /Retry/,
  ]) {
    expect(within(fallback).queryByRole("button", { name })).toBeNull();
  }
  expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
  // The press's own fall-back: the question's card, never the early form or the placed block.
  expect(fallback.querySelector(`[data-ask-card="${ask.id}"]`)).not.toBeNull();
  expect(view.container.querySelector(`[data-inbox-decision="${ask.id}"]`)).toBeNull();
  await settleWithNoRoom(runtime);
}

test("a decision in a retired document whose other disposition is unknown shows its fall-back with nothing that needs that fact, and no room", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(readinessOf(retired()));
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    await expectUnreadable(view, runtime, ask);
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision's Reply row whose readiness read fails, in a retired document, shows its own fall-back with nothing that needs its facts, and no room", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "readiness failed" })
  );
  const retirement = spyOn(api, "artifactRetired").mockResolvedValue(true);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await expectUnreadable(view, runtime, ask);
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    retirement.mockRestore();
    asks.mockRestore();
  }
});

test("a decision whose readiness read fails, in a document the artifact read says is retired, shows its fall-back with nothing that needs its facts, and no room", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "readiness failed" })
  );
  const retirement = spyOn(api, "artifactRetired").mockResolvedValue(true);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    await expectUnreadable(view, runtime, ask);
    expect(retirement.mock.calls[0]?.[0]).toBe("artifact-1");
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    retirement.mockRestore();
    asks.mockRestore();
  }
});

test("a decision whose retired document's readiness answers without its block shows its fall-back with nothing that needs its facts, and no room", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const paragraph = renderedDocument("Not a decision.\n").firstChild?.toJSON();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue({
    ...readinessOf(retired("writable")),
    node: paragraph,
  } as BlockReadiness);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    await expectUnreadable(view, runtime, ask);
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision whose readiness read fails, with no retirement the artifact read can say, keeps the base's path and its room", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "readiness failed" })
  );
  const retirement = spyOn(api, "artifactRetired").mockResolvedValue(false);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(screen.queryByText("This question's facts could not be read.")).toBeNull();
    expect(view.container).not.toHaveTextContent("This document is retired.");
  } finally {
    view.unmount();
    readiness.mockRestore();
    retirement.mockRestore();
    asks.mockRestore();
  }
});

test("a newer readiness answer that holds the retired decision's facts replaces the failure with the completed retired result", async () => {
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "readiness failed" })
  );
  const retirement = spyOn(api, "artifactRetired").mockResolvedValue(true);
  const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const asks = mockAskReads([ask]);
  const { client, view } = renderPane({ ask, seed: (seeded) => seedDocument(seeded, document()) });
  try {
    expect(await screen.findByText("This question's facts could not be read.")).toBeVisible();
    readiness.mockResolvedValue(readinessOf(retired("writable")));
    await act(async () => client.invalidateQueries({ queryKey: ["block-readiness"] }));
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("This document is retired.");
    expect(await within(early).findByRole("radio", { name: "Ship" })).toBeVisible();
    expect(screen.queryByText("This question's facts could not be read.")).toBeNull();
  } finally {
    view.unmount();
    readiness.mockRestore();
    retirement.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

test("a decision in a retired document is placed at its block in the document's current text, with no editor, keeping its answer box", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const held = Promise.withResolvers<ReturnType<typeof retiredText>>();
  const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(() => held.promise);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    const early = await earlyDecision(view.container);
    const box = await within(early).findByRole<HTMLTextAreaElement>("textbox", ANSWER_BOX);
    const user = userEvent.setup();
    await user.click(box);
    await user.paste("Ship it after the fix");
    const question = early.querySelector<HTMLElement>("[data-ask-question]");
    if (question === null) throw new Error("the early form draws no question");
    await act(async () => held.resolve(retiredText(`# Plan\n\n${SHIP_IT_BLOCK}`)));
    const placed = await waitFor(() => {
      const host = view.container.querySelector<HTMLElement>(
        `[data-inbox-retired-context] [data-block-id="ship_it"] [data-inbox-decision-footer="${ask.id}"]`
      );
      if (host === null) throw new Error("the decision is not placed in the current text");
      return host;
    });
    expect(within(placed).getByRole("textbox", ANSWER_BOX)).toBe(box);
    // The question's painted element is moved into the block, never drawn again.
    expect(question.isConnected).toBe(true);
    expect(
      question.closest('[data-inbox-retired-context] [data-block-id="ship_it"]')
    ).not.toBeNull();
    expect(
      view.container.querySelectorAll("[data-inbox-retired-context] [data-ask-question]")
    ).toHaveLength(1);
    expect(box.value).toBe("Ship it after the fix");
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(screen.getByTestId("inbox-pane")).toHaveTextContent("This document is retired.");
    expect(
      view.container
        .querySelector('[data-inbox-retired-context] [data-block-id="ship_it"]')
        ?.matches(inboxOpenResultSelector(ask.id, "ask"))
    ).toBe(true);
    expect(runtime.connections).toHaveLength(0);
    expect(runtime.editors).toHaveLength(0);
  } finally {
    view.unmount();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

/** What `look` reads of a retired document's drawn text, drawn with every block a screen tall,
 *  given the decision's own block once it is placed there. */
async function withRetiredText<T>(markdown: string, look: (placed: HTMLElement) => T): Promise<T> {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(retiredText(markdown));
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const parent = this.parentElement;
    if (parent?.parentElement?.hasAttribute("data-inbox-retired-context") !== true) {
      return new DOMRect(0, 0, 0, 0);
    }
    const screen = window.innerHeight;
    return new DOMRect(0, [...parent.children].indexOf(this) * screen, 0, screen);
  });
  const asks = mockAskReads([ask]);
  const { view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    const block = await waitFor(() => {
      const placed = view.container.querySelector<HTMLElement>(
        `[data-inbox-retired-context] [data-block-id="ship_it"]:has([data-inbox-decision-footer="${ask.id}"])`
      );
      if (placed === null) throw new Error("the decision is not placed in the current text");
      return placed;
    });
    return look(block);
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
}

/** Each top-level block of a retired document's drawn text, in order, with whether it waits for
 *  the column's view before it is laid out: the decision's own block by that name, and any other
 *  by its words. */
function retiredBlocksWaiting(markdown: string): Promise<(string | boolean)[][]> {
  return withRetiredText(markdown, (placed) =>
    [...(placed.parentElement?.children ?? [])].map((each) => [
      each === placed ? "the decision's block" : (each.textContent ?? "").trim(),
      getComputedStyle(each).contentVisibility === "auto",
    ])
  );
}

// A waiting block keeps the containment of `content-visibility` while it is drawn, which would
// clip a long unbroken word at its edge where the text without it overflows. So the first time
// the browser draws it, it stops waiting, and draws as it would have.
test("a block of a retired document's current text that waits for the column's view stops waiting the first time the browser draws it", async () => {
  const waitingStyle = (block: HTMLElement) =>
    ["content-visibility", "contain-intrinsic-block-size", "overflow-clip-margin"].map(
      (property) => block.style.getPropertyValue(property) !== ""
    );
  const states = await withRetiredText(
    `# Plan\n\n${SHIP_IT_BLOCK}\nNext one.\n\nNext two.\n\nNext three.\n\nNext four.\n\nLater one.\n`,
    (placed) => {
      const later = [...(placed.parentElement?.children ?? [])].find(
        (each): each is HTMLElement =>
          each instanceof HTMLElement && each.textContent?.trim() === "Later one."
      );
      if (later === undefined) throw new Error("the text draws no later block");
      const drawn = (skipped: boolean) =>
        later.dispatchEvent(
          Object.assign(new Event("contentvisibilityautostatechange"), { skipped })
        );
      const waiting = waitingStyle(later);
      drawn(true);
      const stillSkipped = waitingStyle(later);
      drawn(false);
      return { drawnOnce: waitingStyle(later), stillSkipped, waiting };
    }
  );
  expect(states).toEqual({
    drawnOnce: [false, false, false],
    stillSkipped: [true, true, true],
    waiting: [true, true, true],
  });
});

// The text more than four screens past the decision's block waits for the column's view before
// the browser lays it out, so a long document's open lays out little more than the block's
// section. The four screens after the block are laid out as they are drawn: the browser lays a
// waiting block out once it nears the view, and the frame that opens the column would hold that
// work. A block holding preformatted text never waits: its lines do not wrap, and the containment
// that waiting brings would cut what stands past the column's edge out of the column's horizontal
// scroll.
test("a retired document's current text more than four screens past the decision's block waits for the column's view, and the four screens after it do not", async () => {
  const code = '```\nconst wide = "a line that does not wrap";\n```\n\n';
  expect(
    await retiredBlocksWaiting(
      `# Plan\n\nBefore the question.\n\n${SHIP_IT_BLOCK}\nNext one.\n\nNext two.\n\nNext three.\n\nNext four.\n\nLater one.\n\n${code}Later two.\n`
    )
  ).toEqual([
    ["Plan", false],
    ["Before the question.", false],
    ["the decision's block", false],
    ["Next one.", false],
    ["Next two.", false],
    ["Next three.", false],
    ["Next four.", false],
    ["Later one.", true],
    ['const wide = "a line that does not wrap";', false],
    ["Later two.", true],
  ]);
});

// So does the text more than four screens above the decision's section. Nothing of the section
// waits, nor the four screens above it: a block above the heading that came into layout as it
// neared the view would move the heading under the section bar while the bar or the open's first
// frame shows it. A block with no heading before it opens the column at the text's start, so
// nothing above it waits.
test("a retired document's current text more than four screens above the decision's section waits for the column's view, and its section, the four screens above it, or all of it above a block with no section, do not", async () => {
  const above = "Far one.\n\nFar two.\n\nNear one.\n\nNear two.\n\nNear three.\n\nNear four.\n\n";
  const near = [
    ["Near one.", false],
    ["Near two.", false],
    ["Near three.", false],
    ["Near four.", false],
  ];
  expect(
    await retiredBlocksWaiting(
      `# Plan\n\n${above}## The question\n\nIts context.\n\n${SHIP_IT_BLOCK}\nAfter the question.\n`
    )
  ).toEqual([
    ["Plan", true],
    ["Far one.", true],
    ["Far two.", true],
    ...near,
    ["The question", false],
    ["Its context.", false],
    ["the decision's block", false],
    ["After the question.", false],
  ]);
  expect(await retiredBlocksWaiting(`${above}${SHIP_IT_BLOCK}\nAfter the question.\n`)).toEqual([
    ["Far one.", false],
    ["Far two.", false],
    ...near,
    ["the decision's block", false],
    ["After the question.", false],
  ]);
});

test("a retired document's current text that cannot be read, or holds no such block, says so and keeps the question", async () => {
  for (const answer of ["failed", "missing"] as const) {
    const ask = decisionAsk();
    const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
      readinessOf(retired("writable"))
    );
    const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(async () => {
      if (answer === "failed") throw new ApiError(500, { code: "INTERNAL", error: "down" });
      return retiredText("# Plan\n\nNo decision here.\n");
    });
    const asks = mockAskReads([ask]);
    const { runtime, view } = renderPane({
      ask,
      seed: (client) => seedDocument(client, document()),
    });
    try {
      const early = await earlyDecision(view.container);
      expect(
        await screen.findByText(
          answer === "failed"
            ? "The document's current text could not be read."
            : "The document's current text holds no such question."
        )
      ).toBeVisible();
      expect(early).toHaveTextContent("Ship behind a flag?");
      expect(within(early).getByRole("textbox", ANSWER_BOX)).toBeVisible();
      expect(runtime.connections).toHaveLength(0);
    } finally {
      view.unmount();
      readiness.mockRestore();
      text.mockRestore();
      asks.mockRestore();
    }
  }
});

// A display tree this build cannot draw - a node its schema does not hold - is the current text
// failing as surely as a refused read, and the question the reader has stays theirs.
test("a retired document's current text that cannot be drawn says so and keeps the completed question", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    ...retiredText(`# Plan\n\n${SHIP_IT_BLOCK}`),
    markdown_tree: { content: [{ type: "a_block_this_build_lacks" }], type: "doc" },
  } as unknown as Awaited<ReturnType<typeof api.getArtifactTextWithBlocks>>);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    const early = await earlyDecision(view.container);
    await waitFor(() => expect(text).toHaveBeenCalled());
    expect(await screen.findByText("The document's current text could not be read.")).toBeVisible();
    expect(early.isConnected).toBe(true);
    expect(early).toHaveTextContent("This document is retired.");
    expect(early).toHaveTextContent("Ship behind a flag?");
    expect(within(early).getByRole("textbox", ANSWER_BOX)).toBeVisible();
    expect(runtime.connections).toHaveLength(0);
  } finally {
    view.unmount();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

test("a decision on the column's path to its document scopes its own placed card for the open, and no other block's", async () => {
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const other = decisionAsk({
    block_id: "hold_it",
    id: "ask-other",
    question: "Hold the rollout?",
  });
  const asks = mockAskReads([ask, other]);
  const drawBoth: (inner: CreateEditor) => CreateEditor = (inner) => async (root, options) => {
    const handle = await drawLiveAskBlock(SHIP_IT_BLOCK)(inner)(root, options);
    const nodeViews = handle.view.props.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    root.append(construct(askNodeOf(":::ask{#hold_it}\nHold the rollout?\n:::\n")).dom);
    return handle;
  };
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawBoth,
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [ask, other]);
    },
  });
  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    const cardOf = (id: string) => {
      const card = view.container.querySelector<HTMLElement>(
        `[data-dispatch-ask-block="${id}"] [data-ask-card]`
      );
      if (card === null) throw new Error(`block ${id} draws no card`);
      return card;
    };
    await waitFor(() =>
      expect(cardOf("ship_it").querySelectorAll("[data-inbox-open-body]").length).toBeGreaterThan(0)
    );
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    const other = await waitFor(() => cardOf("hold_it"));
    expect(other.querySelector('[elementtiming^="inbox-open:"]')).toBeNull();
    expect(other.querySelector("[data-inbox-open-body]")).toBeNull();
    const selector = inboxOpenResultSelector(ask.id, "ask");
    expect(
      view.container.querySelector('[data-dispatch-ask-block="ship_it"]')?.matches(selector)
    ).toBe(true);
    expect(
      view.container.querySelector('[data-dispatch-ask-block="hold_it"]')?.matches(selector)
    ).toBe(false);
  } finally {
    view.unmount();
    asks.mockRestore();
  }
});

/** A decision block's header, its footer's ask card (an `<article>`) and that card's option rows,
 *  as elements. */
interface DrawnDecision {
  readonly article: Element | null;
  readonly header: Element | null;
  readonly rows: readonly (Element | null)[];
}

/** The pane on the first of `decisions`, the decision blocks of one document, each read ready at
 *  once; `place` waits for the first one's early form and places it under its block. The asks of
 *  `elsewhere` are read too, and drawn in no block of it. */
function renderDecisions(
  decisions: readonly { readonly ask: InboxRow; readonly markdown: string }[],
  elsewhere: readonly InboxRow[] = []
) {
  const readiness = spyOn(api, "blockReadiness").mockImplementation(async (_artifact, blockId) =>
    readinessOf(
      { state: "writable" },
      {},
      decisions.find(({ ask }) => ask.block_id === blockId)?.markdown
    )
  );
  const asks = mockAskReads([...decisions.map(({ ask }) => ask), ...elsewhere]);
  // Each block's node view, by block id, as the editor drew it.
  const views = new Map<string, { dom: HTMLElement; destroy(): void }>();
  const drawAll: (inner: CreateEditor) => CreateEditor = (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const nodeViews = handle.view.props.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement; destroy(): void }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    for (const { ask, markdown } of decisions) {
      views.set(ask.block_id ?? "", construct(askNodeOf(markdown)));
    }
    root.replaceChildren(...[...views.values()].map(({ dom }) => dom));
    return handle;
  };
  const first = decisions[0];
  if (first === undefined) throw new Error("no decision to open");
  const pane = renderPane({
    ask: first.ask,
    createEditor: drawAll,
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(
        ["asks", "CORE-1"],
        decisions.map(({ ask }) => ask)
      );
    },
  });
  const container = pane.view.container;
  const blockOf = (blockId: string) => {
    const block = container.querySelector<HTMLElement>(`[data-dispatch-ask-block="${blockId}"]`);
    if (block === null) throw new Error(`no block ${blockId}`);
    return block;
  };
  const drawnIn = (blockId: string): DrawnDecision => {
    const block = blockOf(blockId);
    return {
      article: block.querySelector("[data-dispatch-ask-footer] article[data-ask-card]"),
      header: block.querySelector("[data-dispatch-ask-header]")?.firstElementChild ?? null,
      rows: [...block.querySelectorAll('input[type="radio"]')].map((radio) =>
        radio.closest("label")
      ),
    };
  };
  return {
    ...pane,
    blockOf,
    drawnIn,
    /** How many readers of the ask's thread are mounted: its card's, while it stands. */
    threadReaders: (askId: string) =>
      pane.client
        .getQueryCache()
        .findAll({ queryKey: ["ask-thread", askId] })
        .reduce((count, query) => count + query.getObserversCount(), 0),
    views,
    /** Whether the block draws the very header, footer article and option rows it drew in
     *  `drawn`. */
    keeps: (blockId: string, drawn: DrawnDecision) => {
      const now = drawnIn(blockId);
      return (
        now.header === drawn.header &&
        now.article === drawn.article &&
        now.rows.length === drawn.rows.length &&
        now.rows.every((row, index) => row === drawn.rows[index])
      );
    },
    place: async () => {
      await earlyDecision(container);
      await waitFor(() => expect(pane.runtime.connections).toHaveLength(1));
      act(() => pane.runtime.sync());
      await waitFor(() =>
        expect(container.querySelector(placedFooter(first.ask.id))).not.toBeNull()
      );
      await waitFor(() =>
        expect(decisions.every(({ ask }) => drawnIn(ask.block_id ?? "").rows.length > 1)).toBe(true)
      );
    },
    restore: () => {
      pane.view.unmount();
      readiness.mockRestore();
      asks.mockRestore();
    },
    /** Selects `ask`, under `open` where a press timed one, and waits for its block to carry the
     *  selection. */
    select: async (ask: InboxRow, open?: InboxOpenTiming) => {
      pane.rerender(ask, open);
      await waitFor(() =>
        expect(blockOf(ask.block_id ?? "").getAttribute("data-inbox-decision")).toBe(ask.id)
      );
    },
  };
}

const SHIP_IT_DECISION = {
  ask: decisionAsk({ options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }] }),
  markdown: SHIP_IT_BLOCK,
};
const HOLD_IT_DECISION = {
  ask: decisionAsk({
    block_id: "hold_it",
    id: "ask-hold",
    options: [{ label: "Wait" }, { label: "Go" }],
    question: "Hold the rollout?",
  }),
  markdown: ":::ask{#hold_it}\nHold the rollout?\n\n- Wait\n- Go\n:::\n",
};
const REVIEW_IT_DECISION = {
  ask: decisionAsk({
    block_id: "review_it",
    id: "ask-review",
    options: [{ label: "Review" }, { label: "Skip" }],
    question: "Review it first?",
  }),
  markdown: ":::ask{#review_it}\nReview it first?\n\n- Review\n- Skip\n:::\n",
};

// The footer the early form moved into a decision's block stays that block's while the reader
// selects another decision of the document: as the base keeps each block's own footer, neither
// block mounts its card or an option row again, and a pick made before Answer stays.
test("a placed decision's footer stays in its block while another decision of the document is selected, and neither block mounts its card or an option row again", async () => {
  const ship = SHIP_IT_DECISION.ask;
  const hold = HOLD_IT_DECISION.ask;
  const pane = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION]);
  const { blockOf, drawnIn, keeps } = pane;
  try {
    await pane.place();
    await userEvent.setup().click(within(blockOf("ship_it")).getByRole("radio", { name: "Hold" }));
    const shipIt = drawnIn("ship_it");
    const holdIt = drawnIn("hold_it");
    expect(
      [shipIt, holdIt].every(({ article, header }) => article !== null && header !== null)
    ).toBe(true);

    await pane.select(hold);
    expect(keeps("ship_it", shipIt)).toBe(true);
    expect(keeps("hold_it", holdIt)).toBe(true);
    expect(within(blockOf("ship_it")).getByRole("radio", { name: "Hold" })).toBeChecked();
    // Left behind, the footer is no longer the open's: its tags keep the value they were built
    // with, since nothing draws it again.
    expect(blockOf("ship_it").hasAttribute("data-inbox-decision")).toBe(false);
    expect(blockOf("ship_it").querySelector("[data-inbox-decision-footer]")).toBeNull();

    await pane.select(ship);
    await waitFor(() =>
      expect(blockOf("ship_it").querySelector(placedFooter(ship.id))).not.toBeNull()
    );
    expect(keeps("ship_it", shipIt)).toBe(true);
    expect(keeps("hold_it", holdIt)).toBe(true);
    expect(within(blockOf("ship_it")).getByRole("radio", { name: "Hold" })).toBeChecked();
    expect(blockOf("hold_it").hasAttribute("data-inbox-decision")).toBe(false);
    // Selected again, the footer is the open's once more.
    expect(
      blockOf("ship_it").querySelector(
        `[data-inbox-decision-footer="${ship.id}"] [data-inbox-open-body]`
      ) !== null
    ).toBe(true);
    expect(pane.view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
  } finally {
    pane.restore();
  }
});

// A decision whose block the built document already draws keeps that block's own card when it is
// selected, even with its readiness already read on an earlier visit: no early footer moves into a
// block that draws one.
test("a decision selected again in its built document keeps its block's own card, though its readiness is already read", async () => {
  const hold = HOLD_IT_DECISION.ask;
  const review = REVIEW_IT_DECISION.ask;
  const pane = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION, REVIEW_IT_DECISION]);
  const { blockOf, client, drawnIn, keeps } = pane;
  try {
    await pane.place();
    await pane.select(hold);
    await waitFor(() =>
      expect(
        client
          .getQueryCache()
          .findAll({ queryKey: ["block-readiness", "artifact-1", "hold_it"] })
          .some((query) => query.state.data !== undefined)
      ).toBe(true)
    );
    await pane.select(review);
    const holdIt = drawnIn("hold_it");
    expect(holdIt.article !== null).toBe(true);

    await pane.select(hold);
    expect(keeps("hold_it", holdIt)).toBe(true);
    expect(blockOf("hold_it").querySelector("[data-inbox-decision-footer]")).toBeNull();
    expect(pane.view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
  } finally {
    pane.restore();
  }
});

// A footer a block keeps goes with that block: once the editor draws the block away, nothing of
// the footer stays mounted.
test("a kept decision footer is released once the editor draws its block away", async () => {
  const ship = SHIP_IT_DECISION.ask;
  const pane = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION]);
  try {
    await pane.place();
    await pane.select(HOLD_IT_DECISION.ask);
    expect(pane.threadReaders(ship.id)).toBeGreaterThan(0);

    const block = pane.views.get("ship_it");
    if (block === undefined) throw new Error("no node view for ship_it");
    act(() => {
      block.dom.remove();
      block.destroy();
    });
    await waitFor(() => expect(pane.threadReaders(ship.id)).toBe(0));
  } finally {
    pane.restore();
  }
});

// Every footer the blocks of a document keep goes with that document, the selected decision's
// among them.
test("the kept decision footers are released once the column leaves their document", async () => {
  const ship = SHIP_IT_DECISION.ask;
  const elsewhere = decisionAsk({
    block_artifact: { id: "artifact-2", primary: false, slug: "talk-md" },
    block_id: "elsewhere",
    id: "ask-elsewhere",
  });
  const pane = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION]);
  try {
    await pane.place();
    await pane.select(HOLD_IT_DECISION.ask);
    await pane.select(ship);
    expect(pane.threadReaders(ship.id)).toBeGreaterThan(0);

    pane.rerender(elsewhere);
    await waitFor(() => expect(pane.threadReaders(ship.id)).toBe(0));
  } finally {
    pane.restore();
  }
});

/** A decision of the document with no options, whose card draws no option row. */
const BARE_IT_DECISION = {
  ask: decisionAsk({ block_id: "bare_it", id: "ask-bare", options: [], question: "Ship it bare?" }),
  markdown: ":::ask{#bare_it}\nShip it bare?\n:::\n",
};
/** A decision of the document whose block holds no question, so it cannot be answered. */
const BLANK_IT_DECISION = {
  ask: decisionAsk({ block_id: "blank_it", id: "ask-blank", options: [{ label: "Ship" }] }),
  markdown: ":::ask{#blank_it}\n- Ship\n:::\n",
};

// Once the editor has drawn the document, a decision selected there gets no early form: its
// result is its block, whose question is the editor's untagged content, and whose card draws no
// option row where it has no options, and no card at all where its block is malformed.
for (const { decision, kind, drawn } of [
  {
    decision: BARE_IT_DECISION,
    drawn: (block: HTMLElement) =>
      block.querySelector("[data-dispatch-ask-footer] article") !== null,
    kind: "with no options and no replies",
  },
  {
    decision: BLANK_IT_DECISION,
    drawn: (block: HTMLElement) => block.textContent?.includes("The question is empty") === true,
    kind: "whose block is malformed",
  },
]) {
  test(`a decision ${kind}, selected in a document the editor has already drawn, ends its open at a native paint of its block`, async () => {
    const pane = renderDecisions([SHIP_IT_DECISION, decision]);
    pane.view.container.id = "main-content";
    pane.client.setQueryData(agentStatesQuery(["session:session-1"]).queryKey, []);
    let watched: WatchedOpen | undefined;
    try {
      await earlyDecision(pane.view.container);
      await waitFor(() => expect(pane.runtime.connections).toHaveLength(1));
      act(() => pane.runtime.sync());
      await waitFor(() => expect(drawn(pane.blockOf(decision.ask.block_id ?? ""))).toBe(true));
      watched = watchedOpen();
      await pane.select(decision.ask, watched.open);
      const tagged = await taggedInView(decision.ask);
      const paintedAt = performance.now();
      act(() => watched?.paint(tagged.map((element) => elementPaint(element, paintedAt))));
      expectMarkedAt(watched, paintedAt);
    } finally {
      pane.restore();
      watched?.restore();
    }
  });
}

// An answer still out on a kept footer is the block's, as on the base's own card: the reader
// selecting another decision leaves it out there, and its refusal shows on that block's card.
test("an answer still out on a kept footer stays out while another decision is selected, and its refusal shows on that block's card", async () => {
  const ship = SHIP_IT_DECISION.ask;
  const held = Promise.withResolvers<Ask>();
  const answer = answerAskAnswers().mockImplementation(() => held.promise);
  const pane = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION]);
  try {
    await pane.place();
    const user = userEvent.setup();
    const shipBlock = within(pane.blockOf("ship_it"));
    await user.click(shipBlock.getByRole("radio", { name: "Hold" }));
    await user.click(shipBlock.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    const shipIt = pane.drawnIn("ship_it");

    await pane.select(HOLD_IT_DECISION.ask);
    expect(pane.keeps("ship_it", shipIt)).toBe(true);
    await act(async () => {
      held.reject(new ApiError(400, { error: "Dispatch refused this answer." }));
      await held.promise.catch(() => {});
    });
    const card = pane.drawnIn("ship_it").article;
    if (!(card instanceof HTMLElement)) throw new Error("the kept footer draws no card");
    expect((await within(card).findByRole("alert")).textContent).toContain(
      "Could not save your answer."
    );
    expect(within(pane.blockOf("hold_it")).queryByRole("alert")).toBeNull();
    expect(answer.mock.calls.map(([id]) => id)).toEqual([ship.id]);
  } finally {
    pane.restore();
  }
});

/** The controls a decision block's card offers, and the items of its More actions menu. */
async function controlsOf(block: HTMLElement): Promise<readonly string[]> {
  const controls = ["button", "radio", "checkbox", "textbox", "combobox"].flatMap((role) =>
    within(block)
      .queryAllByRole(role)
      .map((element) => `${role}: ${element.getAttribute("aria-label") ?? element.textContent}`)
  );
  await userEvent.setup().click(within(block).getByRole("button", { name: "More actions" }));
  const menu = await within(globalThis.document.body).findByRole("menu", { name: "More actions" });
  const items = within(menu)
    .queryAllByRole("menuitem")
    .map((item) => `menuitem: ${item.textContent}`);
  await userEvent.setup().keyboard("{Escape}");
  return [...controls, ...items];
}

// A kept footer is the block's own card in all but its instance: it offers the controls and the
// menu the block draws for the same ask where the Inbox never moved a footer in.
test("a kept footer offers the controls and the menu its block's own card offers", async () => {
  const own = renderDecisions([HOLD_IT_DECISION, SHIP_IT_DECISION]);
  let base: readonly string[];
  try {
    await own.place();
    base = await controlsOf(own.blockOf("ship_it"));
  } finally {
    own.restore();
  }
  const kept = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION]);
  try {
    await kept.place();
    await kept.select(HOLD_IT_DECISION.ask);
    expect(base.some((control) => control.startsWith("menuitem: "))).toBe(true);
    expect(await controlsOf(kept.blockOf("ship_it"))).toEqual(base);
  } finally {
    kept.restore();
  }
});

/** The column on a comment thread of the spec, whose document it builds and whose editor waits on
 *  its room, so that nothing of the document is drawn; `select` moves it to `ask`'s decision of
 *  the same document. */
function threadThenDecision(ask: InboxRow) {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const getComment = spyOn(api, "getComment").mockImplementation(async (id) => ({
    comment: rootComment(id, "CORE-1"),
    replies: [],
  }));
  const asks = mockAskReads([ask]);
  const thread = threadRow({
    anchor: anchor({ block_id: "b-1" }),
    issue: { key: "CORE-1", title: "Fix the thing" },
  });
  const column = renderColumn({ kind: "thread", thread }, SHIP_IT_UNDER_ROLLOUT, (client) =>
    seedDocument(client, document())
  );
  return {
    ...column,
    restore: () => {
      column.view.unmount();
      asks.mockRestore();
      getComment.mockRestore();
      listAgents.mockRestore();
    },
    select: async () => {
      await waitFor(() => expect(column.runtime.connections).toHaveLength(1));
      expect(column.runtime.editors).toHaveLength(0);
      column.rerender({ ask, kind: "ask" });
    },
  };
}

// A built document whose editor has drawn nothing draws no card of its own, so a decision of it
// draws its early form at once, as it does before its document is built.
test("a decision selected after a thread built its document draws its early form at once while the editor has drawn nothing", async () => {
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const column = threadThenDecision(decisionAsk());
  try {
    await column.select();
    const early = await earlyDecision(column.view.container);
    expect(within(early).getByRole("article", { name: "Urgency: Medium" })).toBeTruthy();
  } finally {
    column.restore();
    readiness.mockRestore();
  }
});

// A document the pane built and that its decision's readiness now reads as retired opens no room:
// the decision draws its early form and its retired context, as one opened first does.
test("a decision in a document retired after the pane built it draws its early form and its retired context", async () => {
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const column = threadThenDecision(
    decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] })
  );
  try {
    await column.select();
    const early = await earlyDecision(column.view.container);
    expect(early).toHaveTextContent("This document is retired.");
    await waitFor(() =>
      expect(column.view.container.querySelector("[data-inbox-retired-context]")).not.toBeNull()
    );
  } finally {
    column.restore();
    readiness.mockRestore();
  }
});

// A decision's footer element leaves the early form once the next decision's takes its place:
// back on a decision whose readiness is read, the form stays drawn and holds that decision's
// footer alone, never the emptied element of the one before.
test("the early form holds the selected decision's footer element alone after the reader moves between decisions", async () => {
  const first = decisionAsk({
    block_id: "hold_it",
    id: "ask-first",
    question: "Hold the rollout?",
  });
  const next = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(async (_artifact, blockId) =>
    blockId === "hold_it"
      ? readinessOf({ state: "writable" }, {}, ":::ask{#hold_it}\nHold the rollout?\n:::\n")
      : readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([first, next]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  try {
    const { rerender, view } = renderPane({ ask: first });
    const footerOf = (ask: InboxRow) =>
      view.container.querySelector(`[data-inbox-decision-footer="${ask.id}"]`);
    try {
      await earlyDecision(view.container);
      rerender(next);
      await waitFor(() => expect(footerOf(next)).not.toBeNull());
      const section = await earlyDecision(view.container);
      rerender(first);
      await waitFor(() => expect(footerOf(first)).not.toBeNull());
      expect(await earlyDecision(view.container)).toBe(section);
      // The footer's own element, and the holder the early form moved it into.
      const holder = footerOf(first)?.parentElement?.parentElement;
      expect(holder?.children.length).toBe(1);
    } finally {
      view.unmount();
    }
  } finally {
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A document retired after its live editor drew the decision's block takes that editor, and the
// block's own card with it, away: the decision draws its early form with the retired notice, and
// its retired context, in their place, never a skeleton.
test("a decision whose document is retired after its live editor drew the block draws its early form and its retired notice", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const held = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => held.promise);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [ask]);
    },
  });
  try {
    // The build's wait passes with the readiness read still out, so the document is built and
    // its editor draws the block's own card.
    await tick(FIRST_DRAW_WAIT_MS + DOCUMENT_SETTLE_MS);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await tick(100);
    await waitFor(() => expect(view.container.querySelectorAll("[data-ask-card]")).toHaveLength(1));
    await act(async () => held.resolve(readinessOf(retired("writable"))));
    await tick(100);
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    expect(early?.textContent?.includes("This document is retired.")).toBe(true);
    expect(view.container.querySelector("[data-inbox-retired-context]") !== null).toBe(true);
    expect(view.container.querySelector('[role="status"][aria-label^="Opening"]')).toBeNull();
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

/** The page feed's event `type` on CORE-1, with `payload`. */
function coreEvent(type: DispatchEvent["type"], payload: Record<string, unknown>): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-10-26T00:00:00Z",
    id: 12,
    issue_key: "CORE-1",
    notify: true,
    payload,
    project: "CORE",
    seq: 4,
    type,
  } as DispatchEvent;
}

/** Marks stale in `client` what the page's feed marks for its event `type` on CORE-1. */
async function feedEvent(
  client: QueryClient,
  type: DispatchEvent["type"],
  payload: Record<string, unknown>
): Promise<void> {
  await act(async () =>
    refreshQueries(client, eventRefreshTargets(coreEvent(type, payload), "alice"))
  );
}

// A readiness answer says what the document admitted when it was read. The document's retirement
// after it, which the feed reports, takes the column off that answer: a decision drawn live is
// drawn as the retired question it now is.
test("a decision drawn live from its readiness is drawn retired once the feed reports its document retired", async () => {
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  try {
    const early = await earlyDecision(view.container);
    expect(await within(early).findByRole("radio", { name: "Ship" })).toBeVisible();
    expect(early).not.toHaveTextContent("This document is retired.");
    readiness.mockResolvedValue(readinessOf(retired("read_only")));
    await feedEvent(client, "document.retired", {
      artifact_id: "artifact-1",
      name: "spec.md",
      reason: "Converted to decision blocks.",
    });
    await waitFor(() =>
      expect(screen.getByTestId("inbox-pane")).toHaveTextContent("This document is retired.")
    );
    expect(within(screen.getByTestId("inbox-pane")).queryAllByRole("radio")).toEqual([]);
  } finally {
    view.unmount();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

// A retired document's decision is read-only while its issue is closed, as its readiness answer
// says. The issue's reopen, which the feed reports, moves that admission: the column reads it
// again, and the decision gets the actions its rules permit.
test("a retired decision opened on a closed issue gets its actions once the feed reports the issue reopened", async () => {
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("read_only"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  try {
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("This document is retired.");
    expect(within(early).queryAllByRole("radio")).toEqual([]);
    readiness.mockResolvedValue(readinessOf(retired("writable")));
    await feedEvent(client, "issue.updated", {
      assignee: "alice@example.com",
      blocked_by: [],
      changed: ["status", "closed_at"],
      closed_at: null,
      components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
      key: "CORE-1",
      parent: null,
      priority: 1,
      priority_from: null,
      project: "CORE",
      resolved_priority: 1,
      status: "todo",
      title: "Ship the release",
    });
    const pane = screen.getByTestId("inbox-pane");
    expect(await within(pane).findByRole("radio", { name: "Ship" })).toBeVisible();
    expect(within(pane).getByRole("button", { name: "Ask back" })).toBeVisible();
    await userEvent.setup().click(within(pane).getByRole("button", { name: "More actions" }));
    const menu = await within(globalThis.document.body).findByRole("menu", {
      name: "More actions",
    });
    const items = within(menu)
      .getAllByRole("menuitem")
      .map((item) => item.firstElementChild?.textContent ?? "");
    expect(items).toContain("Hand this question to…");
    expect(items).toContain("Decline to answer");
  } finally {
    view.unmount();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

// The same holds for the block's own facts: a version of the document that edits the block,
// which the feed reports, takes the early form off the readiness answer read before it.
test("a decision drawn from its readiness draws its block's edited question once the feed reports the version", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  try {
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("Ship behind a flag?");
    readiness.mockResolvedValue(
      readinessOf(
        { state: "writable" },
        {},
        ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
      )
    );
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    await waitFor(() => expect(early).toHaveTextContent("Ship behind a canary?"));
    expect(early).not.toHaveTextContent("Ship behind a flag?");
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// An answer already out when the feed reports such a version was composed before it: the column
// draws nothing of it, and draws the answer read after the version.
test("a decision's readiness answer still out when the feed reports its block's version draws nothing, and the answer read after it draws the edited question", async () => {
  const ask = decisionAsk();
  const held = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => held.promise)
    .mockResolvedValue(
      readinessOf(
        { state: "writable" },
        {},
        ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
      )
    );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(1));
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    await act(async () => held.resolve(readinessOf({ state: "writable" })));
    const early = await earlyDecision(view.container);
    await waitFor(() => expect(early).toHaveTextContent("Ship behind a canary?"));
    expect(readiness).toHaveBeenCalledTimes(2);
    expect(drawnStale).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// So is an answer the column read on an earlier visit, which the feed has reported changed since:
// back on its decision, the column draws nothing of it, and draws the answer read again.
test("a decision selected again after the feed reports its block's version draws nothing of the answer read before it, and draws the answer read again", async () => {
  const ask = decisionAsk();
  const other = decisionAsk({
    block_id: "hold_it",
    id: "ask-other",
    question: "Hold the rollout?",
  });
  const again = Promise.withResolvers<BlockReadiness>();
  let shipReads = 0;
  const readiness = spyOn(api, "blockReadiness").mockImplementation((_artifact, blockId) => {
    if (blockId === "hold_it") {
      return Promise.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#hold_it}\nHold the rollout?\n\n- Hold\n- Go\n:::\n"
        )
      );
    }
    shipReads += 1;
    return shipReads === 1 ? Promise.resolve(readinessOf({ state: "writable" })) : again.promise;
  });
  const asks = mockAskReads([ask, other]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, rerender, view } = renderPane({ ask });
  let selectedAgain = false;
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (selectedAgain && early?.textContent?.includes("Ship behind a flag?")) {
      drawnStale.push(early.textContent);
    }
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship behind a flag?");
    rerender(other);
    await waitFor(() =>
      expect(screen.getByTestId("inbox-pane")).toHaveTextContent("Hold the rollout?")
    );
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    selectedAgain = true;
    rerender(ask);
    await waitFor(() => expect(shipReads).toBe(2));
    await act(async () =>
      again.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship behind a canary?");
    expect(drawnStale).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// An answer stays marked stale while the read its version asked for is out, so a second version
// reported then marks nothing more, and that read's answer clears the mark: the read the second
// version is owed (`owesRefresh`) still has to come. The column, its owner's read held so no
// early form has drawn, draws nothing of the first read's answer, and draws the read after both.
test("a decision's readiness read out when the feed reports a second version draws nothing of its answer, and the read after both versions draws", async () => {
  const ask = decisionAsk();
  const second = Promise.withResolvers<BlockReadiness>();
  const owner = Promise.withResolvers<IssueDetails>();
  getIssue.mockImplementation(() => owner.promise);
  const readiness = spyOn(api, "blockReadiness")
    .mockResolvedValueOnce(readinessOf({ state: "writable" }))
    .mockImplementationOnce(() => second.promise)
    .mockResolvedValue(
      readinessOf(
        { state: "writable" },
        {},
        ":::ask{#ship_it}\nShip behind a rollback?\n\n- Ship: Release it\n- Hold\n:::\n"
      )
    );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    const text = early?.textContent ?? "";
    if (text !== "" && !text.includes("Ship behind a rollback?")) drawnStale.push(text);
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    await waitFor(() =>
      expect(
        client.getQueryState(decisionReadinessQuery("artifact-1", "ship_it").queryKey)?.status
      ).toBe("success")
    );
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(2));
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    await act(async () =>
      second.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    await act(async () => owner.resolve({ closed_at: null } as unknown as IssueDetails));
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship behind a rollback?");
    expect(readiness).toHaveBeenCalledTimes(3);
    expect(drawnStale).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The early form drawn on an earlier selection of a decision went with that selection, so back on
// the decision after the feed reports a change, the column draws nothing of the answer read
// before, though no other decision's early form drew in between.
test("a decision selected again, after a decision whose readiness never answered and a version the feed reports, draws nothing of the answer read before it, and draws the answer read again", async () => {
  const ask = decisionAsk();
  const other = decisionAsk({
    block_id: "hold_it",
    id: "ask-other",
    question: "Hold the rollout?",
  });
  const again = Promise.withResolvers<BlockReadiness>();
  let shipReads = 0;
  const readiness = spyOn(api, "blockReadiness").mockImplementation((_artifact, blockId) => {
    if (blockId === "hold_it") return new Promise(() => {});
    shipReads += 1;
    return shipReads === 1 ? Promise.resolve(readinessOf({ state: "writable" })) : again.promise;
  });
  const asks = mockAskReads([ask, other]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, rerender, view } = renderPane({ ask });
  let selectedAgain = false;
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (selectedAgain && early?.textContent?.includes("Ship behind a flag?")) {
      drawnStale.push(early.textContent);
    }
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship behind a flag?");
    rerender(other);
    await waitFor(() =>
      expect(readiness.mock.calls.some(([, blockId]) => blockId === "hold_it")).toBe(true)
    );
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    selectedAgain = true;
    rerender(ask);
    await waitFor(() => expect(shipReads).toBe(2));
    await act(async () =>
      again.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship behind a canary?");
    expect(drawnStale).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The feed hands an event's refresh over at the end of its batch window, and an answer already
// read when the event arrived is no newer than one that lands inside the window: the column, its
// owner's read answering inside the window, draws nothing of it, and draws the read after.
test("a decision whose readiness answer is already read when the feed hears its block's version draws nothing of it inside the batch window, and draws the answer read after the version", async () => {
  const ask = decisionAsk();
  const owner = Promise.withResolvers<IssueDetails>();
  getIssue.mockImplementation(() => owner.promise);
  const readiness = spyOn(api, "blockReadiness")
    .mockResolvedValueOnce(readinessOf({ state: "writable" }))
    .mockResolvedValue(
      readinessOf(
        { state: "writable" },
        {},
        ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
      )
    );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  function Feed(): ReactNode {
    useEventFeed();
    return null;
  }
  const feed = render(
    <QueryClientProvider client={client}>
      <Feed />
    </QueryClientProvider>
  );
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    await waitFor(() =>
      expect(
        client.getQueryState(decisionReadinessQuery("artifact-1", "ship_it").queryKey)?.status
      ).toBe("success")
    );
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    const version = coreEvent("artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    act(() => onEvent(String(version.id), version));
    await act(async () => owner.resolve({ closed_at: null } as unknown as IssueDetails));
    await waitFor(() =>
      expect(
        view.container.querySelector('[data-inbox-pane-early] section[aria-label="Decision"]')
      ).toHaveTextContent("Ship behind a canary?")
    );
    expect(drawnStale).toEqual([]);
  } finally {
    watch.disconnect();
    feed.unmount();
    subscription.mockRestore();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The read a version is owed, sent once an answer read before the version lands, can fail. That
// answer is no more current for it: the early stage ends as a failed read ends it, drawing
// nothing of the answer.
test("a decision whose readiness read owed after a version fails draws nothing of the answer read before the version, and ends its early stage as a failed read does", async () => {
  const ask = decisionAsk();
  const owner = Promise.withResolvers<IssueDetails>();
  getIssue.mockImplementation(() => owner.promise);
  const first = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => first.promise)
    .mockRejectedValue(new ApiError(500, { code: "INTERNAL", error: "readiness failed" }));
  const retirement = spyOn(api, "artifactRetired").mockResolvedValue(false);
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, view } = renderPane({ ask });
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(1));
    await feedEvent(client, "artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    await act(async () => first.resolve(readinessOf({ state: "writable" })));
    await waitFor(() =>
      expect(
        client.getQueryState(decisionReadinessQuery("artifact-1", "ship_it").queryKey)?.status
      ).toBe("error")
    );
    expect(readiness).toHaveBeenCalledTimes(2);
    await act(async () => owner.resolve({ closed_at: null } as unknown as IssueDetails));
    await waitFor(() => expect(retirement).toHaveBeenCalled());
    await act(async () => {});
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(drawnStale).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
    readiness.mockRestore();
    retirement.mockRestore();
    asks.mockRestore();
  }
});

// Isolates the stale mark: a refresh of a readiness nothing renders marks it and owes no read.
test("a decision whose readiness answer the feed's refresh marked stale before the column mounted draws nothing of it, and completes its open on the answer its mount reads", async () => {
  const ask = decisionAsk();
  const mounted = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => mounted.promise);
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  const drawnStale: string[] = [];
  let completedOn: string | null | undefined;
  // On the page from before the column mounts, so its first commit is watched too.
  const watch = new MutationObserver(() => {
    const early = globalThis.document.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
    if (completedOn === undefined && timed.open.ready > 0) completedOn = early?.textContent ?? null;
  });
  watch.observe(globalThis.document.body, { characterData: true, childList: true, subtree: true });
  const { view } = renderPane({
    ask,
    openTiming: timed.open,
    // The press's read landed, then the event's batch refreshed it, both before the column mounts.
    seed: (seeded) => {
      seeded.setQueryData(
        decisionReadinessQuery("artifact-1", "ship_it").queryKey,
        readinessOf({ state: "writable" })
      );
      refreshQueries(
        seeded,
        eventRefreshTargets(
          coreEvent("artifact.version", { artifact_id: "artifact-1", name: "spec.md" }),
          "alice"
        )
      );
    },
  });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getIssue).toHaveBeenCalled());
    await act(async () => {});
    expect(drawnStale).toEqual([]);
    await act(async () =>
      mounted.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    await waitFor(() => expect(timed.open.ready).toBeGreaterThan(0));
    expect(completedOn).toContain("Ship behind a canary?");
    expect(drawnStale).toEqual([]);
    expect(readiness).toHaveBeenCalledTimes(1);
  } finally {
    watch.disconnect();
    view.unmount();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// Isolates the debt: the read out at the event lands after the batch's mark, clearing it.
test("a decision whose readiness read out at its block's version lands after the batch's refresh draws nothing of it while its own read sent after the version is out, and completes its open on that read", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk();
  const first = Promise.withResolvers<BlockReadiness>();
  const second = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => second.promise);
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  const { client, view } = renderPane({
    ask,
    openTiming: timed.open,
    seed: (seeded) => trackQueryFetches(seeded),
  });
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  function Feed(): ReactNode {
    useEventFeed();
    return null;
  }
  const feed = render(
    <QueryClientProvider client={client}>
      <Feed />
    </QueryClientProvider>
  );
  const drawnStale: string[] = [];
  let completedOn: string | null | undefined;
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
    if (completedOn === undefined && timed.open.ready > 0) completedOn = early?.textContent ?? null;
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  const advance = () => act(() => jest.advanceTimersByTime(1));
  try {
    await tick(0);
    expect(readiness).toHaveBeenCalledTimes(1);
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    const version = coreEvent("artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    act(() => onEvent(String(version.id), version));
    // Past the batch's refresh, with the read out at the version still out.
    await tick(150, 50);
    expect(readiness).toHaveBeenCalledTimes(1);
    await act(async () => first.resolve(readinessOf({ state: "writable" })));
    await onRealTurns(() => readiness.mock.calls.length === 2, "the column's own read sent", {
      each: advance,
    });
    // Held past the early stage's grace, which draws the column again with that read still out.
    await tick(2 * EARLY_READ_GRACE_MS, 50);
    expect(drawnStale).toEqual([]);
    expect(timed.open.ready).toBe(0);
    await act(async () =>
      second.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    await onRealTurns(() => timed.open.ready > 0, "the open completed", { each: advance });
    expect(completedOn).toContain("Ship behind a canary?");
    expect(drawnStale).toEqual([]);
    await tick(2 * MIN_REFETCH_INTERVAL_MS);
    expect(readiness).toHaveBeenCalledTimes(2);
  } finally {
    watch.disconnect();
    feed.unmount();
    subscription.mockRestore();
    view.unmount();
    realClock();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A pressed decision's readiness read can still be out when the feed hears a change of its block,
// and lands composed before it. The column sends the read again itself, at once: it reads what was
// committed after the change, so its answer completes the open, with no wait for the second the
// scheduler holds its own read to, and the batch's refresh then sends nothing more.
test("a decision whose readiness read is out when the feed hears its block's version completes its open on its own read sent after the version, before the scheduler's interval", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk();
  const first = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => first.promise)
    .mockResolvedValue(
      readinessOf(
        { state: "writable" },
        {},
        ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
      )
    );
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  // The page's feed records when each read begins from before the column reads anything.
  const { client, view } = renderPane({
    ask,
    openTiming: timed.open,
    seed: (seeded) => trackQueryFetches(seeded),
  });
  const sentAt = Date.now();
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  function Feed(): ReactNode {
    useEventFeed();
    return null;
  }
  const feed = render(
    <QueryClientProvider client={client}>
      <Feed />
    </QueryClientProvider>
  );
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    await tick(0);
    expect(readiness).toHaveBeenCalledTimes(1);
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    const version = coreEvent("artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    act(() => onEvent(String(version.id), version));
    await act(async () => first.resolve(readinessOf({ state: "writable" })));
    await onRealTurns(() => timed.open.ready > 0, "the open completed", {
      each: () => act(() => jest.advanceTimersByTime(1)),
    });
    expect(Date.now() - sentAt).toBeLessThan(MIN_REFETCH_INTERVAL_MS);
    expect(readiness).toHaveBeenCalledTimes(2);
    expect(
      view.container.querySelector('[data-inbox-pane-early] section[aria-label="Decision"]')
    ).toHaveTextContent("Ship behind a canary?");
    expect(drawnStale).toEqual([]);
    await tick(2 * MIN_REFETCH_INTERVAL_MS);
    expect(readiness).toHaveBeenCalledTimes(2);
  } finally {
    watch.disconnect();
    feed.unmount();
    subscription.mockRestore();
    view.unmount();
    realClock();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The record a pressed decision's early form draws is its ask's own read, which an answer written
// elsewhere leaves owing a read, as it leaves the block's readiness. With the readiness read still
// out when the feed hears that answer, the column waits for the newer answer too, and reads it
// itself at once: the open completes on the answer as it now stands, inside the second the
// scheduler holds its own read to, and neither read is sent again.
test("a decision whose ask the feed hears answered while its readiness read is out completes its open on the newer answer, read at once, before the scheduler's interval", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({
    answer: {
      at: "2026-10-25T00:00:00Z",
      selected: ["Ship"],
      text: "Ship on Friday.",
      user: "alice",
    },
    options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
    state: "answered",
  });
  const newer: InboxRow = {
    ...ask,
    answer: {
      at: "2026-10-26T00:00:00Z",
      selected: ["Hold"],
      text: "Changed in another tab.",
      user: "alice",
    },
  };
  const first = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => first.promise)
    .mockResolvedValue(readinessOf({ state: "writable" }));
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  const { client, view } = renderPane({
    ask,
    openTiming: timed.open,
    seed: (seeded) => trackQueryFetches(seeded),
  });
  const sentAt = Date.now();
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  function Feed(): ReactNode {
    useEventFeed();
    return null;
  }
  const feed = render(
    <QueryClientProvider client={client}>
      <Feed />
    </QueryClientProvider>
  );
  // The early form as the open's completion drew it: the commit that completes it draws it.
  let completedOn: string | null | undefined;
  const watch = new MutationObserver(() => {
    if (completedOn !== undefined || timed.open.ready === 0) return;
    completedOn =
      view.container.querySelector('[data-inbox-pane-early] section[aria-label="Decision"]')
        ?.textContent ?? null;
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  const newerRead = Promise.withResolvers<void>();
  try {
    await tick(0);
    expect(readiness).toHaveBeenCalledTimes(1);
    const askReadsBefore = asks.mock.calls.length;
    asks.mockImplementation(async () => {
      await newerRead.promise;
      return { ask: newer, ...newer.thread };
    });
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    const answered = coreEvent("ask.answered", { ...newer });
    act(() => onEvent(String(answered.id), answered));
    await act(async () => first.resolve(readinessOf({ state: "writable" })));
    // Past the batch's refresh, with the ask's read still out.
    await tick(150, 50);
    expect(readiness).toHaveBeenCalledTimes(2);
    await act(async () => newerRead.resolve());
    await onRealTurns(() => timed.open.ready > 0, "the open completed", {
      each: () => act(() => jest.advanceTimersByTime(1)),
    });
    expect(Date.now() - sentAt).toBeLessThan(MIN_REFETCH_INTERVAL_MS);
    expect(completedOn).toContain("Changed in another tab.");
    expect(completedOn).not.toContain("Ship on Friday.");
    await tick(2 * MIN_REFETCH_INTERVAL_MS);
    expect(readiness).toHaveBeenCalledTimes(2);
    expect(asks).toHaveBeenCalledTimes(askReadsBefore + 1);
  } finally {
    watch.disconnect();
    feed.unmount();
    subscription.mockRestore();
    view.unmount();
    realClock();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A read of the ask that fails lets its early form draw the record it holds, since no newer answer
// is coming then. That holds for the visit whose read failed only: the next visit to the decision,
// after an event, reads the ask again, as the stale mark the failure and the event left says, and
// draws nothing of the record from before that event.
test("a decision whose ask read failed on an earlier visit reads its ask again on the next visit after an event, and draws nothing of the record from before it", async () => {
  const ask = decisionAsk({
    answer: {
      at: "2026-10-25T00:00:00Z",
      selected: ["Ship"],
      text: "Ship on Friday.",
      user: "alice",
    },
    options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
    state: "answered",
  });
  const newer: InboxRow = {
    ...ask,
    answer: {
      at: "2026-10-26T00:00:00Z",
      selected: ["Hold"],
      text: "Changed in another tab.",
      user: "alice",
    },
  };
  const other = issueAsk({ id: "ask-b", question: "Ship the other thing?" });
  const first = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => first.promise)
    .mockResolvedValue(readinessOf({ state: "writable" }));
  let askAnswers = false;
  const newerRead = Promise.withResolvers<void>();
  const asks = spyOn(api, "getAsk").mockImplementation(async (id) => {
    if (id === other.id) return { ask: other, ...other.thread };
    if (!askAnswers) throw new ApiError(500, { code: "INTERNAL", error: "ask read failed" });
    await newerRead.promise;
    return { ask: newer, ...newer.thread };
  });
  const askReads = () => asks.mock.calls.filter(([id]) => id === ask.id).length;
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { client, rerender, view } = renderPane({ ask });
  let watching = false;
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (watching && early?.textContent?.includes("Ship on Friday.")) {
      drawnStale.push(early.textContent);
    }
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(1));
    await feedEvent(client, "ask.answered", { ...newer });
    await waitFor(() => expect(askReads()).toBe(1));
    await act(async () => first.resolve(readinessOf({ state: "writable" })));
    expect(await earlyDecision(view.container)).toHaveTextContent("Ship on Friday.");
    rerender(other);
    await waitFor(() => expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull());
    await feedEvent(client, "ask.answered", { ...newer });
    askAnswers = true;
    watching = true;
    const readsBefore = askReads();
    rerender(ask);
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(3));
    await act(async () => {});
    expect(drawnStale).toEqual([]);
    await waitFor(() => expect(askReads()).toBe(readsBefore + 1));
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    await act(async () => newerRead.resolve());
    expect(await earlyDecision(view.container)).toHaveTextContent("Changed in another tab.");
    expect(drawnStale).toEqual([]);
    expect(askReads()).toBe(readsBefore + 1);
  } finally {
    watch.disconnect();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// An ask event that comes while the Inbox's list read is out, for a thread the cache does not hold
// yet, marks nothing in the cache: the feed records it for the ask's readers instead
// (`markAskThreadsSeededByAnInFlightInbox`). The early form, seeded from the row that list read,
// takes that record as its ask superseded: it reads the ask again at once, and its open completes
// on that read, never on the seeded record.
test("a decision whose ask an event reached while the Inbox's list read was out, before its thread was cached, reads its ask again before its early form draws, and completes its open on that read", async () => {
  const ask = decisionAsk({
    answer: {
      at: "2026-10-25T00:00:00Z",
      selected: ["Ship"],
      text: "Ship on Friday.",
      user: "alice",
    },
    options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
    state: "answered",
  });
  const newer: InboxRow = {
    ...ask,
    answer: {
      at: "2026-10-26T00:00:00Z",
      selected: ["Hold"],
      text: "Changed in another tab.",
      user: "alice",
    },
  };
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const newerRead = Promise.withResolvers<void>();
  const asks = spyOn(api, "getAsk").mockImplementation(async () => {
    await newerRead.promise;
    return { ask: newer, ...newer.thread };
  });
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  const drawnStale: string[] = [];
  let completedOn: string | null | undefined;
  // On the page from before the column mounts, so its first commit is watched too.
  const watch = new MutationObserver(() => {
    const early = globalThis.document.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship on Friday.")) drawnStale.push(early.textContent);
    if (completedOn === undefined && timed.open.ready > 0) completedOn = early?.textContent ?? null;
  });
  watch.observe(globalThis.document.body, { characterData: true, childList: true, subtree: true });
  const { view } = renderPane({
    ask,
    openTiming: timed.open,
    // The event comes while the list read the row is from is out, as the feed hears it.
    seed: (seeded) => {
      void seeded.prefetchQuery({
        queryFn: () => new Promise<never>(() => {}),
        queryKey: inboxQuery().queryKey,
      });
      const answered = coreEvent("ask.answered", { ...newer });
      markAskThreadsSeededByAnInFlightInbox(
        seeded,
        eventRefreshTargets(answered, "alice"),
        askThreadsIssue(answered)
      );
    },
  });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getIssue).toHaveBeenCalled());
    await act(async () => {});
    expect(drawnStale).toEqual([]);
    await waitFor(() => expect(asks).toHaveBeenCalledTimes(1));
    expect(timed.open.ready).toBe(0);
    await act(async () => newerRead.resolve());
    await waitFor(() => expect(timed.open.ready).toBeGreaterThan(0));
    expect(completedOn).toContain("Changed in another tab.");
    expect(drawnStale).toEqual([]);
    expect(asks).toHaveBeenCalledTimes(1);
  } finally {
    watch.disconnect();
    view.unmount();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// Events can keep coming while the early form waits. Each read the column sends lands older than
// the event heard after it began, so the column sends the next, one at a time, and the scheduler
// sends none beside it. The answer that lands with no newer event completes the open, inside the
// scheduler's second, and nothing is read after it.
test("a decision whose block the feed reports changed again and again while its early form waits keeps one read out at a time, and completes its open on the read no event follows", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk();
  const answers: ((answer: BlockReadiness) => void)[] = [];
  let out = 0;
  let mostOut = 0;
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => {
    out += 1;
    mostOut = Math.max(mostOut, out);
    const { promise, resolve } = Promise.withResolvers<BlockReadiness>();
    answers.push((answer) => {
      out -= 1;
      resolve(answer);
    });
    return promise;
  });
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  const { client, view } = renderPane({
    ask,
    openTiming: timed.open,
    seed: (seeded) => trackQueryFetches(seeded),
  });
  const sentAt = Date.now();
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  function Feed(): ReactNode {
    useEventFeed();
    return null;
  }
  const feed = render(
    <QueryClientProvider client={client}>
      <Feed />
    </QueryClientProvider>
  );
  const drawnStale: string[] = [];
  const watch = new MutationObserver(() => {
    const early = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    );
    if (early?.textContent?.includes("Ship behind a flag?")) drawnStale.push(early.textContent);
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  const advance = () => act(() => jest.advanceTimersByTime(1));
  const events = 4;
  try {
    await tick(0);
    expect(answers).toHaveLength(1);
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    const version = coreEvent("artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    for (let event = 1; event <= events; event += 1) {
      act(() => onEvent(String(100 + event), version));
      await act(async () => answers[event - 1]?.(readinessOf({ state: "writable" })));
      await onRealTurns(() => answers.length === event + 1, `read ${event + 1} sent`, {
        each: advance,
      });
      expect(out).toBe(1);
      expect(timed.open.ready).toBe(0);
      // Past the batch's refresh of this event, with the column's read still out.
      await tick(150, 50);
      expect(answers).toHaveLength(event + 1);
    }
    await act(async () =>
      answers[events]?.(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    await onRealTurns(() => timed.open.ready > 0, "the open completed", { each: advance });
    expect(Date.now() - sentAt).toBeLessThan(MIN_REFETCH_INTERVAL_MS);
    expect(mostOut).toBe(1);
    expect(
      view.container.querySelector('[data-inbox-pane-early] section[aria-label="Decision"]')
    ).toHaveTextContent("Ship behind a canary?");
    expect(drawnStale).toEqual([]);
    await tick(2 * MIN_REFETCH_INTERVAL_MS);
    expect(answers).toHaveLength(events + 1);
  } finally {
    watch.disconnect();
    feed.unmount();
    subscription.mockRestore();
    view.unmount();
    realClock();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The scheduler's own read pays a version's debt only once it lands. The column's read after a
// first version can still be out when a second comes, and land a second or more after it began,
// composed before the second: the scheduler then reads at once, and until that read lands the
// column draws nothing of the answer before it. Observers hear a change a task later, as on the
// page (`main.tsx`), so that read starts before the column draws again.
test("a decision whose readiness read is out across a second version for over a second draws nothing of its answer while the scheduler's read after that version is out, and completes its open on that read", async () => {
  jest.useFakeTimers();
  notifyManager.setScheduler((callback) => setTimeout(callback, 0));
  const ask = decisionAsk();
  const first = Promise.withResolvers<BlockReadiness>();
  const afterFirst = Promise.withResolvers<BlockReadiness>();
  const afterSecond = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness")
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => afterFirst.promise)
    .mockImplementationOnce(() => afterSecond.promise);
  const asks = mockAskReads([ask]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const timed = timedOpen();
  const { client, view } = renderPane({
    ask,
    openTiming: timed.open,
    seed: (seeded) => trackQueryFetches(seeded),
  });
  let receive: EventsHandlers["onEvent"] | undefined;
  const subscription = spyOn(liveSocketFor(client), "subscribeEvents").mockImplementation(
    (handlers) => {
      receive = handlers.onEvent;
      return () => {};
    }
  );
  function Feed(): ReactNode {
    useEventFeed();
    return null;
  }
  const feed = render(
    <QueryClientProvider client={client}>
      <Feed />
    </QueryClientProvider>
  );
  const drawnStale: string[] = [];
  let completedOn: string | null | undefined;
  const watch = new MutationObserver(() => {
    const drawn = view.container.querySelector(
      '[data-inbox-pane-early] section[aria-label="Decision"]'
    )?.textContent;
    if (drawn?.includes("Ship behind a flag?") || drawn?.includes("Ship behind a canary?")) {
      drawnStale.push(drawn);
    }
    if (completedOn === undefined && timed.open.ready > 0) completedOn = drawn ?? null;
  });
  watch.observe(view.container, { characterData: true, childList: true, subtree: true });
  const advance = () => act(() => jest.advanceTimersByTime(1));
  try {
    await onRealTurns(() => readiness.mock.calls.length === 1, "the first read sent", {
      each: advance,
    });
    const onEvent = receive;
    if (onEvent === undefined) throw new Error("the feed did not subscribe");
    const version = coreEvent("artifact.version", { artifact_id: "artifact-1", name: "spec.md" });
    act(() => onEvent("101", version));
    await act(async () => first.resolve(readinessOf({ state: "writable" })));
    await onRealTurns(() => readiness.mock.calls.length === 2, "the read after the first version", {
      each: advance,
    });
    // Past the first version's batch, then the second's, with that read still out.
    await tick(150, 50);
    act(() => onEvent("102", version));
    await tick(150, 50);
    // Out for over a second, so the scheduler's interval holds nothing back once it lands.
    await tick(MIN_REFETCH_INTERVAL_MS, 50);
    expect(readiness).toHaveBeenCalledTimes(2);
    await act(async () =>
      afterFirst.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a canary?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    await onRealTurns(
      () => readiness.mock.calls.length === 3,
      "the scheduler's read after the second version",
      { each: advance }
    );
    await tick(2 * EARLY_READ_GRACE_MS, 50);
    expect(drawnStale).toEqual([]);
    expect(timed.open.ready).toBe(0);
    await act(async () =>
      afterSecond.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#ship_it}\nShip behind a dark launch?\n\n- Ship: Release it\n- Hold\n:::\n"
        )
      )
    );
    await onRealTurns(() => timed.open.ready > 0, "the open completed", { each: advance });
    expect(completedOn).toContain("Ship behind a dark launch?");
    expect(drawnStale).toEqual([]);
    await tick(2 * MIN_REFETCH_INTERVAL_MS);
    expect(readiness).toHaveBeenCalledTimes(3);
  } finally {
    notifyManager.setScheduler((callback) => callback());
    watch.disconnect();
    feed.unmount();
    subscription.mockRestore();
    view.unmount();
    realClock();
    timed.restore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The base opens a decision in its document whatever its readiness does, and so does the column
// once the early form's reads have stayed out past the open's target, which they have missed.
test("a decision whose readiness stays out past the open's target is shown in its built document", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => new Promise(() => {}));
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [ask]);
    },
  });
  try {
    await tick(DOCUMENT_SETTLE_MS + EARLY_READ_GRACE_MS);
    await onRealTurns(() => runtime.connections.length === 1, "the document's room opened");
    act(() => runtime.sync());
    await tick(100);
    await onRealTurns(
      () =>
        view.container.querySelector(
          '[data-dispatch-ask-block="ship_it"] [data-dispatch-ask-footer] [data-ask-card]'
        ) !== null,
      "the decision drawn in its block"
    );
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The decision's open waits for the registry to settle its asker's name, but nothing it reads or
// draws does: with that read still out, the document is built on the same clock as above, and the
// card in its block names the asker by its registry title once the read answers.
test("a decision whose readiness stays out past the open's target is built on the same clock while the registry's read of its asker is out", async () => {
  jest.useFakeTimers();
  const states = Promise.withResolvers<void>();
  const statesRead = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    await states.promise;
    return statesOf([ASKER])(sessions, roles);
  });
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => new Promise(() => {}));
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [ask]);
      // The press sends the registry's read of the asker (`startInboxRowRead`).
      startInboxRowRead(client, { ask, kind: "ask" }, undefined, { current: ask.id });
    },
  });
  const inBlock = () =>
    view.container.querySelector(
      '[data-dispatch-ask-block="ship_it"] [data-dispatch-ask-footer] [data-ask-card]'
    );
  try {
    // The registry's read is out the whole time the clock runs: the room still opens after the
    // settle and the grace alone, as it does with no read out.
    await tick(DOCUMENT_SETTLE_MS + EARLY_READ_GRACE_MS);
    await onRealTurns(() => runtime.connections.length === 1, "the document's room opened");
    expect(statesRead).toHaveBeenCalled();
    act(() => runtime.sync());
    await tick(100);
    await onRealTurns(() => inBlock() !== null, "the decision drawn in its block");
    await act(async () => states.resolve());
    await onRealTurns(
      () => inBlock()?.textContent?.includes("Release bot") === true,
      "the decision's card naming its asker by its registry title"
    );
  } finally {
    view.unmount();
    realClock();
    statesRead.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A readiness read that says retired only after the open's target finds the live document built in
// the meantime: the retired correction takes that room away, places the decision in the
// document's current text, and keeps what the reader typed meanwhile.
test("a decision whose readiness says retired only past the open's target leaves no live room and is placed in the current text, keeping the reader's answer", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const held = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => held.promise);
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(
    retiredText(`# Plan\n\n${SHIP_IT_BLOCK}`)
  );
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [ask]);
    },
  });
  try {
    await tick(DOCUMENT_SETTLE_MS + EARLY_READ_GRACE_MS);
    await onRealTurns(() => runtime.connections.length === 1, "the document's room opened");
    act(() => runtime.sync());
    await tick(100);
    const liveBoxSelector =
      '[data-dispatch-ask-block="ship_it"] [data-dispatch-ask-footer] textarea';
    await onRealTurns(
      () => view.container.querySelector(liveBoxSelector) !== null,
      "the live block's answer box"
    );
    const liveBox = view.container.querySelector<HTMLTextAreaElement>(liveBoxSelector);
    if (liveBox === null) throw new Error("the live block draws no answer box");
    await userOnFakeClock().type(liveBox, "Ship it after the fix");
    await tick(100);

    await act(async () => held.resolve(readinessOf(retired("writable"))));
    await tick(100);
    const placedSelector = `[data-inbox-retired-context] [data-block-id="ship_it"] [data-inbox-decision-footer="${ask.id}"]`;
    await onRealTurns(
      () => view.container.querySelector(placedSelector) !== null,
      "the decision placed in the current text"
    );
    const placed = view.container.querySelector<HTMLElement>(placedSelector);
    if (placed === null) throw new Error("the decision is not placed in the current text");
    expect(screen.getByTestId("inbox-pane")).toHaveTextContent("This document is retired.");
    expect(within(placed).getByRole<HTMLTextAreaElement>("textbox", ANSWER_BOX).value).toBe(
      "Ship it after the fix"
    );
    expect(runtime.connections.every((connection) => connection.destroyed)).toBe(true);
    expect(runtime.editors.every((editor) => editor.destroyed)).toBe(true);
    expect(view.container.querySelector("[data-dispatch-ask-block]")).toBeNull();
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

// A decision's document is built once its readiness has stayed out past the open's target, and
// its room can be refused before that read answers. Until the readiness says which path the
// question takes, the column draws neither the base's card nor a result: a retired answer then
// completes the retired question and opens no room again, and a live one takes the base's
// fall-back.
for (const answer of ["retired", "live"] as const) {
  test(`a room refused while a decision's readiness is out draws no fall-back and completes nothing until its ${answer} readiness answers`, async () => {
    jest.useFakeTimers();
    const ask = decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
    const held = Promise.withResolvers<BlockReadiness>();
    const readiness = spyOn(api, "blockReadiness").mockImplementation(() => held.promise);
    const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(
      retiredText(`# Plan\n\n${SHIP_IT_BLOCK}`)
    );
    // The room's admission reads the live text afresh, and the server refuses it.
    getArtifactText.mockRejectedValue(
      new ApiError(409, { code: "DOCUMENT_RETIRED", error: "The document was retired." })
    );
    const asks = mockAskReads([ask]);
    const timed = timedOpen();
    const { view } = renderPane({
      ask,
      openTiming: timed.open,
      seed: (client) => {
        seedDocument(client, document());
        client.setQueryData(["asks", "CORE-1"], [ask]);
      },
    });
    const pane = () => screen.getByTestId("inbox-pane");
    try {
      await tick(DOCUMENT_SETTLE_MS + EARLY_READ_GRACE_MS);
      await onRealTurns(
        () => getArtifactText.mock.calls.length > 0,
        "the room's admission read the live text"
      );
      await tick(100);
      expect(within(pane()).queryAllByRole("radio")).toEqual([]);
      expect(within(pane()).queryAllByRole("textbox")).toEqual([]);
      expect(pane().querySelector("[data-ask-card]")).toBeNull();
      expect(timed.open.ready).toBe(0);
      const admissions = getArtifactText.mock.calls.length;

      await act(async () =>
        held.resolve(
          readinessOf(answer === "retired" ? retired("writable") : { state: "writable" })
        )
      );
      await tick(100);
      await onRealTurns(
        () => within(pane()).queryByRole("radio", { name: "Ship" }) !== null,
        "the question's options drawn"
      );
      if (answer === "retired") {
        expect(pane()).toHaveTextContent("This document is retired.");
      } else {
        expect(pane()).not.toHaveTextContent("This document is retired.");
        expect(pane().querySelector("[data-inbox-pane-early]")).toBeNull();
      }
      expect(timed.open.ready).toBe(1);
      await tick(DOCUMENT_SETTLE_MS * 3);
      expect(getArtifactText.mock.calls.length).toBe(admissions);
    } finally {
      view.unmount();
      realClock();
      timed.restore();
      readiness.mockRestore();
      text.mockRestore();
      asks.mockRestore();
    }
  });
}

// Early-form reads answered within the open's target are the open's normal case: the early form
// draws before the editor's build, even where the document is ready first.
test("a decision whose readiness answers within the open's target draws its early form before its ready document is built", async () => {
  jest.useFakeTimers();
  const hold = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation((_artifact, blockId) =>
    blockId === HOLD_IT_DECISION.ask.block_id ? hold.promise : new Promise(() => {})
  );
  const decisions = [SHIP_IT_DECISION.ask, HOLD_IT_DECISION.ask];
  const asks = mockAskReads(decisions);
  const documentRead = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation(() => documentRead.promise);
  const { rerender, runtime, view } = renderPane({
    ask: SHIP_IT_DECISION.ask,
    seed: (client) => {
      seedDocument(client, document());
      client.removeQueries({ exact: true, queryKey: ["artifact", "artifact-1"] });
      client.setQueryData(["asks", "CORE-1"], decisions);
    },
  });
  try {
    // The column has settled on the document, whose read is still out, when the reader moves to
    // its next decision: that document is ready the moment its read lands.
    await tick(DOCUMENT_SETTLE_MS * 2);
    act(() => rerender(HOLD_IT_DECISION.ask));
    await act(async () => documentRead.resolve(document()));
    await tick(EARLY_READ_GRACE_MS / 2);
    expect(runtime.connections).toHaveLength(0);
    await act(async () =>
      hold.resolve(readinessOf({ state: "writable" }, {}, HOLD_IT_DECISION.markdown))
    );
    await onRealTurns(
      () =>
        view.container
          .querySelector('[data-inbox-pane-early] section[aria-label="Decision"]')
          ?.textContent?.includes("Hold the rollout?") === true,
      "the decision's early form drawn"
    );
    expect(runtime.connections).toHaveLength(0);
    // The early form's first content is drawn two frames on, and the document is built then.
    await tick(100);
    await onRealTurns(
      () => runtime.connections.length === 1,
      "the document built once the early form drew"
    );
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// Only the selected document's own drawn editor holds a decision's early form back: from a
// document whose editor has drawn it, a decision of another document whose readiness the column
// holds draws its early form in the commit that selects it, with no skeleton before it.
test("a decision of another document draws its early form at once after a document whose editor has drawn", async () => {
  const elsewhere = decisionAsk({
    block_artifact: { id: "artifact-2", primary: false, slug: "talk-md" },
    block_id: "elsewhere",
    id: "ask-elsewhere",
    question: "Ship elsewhere?",
  });
  const pane = renderDecisions([SHIP_IT_DECISION, HOLD_IT_DECISION], [elsewhere]);
  const skeleton = '[role="status"][aria-label^="Opening"]';
  const skeletons: Element[] = [];
  const seen = (records: readonly MutationRecord[]) => {
    for (const { addedNodes } of records) {
      for (const node of addedNodes) {
        if (!(node instanceof Element)) continue;
        if (node.matches(skeleton)) skeletons.push(node);
        skeletons.push(...node.querySelectorAll(skeleton));
      }
    }
  };
  const watch = new MutationObserver(seen);
  try {
    await pane.place();
    await waitFor(() =>
      expect(pane.view.container.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)).not.toBeNull()
    );
    pane.client.setQueryData(
      decisionReadinessQuery("artifact-2", "elsewhere").queryKey,
      readinessOf({ state: "writable" }, {}, ":::ask{#elsewhere}\nShip elsewhere?\n:::\n")
    );
    watch.observe(pane.view.container, { childList: true, subtree: true });
    pane.rerender(elsewhere);
    await earlyDecision(pane.view.container);
    seen(watch.takeRecords());
    expect(skeletons.length).toBe(0);
  } finally {
    watch.disconnect();
    pane.restore();
  }
});

// Two asks of one block - the one it held, and one asked of it again - can each move a footer into
// it while its editor is still building. The block then holds the selected one's footer, and the
// one it took the place of is released, not kept off the page.
test("a decision footer whose place in its block another ask's footer takes is released", async () => {
  const older = SHIP_IT_DECISION.ask;
  const newer = decisionAsk({
    id: "ask-newer",
    options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
  });
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([older, newer]);
  const { client, rerender, runtime, view } = renderPane({
    ask: older,
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [older, newer]);
    },
  });
  // The editor's build is held, so it draws the block before it has drawn the whole document.
  const releaseBuild = runtime.holdBuilds();
  const readers = (askId: string) =>
    client
      .getQueryCache()
      .findAll({ queryKey: ["ask-thread", askId] })
      .reduce((count, query) => count + query.getObserversCount(), 0);
  try {
    await earlyDecision(view.container);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    const editor = runtime.editors[0];
    if (editor === undefined) throw new Error("no editor was built");
    const construct = (
      editor.viewProps.nodeViews as Record<string, (node: ProseMirrorNode) => { dom: HTMLElement }>
    ).ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    act(() => {
      editor.root.append(construct(askNodeOf(SHIP_IT_BLOCK)).dom);
    });
    await waitFor(() =>
      expect(view.container.querySelector(placedFooter(older.id))).not.toBeNull()
    );
    expect(readers(older.id)).toBeGreaterThan(0);

    rerender(newer);
    await waitFor(() =>
      expect(view.container.querySelector(placedFooter(newer.id))).not.toBeNull()
    );
    const slot = view.container.querySelector(
      '[data-dispatch-ask-block="ship_it"] [data-dispatch-ask-footer]'
    );
    expect(slot?.firstElementChild?.children.length).toBe(1);
    await waitFor(() => expect(readers(older.id)).toBe(0));
  } finally {
    releaseBuild();
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision's early question is its own open's result, with its painted text, and a previous decision's question is not", async () => {
  const first = decisionAsk({
    block_id: "hold_it",
    id: "ask-first",
    question: "Hold the rollout?",
  });
  const next = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(async (_artifact, blockId) =>
    blockId === "hold_it"
      ? readinessOf({ state: "writable" }, {}, ":::ask{#hold_it}\nHold the rollout?\n:::\n")
      : readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([first, next]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  // Each decision draws as the Inbox result it is, its text built tagged.
  let rendered: ReturnType<typeof renderPane> | undefined;
  try {
    rendered = renderPane({ ask: first });
    const { rerender, view } = rendered;
    const witnessOf = async (question: string) =>
      waitFor(() => {
        const early = view.container.querySelector("[data-inbox-pane-early]");
        const painted = [
          ...(early?.querySelectorAll<HTMLElement>("[elementtiming^='inbox-open:']") ?? []),
        ].find((element) => element.textContent?.includes(question) === true);
        if (painted === undefined) throw new Error(`no painted text "${question}"`);
        return painted;
      });
    const firstQuestion = await witnessOf("Hold the rollout?");
    expect(firstQuestion.closest(inboxOpenResultSelector(first.id, "ask"))).not.toBeNull();
    expect(firstQuestion.closest("[data-inbox-open-body]")).not.toBeNull();

    rerender(next);
    const nextQuestion = await witnessOf("Ship behind a flag?");
    expect(nextQuestion.closest(inboxOpenResultSelector(next.id, "ask"))).not.toBeNull();
    expect(firstQuestion.closest(inboxOpenResultSelector(next.id, "ask"))).toBeNull();
    expect(nextQuestion.closest(inboxOpenResultSelector(first.id, "ask"))).toBeNull();
  } finally {
    rendered?.view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision left before its readiness answers draws nothing of its own, and the next one draws its own", async () => {
  const left = decisionAsk({ block_id: "hold_it", id: "ask-left", question: "Hold the rollout?" });
  const next = decisionAsk();
  const held = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation((_artifact, blockId) =>
    blockId === "hold_it" ? held.promise : Promise.resolve(readinessOf({ state: "writable" }))
  );
  const asks = mockAskReads([left, next]);
  getArtifact.mockImplementation(() => new Promise(() => {}));
  const { rerender, view } = renderPane({ ask: left });
  try {
    await waitFor(() => expect(readiness).toHaveBeenCalledTimes(1));
    rerender(next);
    const early = await earlyDecision(view.container);
    expect(early).toHaveTextContent("Ship behind a flag?");
    await act(async () =>
      held.resolve(
        readinessOf(
          { state: "writable" },
          {},
          ":::ask{#hold_it}\nHold the rollout?\n\n- Hold\n- Go\n:::\n"
        )
      )
    );
    expect(view.container).not.toHaveTextContent("Hold the rollout?");
    expect(view.container.querySelectorAll("[data-inbox-decision-footer]")).toHaveLength(1);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision whose readiness answers after its document drew the block keeps the placed card's own footer", async () => {
  jest.useFakeTimers();
  const ask = decisionAsk();
  const held = Promise.withResolvers<BlockReadiness>();
  const readiness = spyOn(api, "blockReadiness").mockImplementation(() => held.promise);
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["asks", "CORE-1"], [ask]);
    },
  });
  try {
    // The build's wait passes with the readiness read still out, so the document is built.
    await tick(FIRST_DRAW_WAIT_MS + DOCUMENT_SETTLE_MS);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await tick(100);
    await waitFor(() => expect(view.container.querySelectorAll("[data-ask-card]")).toHaveLength(1));
    const card = view.container.querySelector("[data-ask-card]");
    await act(async () => held.resolve(readinessOf({ state: "writable" })));
    await tick(100);
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(view.container.querySelector("[data-inbox-decision-footer]")).toBeNull();
    expect(view.container.querySelector("[data-ask-card]")).toBe(card);
  } finally {
    view.unmount();
    realClock();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A decision whose drawn document lacks its block shows that document alone, with no card, at the
// end of every commit in which the document stands drawn, whether the readiness answered before
// the editor drew or after it. The page's animation frames are held from just before the editor
// draws until the readiness has answered, so one that answers second answers before any frame the
// column asked for once the document drew.
for (const first of ["readiness", "document"] as const) {
  test(`a decision whose drawn document lacks its block shows the document with no card, its ${first} answering first`, async () => {
    const ask = decisionAsk();
    const held = Promise.withResolvers<BlockReadiness>();
    const readiness = spyOn(api, "blockReadiness").mockImplementation(() => held.promise);
    const asks = mockAskReads([ask]);
    const drawn = () => globalThis.document.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) !== null;
    const early = () => globalThis.document.querySelector("[data-inbox-pane-early]") !== null;
    let earlyOverDrawn = false;
    const { runtime, view } = renderPane({
      ask,
      atCommitEnd: () => {
        if (drawn() && early()) earlyOverDrawn = true;
      },
      createEditor: drawBlocks(
        '<h2 data-block-id="rollout">Rollout</h2><p data-block-id="context">How it goes out.</p>'
      ),
      seed: (client) => seedDocument(client, document()),
    });
    const frames = new Map<number, FrameRequestCallback>();
    let letFramesGo = () => {};
    try {
      if (first === "readiness") {
        await act(async () => held.resolve(readinessOf({ state: "writable" })));
        await earlyDecision(view.container);
      }
      await waitFor(() => expect(runtime.connections).toHaveLength(1));
      let nextFrame = 0;
      const requestFrame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
        nextFrame += 1;
        frames.set(nextFrame, callback);
        return nextFrame;
      });
      const cancelFrame = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
        frames.delete(id);
      });
      letFramesGo = () => {
        requestFrame.mockRestore();
        cancelFrame.mockRestore();
      };
      act(() => runtime.sync());
      await waitFor(() => expect(drawn()).toBe(true));
      await waitFor(() =>
        expect(frames.size, "the frame the column's watch asks for").toBeGreaterThan(0)
      );
      if (first === "document") {
        await act(async () => held.resolve(readinessOf({ state: "writable" })));
        await act(async () => {});
      }
      letFramesGo();
      act(() => {
        const due = [...frames.values()];
        frames.clear();
        for (const callback of due) callback(performance.now());
      });
      await waitFor(() => expect(early()).toBe(false));
      expect(earlyOverDrawn).toBe(false);
      expect(view.container.querySelector("[data-ask-card]")).toBeNull();
      expect(view.container.querySelector("[data-inbox-pane-fallback]")).toBeNull();
      expect(within(screen.getByTestId("inbox-pane")).queryByRole("radio")).toBeNull();
      expect(view.container.querySelector('[data-block-id="context"]')).not.toBeNull();
    } finally {
      letFramesGo();
      view.unmount();
      readiness.mockRestore();
      asks.mockRestore();
    }
  });
}

test("a Reply row on a decision draws the same readiness-gated early footer and places it", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => seedDocument(client, document()),
  });
  try {
    const early = await earlyDecision(view.container);
    const box = await within(early).findByRole("textbox", ANSWER_BOX);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(view.container.querySelector(placedFooter(ask.id))).not.toBeNull());
    expect(screen.getByRole("textbox", ANSWER_BOX)).toBe(box);
    expect(view.container.querySelectorAll("[data-ask-card]")).toHaveLength(1);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// The Inbox draws the column again on every render of its own, with the same row.
test("a decision's column drawn again with the same row makes no second commit", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const { commits, rerender, view } = renderPane({
    ask,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await act(async () => {});
    const before = commits.count;
    act(() => rerender(ask));
    expect(commits.count - before).toBe(1);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a decision's Reply row drawn again with the same row makes no second commit", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const thread = askThread(ask);
  const { commits, rerender, view } = renderThread(thread, {
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await act(async () => {});
    const before = commits.count;
    act(() => rerender(thread));
    expect(commits.count - before).toBe(1);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a comment thread's column drawn again with the same row makes no second commit, and with a changed row draws the change", async () => {
  const getComment = mockCommentThreadReads([]);
  const thread = threadRow({
    anchor: anchor(),
    document: { name: "spec.md", project: "CORE", slug: "spec" },
    ref: "/projects/CORE/documents/spec?comment=comment-1",
  });
  const { commits, rerender, view } = renderThread(thread, {
    seed: (client) => seedDocument(client, document({ issue_key: null, versions: [version(1)] })),
  });
  try {
    await paneBody();
    await act(async () => {});
    const before = commits.count;
    act(() => rerender(thread));
    expect(commits.count - before).toBe(1);
    act(() => rerender({ ...thread, subject: "The subject as it was edited" }));
    expect(
      await within(screen.getByTestId("inbox-pane")).findByText("The subject as it was edited")
    ).toBeTruthy();
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});

/** The Inbox's column as the Inbox draws it under the page's event feed: the row read from the
 *  Inbox's own thread read, so a live event's write of that read reaches the column as the
 *  read's notification. */
function LiveColumn(): ReactNode {
  useEventFeed();
  const row = useQuery(inboxThreadsQuery()).data?.rows?.[0];
  return row === undefined ? null : (
    <ReadingPane onAnswered={() => {}} row={{ kind: "thread", thread: row }} viewer="alice" />
  );
}

// One delete writes both the Inbox's thread read (the row's latest reply) and the comment's read
// (the thread's turns). A browser tells each write's observers at a timer of its own
// (`holdNotifications`), and the document body under the column's owner draws again only for a
// pane handed anew, which its host hands in a commit after its own. So the thread drawn in that
// body shows the delete in the first commit after the event only where the feed tells both
// writes' observers together.
test("a live delete of a reply in a comment thread anchored in a document is drawn in the first commit after the event", async () => {
  const getComment = mockCommentThreadReads([]);
  const thread = threadRow({
    anchor: anchor(),
    document: { name: "spec.md", project: "CORE", slug: "spec" },
    ref: "/projects/CORE/documents/spec?comment=comment-1",
  });
  const threads: MyRepliesResponse = {
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: [thread],
    total: 1,
  };
  const client = createQueryClient();
  // The Inbox's thread read is in the cache before the comment's, as the page reads its list
  // before the reader opens a thread of it.
  client.setQueryData(inboxThreadsQuery().queryKey, threads);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seedDocument(client, document({ issue_key: null, versions: [version(1)] }));
  client.setQueryData(["comment", "comment-1"], {
    comment: { ...rootComment("comment-1", "CORE-1"), artifact_id: "artifact-1" },
    replies: [
      {
        ...rootComment("comment-2", "CORE-1"),
        artifact_id: "artifact-1",
        body: "Three attempts is right.",
        created_at: "2026-10-12T01:00:00Z",
        reply_to: "comment-1",
      },
    ],
  });
  const reply = () => {
    const turn = globalThis.document.querySelector('[data-inbox-thread-turn="comment-2"]');
    if (turn === null) return "not drawn";
    if (turn.querySelector("[data-post-deleted]") !== null) return "deleted";
    return turn.textContent?.includes("Three attempts is right.") ? "its words" : "neither";
  };
  /** What each commit that drew anything in the column left of the reply. */
  const commits: string[] = [];
  const feed = correctionFeed(client);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider
          value={fakeDocumentRuntime({ text: "The live document" }).runtime}
        >
          <MarginProvider>
            <Profiler id="reading-pane" onRender={() => commits.push(reply())}>
              <LiveColumn />
            </Profiler>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  let notifications: HeldNotifications | undefined;
  try {
    await paneBody();
    await waitFor(() => expect(reply()).toBe("its words"));
    await act(async () => {});
    feed.start();
    notifications = holdNotifications();
    const before = commits.length;
    feed.receive(
      correction("comment", "comment-2", false, {
        anchor: { artifact_id: "artifact-1" },
        reply_to: "comment-1",
        thread_logins: ["alice"],
      })
    );
    notifications.tell();
    expect(commits.slice(before, before + 1)).toEqual(["deleted"]);
  } finally {
    notifications?.tell();
    view.unmount();
    feed.restore();
    client.clear();
    getComment.mockRestore();
  }
});

// The decision of `decisionAsk()` lists no options, so the box's words are its answer.
test("an answer still out in the early footer stays there through placement, and its refusal stays on that footer", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const held = Promise.withResolvers<Ask>();
  const answer = answerAskAnswers().mockImplementation(() => held.promise);
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (client) => seedDocument(client, document()),
  });
  try {
    const early = await earlyDecision(view.container);
    const user = userEvent.setup();
    const box = (await within(early).findByRole("textbox", {
      name: "Your answer",
    })) as HTMLTextAreaElement;
    await user.click(box);
    await user.paste("Hold until the freeze");
    await user.click(within(early).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(view.container.querySelector(placedFooter(ask.id))).not.toBeNull());
    expect(view.container.querySelector("[data-inbox-pane-early]")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Your answer" })).toBe(box);
    await act(async () => {
      held.reject(new ApiError(400, { error: "Dispatch refused this answer." }));
      await held.promise.catch(() => {});
    });
    const card = view.container.querySelector<HTMLElement>(`[data-ask-card="${ask.id}"]`);
    if (card === null) throw new Error("the placed block draws no card");
    expect((await within(card).findByRole("alert")).textContent).toContain(
      "Could not save your answer."
    );
    expect(screen.getByRole("textbox", { name: "Your answer" })).toBe(box);
    expect(box.value).toBe("Hold until the freeze");
    expect(answer).toHaveBeenCalledTimes(1);
    expect(view.container.querySelectorAll("[data-ask-card]")).toHaveLength(1);
  } finally {
    view.unmount();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// A decision block's own card reads its document again once the server has recorded its answer
// (`ProofDocument`), and a decline's own write refreshes only the reads of the ask's owner, so the
// footer the pane moves into the selected decision's block reads the document again itself.
test("a decline in the selected decision's footer under its block reads its document again, as its block's own card does", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  // As the server hands a declined ask back: resolved, with its resolution.
  const decline = answerAskDeclines().mockResolvedValue({
    ...ask,
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-10-12T02:00:00Z",
      dispatch_words: "The person chose not to answer this question.",
      kind: "declined",
      reason: "",
    },
    state: "resolved",
  });
  // The decline's refresh reads the document, its blocks and its owner's asks again.
  getArtifact.mockResolvedValue(document());
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const issueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const { answered, client, runtime, view } = renderPane({
    ask,
    createEditor: drawLiveAskBlock(SHIP_IT_BLOCK),
    seed: (seeded) => seedDocument(seeded, document()),
  });
  const invalidateQueries = spyOn(client, "invalidateQueries");
  try {
    await earlyDecision(view.container);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    const footer = await waitFor(() => {
      const placed = view.container.querySelector<HTMLElement>(placedFooter(ask.id));
      if (placed === null) throw new Error("the decision's footer is not placed under its block");
      return placed;
    });
    const user = userEvent.setup();
    await user.click(within(footer).getByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(decline).toHaveBeenCalledTimes(1);
    // The refresh's reads land before the stubs go, so none reaches the network.
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(invalidateQueries.mock.calls.map(([filters]) => filters?.queryKey)).toContainEqual([
      "artifact",
      "artifact-1",
    ]);
  } finally {
    view.unmount();
    decline.mockRestore();
    blocks.mockRestore();
    issueAsks.mockRestore();
    invalidateQueries.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

// happy-dom lays nothing out, so the column is laid out here: its box 300 px tall, the section's
// heading 1000 px and the decision's card 1250 px down its content, so the base's section
// placement leaves the card's top in view and its foot cut by the column's.
test("a decision whose card the section's placement already shows, cut by the column's foot, opens where the base opens it", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf({ state: "writable" })
  );
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-block-id="rollout"]')) return new DOMRect(0, 1000 - scrolled, 400, 24);
    if (this.matches(`[data-dispatch-ask-block] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 1250 - scrolled, 400, 100);
    }
    return real.call(this);
  });
  const drawUnderHeading: (inner: CreateEditor) => CreateEditor =
    (inner) => async (root, options) => {
      const handle = await drawLiveAskBlock(SHIP_IT_BLOCK)(inner)(root, options);
      const heading = globalThis.document.createElement("h2");
      heading.dataset.blockId = "rollout";
      heading.textContent = "Rollout";
      root.prepend(heading);
      return handle;
    };
  const { runtime, view } = renderPane({
    ask,
    createEditor: drawUnderHeading,
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await earlyDecision(view.container);
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    await waitFor(() => expect(view.container.querySelector(placedFooter(ask.id))).not.toBeNull());
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(1000));
    // The placement writes the column only while it holds it, with the browser's own anchoring
    // off, and lets it go once its drawing has stayed quiet (`pane-placement.ts`).
    await waitFor(() => expect(scroller.style.getPropertyValue("overflow-anchor")).toBe(""));
    expect(scroller.scrollTop).toBe(1000);
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    asks.mockRestore();
  }
});

test("a retired decision's current text is placed only once its early form's first content has drawn", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue(
    retiredText(`# Plan\n\n${SHIP_IT_BLOCK}`)
  );
  const frames: FrameRequestCallback[] = [];
  const frame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    frames.push(callback);
    return frames.length;
  });
  const asks = mockAskReads([ask]);
  const { view } = renderPane({ ask, seed: (client) => seedDocument(client, document()) });
  try {
    const early = await earlyDecision(view.container);
    await act(async () => {});
    expect(view.container.querySelector("[data-inbox-retired-context]")).toBeNull();
    expect(early.isConnected).toBe(true);
    frame.mockRestore();
    act(() => {
      for (const callback of frames.splice(0)) callback(performance.now());
    });
    await waitFor(() =>
      expect(
        view.container.querySelector(
          `[data-inbox-retired-context] [data-inbox-decision-footer="${ask.id}"]`
        )
      ).not.toBeNull()
    );
  } finally {
    frame.mockRestore();
    view.unmount();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

// happy-dom lays nothing out, so the column is laid out here: its box 300 px tall, the section's
// heading 1000 px and the decision's card 2000 px down the retired document's current text.
test("a far decision in a retired document is placed with its card in the column as its current text draws, with no settled document read and no live-text read", async () => {
  const ask = decisionAsk();
  const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
    readinessOf(retired("writable"))
  );
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    ...retiredText(`## Rollout\n\n${SHIP_IT_BLOCK}`),
    blocks: [{ id: "rollout" }, { id: "ship_it" }],
  } as unknown as ReturnType<typeof retiredText>);
  getArtifact.mockImplementation(() => Promise.withResolvers<never>().promise);
  const asks = mockAskReads([ask]);
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scroller = globalThis.document.querySelector<HTMLElement>(
      '[data-testid="inbox-pane-scroller"]'
    );
    const scrolled = scroller?.scrollTop ?? 0;
    if (this === scroller) return new DOMRect(0, 0, 400, 300);
    if (this.matches('[data-inbox-retired-context] [data-block-id="rollout"]')) {
      return new DOMRect(0, 1000 - scrolled, 400, 24);
    }
    if (this.matches(`[data-inbox-retired-context] [data-ask-card="${ask.id}"]`)) {
      return new DOMRect(0, 2000 - scrolled, 400, 100);
    }
    return real.call(this);
  });
  const { view } = renderPane({ ask });
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector(
          `[data-inbox-retired-context] [data-inbox-decision-footer="${ask.id}"]`
        )
      ).not.toBeNull()
    );
    const scroller = screen.getByTestId("inbox-pane-scroller");
    await waitFor(() => expect(scroller.scrollTop).toBe(1800));
    expect(getArtifactText).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    rect.mockRestore();
    readiness.mockRestore();
    text.mockRestore();
    asks.mockRestore();
  }
});

/** The session `issueAsk` names as every question's asker, as the registry lists it: a write of
 *  it carries no title of its own, so a name drawn before the registry answers is its short id. */
const ASKER: Agent = {
  capabilities: [],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "session-1",
  state: "live",
  title: "Release bot",
};

/** A timed Inbox open, as a press on the Inbox page makes one. No first screen is watched, so the
 *  open's result arms no paint watch. */
function timedOpen(): { readonly open: InboxOpenTiming; readonly restore: () => void } {
  const rum = spyOnRum("changed");
  startBrowserVisit("/", "/", "inbox", undefined);
  const press = beginNamedPress("dispatch.inbox.open", {
    isTrusted: true,
    target: globalThis.document.body,
    timeStamp: performance.now(),
    type: "click",
  });
  if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
  return {
    open: { canTimeRead: () => false, isCurrent: () => true, press, ready: 0 },
    restore() {
      identifyBrowserUser(undefined);
      rum.mockRestore();
    },
  };
}

/** Each kind of question whose result names its asker, and where the column draws it. An
 *  approval's result is its request's own words, which name nobody. */
const askedResults = [
  { kind: "question", ask: issueAsk(), thread: false },
  { kind: "decision block", ask: decisionAsk(), thread: false },
  { kind: "decision block's Reply row", ask: decisionAsk(), thread: true },
] as const;

for (const { ask, kind, thread } of askedResults) {
  test(`a ${kind} draws at once, its open waiting for the registry to settle its asker's name, which it then draws as the registry titles it`, async () => {
    const states = Promise.withResolvers<void>();
    const statesRead = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await states.promise;
      return statesOf([ASKER])(sessions, roles);
    });
    const readiness = spyOn(api, "blockReadiness").mockResolvedValue(
      readinessOf({ state: "writable" })
    );
    const asks = mockAskReads([ask]);
    getArtifact.mockImplementation(() => new Promise(() => {}));
    const id = CSS.escape(ask.id);
    const result = () =>
      globalThis.document.querySelector(
        `[data-ask-card="${id}"], [data-ask-record="${id}"], [data-inbox-decision="${id}"]`
      );
    // The mark stands on the result or on what holds it.
    const waiting = () => {
      const drawn = result();
      return (
        drawn !== null &&
        [...globalThis.document.querySelectorAll(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)].some(
          (mark) => mark.contains(drawn) || drawn.contains(mark)
        )
      );
    };
    const timed = timedOpen();
    const { view } = thread
      ? renderThread(askThread(ask), { openTiming: timed.open })
      : renderPane({ ask, openTiming: timed.open });
    try {
      await waitFor(() => expect(result()).not.toBeNull());
      expect(waiting()).toBe(true);
      expect(view.container.textContent).not.toContain("Release bot");
      await act(async () => states.resolve());
      await waitFor(() => expect(waiting()).toBe(false));
      await waitFor(() => expect(view.container.textContent).toContain("Release bot"));
    } finally {
      view.unmount();
      timed.restore();
      statesRead.mockRestore();
      readiness.mockRestore();
      asks.mockRestore();
    }
  });
}

// The common case: the Inbox list's own bylines have asked the registry for the asker before any
// press, so the open waits for nothing - no mark of waiting even in the commit the card mounts in.
test("a question whose asker the registry has already answered for puts no mark of waiting on its card", () => {
  const ask = issueAsk();
  const timed = timedOpen();
  const { view } = renderPane({
    ask,
    openTiming: timed.open,
    seed: (client) => client.setQueryData(agentStatesQuery(["session:session-1"]).queryKey, []),
  });
  try {
    expect(view.container.querySelector(`[data-ask-card="${CSS.escape(ask.id)}"]`)).not.toBeNull();
    expect(view.container.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).toBeNull();
  } finally {
    view.unmount();
    timed.restore();
  }
});
