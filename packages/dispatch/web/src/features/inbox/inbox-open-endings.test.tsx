import { afterEach, beforeAll, expect, jest, spyOn } from "bun:test";
import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import { afterFrameAndTasks, nextFrame } from "../../__tests__/frames";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { agentMessagesQuery, issueDocumentAsksQuery } from "../../api/queries";
import type {
  Agent,
  Artifact,
  AskRead,
  Comment,
  InboxRow,
  IssueDetails,
  Message,
  MessageRead,
} from "../../api/types";
import {
  armInboxOpenBound,
  beginNamedPress,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../lib/browser-timings";
import { INBOX_OPEN_NAMING_ATTRIBUTE, PRESS_LIMIT_MS } from "../../lib/timing-contract";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { AskAssignWritesProvider } from "./AssignToMe";
import { answeredAsk as answeredCardAsk, thread } from "./ask-card-fixture";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { answerEntry, answeredAsk, dismissedAskThread } from "./done-fixture";
import { installInboxApiMocks, issueAsk } from "./inbox-fixture";
import type { InboxOpenTiming } from "./inbox-open-timing";
import type { InboxListRow } from "./list-row";
import { DocumentPane } from "./PaneDocument";
import { ReadingPane } from "./ReadingPane";

beforeAll(warmMarkdownRenderer);
installInboxApiMocks();

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
  restoreParseWorker();
});

function mainRegion(): HTMLElement {
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  return main;
}

function laidOut(main: HTMLElement): void {
  spies.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
    })
  );
}

type Mark = Readonly<Record<string, unknown>>;

interface TimedOpen {
  readonly open: InboxOpenTiming;
  readonly started: number;
  readonly paint: (paints?: (element: Element) => boolean) => Promise<number>;
  readonly marks: () => Mark[];
  readonly restore: () => void;
}

function timedOpen(main: HTMLElement, { bound = false }: { bound?: boolean } = {}): TimedOpen {
  const address = location.href;
  const rum = spyOnRum("changed");
  const timing = elementTimingObserver();
  timing.observe("/", observeBrowserTimings);
  startBrowserVisit("/", "/", "inbox", undefined);
  const press = beginNamedPress("dispatch.inbox.open", {
    isTrusted: true,
    target: main,
    timeStamp: performance.now(),
    type: "click",
  });
  if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed.");
  const open: InboxOpenTiming = {
    canTimeRead: () => false,
    isCurrent: () => true,
    press,
    ready: 0,
  };
  const endBound = bound ? armInboxOpenBound(press, open.isCurrent, () => undefined) : undefined;
  const painted = new WeakSet<Element>();
  return {
    open,
    started: press.started,
    async paint(paints = () => true) {
      const held = jest.isFakeTimers();
      if (held) {
        await tick(1);
      } else {
        await act(async () => {
          const passed = Promise.withResolvers<void>();
          setTimeout(passed.resolve, 2);
          await passed.promise;
        });
      }
      const fresh = [...main.querySelectorAll("[elementtiming]")].filter(
        (element) => !painted.has(element) && paints(element)
      );
      for (const element of fresh) painted.add(element);
      const at = performance.now();
      act(() => timing.emit(fresh.map((element) => elementPaint(element, at))));
      if (held) await tick(1);
      else await afterFrameAndTasks();
      return at;
    },
    marks: (): Mark[] =>
      rum.mark.mock.calls
        .filter(([name]) => name === "dispatch.inbox.open")
        .map(([, context]) => context as Mark),
    restore() {
      endBound?.();
      identifyBrowserUser(undefined);
      history.replaceState(null, "", address);
      timing.restore();
      rum.mockRestore();
    },
  };
}

function client(): QueryClient {
  const made = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  made.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return made;
}

function readingColumn(row: InboxListRow, open: InboxOpenTiming, queries: QueryClient) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <SnoozeWrites>
          <AskAssignWritesProvider>
            <ReadingPane onAnswered={() => {}} openTiming={open} row={row} viewer="alice" />
          </AskAssignWritesProvider>
        </SnoozeWrites>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const SPEC: Artifact = {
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
};

function seedSpec(queries: QueryClient, closed = false): void {
  queries.setQueryData(["artifact", SPEC.id], SPEC);
  queries.setQueryData(["artifact", SPEC.id, "text"], {
    markdown: "",
    unsettled: true,
    version: null,
  });
  queries.setQueryData(["artifact", SPEC.id, "blocks"], []);
  queries.setQueryData(["artifact", SPEC.id, "asks"], []);
  queries.setQueryData(["asks", "CORE-1"], []);
  queries.setQueryData(issueDocumentAsksQuery("CORE-1", "artifact-1").queryKey, []);
  spies.push(
    spyOn(api, "getIssue").mockResolvedValue({
      closed_at: closed ? "2026-10-05T00:00:00Z" : null,
    } as unknown as IssueDetails),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "",
      unsettled: true,
      version: null,
    })
  );
}

const shipIt = issueAsk({
  author: { id: "bob", kind: "user" },
  block_artifact: { id: SPEC.id, primary: true, slug: "spec" },
  block_id: "ship_it",
  options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
  question: "Ship behind a flag?",
});

function drawBlocks(blocks: string): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    root.innerHTML = blocks;
    return handle;
  };
}

function decisionColumn(
  ask: InboxRow,
  open: InboxOpenTiming | undefined,
  queries: QueryClient,
  runtime: FakeDocumentRuntime["runtime"]
): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={queries}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <DocumentPane
              artifactId={SPEC.id}
              blockId={ask.block_id ?? ""}
              decision={{ ask, initialThread: { ask, ...ask.thread }, open, owner: undefined }}
              fallback={null}
              head={() => null}
              issueKey="CORE-1"
              item={ask.id}
              loadingName="spec.md"
            />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const inAskCard = (element: Element) =>
  element.closest(`[data-ask-card="ask-1"], [data-ask-record="ask-1"]`) !== null;

for (const [shape, dismissed] of [
  ["", undefined],
  [" carrying its dismissed thread", dismissedAskThread("ask-1", "2026-10-09T00:00:00Z")],
] as const) {
  test(`an open of an answered ask in Done${shape} ends at the paint of its card, drawn once the ask's read answers`, async () => {
    const ask = answeredCardAsk({ author: { id: "bob", kind: "user" } });
    const read = Promise.withResolvers<AskRead>();
    spies.push(spyOn(api, "getAsk").mockImplementation(() => read.promise));
    const main = mainRegion();
    laidOut(main);
    const timed = timedOpen(main);
    const queries = client();
    const view = render(
      readingColumn(
        { answered: answeredAsk([answerEntry()], dismissed), kind: "answered" },
        timed.open,
        queries
      ),
      { container: main }
    );
    try {
      await waitFor(() => expect(main.querySelector("#inbox-pane")).not.toBeNull());
      await timed.paint();
      expect(timed.marks(), "a mark before the ask's read answered").toEqual([]);
      await act(async () => read.resolve(thread(ask)));
      await waitFor(() => {
        const card = main.querySelector(`[data-ask-card="ask-1"], [data-ask-record="ask-1"]`);
        expect(card?.querySelector("[elementtiming]")).not.toBeNull();
        expect(main.querySelector("[data-markdown-pending]")).toBeNull();
      });
      await timed.paint((element) => !inAskCard(element));
      expect(timed.marks(), "a mark before the card painted").toEqual([]);
      endedAt(timed, await timed.paint());
    } finally {
      view.unmount();
      queries.clear();
      timed.restore();
      main.remove();
    }
  });
}

function askNode(markdown: string): ProseMirrorNode {
  let found: ProseMirrorNode | undefined;
  loadedEngine()
    ?.parse(markdown)
    ?.descendants((node) => {
      if (found === undefined && node.type.name === "ask") found = node;
      return found === undefined;
    });
  if (found === undefined) throw new Error(`the engine parsed no decision block in "${markdown}"`);
  return found;
}

const SHIP_IT_BLOCK = ":::ask{#ship_it}\nShip behind a flag?\n\n- Ship: Release it\n- Hold\n:::\n";

function readinessOf(serverAttrs: Readonly<Record<string, unknown>> = {}): BlockReadiness {
  const node = askNode(SHIP_IT_BLOCK);
  return {
    admission: { state: "writable" },
    ask: null,
    document: `sha256:${"a".repeat(64)}`,
    node: node.type.create({ ...node.attrs, ...serverAttrs }, node.content).toJSON(),
  };
}

async function frames(): Promise<void> {
  for (const _ of [0, 1, 2]) {
    await act(nextFrame);
    await tick(16);
  }
}

function boundMarkOnly(marks: readonly Mark[]): void {
  expect(marks).toEqual([expect.objectContaining({ over_bound_ms: PRESS_LIMIT_MS })]);
  expect(marks[0]).not.toHaveProperty("missed_paint");
}

test("an open of a decision whose block is gone from a document already drawn is not armed, and its bound sends its mark", async () => {
  const main = mainRegion();
  laidOut(main);
  spies.push(spyOn(api, "blockReadiness").mockResolvedValue(readinessOf()));
  const queries = client();
  seedSpec(queries);
  const documents = fakeDocumentRuntime({ text: "The live document" });
  const runtime = {
    ...documents.runtime,
    createEditor: drawBlocks(
      '<section data-block-id="ship_it">Ship behind a flag?</section>' +
        '<p data-block-id="context">How it goes out.</p>'
    )(documents.runtime.createEditor),
  };
  const holdIt = issueAsk({
    author: { id: "bob", kind: "user" },
    block_artifact: { id: SPEC.id, primary: true, slug: "spec" },
    block_id: "hold_it",
    id: "ask-b",
    question: "Hold the release?",
  });
  jest.useFakeTimers();
  const view = render(decisionColumn(shipIt, undefined, queries, runtime), { container: main });
  let timed: TimedOpen | undefined;
  try {
    await tick(DOCUMENT_SETTLE_MS);
    await waitFor(() => expect(documents.connections).toHaveLength(1));
    act(() => documents.sync());
    await waitFor(() => expect(main.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)).not.toBeNull());
    timed = timedOpen(main, { bound: true });
    view.rerender(decisionColumn(holdIt, timed.open, queries, runtime));
    await tick(100);
    expect(main.querySelector('[data-block-id="context"]')).not.toBeNull();
    expect(main.querySelector('[data-inbox-decision="ask-b"]')).toBeNull();
    await timed.paint();
    await frames();
    expect(timed.open.ready, "result hooks holding the decision's data").toBe(0);
    expect(timed.marks(), "a mark before the bound").toEqual([]);
    await tick(PRESS_LIMIT_MS);
    boundMarkOnly(timed.marks());
  } finally {
    view.unmount();
    queries.clear();
    timed?.restore();
    realClock();
    main.remove();
  }
});

test("an open of a decision whose early form drew ends at that form's paint, though the document then draws without its block", async () => {
  const main = mainRegion();
  laidOut(main);
  spies.push(spyOn(api, "blockReadiness").mockResolvedValue(readinessOf()));
  const queries = client();
  seedSpec(queries);
  const documents = fakeDocumentRuntime({ text: "The live document" });
  const runtime = {
    ...documents.runtime,
    createEditor: drawBlocks('<p data-block-id="context">How it goes out.</p>')(
      documents.runtime.createEditor
    ),
  };
  jest.useFakeTimers();
  const timed = timedOpen(main, { bound: true });
  const view = render(decisionColumn(shipIt, timed.open, queries, runtime), { container: main });
  try {
    await waitFor(() =>
      expect(
        main.querySelector('[data-inbox-pane-early] [data-inbox-decision="ask-a"] [elementtiming]')
      ).not.toBeNull()
    );
    const paintedAt = await timed.paint();
    const ended = [
      expect.objectContaining({ duration_ms: paintedAt - timed.started, render_source: "element" }),
    ];
    expect(timed.marks()).toEqual(ended);
    await tick(DOCUMENT_SETTLE_MS);
    await waitFor(() => expect(documents.connections).toHaveLength(1));
    act(() => documents.sync());
    await waitFor(() => expect(main.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)).not.toBeNull());
    await tick(100);
    expect(main.querySelector('[data-inbox-decision="ask-a"]')).toBeNull();
    await tick(PRESS_LIMIT_MS);
    expect(timed.marks()).toEqual(ended);
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    realClock();
    main.remove();
  }
});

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

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

function endedAt(timed: TimedOpen, paintedAt: number): void {
  expect(timed.marks()).toEqual([
    expect.objectContaining({ duration_ms: paintedAt - timed.started, render_source: "element" }),
  ]);
}

test("an open of an Agent conversation whose registry answers after its turns painted ends at the paint of its composer's Send words", async () => {
  const registry = Promise.withResolvers<void>();
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await registry.promise;
      return statesOf([planner])(sessions, roles);
    })
  );
  const queries = client();
  queries.setQueryData(agentMessagesQuery("planner").queryKey, [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Looked at it.", {
          author: { id: "planner", kind: "session" },
          created_at: "2026-10-12T01:00:00Z",
          in_reply_to: "message-1",
        }),
      ],
    } satisfies MessageRead,
  ]);
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const view = render(
    readingColumn(
      { kind: "thread", thread: plannerAgentRow({ unread_reply_ids: [] }) },
      timed.open,
      queries
    ),
    { container: main }
  );
  const sendButton = () =>
    main.querySelector<HTMLElement>("[data-inbox-agent-composer] button[type=submit]");
  try {
    await waitFor(() => {
      expect(main.querySelector(".dispatch-markdown[data-inbox-open-body] p")).not.toBeNull();
      expect(main.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).not.toBeNull();
    });
    await timed.paint();
    expect(timed.marks(), "a mark while the registry is out").toEqual([]);
    await act(async () => registry.resolve());
    await waitFor(() => {
      expect(sendButton()).toHaveTextContent("Send");
      expect(main.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).toBeNull();
    });
    await timed.paint((element) => sendButton()?.contains(element) !== true);
    expect(timed.marks(), "a mark before Send's words painted").toEqual([]);
    endedAt(timed, await timed.paint());
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

test("an open of a comment thread whose root is one reference to a deleted comment ends at the paint of its card's deleted line", async () => {
  spies.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  const queries = client();
  queries.setQueryData(["comment", "comment-1"], {
    comment: comment("comment-1", "dispatch://CORE-1/comment/comment-0"),
    replies: [],
  });
  queries.setQueryData(["comment", "comment-0"], {
    comment: comment("comment-0", "", {
      created_at: "2026-10-11T00:00:00Z",
      deleted_at: "2026-10-11T01:00:00Z",
      deleted_by: { id: "bob", kind: "user" },
    }),
    replies: [],
  });
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const view = render(
    readingColumn({ kind: "thread", thread: replyRow("comment-1") }, timed.open, queries),
    { container: main }
  );
  const inDeletedLine = (element: Element) => element.closest("a [data-post-deleted]") !== null;
  try {
    await waitFor(() => {
      expect(
        main.querySelector('[data-inbox-thread="comment-1"] a [data-post-deleted]')
      ).toHaveTextContent("Deleted by bob");
      expect(main.querySelector("[data-markdown-pending]")).toBeNull();
    });
    await timed.paint((element) => !inDeletedLine(element));
    expect(timed.marks(), "a mark before the card's deleted line painted").toEqual([]);
    endedAt(timed, await timed.paint());
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});

function askReply(body: string, overrides: Partial<Comment> = {}): Comment {
  return comment("reply-1", body, {
    ask_id: "ask-1",
    created_at: "2026-10-12T01:00:00Z",
    ...overrides,
  });
}

const PLANNER_REPLY = askReply("Looked at the build.", {
  author: { id: "planner", kind: "session" },
});

function heldRegistry(): () => Promise<void> {
  const registry = Promise.withResolvers<void>();
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await registry.promise;
      return statesOf([planner])(sessions, roles);
    })
  );
  return () => act(async () => registry.resolve());
}

const inReplyByline = (element: Element) =>
  element.closest("[data-reply] [data-agent-name]") !== null;

async function endsAtTheReplysByline(
  main: HTMLElement,
  timed: TimedOpen,
  settle: () => Promise<void>
): Promise<void> {
  await waitFor(() => {
    expect(main.querySelector(`[data-reply] [${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).not.toBeNull();
    expect(main.querySelector("[data-markdown-pending]")).toBeNull();
  });
  await timed.paint();
  expect(timed.marks(), "a mark while the registry is out").toEqual([]);
  await settle();
  await waitFor(() => {
    expect(main.querySelector("[data-reply] [data-agent-name]")).toHaveTextContent("Planner");
    expect(main.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).toBeNull();
  });
  await timed.paint((element) => !inReplyByline(element));
  expect(timed.marks(), "a mark before the reply's byline painted").toEqual([]);
  endedAt(timed, await timed.paint());
}

test("an open of an answered ask in Done with a session's reply in view ends at the paint of the reply's byline, once the registry names its session", async () => {
  const settle = heldRegistry();
  const ask = answeredCardAsk({ author: { id: "bob", kind: "user" } });
  spies.push(spyOn(api, "getAsk").mockResolvedValue({ ...thread(ask), replies: [PLANNER_REPLY] }));
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const queries = client();
  const view = render(
    readingColumn(
      { answered: answeredAsk([answerEntry()]), kind: "answered" },
      timed.open,
      queries
    ),
    { container: main }
  );
  try {
    await endsAtTheReplysByline(main, timed, settle);
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});

test("an open of an approval request with a session's reply in view ends at the paint of the reply's byline, once the registry names its session", async () => {
  const settle = heldRegistry();
  const request = issueAsk({
    approval: {
      artifact_id: SPEC.id,
      documents: null,
      name: SPEC.name,
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: SPEC.name, primary: true, project: SPEC.project, slug: SPEC.slug },
    author: { id: "bob", kind: "user" },
    id: "ask-1",
    kind: "approval",
    question: "Approve spec.md at version 4?",
  });
  const ask: InboxRow = { ...request, thread: { ...request.thread, replies: [PLANNER_REPLY] } };
  const queries = client();
  seedSpec(queries);
  queries.setQueryData(["artifact", SPEC.id], {
    ...SPEC,
    approval: { ask_id: ask.id, carries_version: null, latest_version: 4, state: "awaiting" },
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-10-02T00:00:00Z",
        named: false,
        number: 4,
        summary: null,
      },
    ],
  } satisfies Artifact);
  spies.push(
    spyOn(api, "getAsk").mockResolvedValue({ ...thread(ask), replies: [PLANNER_REPLY] }),
    spyOn(api, "getArtifactVersion").mockImplementation(() => new Promise(() => {}))
  );
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const view = render(readingColumn({ ask, kind: "ask" }, timed.open, queries), {
    container: main,
  });
  try {
    await waitFor(() =>
      expect(main.querySelector("[data-approval-request-approve]")).toHaveTextContent("Approve")
    );
    await endsAtTheReplysByline(main, timed, settle);
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});

test("an open of a settled ask's card with a reply still formatting ends at the paint of the reply's formatted words", async () => {
  const worker = installFakeParseWorker();
  const reply = askReply(`Looked at the build${" again".repeat(400)}`);
  const settled = issueAsk({ ...answeredCardAsk({ author: { id: "bob", kind: "user" } }) });
  const ask: InboxRow = {
    ...settled,
    thread: {
      ...settled.thread,
      answers: settled.answer === null ? [] : [settled.answer],
      replies: [reply],
    },
  };
  spies.push(spyOn(api, "getAsk").mockResolvedValue({ ...thread(ask), replies: [reply] }));
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const queries = client();
  const view = render(readingColumn({ ask, kind: "ask" }, timed.open, queries), {
    container: main,
  });
  const inReply = (element: Element) => element.closest("[data-reply]") !== null;
  try {
    await waitFor(() => {
      expect(main.querySelector('[data-ask-record="ask-1"]')).not.toBeNull();
      expect(main.querySelector("[data-reply] [data-markdown-pending]")).not.toBeNull();
    });
    await timed.paint();
    expect(timed.marks(), "a mark while the reply's words format").toEqual([]);
    await act(() => worker.answer(0));
    await waitFor(() => expect(main.querySelector("[data-markdown-pending]")).toBeNull());
    await timed.paint((element) => !inReply(element));
    expect(timed.marks(), "a mark before the reply's formatted words painted").toEqual([]);
    endedAt(timed, await timed.paint());
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});

const RELEASE_QUESTION = "Which release path?";

const inRecordRow = (element: Element) => element.closest("li[data-selected]") !== null;

for (const [part, last] of [
  [
    "question",
    (element: Element) => element.localName === "p" && element.textContent === RELEASE_QUESTION,
  ],
  ["record rows", inRecordRow],
] as const) {
  test(`an open of an ask's Reply row, on an ask that is no decision, ends at the paint of its card's ${part}`, async () => {
    const ask = answeredCardAsk({
      author: { id: "bob", kind: "user" },
      question: RELEASE_QUESTION,
    });
    spies.push(spyOn(api, "getAsk").mockResolvedValue(thread(ask)));
    const queries = client();
    const main = mainRegion();
    laidOut(main);
    const timed = timedOpen(main);
    const row = replyRow(ask.id, { kind: "ask", ref: `/issues/CORE-1/asks/${ask.id}` });
    const view = render(readingColumn({ kind: "thread", thread: row }, timed.open, queries), {
      container: main,
    });
    try {
      await waitFor(() => {
        const card = main.querySelector(`[data-inbox-thread="${ask.id}"]`);
        expect(card).toHaveTextContent(RELEASE_QUESTION);
        expect(card?.querySelector("li[data-selected]")).toHaveTextContent("Ship");
        expect(main.querySelector("[data-markdown-pending]")).toBeNull();
      });
      await timed.paint((element) => !last(element));
      expect(timed.marks(), `a mark before the ${part} painted`).toEqual([]);
      endedAt(timed, await timed.paint());
    } finally {
      view.unmount();
      queries.clear();
      timed.restore();
      main.remove();
    }
  });
}

const blockContentHolder = (element: Element) =>
  element.closest(
    "[data-inbox-decision] .dispatch-markdown[data-inbox-open-body]:not([data-ask-question])"
  ) !== null;

test("an open of a malformed decision drawn in its early form ends at the paint of its block content's holders", async () => {
  spies.push(
    spyOn(api, "blockReadiness").mockResolvedValue(
      readinessOf({ invalid: "The question is longer than a decision holds." })
    ),
    spyOn(api, "getArtifact").mockImplementation(() => new Promise(() => {})),
    spyOn(api, "getArtifactText").mockImplementation(() => new Promise(() => {})),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  const queries = client();
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const view = render(decisionColumn(shipIt, timed.open, queries, fakeDocumentRuntime().runtime), {
    container: main,
  });
  try {
    await waitFor(() => {
      const early = main.querySelector('[data-inbox-pane-early] [data-inbox-decision="ask-a"]');
      expect(early).toHaveTextContent("Release it");
      expect(
        early?.querySelector(".dispatch-markdown[data-inbox-open-body]:not([data-ask-question])")
      ).toHaveTextContent("Ship behind a flag?");
    });
    await timed.paint((element) => !blockContentHolder(element));
    expect(timed.marks(), "a mark before the block content painted").toEqual([]);
    endedAt(timed, await timed.paint());
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});

function drawAskBlock(markdown: string): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const nodeViews = handle.view.props.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    root.replaceChildren(construct(askNode(markdown)).dom);
    return handle;
  };
}

test("an open of a decision whose block draws its attribute record with options, in the live editor, ends at the paint of its record rows", async () => {
  const queries = client();
  seedSpec(queries, true);
  const documents = fakeDocumentRuntime({ text: "The live document" });
  const runtime = {
    ...documents.runtime,
    createEditor: drawAskBlock(SHIP_IT_BLOCK)(documents.runtime.createEditor),
  };
  const main = mainRegion();
  laidOut(main);
  const timed = timedOpen(main);
  const view = render(decisionColumn(shipIt, timed.open, queries, runtime), { container: main });
  try {
    await waitFor(() => expect(documents.connections).toHaveLength(1));
    act(() => documents.sync());
    await waitFor(() => {
      const block = main.querySelector('[data-inbox-decision="ask-a"]');
      expect(
        block?.querySelector("[data-dispatch-ask-record] li[data-selected]")
      ).toHaveTextContent("Ship");
      expect(main.querySelector("[data-markdown-pending]")).toBeNull();
    });
    expect(main.querySelector("[data-inbox-pane-early]")).toBeNull();
    await timed.paint((element) => !inRecordRow(element));
    expect(timed.marks(), "a mark before the record rows painted").toEqual([]);
    endedAt(timed, await timed.paint());
  } finally {
    view.unmount();
    queries.clear();
    timed.restore();
    main.remove();
  }
});
