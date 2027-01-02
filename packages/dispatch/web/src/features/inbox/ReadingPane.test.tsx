import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  Agent,
  Anchor,
  ApprovalGateLine,
  Artifact,
  ArtifactVersionContent,
  ArtifactVersionText,
  Ask,
  AskAnchorArtifact,
  AskRead,
  Comment,
  DisplayTree,
  InboxRow,
  IssueDetails,
  Message,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  Version,
} from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import type { ChangeDecorations } from "@legion/proof-editor";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a file pasted, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { documentRow } from "../../__tests__/document-rows";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { pickIn } from "../../__tests__/issue-picks";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { statesOf } from "../../__tests__/registry-states";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  type AskSnoozeMark,
  answerAskAnswers,
  answerAskHandOns,
  answerAskSnoozes,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, answerAskRequest, api } from "../../api/client";
import {
  artifactQueryOptions,
  artifactRowQuery,
  inboxQuery,
  issueDocumentAsksQuery,
  myAsksKey,
  myInboxKey,
} from "../../api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import { FRAME_WAIT_MS } from "../../components/after-components";
import { CHANGED_BLOCK_CLASS, type ChangeBaseline, changeMarksAgainst } from "../doc/change-marks";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { liveTextQueryOptions } from "../doc/live-text";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { agentRow, plannerAgentRow } from "../threads/replies-fixture";
import { SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { DOCUMENT_READ_FAILED } from "./ApprovalDocumentPicks";
import { ApprovalRequestReview, useRequestDocuments } from "./ApprovalRequestReview";
import { AskAssignWritesProvider } from "./AssignToMe";
import { answerAskInput } from "./answer-ask";
import { setAnswerDraft } from "./answer-drafts";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import {
  installInboxApiMocks,
  installInboxIssueAskReads,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
  postedComment,
} from "./inbox-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";
import { ReadingPane } from "./ReadingPane";
import { ReadingViewSlotsContext, StripMarkHost } from "./reading-view-slots";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();
installInboxIssueAskReads("CORE-1");

let getArtifact: Mock<typeof api.getArtifact>;
let getArtifactWithVersions: Mock<typeof api.getArtifactWithVersions>;
let defaultGetArtifactVersion: Mock<typeof api.getArtifactVersion>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getArtifactTextWithBlocks: Mock<typeof api.getArtifactTextWithBlocks>;
let getIssue: Mock<typeof api.getIssue>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockRejectedValue(new Error("no document seeded"));
  getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockRejectedValue(
    new Error("no document seeded")
  );
  defaultGetArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(
    new Error("no version seeded")
  );
  getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    version: null,
    unsettled: true,
  });
  getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("no document seeded")
  );
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
});

afterEach(() => {
  getArtifact.mockRestore();
  getArtifactWithVersions.mockRestore();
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

function seedDocument(
  client: QueryClient,
  artifact: Artifact,
  versions: Readonly<Record<number, string>> = {}
): void {
  client.setQueryData(["artifact", artifact.id], artifact);
  client.setQueryData(artifactRowQuery(artifact.id).queryKey, documentRow(artifact));
  client.setQueryData(["artifact", artifact.id, "text"], {
    markdown: "",
    version: null,
    unsettled: true,
  });
  client.setQueryData(["artifact", artifact.id, "blocks"], []);
  client.setQueryData(["artifact", artifact.id, "asks"], []);
  if (artifact.issue_key !== null) {
    client.setQueryData(["asks", artifact.issue_key], []);
    client.setQueryData(issueDocumentAsksQuery(artifact.issue_key, artifact.id).queryKey, []);
  }
  for (const [number, markdown] of Object.entries(versions)) {
    client.setQueryData(
      ["artifact", artifact.id, "version", Number(number)],
      versionText(Number(number), markdown)
    );
  }
}

function renderedDocument(markdown: string): ProseMirrorNode {
  const parsed = loadedEngine()?.parse(markdown);
  if (parsed === undefined) throw new Error(`the engine rendered nothing for "${markdown}"`);
  return parsed;
}

function treeOf(markdown: string): DisplayTree {
  return renderedDocument(markdown).toJSON() as DisplayTree;
}

function baselineOf(markdown: string): ChangeBaseline {
  return { markdown, tree: treeOf(markdown) };
}

function baselineWithoutTree(markdown: string): ChangeBaseline {
  return { markdown, tree: undefined };
}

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

function drawBlocks(blocks: string): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    root.innerHTML = blocks;
    return handle;
  };
}

const SHIP_IT_UNDER_ROLLOUT =
  '<h2 data-block-id="rollout">Rollout</h2>' +
  '<section data-block-id="ship_it">Ship behind a flag?</section>';

const SHIP_IT_BEFORE_ANY_HEADING =
  '<p data-block-id="context">How it goes out.</p>' +
  '<section data-block-id="ship_it">Ship behind a flag?</section>' +
  '<h2 data-block-id="rollout">Rollout</h2>';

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
    <ReadingViewSlotsContext value={true}>
      <StripMarkHost value={mark}>{children}</StripMarkHost>
    </ReadingViewSlotsContext>
  );
}

function renderPane({
  ask,
  client = createQueryClient(),
  createEditor,
  inMain = false,
  seed = () => {},
  slots = false,
}: {
  ask: InboxRow;
  client?: QueryClient;
  createEditor?: (inner: CreateEditor) => CreateEditor;
  inMain?: boolean;
  seed?: (client: QueryClient) => void;
  slots?: boolean;
}) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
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
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(client);
  const answered: string[] = [];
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
  const tree = (row: InboxRow) => {
    const column = (
      <ReadingPane
        onAnswered={(id) => answered.push(id)}
        row={{ ask: row, kind: "ask" }}
        viewer="alice"
      />
    );
    const pane = inMain ? <main>{column}</main> : column;
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <AnswerWrites>
                <HandOnWrites onOut={recordHandOnsOut}>
                  <SnoozeWrites onOut={recordOut}>
                    {}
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
  const view = render(tree(ask));
  return {
    answered,
    client,
    handOnsOut,
    opened,
    rerender: (row: InboxRow) => view.rerender(tree(row)),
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

function FootApprove({
  artifact,
  ask,
  onAnswered,
}: {
  artifact: Artifact;
  ask: InboxRow;
  onAnswered: (id: string) => void;
}): ReactNode {
  const documents = useRequestDocuments(ask, true);
  return (
    <ApprovalRequestReview
      artifact={artifact}
      ask={ask}
      documents={documents}
      onAnswered={onAnswered}
    />
  );
}

const EARLIER_APPROVAL = {
  at: "2026-10-01T00:00:00Z",
  by: { id: "alice", kind: "user" },
  carries_version: null,
  version: 3,
} satisfies NonNullable<NonNullable<InboxRow["approval"]>["approved"]>;

test("Approve hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const ask = approvalAsk();
  const artifact = document({
    approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  });
  const answer = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(answer.promise);
  const client = createQueryClient();
  seedDocument(client, artifact);
  const tree = (selected: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {}
        <SnoozeWrites>
          <AskAssignWritesProvider>
            <main>
              <button type="button">Resize reading pane</button>
              {selected ? (
                <FootApprove artifact={artifact} ask={ask} onAnswered={onAnswered} />
              ) : null}
            </main>
          </AskAssignWritesProvider>
        </SnoozeWrites>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const onAnswered = (id: string) => {
    expect(id).toBe(ask.id);
    view.rerender(tree(false));
  };
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(tree(true));
  try {
    const button = await approveOnceShown();
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveFocus();
    await act(async () => answer.resolve({} as Ask));
    await afterFrameAndTasks();
    expect(button).not.toBeInTheDocument();
    expect(globalThis.document.activeElement).toBe(
      screen.getByRole("button", { name: "Resize reading pane" })
    );
  } finally {
    await act(async () => answer.resolve({} as Ask));
    view.unmount();
    stopFixup();
    answerAsk.mockRestore();
  }
});

test("a decision block draws the document in pane mode, with Skip to the answer at the head", async () => {
  const { opened, runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(opened).toEqual(["artifact-1"]);
    runtime.sync();
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    expect(runtime.editors[0]?.options).toMatchObject({ access: "read", awareness: null });
    await userEvent.setup().click(await screen.findByRole("button", { name: /^More for / }));
    const skip = await screen.findByRole("menuitem", { name: "Skip to the answer" });
    expect(skip.closest('[role="menu"]')).toHaveTextContent("Show in the document");
  } finally {
    view.unmount();
  }
});

const TWO_DECISIONS = `${SHIP_IT_UNDER_ROLLOUT}<section data-block-id="ship_b">Ship the second part?</section>`;

function twoDecisions(): readonly [InboxRow, InboxRow] {
  const options = [{ label: "Ship" }, { label: "Hold" }];
  return [
    decisionAsk({
      answer: {
        at: "2026-10-08T01:00:00Z",
        selected: ["Ship"],
        text: "A private note",
        user: "alice",
      },
      options,
      state: "answered",
    }),
    decisionAsk({
      answer: null,
      block_id: "ship_b",
      id: "ask-b",
      options,
      question: "Ship the second part?",
      state: "open",
    }),
  ];
}

test("a second decision in the same document draws its own answer form, not the first decision's Change answer", async () => {
  const user = userEvent.setup();
  const [first, second] = twoDecisions();
  const { rerender, runtime, view } = renderPane({
    ask: first,
    createEditor: drawBlocks(TWO_DECISIONS),
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await drawnAt(runtime, "ship_it");
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    expect(await view.findByRole("button", { name: "Save answer" })).toBeDefined();
    rerender(second);
    await waitFor(() =>
      expect(view.container.querySelector('[data-ask-card="ask-b"]')).not.toBeNull()
    );
    await afterFrameAndTasks();
    expect(view.getByRole("textbox")).toHaveValue("");
    expect(view.queryByRole("button", { name: "Save answer" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a second decision's thread in the same document draws its own answer form, not the first decision's Change answer", async () => {
  const user = userEvent.setup();
  const [first, second] = twoDecisions();
  const getAsk = mockAskReads([first, second]);
  const { rerender, runtime, view } = renderThread(askThread(first), {
    createEditor: drawBlocks(TWO_DECISIONS),
    seed: (client) => {
      seedDocument(client, document());
      client.setQueryData(["ask-thread", second.id], { ask: second, ...second.thread });
    },
  });
  try {
    await drawnAt(runtime, "ship_it");
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    expect(await view.findByRole("button", { name: "Save answer" })).toBeDefined();
    rerender(askThread(second));
    await waitFor(() =>
      expect(view.container.querySelector('[data-ask-card="ask-b"]')).not.toBeNull()
    );
    await afterFrameAndTasks();
    expect(view.getByRole("textbox")).toHaveValue("");
    expect(view.queryByRole("button", { name: "Save answer" })).toBeNull();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("Skip to the answer in a decision's More hands the focus on to the decision's first option, with the answer box held at the column's foot", async () => {
  const user = userEvent.setup();
  const { runtime, view } = renderPane({
    ask: decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] }),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });
  try {
    await drawnAt(runtime, "ship_it");
    const card = within(view.getByTestId("ask-ask-a"));
    await user.click(card.getByRole("button", { name: /^More for / }));
    expect(screen.getByRole("menuitem", { name: "Skip to the answer" })).toHaveFocus();
    expect(screen.getByTestId("inbox-pane").querySelector("[data-held-foot] form")).not.toBeNull();
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(screen.queryByRole("menuitem", { name: "Skip to the answer" })).toBeNull();
    expect(card.getByRole("radio", { name: /^Ship\b/ })).toHaveFocus();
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
    ask: approvalAsk(EARLIER_APPROVAL, {
      options: [{ label: "Approve" }, { label: "Request changes" }],
    }),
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
    expect(await approveOnceShown()).toBeDefined();
    expect(screen.getByRole("button", { name: "Request changes" })).toBeDefined();
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    await waitFor(() => expect(drawn).toHaveLength(1));
    const marks = changeMarksAgainst(baselineOf(baseline), renderedDocument(latest));
    expect(marks.text.length).toBeGreaterThan(0);
    expect(drawn[0]).toEqual(marks);
  } finally {
    view.unmount();
  }
});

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

function seedAwaitingPair(client: QueryClient, specVersion = 4): void {
  seedTwoDocuments(client, specVersion);
  seedDocument(
    client,
    document({
      approval: { carries_version: null, latest_version: specVersion, state: "awaiting" },
      versions: [version(specVersion)],
    }),
    { [specVersion]: "# Spec\n\nThe spec.\n" }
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

function approvalItem(): HTMLElement {
  const item = screen.getByTestId("inbox-pane").querySelector<HTMLElement>("[data-approval-held]");
  if (item === null) throw new Error("the question has no box under it");
  return item;
}

function expectNoApprovalState(container: HTMLElement): void {
  expect(container.querySelector("[data-request-awaits]")).toBeNull();
  expect(container.querySelector("[data-inbox-approval-state]")).toBeNull();
  expect(container.querySelector('button[aria-haspopup="dialog"]')).toBeNull();
}

function expectWaitingState(item: HTMLElement, label: string, readOut = label): void {
  const state = within(item).getByText(label).closest("[data-request-awaits]");
  expect(state).toHaveAttribute("title", readOut);
  expect(state?.textContent).toBe(readOut);
  expect(item.querySelector('button[aria-haspopup="dialog"]')).toBeNull();
}

function expectUnknownSecondDocument(menu: HTMLElement): void {
  const list = within(menu).getByRole("list", { name: "Documents of this request" });
  expect(
    within(list)
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["spec.md v4 · Approved", "verification.md v2"]);
}

function withSpecGate(ask: InboxRow, version = 4): InboxRow {
  return {
    ...ask,
    approval_gate: [
      {
        approval: { carries_version: null, latest_version: version, state: "approved", version },
        artifact_id: "artifact-1",
      },
    ],
  };
}

const VERIFICATION_GATE_LINE = {
  approval: { carries_version: null, latest_version: 2, state: "approved", version: 2 },
  artifact_id: "artifact-v",
  step: "criteria",
} as const;

const SPEC_GATE_LINE = {
  approval: { carries_version: null, latest_version: 4, state: "approved", version: 4 },
  artifact_id: "artifact-1",
  step: "spec",
} as const;

function withGate(ask: InboxRow, approval_gate: readonly ApprovalGateLine[]): InboxRow {
  return { ...ask, approval_gate: [...approval_gate] };
}

function approvalLine(step: string): HTMLElement | null {
  return screen
    .getByTestId("inbox-pane")
    .querySelector<HTMLElement>(`[data-inbox-approval-line="${step}"]`);
}

function requestDocumentsHost(): HTMLElement {
  const list = within(screen.getByTestId("inbox-pane")).getByRole("list", {
    name: "Documents of this request",
  });
  const host = list.parentElement;
  if (host === null) throw new Error("the request's document list has no host");
  return host;
}

function seedApprovedPair(client: QueryClient): void {
  seedPhoneSpec(client, "approved");
  seedDocument(
    client,
    verificationDocument({
      approval: { carries_version: null, latest_version: 2, state: "approved", version: 2 },
    })
  );
}

function requestDocumentLines(): (string | null)[] {
  const list = within(screen.getByTestId("inbox-pane")).getByRole("list", {
    name: "Documents of this request",
  });
  return within(list)
    .getAllByRole("listitem")
    .map((item) => item.textContent);
}

function expectCard({ approve, earlier }: { approve: boolean; earlier: boolean }): void {
  const pane = screen.getByTestId("inbox-pane");
  expect(within(pane).queryAllByRole("button", { name: "Approve" })).toHaveLength(approve ? 1 : 0);
  expect(within(pane).queryAllByText(/^Approved at version 3 on/)).toHaveLength(earlier ? 1 : 0);
}

function withAwaitingSpecGate(ask: InboxRow): InboxRow {
  return {
    ...ask,
    approval_gate: [
      {
        approval: { carries_version: null, latest_version: 4, state: "awaiting" },
        artifact_id: "artifact-1",
      },
    ],
  };
}

function paneApproves(): HTMLElement[] {
  return within(screen.getByTestId("inbox-pane")).queryAllByRole("button", { name: "Approve" });
}

async function settledApprovalCard(): Promise<HTMLElement> {
  const pane = screen.getByTestId("inbox-pane");
  await waitFor(() => {
    expect(approvalItem().querySelector("[data-approval-marking]")).not.toBeNull();
    expect(pane.querySelector("[data-held-foot]")).not.toBeNull();
  });
  return pane;
}

test("the card lists the request's documents on its own document's approval line, not on the first", async () => {
  const { view } = renderPane({
    ask: withGate(twoDocumentApproval(EARLIER_APPROVAL), [VERIFICATION_GATE_LINE, SPEC_GATE_LINE]),
    seed: seedApprovedPair,
  });
  try {
    await settledApprovalCard();
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Approved",
        "verification.md v2 · Approved",
      ])
    );
    expect<HTMLElement | null>(requestDocumentsHost()).toBe(approvalLine("spec"));
    expect(
      approvalLine("criteria")?.querySelector('[aria-label="Documents of this request"]')
    ).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the card lists the request's documents on a row of their own when no approval line is its document's", async () => {
  const { view } = renderPane({
    ask: withGate(twoDocumentApproval(EARLIER_APPROVAL), [VERIFICATION_GATE_LINE]),
    seed: seedApprovedPair,
  });
  try {
    await settledApprovalCard();
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Approved",
        "verification.md v2 · Approved",
      ])
    );
    expect(requestDocumentsHost().closest("[data-inbox-approval-line]")).toBeNull();
    expect(
      approvalLine("criteria")?.querySelector('[aria-label="Documents of this request"]')
    ).toBeNull();
  } finally {
    view.unmount();
  }
});

for (const [name, states, lines] of [
  [
    "spec.md, which leads and which no approval line names,",
    ["changes_requested", "awaiting"],
    ["spec.md v4 · Changes requested", "verification.md v2 · Awaiting approval"],
  ],
  [
    "verification.md, the second document,",
    ["awaiting", "changes_requested"],
    ["spec.md v4 · Awaiting approval", "verification.md v2 · Changes requested"],
  ],
] as const) {
  test(`a request of two documents says Changes requested of ${name} once a review asks for them`, async () => {
    await warmMarkdownRenderer();
    const { view } = renderPane({
      ask: twoDocumentApproval(),
      seed: (client) => {
        seedDocument(
          client,
          document({
            approval: { carries_version: null, latest_version: 4, state: states[0] },
            versions: [version(4)],
          }),
          { 4: "# Spec\n" }
        );
        seedDocument(
          client,
          verificationDocument({
            approval: { carries_version: null, latest_version: 2, state: states[1] },
            versions: [version(1), version(2)],
          })
        );
      },
    });
    try {
      await settledApprovalCard();
      await waitFor(() => expect(requestDocumentLines()).toHaveLength(2));
      expect(requestDocumentLines()).toEqual([...lines]);
    } finally {
      view.unmount();
    }
  });
}

const AWAITING_LEAD = { carries_version: null, latest_version: 4, state: "awaiting" } as const;

const UNGATED_ONE_DOCUMENT = [
  ["an issue document no gate line names", () => approvalAsk(EARLIER_APPROVAL), () => document()],
  [
    "an issue document whose gate line names another document",
    () => withGate(approvalAsk(EARLIER_APPROVAL), [VERIFICATION_GATE_LINE]),
    () => document(),
  ],
  [
    "a project document",
    () => documentApprovalAsk("artifact-1", DESIGN_NOTES_NAMED, IN_DESIGN_NOTES),
    () => document({ issue_key: null, name: "Design notes", primary: false, slug: "design-notes" }),
  ],
] as const;

for (const [shape, row, lead] of UNGATED_ONE_DOCUMENT) {
  test(`an approval of ${shape} draws the document's state right after the question, on the line that lists it`, async () => {
    const { view } = renderPane({
      ask: row(),
      seed: (client) =>
        seedDocument(
          client,
          { ...lead(), approval: AWAITING_LEAD, versions: [version(4)] },
          {
            3: "# Earlier spec\n",
            4: "# Spec\n",
          }
        ),
    });
    try {
      const pane = await settledApprovalCard();
      const state = await waitFor(() => {
        const drawn = approvalLine("")?.querySelector("[data-inbox-approval-state]");
        if (drawn == null) throw new Error("the card draws no state for its document");
        return drawn;
      });
      expect(state).toHaveAttribute("data-inbox-approval-state", "awaiting");
      expect(state).toHaveTextContent("Awaiting approval");
      expect<HTMLElement | null>(requestDocumentsHost()).toBe(approvalLine(""));
      const question = pane.querySelector("[data-ask-question]");
      if (question === null) throw new Error("the card draws no question");
      const drawnDocument = within(approvalItem()).getByLabelText("Document version 4");
      expect({
        afterQuestion: question.compareDocumentPosition(state) & Node.DOCUMENT_POSITION_FOLLOWING,
        beforeDocument:
          state.compareDocumentPosition(drawnDocument) & Node.DOCUMENT_POSITION_FOLLOWING,
      }).toEqual({
        afterQuestion: Node.DOCUMENT_POSITION_FOLLOWING,
        beforeDocument: Node.DOCUMENT_POSITION_FOLLOWING,
      });
    } finally {
      view.unmount();
    }
  });
}

test("an approval of one document no gate line names keeps its state's room on the document's line while the document is read", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifactWithVersions.mockReturnValue(read.promise);
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    seed: (client) => {
      client.setQueryData(["artifact", "artifact-1", "version", 3], versionText(3, "# Earlier"));
      client.setQueryData(["artifact", "artifact-1", "version", 4], versionText(4, "# Spec"));
    },
  });
  try {
    await waitFor(() => expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-1"));
    const line = approvalLine("");
    if (line === null) throw new Error("the card keeps no line for its document's state");
    expect(line.querySelector("[data-inbox-approval-state]")).toBeNull();
    const room = line.querySelector<HTMLElement>(':scope > [aria-hidden="true"]');
    if (room === null) throw new Error("the line keeps no room for the state");
    expect(room.textContent).toBe("Awaiting approval");
    expect(room.className).toContain("invisible");
    expect<HTMLElement | null>(requestDocumentsHost()).toBe(line);

    await act(async () => read.resolve(phoneSpec("awaiting")));

    const state = await waitFor(() => {
      const drawn = line.querySelector("[data-inbox-approval-state]");
      if (drawn === null) throw new Error("the line draws no state once the document is read");
      return drawn;
    });
    expect(state).toHaveTextContent("Awaiting approval");
    expect(approvalLine("")).toBe(line);
    expect(line.querySelector(':scope > [aria-hidden="true"]')).toBeNull();
  } finally {
    view.unmount();
    read.resolve(phoneSpec("awaiting"));
  }
});

test("on a phone the card holds its Approve, and its item draws no approval state, until its document is read", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifactWithVersions.mockReturnValue(read.promise);
  const { mark, view } = renderPhonePane({
    ask: approvalAsk(EARLIER_APPROVAL),
    seed: (client) => {
      client.setQueryData(["artifact", "artifact-1", "version", 3], versionText(3, "# Earlier"));
      client.setQueryData(["artifact", "artifact-1", "version", 4], versionText(4, "# Spec"));
    },
  });
  try {
    await waitFor(() => expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-1"));
    const item = approvalItem();
    expectNoApprovalState(item);
    expectNoApprovalState(mark);
    expect(paneApproves()).toHaveLength(1);
    expect(paneApproves()[0]).toHaveAttribute("aria-disabled", "true");
    expectCard({ approve: true, earlier: true });
    await act(async () => read.resolve(phoneSpec("approved")));
    await within(item).findByLabelText("Document version 4");
    await waitFor(() => expect(paneApproves()).toHaveLength(0));
    expectNoApprovalState(item);
    expectNoApprovalState(mark);
    expectCard({ approve: false, earlier: true });
  } finally {
    view.unmount();
    read.resolve(phoneSpec("approved"));
  }
});

test("on a phone an approval of one document opens the document's reviews from More, then Reviews, in the card head", async () => {
  const user = userEvent.setup();
  const { mark, menu, view } = renderPhonePane({
    ask: approvalAsk(EARLIER_APPROVAL),
    seed: (client) => {
      seedPhoneSpec(client, "awaiting");
      client.setQueryData(["artifact-reviews", "artifact-1"], []);
    },
  });
  try {
    const pane = await settledApprovalCard();
    expect(within(menu).queryAllByRole("button", { name: "Awaiting approval" })).toHaveLength(0);
    expectNoApprovalState(mark);
    expectCard({ approve: true, earlier: true });
    const more = pane.querySelector<HTMLElement>("[data-ask-card-head] [data-ask-more]");
    if (more === null) throw new Error("the card head has no More");
    await user.click(more);
    await user.click(await screen.findByRole("menuitem", { name: "Reviews" }));
    expect(await screen.findByRole("dialog", { name: "Reviews" })).toHaveTextContent(
      "No reviews yet."
    );
  } finally {
    view.unmount();
  }
});

async function requestRead(seed: (client: QueryClient) => void) {
  const { client, view } = renderPhonePane({
    ask: twoDocumentApproval(),
    client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
    seed,
  });
  await waitFor(() => expect(requestDocumentLines()).toHaveLength(2));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  return {
    approve: () => paneApproves()[0] ?? null,
    client,
    listed: requestDocumentLines,
    readAgain: (id: string) =>
      act(() => client.invalidateQueries({ exact: true, queryKey: ["artifact", id] })),
    view,
  };
}

test("each document of a request keeps its state, and Approve sends, when a later read gets no answer; a refusal takes its state and holds Approve", async () => {
  await warmMarkdownRenderer();
  const page = await requestRead(seedWaitingVerification);
  try {
    await approveOnceShown();
    const before = ["spec.md v4 · Approved", "verification.md v2 · Awaiting approval"];
    expect(page.listed()).toEqual(before);
    getArtifactWithVersions.mockRejectedValue(noAnswer());
    await page.readAgain("artifact-1");
    await page.readAgain("artifact-v");
    expect(page.listed()).toEqual(before);
    expectWaitingState(approvalItem(), "Verification v2", "Verification v2 awaits you");
    expect(page.approve()).not.toHaveAttribute("aria-disabled");

    getArtifactWithVersions.mockRejectedValue(refusal());
    await page.readAgain("artifact-v");
    expect(page.listed()).toEqual(["spec.md v4 · Approved", "verification.md v2"]);
    expectNoApprovalState(approvalItem());
    expect(page.approve()).toHaveAttribute("aria-disabled", "true");
  } finally {
    page.view.unmount();
  }
});

test("a request whose documents are all approved offers no Approve when a later read of them gets no answer", async () => {
  const page = await requestRead((client) => {
    seedTwoDocuments(client);
    seedDocument(
      client,
      verificationDocument({
        approval: { carries_version: null, latest_version: 2, state: "approved", version: 2 },
        versions: [version(1), version(2)],
      })
    );
  });
  try {
    const before = ["spec.md v4 · Approved", "verification.md v2 · Approved"];
    expect(page.listed()).toEqual(before);
    expect(page.approve()).toBeNull();
    getArtifactWithVersions.mockRejectedValue(noAnswer());
    await page.readAgain("artifact-1");
    await page.readAgain("artifact-v");
    expect(page.listed()).toEqual(before);
    expect(page.approve()).toBeNull();
  } finally {
    page.view.unmount();
  }
});

test("Approve keeps the focus while a document of its request that never loaded is read again", async () => {
  getArtifactWithVersions.mockRejectedValue(noAnswer());
  const page = await requestRead((client) => {
    seedTwoDocuments(client);
    client.removeQueries({ exact: true, queryKey: ["artifact", "artifact-v"] });
  });
  const again = Promise.withResolvers<Artifact>();
  try {
    expect(page.listed()).toEqual(["spec.md v4 · Approved", "verification.md v2"]);
    const approve = page.approve();
    act(() => approve?.focus());
    getArtifactWithVersions.mockReturnValue(again.promise);
    act(
      () =>
        void page.client.invalidateQueries({ exact: true, queryKey: ["artifact", "artifact-v"] })
    );
    await afterFrameAndTasks();
    expect(page.client.isFetching({ exact: true, queryKey: ["artifact", "artifact-v"] })).toBe(1);
    expect(page.approve()).toBe(approve);
    expect(approve).toHaveFocus();
  } finally {
    page.view.unmount();
    again.resolve(verificationDocument({}));
  }
});

test("on a phone the card of an approved one-document request shows Approved in its approval line, with no Approve", async () => {
  const { mark, view } = renderPhonePane({
    ask: withSpecGate(approvalAsk(EARLIER_APPROVAL)),
    seed: (client) => seedPhoneSpec(client, "approved"),
  });
  try {
    const pane = await settledApprovalCard();
    const line = pane.querySelector("[data-inbox-approval-state]");
    expect(line).toHaveAttribute("data-inbox-approval-state", "approved");
    expect(line).toHaveTextContent("Approved v4");
    expect(requestDocumentLines()).toEqual(["spec.md v4"]);
    expectNoApprovalState(approvalItem());
    expectNoApprovalState(mark);
    expectCard({ approve: false, earlier: true });
  } finally {
    view.unmount();
  }
});

test("on a phone the card lists the second document with no state, holds Approve and opens no document, while that document is still being read", async () => {
  const read = Promise.withResolvers<Artifact>();
  const verification = verificationDocument({
    approval: { carries_version: null, latest_version: 2, state: "awaiting" },
    versions: [version(2)],
  });
  getArtifactWithVersions.mockReturnValue(read.promise);
  defaultGetArtifactVersion.mockResolvedValue(versionText(2, "# Verification\n"));
  const { mark, view } = renderPhonePane({
    ask: withSpecGate(twoDocumentApproval(EARLIER_APPROVAL)),
    seed: (client) => seedPhoneSpec(client, "approved"),
  });
  try {
    await waitFor(() => expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-v"));
    const pane = screen.getByTestId("inbox-pane");
    const item = approvalItem();
    await waitFor(() => expectUnknownSecondDocument(pane));
    expect(within(item).queryByLabelText(/^Document version/)).toBeNull();
    expectNoApprovalState(item);
    expectNoApprovalState(mark);
    expect(paneApproves()).toHaveLength(1);
    expect(paneApproves()[0]).toHaveAttribute("aria-disabled", "true");
    expectCard({ approve: true, earlier: true });

    await act(async () => read.resolve(verification));
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Approved",
        "verification.md v2 · Awaiting approval",
      ])
    );
    expect(shownTab()).toBe("verification.md v2");
    expectWaitingState(item, "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expect(paneApproves()).toHaveLength(1);
    await waitFor(() => expect(paneApproves()[0]).not.toHaveAttribute("aria-disabled"));
    expect(pane.querySelector("[data-inbox-approval-state]")).toHaveTextContent(
      "Awaiting approval"
    );
    expectCard({ approve: true, earlier: true });
  } finally {
    view.unmount();
    read.resolve(verification);
  }
});

test("on a phone the card lists the waiting lead document as awaiting approval while the second is still being read", async () => {
  const read = Promise.withResolvers<Artifact>();
  getArtifactWithVersions.mockReturnValue(read.promise);
  const { mark, view } = renderPhonePane({
    ask: withAwaitingSpecGate(twoDocumentApproval(EARLIER_APPROVAL)),
    seed: (client) => seedPhoneSpec(client, "awaiting"),
  });
  try {
    await waitFor(() => expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-v"));
    const item = approvalItem();
    await within(item).findByLabelText("Document version 4");
    expect(requestDocumentLines()).toEqual([
      "spec.md v4 · Awaiting approval",
      "verification.md v2",
    ]);
    expectWaitingState(item, "Spec v4", "Spec v4 awaits you");
    expectNoApprovalState(mark);
    expect(paneApproves()).toHaveLength(1);
    expectCard({ approve: true, earlier: true });
  } finally {
    view.unmount();
    read.resolve(verificationDocument());
  }
});

test("on a phone the card lists verification.md v2 as awaiting approval, not the request as Approved, when the spec is approved at v1", async () => {
  const { mark, view } = renderPhonePane({
    ask: withSpecGate(twoDocumentApproval(undefined, 1), 1),
    seed: (client) => seedWaitingVerification(client, 1),
  });
  try {
    const item = approvalItem();
    const pane = screen.getByTestId("inbox-pane");
    expect(pane.querySelector("[data-ask-question]")).toHaveTextContent(
      "Approve spec.md (version 1) and verification.md (version 1)?"
    );
    const drawn = await within(item).findByLabelText("Document version 2");
    expect(shownTab()).toBe("verification.md v2");
    expect(requestDocumentLines()).toEqual([
      "spec.md v1 · Approved",
      "verification.md v2 · Awaiting approval",
    ]);
    const documents = within(pane).getByRole("list", { name: "Documents of this request" });
    expect(
      documents.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeGreaterThan(0);
    expect(item).not.toHaveTextContent("Approved");
    expectWaitingState(item, "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expectCard({ approve: true, earlier: false });
  } finally {
    view.unmount();
  }
});

test("the line of a request that still waits for its second document reads Awaiting approval, and reads Approved once that document is approved", async () => {
  const reviews = spyOn(api, "listArtifactReviews").mockResolvedValue([]);
  const { client, view } = renderPane({
    ask: withSpecGate(twoDocumentApproval()),
    seed: seedWaitingVerification,
  });
  try {
    await settledApprovalCard();
    const state = () => approvalLine("")?.querySelector("[data-inbox-approval-state]");
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Approved",
        "verification.md v2 · Awaiting approval",
      ])
    );
    expect(state()).toHaveTextContent("Awaiting approval");
    expect(state()).toHaveAttribute("data-inbox-approval-state", "awaiting");

    act(() => seedApprovedPair(client));

    await waitFor(() => expect(state()).toHaveTextContent("Approved v4"));
    expect(state()).toHaveAttribute("data-inbox-approval-state", "approved");
  } finally {
    view.unmount();
    reviews.mockRestore();
  }
});

test("a line that names its step keeps that step's own state while the request waits for another document", async () => {
  const { view } = renderPane({
    ask: withGate(twoDocumentApproval(), [SPEC_GATE_LINE]),
    seed: seedWaitingVerification,
  });
  try {
    await settledApprovalCard();
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Approved",
        "verification.md v2 · Awaiting approval",
      ])
    );
    expect(approvalLine("spec")).toHaveTextContent("SpecApproved v4");
  } finally {
    view.unmount();
  }
});

test("on a phone the card lists each document that waits as awaiting approval", async () => {
  const { mark, view } = renderPhonePane({
    ask: withAwaitingSpecGate(twoDocumentApproval(EARLIER_APPROVAL)),
    createEditor: recordMarks("# Spec\n", []),
    seed: (client) => {
      seedTwoDocuments(client);
      seedPhoneSpec(client, "awaiting");
    },
  });
  try {
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Awaiting approval",
        "verification.md v2 · Awaiting approval",
      ])
    );
    expectWaitingState(approvalItem(), "2 await you");
    expectNoApprovalState(mark);
    expect(paneApproves()).toHaveLength(1);
    await waitFor(() => expect(paneApproves()[0]).not.toHaveAttribute("aria-disabled"));
    expectCard({ approve: true, earlier: true });
  } finally {
    view.unmount();
  }
});

test("on a phone the card lists every document approved, under the lead's approval line, with no Approve, when all documents are approved", async () => {
  const { mark, view } = renderPhonePane({
    ask: withSpecGate(twoDocumentApproval(EARLIER_APPROVAL)),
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
    const pane = await settledApprovalCard();
    await waitFor(() =>
      expect(requestDocumentLines()).toEqual([
        "spec.md v4 · Approved",
        "verification.md v2 · Approved",
      ])
    );
    const line = pane.querySelector("[data-inbox-approval-state]");
    expect(line).toHaveAttribute("data-inbox-approval-state", "approved");
    expect(line).toHaveTextContent("Approved v4");
    expect(pane.querySelectorAll("[data-inbox-approval-state]")).toHaveLength(1);
    expectNoApprovalState(approvalItem());
    expectNoApprovalState(mark);
    expectCard({ approve: false, earlier: true });
  } finally {
    view.unmount();
  }
});

test("on a phone the card lists the second document with no state when its read fails, opens on it, and its foot offers Approve", async () => {
  const quiet = quietConsoleError();
  getArtifactWithVersions.mockRejectedValue(new Error("Verification could not be read"));
  const { client, mark, view } = renderPhonePane({
    ask: withSpecGate(twoDocumentApproval(EARLIER_APPROVAL)),
    seed: (client) => seedPhoneSpec(client, "approved"),
  });
  try {
    await waitFor(() =>
      expect(client.getQueryState(["artifact", "artifact-v"])?.status).toBe("error")
    );
    const pane = screen.getByTestId("inbox-pane");
    expectUnknownSecondDocument(pane);
    const item = approvalItem();
    await within(item).findByText("Could not open verification.md.");
    expect(shownTab()).toBe("verification.md v2");
    expectNoApprovalState(item);
    expect(item).not.toHaveTextContent("Approved");
    expectNoApprovalState(mark);
    await within(pane).findByRole("button", { name: "Approve" });
    expect(within(pane).getAllByRole("button", { name: "Approve" })).toHaveLength(1);
    expectCard({ approve: true, earlier: true });
  } finally {
    view.unmount();
    quiet.mockRestore();
  }
});

function shownTab(): string | null {
  const tabs = within(screen.getByRole("tablist", { name: "Document shown" })).getAllByRole("tab");
  return tabs.find((tab) => tab.getAttribute("aria-selected") === "true")?.textContent ?? null;
}

function seedWaitingVerification(client: QueryClient, specVersion = 4): void {
  seedTwoDocuments(client, specVersion);
  client.setQueryData(
    ["artifact", "artifact-v", "version", 2],
    versionText(2, "# Verification\n\nThe check reads the ledger.\n")
  );
}

test("an approval opens on the first of its documents that awaits review, and a tab the reader presses still draws the lead", async () => {
  const user = userEvent.setup();
  const { view } = renderPane({
    ask: withSpecGate(twoDocumentApproval()),
    seed: seedWaitingVerification,
  });
  try {
    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    expect(screen.queryByLabelText("Document version 4")).toBeNull();
    expect(shownTab()).toBe("verification.md v2");
    await user.click(screen.getByRole("tab", { name: "spec.md v4" }));
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    expect(screen.queryByLabelText("Document version 2")).toBeNull();
    expect(shownTab()).toBe("spec.md v4");
  } finally {
    view.unmount();
  }
});

test("an approval none of whose documents awaits review opens on its lead document", async () => {
  const { view } = renderPane({
    ask: withSpecGate(twoDocumentApproval()),
    seed: seedApprovedPair,
  });
  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    expect(shownTab()).toBe("spec.md v4");
  } finally {
    view.unmount();
  }
});

test("an approval of a document with one version draws its version picker", async () => {
  const { view } = renderPane({
    ask: approvalAsk(),
    seed: (client) => seedPhoneSpec(client, "awaiting"),
  });
  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Version 4" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

const LINKED_REQUESTS = [
  {
    ask: () => approvalAsk(),
    links: [["spec.md", "/issues/CORE-1/artifacts/spec?v=4"]],
    seed: (client: QueryClient) => seedPhoneSpec(client, "awaiting"),
    what: "one document",
  },
  {
    ask: () => twoDocumentApproval(),
    links: [
      ["spec.md", "/issues/CORE-1/artifacts/spec?v=4"],
      ["verification.md", "/issues/CORE-1/artifacts/verification-md?v=2"],
    ],
    seed: (client: QueryClient) => {
      seedTwoDocuments(client);
      seedPhoneSpec(client, "awaiting");
    },
    what: "two documents",
  },
];

for (const { ask, links, seed, what } of LINKED_REQUESTS) {
  test(`an approval of ${what} links each document in its documents line, and draws no other link to them`, async () => {
    const { view } = renderPane({ ask: ask(), seed });
    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      const list = screen.getByRole("list", { name: "Documents of this request" });
      await waitFor(() =>
        expect(
          within(list)
            .getAllByRole("link")
            .map((link) => [link.textContent, link.getAttribute("href")])
        ).toEqual(links)
      );
      expect(screen.queryByRole("link", { name: /, version \d/ })).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

test("on a phone the card keeps its documents' states while an edited approval is read again", async () => {
  const refusal = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(refusal.promise);
  const spec = Promise.withResolvers<Artifact>();
  const verification = Promise.withResolvers<Artifact>();
  getArtifactWithVersions.mockImplementation((id) =>
    id === "artifact-1" ? spec.promise : verification.promise
  );
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_id, number) => versionText(number, "# Spec")
  );
  const getAsk = spyOn(api, "getAsk").mockReturnValue(new Promise<never>(() => {}));
  const { client, mark, view } = renderPhonePane({
    ask: withSpecGate(twoDocumentApproval()),
    seed: seedTwoDocuments,
  });
  try {
    const pane = screen.getByTestId("inbox-pane");
    const states = ["spec.md v4 · Approved", "verification.md v2 · Awaiting approval"];
    await waitFor(() => expect(requestDocumentLines()).toEqual(states));
    expectWaitingState(approvalItem(), "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expectCard({ approve: true, earlier: false });
    await userEvent.setup().click(await approveOnceShown());
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await act(async () => {
      refusal.reject(new ApiError(409, { code: "ASK_EDITED", error: "Approval request edited" }));
    });
    const edited =
      "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again.";
    await within(pane).findByText(edited);
    expect(
      within(pane)
        .getAllByRole("alert")
        .map((alert) => alert.textContent)
    ).toEqual([edited]);
    for (const id of ["artifact-1", "artifact-v"]) {
      expect(getArtifactWithVersions).toHaveBeenCalledWith(id);
      expect(client.getQueryState(["artifact", id])?.fetchStatus).toBe("fetching");
    }
    expect(requestDocumentLines()).toEqual(states);
    expectWaitingState(approvalItem(), "Verification v2", "Verification v2 awaits you");
    expectNoApprovalState(mark);
    expectCard({ approve: true, earlier: false });
  } finally {
    view.unmount();
    spec.resolve(phoneSpec("approved"));
    verification.resolve(verificationDocument());
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
    getAsk.mockRestore();
  }
});

test("on a phone Approve keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  answerAskAnswers().mockResolvedValue({} as Ask);
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const stopFixup = emulateChromiumFocusFixup();
  const { view } = renderPhonePane({
    ask: approvalAsk(),
    seed: (client) => seedPhoneSpec(client, "awaiting"),
  });
  try {
    const approve = await approveOnceShown();
    act(() => approve.focus());
    getArtifactWithVersions.mockRejectedValue(noAnswer());
    await user.keyboard("{Enter}");
    await screen.findByText("Could not refresh this document. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("this document", approve, "Approve");
  } finally {
    view.unmount();
    stopFixup();
  }
});

test("an approval keeps the document's text when its version's read gets no answer, Retry reads it too, and a refusal takes it away", async () => {
  await warmMarkdownRenderer();
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const { view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  const versionReads = () =>
    act(() =>
      client.refetchQueries({
        predicate: ({ queryKey }) => queryKey[2] === "version",
        type: "active",
      })
    );
  const text = () => screen.queryByRole("region", { name: "Document version 4" });
  try {
    await screen.findByRole("region", { name: "Document version 4" });

    defaultGetArtifactVersion.mockRejectedValue(noAnswer());
    await versionReads();
    expect(text()).toBeInTheDocument();
    screen.getByText("Could not refresh this document. Showing what was last loaded.");

    defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText(/Could not refresh this document/)).toBeNull());
    expect(text()).toBeInTheDocument();

    defaultGetArtifactVersion.mockRejectedValue(new ApiError(404, { error: "no such version" }));
    await versionReads();
    expect(text()).toBeNull();
    screen.getByText(DOCUMENT_READ_FAILED);
  } finally {
    view.unmount();
  }
});

test("an approval whose document Dispatch then refuses sends nothing by Approve or Request changes, and says why in sight, until the document can be read again", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const { view } = renderPane({
    ask: approvalAsk(undefined, APPROVAL_OPTIONS),
    client,
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  const readDocument = () =>
    act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", "artifact-1"] }));
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    getArtifactWithVersions.mockRejectedValue(refusal());
    await readDocument();
    expect(screen.queryByRole("region", { name: "Document version 4" })).toBeNull();
    const why = /This document can no longer be read\. You can approve it/;
    for (const name of ["Approve", "Request changes"]) {
      const button = screen.getByRole("button", { name });
      expect(screen.getByText(why).closest(".sr-only")).toBeNull();
      expect(button).toHaveAccessibleDescription(why);
      await user.click(button);
      act(() => button.focus());
      await user.keyboard("{Enter}");
      expect(button).toHaveFocus();
    }
    expect(reasonBox()).toBeNull();
    expect(answerAsk).not.toHaveBeenCalled();

    getArtifactWithVersions.mockResolvedValue(phoneSpec("awaiting"));
    await readDocument();
    expect(screen.queryByText(/can no longer be read/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

const REFUSED_DOCUMENT =
  "This document can no longer be read. You can review it once it can be read again.";

const reviewAsk = () =>
  approvalAsk(undefined, { options: [{ label: "Approve" }, { label: "Request changes" }] });

test.each([
  ["Dispatch refuses", refusal, REFUSED_DOCUMENT],
  [
    "could not be loaded",
    noAnswer,
    "The text of this request could not be loaded. You can approve it once it is shown here.",
  ],
] as const)(
  "the card of an approval whose document %s sends no answer by pointer or by key, says why in sight, and still asks back",
  async (_, error, words) => {
    const user = userEvent.setup();
    const ask = reviewAsk();
    const answerAsk = answerAskAnswers().mockRejectedValue(new SendStoppedError());
    const askBack = answerIssueComments().mockResolvedValue(
      postedComment("CORE-1", ask.id, "Which version?")
    );
    const getAsk = mockAskReads([ask]);
    getArtifactWithVersions.mockRejectedValue(error());
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const { view } = renderPane({ ask, client });
    try {
      await user.click(await screen.findByRole("radio", { name: "Approve" }));
      const answer = screen.getByRole("button", { name: "Answer" });
      expect(answer).toHaveAccessibleDescription(words);
      expect(
        screen.getAllByText(words).filter((shown) => shown.closest(".sr-only") === null)
      ).toHaveLength(1);
      await user.click(answer);
      act(() => answer.focus());
      await user.keyboard("{Enter}");
      expect(answer).toHaveFocus();
      await user.click(screen.getByRole("radio", { name: "Request changes" }));
      const box = screen.getByRole("textbox", { name: /Reason/ });
      await user.click(box);
      await user.paste("Which version?");
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(answerAsk).not.toHaveBeenCalled();

      await user.click(screen.getByRole("button", { name: "More actions" }));
      await user.click(await screen.findByRole("menuitem", { name: /^Ask back/ }));
      await waitFor(() => expect(askBack).toHaveBeenCalledTimes(1));
      expect(askBack.mock.calls[0]?.[1]).toMatchObject({ ask_id: ask.id, body: "Which version?" });
      expect(answerAsk).not.toHaveBeenCalled();
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      answerAsk.mockRestore();
      askBack.mockRestore();
      getAsk.mockRestore();
    }
  }
);

test("the Retry of an approval's answer kept through a reload sends nothing while Dispatch refuses its document", async () => {
  const user = userEvent.setup();
  const ask = reviewAsk();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: `Answer to “${ask.question}”`,
    request: answerAskRequest(ask.id, answerAskInput(ask, ["Approve"], "")),
    subject: `answer:${ask.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  getArtifactWithVersions.mockRejectedValue(refusal());
  const { view } = renderPane({ ask, client });
  try {
    const note = await screen.findByText(/Dispatch has not confirmed your answer/);
    const retry = within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(retry).toHaveAccessibleDescription(REFUSED_DOCUMENT));
    expect(
      screen.getAllByText(REFUSED_DOCUMENT).filter((words) => words.closest(".sr-only") === null)
    ).toHaveLength(1);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    expect(retry).toHaveFocus();
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writes.clear());
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("Retry of an approval's document that never loaded brings its text and a live Approve, and keeps the focus in the pane", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  getArtifactWithVersions.mockRejectedValue(noAnswer());
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const client = neverStale();
  const { view } = renderPane({ ask: approvalAsk(), client, inMain: true });
  try {
    const alert = (await screen.findByText("Could not open spec.md.")).closest("[role=alert]");
    const retry = within(alert as HTMLElement).getByRole("button", { name: "Retry" });
    const again = Promise.withResolvers<Artifact>();
    getArtifactWithVersions.mockClear();
    getArtifactWithVersions.mockReturnValue(again.promise);
    await pressHeld(user, retry, {
      name: "Retry",
      sent: () => getArtifactWithVersions.mock.calls.length,
    });
    await act(async () => again.resolve(phoneSpec("awaiting")));
    await screen.findByRole("region", { name: "Document version 4" });
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(globalThis.document.activeElement).toHaveAccessibleName("spec.md");
    await user.click(await approveOnceShown());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    stopFixup();
    answerAsk.mockRestore();
  }
});

test.each([
  {
    ask: approvalAsk(),
    lands: "spec.md",
    name: "spec.md",
    reason: "This document can no longer be read. You can approve it once it can be read again.",
    refused: phoneSpec("awaiting"),
    seed: (client: QueryClient) => seedPhoneSpec(client, "awaiting"),
    text: false,
  },
  {
    ask: twoDocumentApproval(),
    lands: "spec.md v4",
    name: "verification.md",
    reason:
      "A document of this request can no longer be read. You can approve the request once it can be read again.",
    refused: verificationDocument({
      approval: { ask_id: "ask-1", carries_version: null, latest_version: 2, state: "awaiting" },
      versions: [version(1), version(2)],
    }),
    seed: seedAwaitingPair,
    text: true,
  },
])(
  "an approval whose $name Dispatch refuses draws an error with no Retry until a read gets no answer, and Retry brings back the document and a live Approve and keeps the focus in the pane",
  async ({ ask, lands, name, reason, refused, seed, text }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const stopFixup = emulateChromiumFocusFixup();
    const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
    const client = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const { view } = renderPane({ ask, client, inMain: true, seed });
    const drawn = () => screen.queryByRole("region", { name: "Document version 4" }) !== null;
    try {
      await screen.findByRole("region", { name: "Document version 4" });
      getArtifactWithVersions.mockRejectedValue(refusal());
      await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", refused.id] }));
      expect(drawn()).toBe(text);
      const pane = screen.getByRole("region", { name: "Question body" });
      const alert = within(pane).getByText(`Could not open ${name}.`).closest("[role=alert]");
      expect(within(alert as HTMLElement).queryByRole("button", { name: "Retry" })).toBeNull();
      const approve = screen.getByRole("button", { name: "Approve" });
      expect(approve).toHaveAccessibleDescription(reason);
      getArtifactWithVersions.mockRejectedValue(noAnswer());
      await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", refused.id] }));
      expect(drawn()).toBe(text);
      const retry = within(alert as HTMLElement).getByRole("button", { name: "Retry" });
      expect(approve).toHaveAccessibleDescription(reason);
      await user.click(approve);
      expect(answerAsk).not.toHaveBeenCalled();

      const again = Promise.withResolvers<Artifact>();
      getArtifactWithVersions.mockClear();
      getArtifactWithVersions.mockImplementation(async (id) =>
        id === refused.id
          ? again.promise
          : (client.getQueryData<Artifact>(["artifact", id]) ?? Promise.reject(noAnswer()))
      );
      await pressHeld(user, retry, {
        name: "Retry",
        sent: () => getArtifactWithVersions.mock.calls.length,
      });
      expect(getArtifactWithVersions).toHaveBeenCalledWith(refused.id);
      await act(async () => again.resolve(refused));
      await screen.findByRole("region", { name: "Document version 4" });
      await afterFrameAndTasks();
      expect(retry).not.toBeInTheDocument();
      expect(screen.queryByText(/can no longer be read/)).toBeNull();
      expect(globalThis.document.activeElement).toHaveAccessibleName(lands);

      await user.click(approve);
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      stopFixup();
      answerAsk.mockRestore();
    }
  }
);

const HELD = {
  newer: /^You are reading version 4 of spec\.md\. This request is for version 5\.$/,
  textFailed: /^The text of this request could not be loaded\./,
  textLoading: /^The text of this request is still loading\./,
} as const;

async function expectApproveHeld(
  answerAsk: ReturnType<typeof answerAskAnswers>,
  reason: keyof typeof HELD
): Promise<void> {
  const user = userEvent.setup();
  const approve = screen.getByRole("button", { name: "Approve" });
  await user.click(approve);
  act(() => approve.focus());
  await user.keyboard("{Enter}");
  expect(answerAsk).not.toHaveBeenCalled();
  expect(approve).toHaveFocus();
  expect(approve).toHaveAccessibleDescription(HELD[reason]);
}

const reasonBox = () => screen.queryByRole("textbox", { name: "Reason (required)" });

async function expectChangesHeld(reason: keyof typeof HELD): Promise<void> {
  const changes = screen.getByRole("button", { name: "Request changes" });
  await userEvent.setup().click(changes);
  expect(reasonBox()).toBeNull();
  expect(changes).toHaveAccessibleDescription(HELD[reason]);
}

async function approveOnceShown(): Promise<HTMLElement> {
  const approve = await screen.findByRole("button", { name: "Approve" });
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
  return approve;
}

function neverStale(): QueryClient {
  return new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

test("an approval whose request names a newer version than the pane draws sends nothing until the pane draws that version, also after another row was open", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const text = Promise.withResolvers<ArtifactVersionText>();
  defaultGetArtifactVersion.mockReturnValue(text.promise);
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: twoDocumentApproval(),
    client,
    seed: seedAwaitingPair,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    getArtifactWithVersions.mockResolvedValue({
      ...phoneSpec("awaiting"),
      versions: [version(4), version(5)],
    });
    rerender(twoDocumentApproval(undefined, 5));
    screen.getByRole("region", { name: "Document version 4" });
    await expectApproveHeld(answerAsk, "newer");
    expect(getArtifactWithVersions.mock.calls.map(([id]) => id)).toEqual(["artifact-1"]);

    rerender({ ...twoDocumentApproval(undefined, 5), id: "ask-9" });
    await act(async () => undefined);
    rerender(twoDocumentApproval(undefined, 5));
    await expectApproveHeld(answerAsk, "newer");

    await act(async () => text.reject(noAnswer()));
    await screen.findByText(DOCUMENT_READ_FAILED);
    await expectApproveHeld(answerAsk, "newer");

    defaultGetArtifactVersion.mockResolvedValue(versionText(5, "# Spec\n"));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByRole("region", { name: "Document version 5" });
    const approve = await approveOnceShown();
    expect(approve).not.toHaveAccessibleDescription();
    const clock = spyOn(performance, "now").mockReturnValue(performance.now() + 1_000);
    try {
      await user.click(approve);
    } finally {
      clock.mockRestore();
    }
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval sends nothing until its text is there, and sends then, also when it is opened again", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const text = Promise.withResolvers<ArtifactVersionText>();
  defaultGetArtifactVersion.mockReturnValue(text.promise);
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seeded.setQueryData(["artifact", "artifact-1"], phoneSpec("awaiting")),
  });
  try {
    await screen.findByText("Loading version…");
    await expectApproveHeld(answerAsk, "textLoading");

    await act(async () => text.resolve(versionText(4, "# Spec\n")));
    await screen.findByRole("region", { name: "Document version 4" });
    expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("aria-disabled");

    rerender(approvalAsk(undefined, { id: "ask-9" }));
    rerender(approvalAsk());
    await user.click(await approveOnceShown());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval sends nothing while its pane waits for the earlier version that it compares with", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const earlier = Promise.withResolvers<ArtifactVersionText>();
  defaultGetArtifactVersion.mockReturnValue(earlier.promise);
  const client = neverStale();
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    client,
    createEditor: recordMarks("# Plan\n", []),
    seed: (seeded) =>
      seedDocument(
        seeded,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting", version: 3 },
          versions: [version(3), version(4)],
        }),
        { 4: "# Plan\n" }
      ),
  });
  try {
    expect(await screen.findByLabelText("Opening spec.md")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Document version 4" })).toBeNull();
    await expectApproveHeld(answerAsk, "textLoading");

    await act(async () => earlier.resolve(versionText(3, "# Old plan\n")));
    await user.click(await approveOnceShown());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval sends nothing until the pane has drawn the text that it has read, nor where that text cannot be drawn", async () => {
  await warmMarkdownRenderer();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const drawn = Promise.withResolvers<void>();
  const client = neverStale();
  const { view } = renderPane({
    ask: approvalAsk(undefined, APPROVAL_OPTIONS),
    client,
    createEditor: () => async () => {
      await drawn.promise;
      throw new Error("no such block");
    },
    seed: (seeded) => seedDocument(seeded, phoneSpec("awaiting"), { 4: "# Plan\n" }),
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await expectApproveHeld(answerAsk, "textLoading");
    await expectChangesHeld("textLoading");

    await act(async () => drawn.resolve());
    await screen.findByText("This version could not be rendered: no such block");
    await expectApproveHeld(answerAsk, "textFailed");
    await expectChangesHeld("textFailed");
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("Request changes, with its reason already written, sends nothing until the pane draws the newer version that the request names", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const text = Promise.withResolvers<ArtifactVersionText>();
  defaultGetArtifactVersion.mockImplementation((_id: string, number: number) =>
    number === 5 ? text.promise : Promise.resolve(versionText(number, "# Spec\n"))
  );
  getArtifactWithVersions.mockResolvedValue({
    ...phoneSpec("awaiting"),
    versions: [version(4), version(5)],
  });
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: { ...twoDocumentApproval(), ...APPROVAL_OPTIONS },
    client,
    seed: seedAwaitingPair,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await approveOnceShown();
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const box = await screen.findByRole("textbox", { name: "Reason (required)" });
    await user.type(box, CHANGES_REASON);
    rerender({ ...twoDocumentApproval(undefined, 5), ...APPROVAL_OPTIONS });

    const send = screen.getByRole("button", { name: SEND_CHANGES });
    const expectSendHeld = async (why: RegExp) => {
      expect(send).toHaveAccessibleDescription(why);
      await user.click(send);
      act(() => box.focus());
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(answerAsk).not.toHaveBeenCalled();
      expect(box).toHaveValue(CHANGES_REASON);
    };
    await expectSendHeld(HELD.newer);

    await act(async () => text.resolve(versionText(5, "# Spec\n")));
    await screen.findByRole("region", { name: "Document version 5" });
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await user.click(send);
    expect(answerAsk.mock.calls.map(([, input]) => [input.selected, input.text])).toEqual([
      [["Request changes"], CHANGES_REASON],
    ]);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test.each([
  ["a stored file", { blob: new Blob(["%PDF"]), mime: "application/pdf", version: 4 }],
  ["JSON that is no version", {} as ArtifactVersionContent],
])("an approval sends nothing where its version is answered with %s", async (_what, answered) => {
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  defaultGetArtifactVersion.mockResolvedValue(answered);
  const client = neverStale();
  const { view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seeded.setQueryData(["artifact", "artifact-1"], phoneSpec("awaiting")),
  });
  try {
    await screen.findByText(DOCUMENT_READ_FAILED);
    await expectApproveHeld(answerAsk, "textFailed");
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval whose request names a newer version than its document's last read asks for the document once, and sends once the pane draws that version", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: twoDocumentApproval(),
    client,
    seed: seedAwaitingPair,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    expect(getArtifactWithVersions).not.toHaveBeenCalled();
    const text = Promise.withResolvers<ArtifactVersionText>();
    defaultGetArtifactVersion.mockReturnValue(text.promise);
    const asked = Promise.withResolvers<Artifact>();
    getArtifactWithVersions.mockReturnValue(asked.promise);
    rerender(twoDocumentApproval(undefined, 5));
    await expectApproveHeld(answerAsk, "newer");
    rerender(twoDocumentApproval(undefined, 5));
    await act(async () => undefined);
    expect(getArtifactWithVersions.mock.calls.map(([id]) => id)).toEqual(["artifact-1"]);

    await act(async () => asked.reject(noAnswer()));
    await screen.findByText(/^Could not refresh this document\./);
    await expectApproveHeld(answerAsk, "newer");
    rerender(twoDocumentApproval(undefined, 5));
    await act(async () => undefined);
    expect(getArtifactWithVersions).toHaveBeenCalledTimes(1);

    getArtifactWithVersions.mockResolvedValue({
      ...phoneSpec("awaiting"),
      versions: [version(4), version(5)],
    });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await act(async () => text.resolve(versionText(5, "# Spec\n")));
    await screen.findByRole("region", { name: "Document version 5" });
    await user.click(await approveOnceShown());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval whose request names a newer version asks for its document no second time where that still answers with the older one", async () => {
  await warmMarkdownRenderer();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: twoDocumentApproval(),
    client,
    seed: seedAwaitingPair,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    const noMore = new Promise<never>(() => undefined);
    getArtifactWithVersions.mockImplementation(() =>
      getArtifactWithVersions.mock.calls.length > 20
        ? noMore
        : Promise.resolve(phoneSpec("awaiting"))
    );
    for (let draw = 0; draw < 4; draw += 1) {
      rerender(twoDocumentApproval(undefined, 5));
      await afterFrameAndTasks();
    }
    expect(getArtifactWithVersions).toHaveBeenCalledTimes(1);
    await expectApproveHeld(answerAsk, "newer");
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval whose compared older version Dispatch then refuses keeps the changes marked in the text", async () => {
  await warmMarkdownRenderer();
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
  const marks = recordMarks(latest, [], { paintMarks: true });
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const { view } = renderPane({
    ask: approvalAsk(EARLIER_APPROVAL),
    client,
    createEditor: (inner) => async (root, options) => {
      const handle = await marks(inner)(root, options);
      const destroy = handle.destroy.bind(handle);
      handle.destroy = () => {
        root.querySelector(`.${CHANGED_BLOCK_CLASS}`)?.remove();
        return destroy();
      };
      return handle;
    },
    seed: (seeded) =>
      seedDocument(
        seeded,
        document({
          approval: { carries_version: null, latest_version: 4, state: "awaiting", version: 3 },
          versions: [version(3), version(4)],
        }),
        { 3: baseline, 4: latest }
      ),
  });
  try {
    await screen.findByRole("button", { name: "Next change" });
    defaultGetArtifactVersion.mockRejectedValue(refusal());
    await act(() =>
      client.refetchQueries({ exact: true, queryKey: ["artifact", "artifact-1", "version", 3] })
    );
    await afterFrameAndTasks();
    expect(screen.getByRole("region", { name: "Document version 4" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Next change" })).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("an approval of two documents whose spec stays approved draws Approve", async () => {
  await warmMarkdownRenderer();
  const { view } = renderPane({
    ask: withSpecGate(twoDocumentApproval()),
    seed: seedWaitingVerification,
  });

  try {
    expect(await approveOnceShown()).toBeDefined();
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

test("an approval of two documents answers the ask at the revision shown", async () => {
  await warmMarkdownRenderer();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
  const ask = twoDocumentApproval();
  const { answered, client, view } = renderPane({ ask, seed: seedTwoDocuments });
  const invalidateQueries = spyOn(client, "invalidateQueries");

  try {
    const approve = await approveOnceShown();
    await userEvent.setup().click(approve);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[0]).toBe(ask.id);
    expect(answerAsk.mock.calls[0]?.[1]).toEqual({
      expected_edited_at: "2026-10-02T09:00:00Z",
      selected: ["Approve"],
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const keys = invalidateQueries.mock.calls.map(([filters]) => filters?.queryKey);
    const expected = [
      myAsksKey,
      myInboxKey,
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
    view.unmount();
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
    invalidateQueries.mockRestore();
  }
});

test("an Inbox approval refreshes the project document list and reference card", async () => {
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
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
    await userEvent.setup().click(await approveOnceShown());
    await waitFor(() => expect(answered).toEqual([ask.id]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect({
      projectList: client.getQueryState(projectList)?.isInvalidated,
      referenceCard: client.getQueryState(referenceCard)?.isInvalidated,
    }).toEqual({ projectList: true, referenceCard: true });
    const keys = invalidateQueries.mock.calls.map(([filters]) => filters?.queryKey);
    const expected = [
      myAsksKey,
      myInboxKey,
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
    new ApiError(409, { code: "SPEC_FORM", error: words, refusal: words })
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
    await userEvent.setup().click(await approveOnceShown());
    expect(await screen.findByRole("alert")).toHaveTextContent(words);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

for (const press of ["click", "Enter"] as const) {
  test(`a form refusal of Approve pressed by ${press} in the foot gives the focus to Send request for changes, under the reason Dispatch wrote`, async () => {
    const user = userEvent.setup();
    const answerAsk = answerAskAnswers().mockRejectedValue(specFormRefusal());
    const stopFixup = emulateChromiumFocusFixup();
    const focused: (string | null)[] = [];
    const noteFocus = ({ target }: FocusEvent) => {
      if (!(target instanceof Element)) return;
      focused.push(target.getAttribute("aria-label") ?? target.textContent);
    };
    const { view } = renderPane({
      ask: approvalAsk(undefined, {
        options: [{ label: "Approve" }, { label: "Request changes" }],
      }),
      inMain: true,
      seed: (client) => seedPhoneSpec(client, "awaiting"),
    });
    try {
      const approve = await within(await screen.findByTestId("inbox-pane")).findByRole("button", {
        name: "Approve",
      });
      await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
      window.addEventListener("focusin", noteFocus);
      if (press === "click") {
        await user.click(approve);
      } else {
        act(() => approve.focus());
        await user.keyboard("{Enter}");
      }
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      const pane = within(screen.getByTestId("inbox-pane"));
      expect((await pane.findByRole("alert")).textContent).toContain(
        "2 texts break the form of The Spec."
      );
      expect(await pane.findByLabelText("Reason (required)")).toHaveValue(
        specFormRefusalBody.changes_reason
      );
      await afterFrameAndTasks();
      expect(pane.getByRole("button", { name: "Send request for changes" })).toHaveFocus();
      expect(focused).toEqual(["Approve", "Send request for changes"]);
    } finally {
      window.removeEventListener("focusin", noteFocus);
      view.unmount();
      stopFixup();
      answerAsk.mockRestore();
    }
  });
}

test("a stopped approval says it may have been recorded", async () => {
  const answerAsk = answerAskAnswers().mockRejectedValue(new SendStoppedError());
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
  const { view } = renderPane({ ask: twoDocumentApproval(), seed: seedTwoDocuments });

  try {
    await userEvent.setup().click(await approveOnceShown());
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed your approval: it may have been recorded. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be recorded twice."
    );
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(screen.queryByText("Could not send your approval.")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getArtifactVersion.mockRestore();
  }
});

for (const { names, row, seed } of [
  {
    names: "one document",
    row: () => approvalAsk(undefined, APPROVAL_OPTIONS),
    seed: (client: QueryClient) => seedPhoneSpec(client, "awaiting"),
  },
  {
    names: "two documents, the first approved",
    row: () => ({ ...twoDocumentApproval(), ...APPROVAL_OPTIONS }),
    seed: (client: QueryClient) => seedWaitingVerification(client),
  },
]) {
  test(`a form refusal of an approval of ${names} is shown once after Cancel puts Approve back`, async () => {
    const user = userEvent.setup();
    const answerAsk = answerAskAnswers().mockRejectedValue(specFormRefusal());
    const { view } = renderPane({ ask: row(), inMain: true, seed });
    try {
      const pane = within(await screen.findByTestId("inbox-pane"));
      const approve = await pane.findByRole("button", { name: "Approve" });
      await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
      await user.click(approve);
      await user.click(await pane.findByRole("button", { name: "Cancel" }));
      await pane.findByRole("button", { name: "Approve" });
      expect(pane.getAllByRole("alert").map((alert) => alert.textContent)).toEqual([
        expect.stringContaining("2 texts break the form of The Spec."),
      ]);
      expect(pane.getByRole("alert")).toHaveTextContent("choose Request changes.");
    } finally {
      view.unmount();
      answerAsk.mockRestore();
    }
  });
}

test("a same-tick double click on Approve sends only one answer", async () => {
  const answer = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockReturnValue(answer.promise);
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
  const ask = twoDocumentApproval();
  const { answered, client, view } = renderPane({ ask, seed: seedTwoDocuments });

  try {
    const approve = await approveOnceShown();
    await act(async () => {
      approve.click();
      approve.click();
    });
    await act(async () => answer.resolve({} as Ask));
    await waitFor(() => expect(answered).toContain(ask.id));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(answerAsk).toHaveBeenCalledTimes(1);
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
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_artifactId: string, number: number) => versionText(number, "# Spec\n\nThe spec.\n")
  );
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
    await userEvent.setup().click(await approveOnceShown());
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
    getArtifactVersion.mockRestore();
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
    const drawn = await screen.findByLabelText("Document version 4");
    const questions = screen.getByTestId("inbox-pane").querySelectorAll("[data-ask-question]");
    expect(questions).toHaveLength(1);
    const block = questions[0] as HTMLElement;
    expect(block).toHaveTextContent("Approve spec.md at version 4?");
    expect(block.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING).toBeGreaterThan(
      0
    );
    expect(screen.getByTestId("inbox-pane-scroller").contains(block)).toBe(true);
  } finally {
    view.unmount();
  }
});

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

test("an approval draws the replies on its ask from the row's own thread in its foot, above its reply box, with no read of its own", async () => {
  await warmMarkdownRenderer();
  const latest = "# Plan\n\nThe plan ships behind a canary today.\n";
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
    const thread = await screen.findByTestId("thread-ask-a");
    const scroller = screen.getByTestId("inbox-pane-scroller");
    const question = scroller.querySelector("[data-ask-question]");
    expect(question).toHaveTextContent("Approve spec.md at version 4?");
    if (question === null) throw new Error("the card drew no question");
    const card = scroller.closest<HTMLElement>("[data-ask-card]");
    const foot = card?.querySelector<HTMLElement>(
      ":scope > [data-held-foot-slot] > [data-held-foot]"
    );
    if (foot == null) throw new Error("the card holds no foot under its scroller");
    expect(foot.contains(thread)).toBe(true);
    expect(scroller.contains(thread)).toBe(false);
    const line = await within(thread).findByRole("button", { expanded: false });
    expect(line).toHaveTextContent(AGENT_REPLY.slice(0, 20));
    expect(within(thread).queryByText(PERSON_REPLY)).toBeNull();
    await userEvent.setup().click(line);
    expect(await within(thread).findByText(PERSON_REPLY)).toBeDefined();
    expect(await within(thread).findByText(AGENT_REPLY)).toBeDefined();
    const box = within(foot).getByRole("textbox", { name: "Note (optional)" });
    expect(within(foot).getByRole("button", { name: "Reply" })).toBeDefined();
    expect(thread.compareDocumentPosition(box) & Node.DOCUMENT_POSITION_FOLLOWING).toBeGreaterThan(
      0
    );
    expect(await screen.findByLabelText("Document version 4")).toBeDefined();
    expect(screen.getAllByText("Approve spec.md at version 4?")).toHaveLength(1);
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("an approval that falls back to the card draws the question once, as the card's own", async () => {
  await warmMarkdownRenderer();
  const { view } = renderPane({ ask: approvalAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(screen.queryByTestId("pane-approval-question")).not.toBeInTheDocument();
    expect(screen.getAllByText("Approve spec.md at version 4?")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

const APPROVAL_OPTIONS: Partial<InboxRow> = {
  options: [{ label: "Approve" }, { label: "Request changes" }],
};

function heldFoot(): HTMLElement {
  const foot = screen.getByTestId("inbox-pane").querySelector<HTMLElement>("[data-held-foot]");
  if (foot === null) throw new Error("the card holds no foot");
  return foot;
}

for (const state of ["awaiting", "approved"] as const) {
  test(`an approval whose document is ${state} keeps its note box and Reply in the foot, with Approve and Request changes only while a document awaits review`, async () => {
    await warmMarkdownRenderer();
    const { view } = renderPane({
      ask: withSpecGate(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS)),
      seed: (client) => seedPhoneSpec(client, state),
    });
    try {
      await screen.findByLabelText("Document version 4");
      const foot = within(heldFoot());
      const decides = state === "awaiting" ? 1 : 0;
      expect(foot.getByRole("textbox", { name: "Note (optional)" })).toBeDefined();
      expect(foot.getByRole("button", { name: "Reply" })).toBeDefined();
      expect(foot.queryAllByRole("button", { name: "Request changes" })).toHaveLength(decides);
      expect(foot.queryAllByRole("button", { name: "Approve" })).toHaveLength(decides);
    } finally {
      view.unmount();
    }
  });
}

for (const [shape, ask, reads] of [
  ["one document", () => approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS), ["artifact-1"]],
  ["two documents", () => twoDocumentApproval(), ["artifact-1", "artifact-v"]],
] as const) {
  test(`Approve on a request of ${shape} keeps the focus it has while a document is read, takes no Enter as it comes free, and sends a second later`, async () => {
    await warmMarkdownRenderer();
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const approval = Promise.withResolvers<Ask>();
    const answerAsk = answerAskAnswers().mockReturnValue(approval.promise);
    const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
      async (_artifactId: string, number: number) => versionText(number, "# Spec\n")
    );
    const landing = {
      "artifact-1": Promise.withResolvers<Artifact>(),
      "artifact-v": Promise.withResolvers<Artifact>(),
    };
    const read = {
      "artifact-1": phoneSpec("awaiting"),
      "artifact-v": verificationDocument({ versions: [version(1), version(2)] }),
    };
    getArtifactWithVersions.mockImplementation((id) => landing[id as keyof typeof landing].promise);
    const stopFixup = emulateChromiumFocusFixup();
    const { answered, client, view } = renderPane({
      ask: ask(),
      createEditor: recordMarks("# Spec\n", []),
    });
    try {
      const approve = within(heldFoot()).getByRole("button", { name: "Approve" });
      act(() => approve.focus());
      for (const id of reads) {
        await tick(DOCUMENT_SETTLE_MS);
        expect(getArtifactWithVersions).toHaveBeenCalledWith(id);
        expect(approve).toHaveAttribute("aria-disabled", "true");
        await user.keyboard("{Enter}");
        await act(async () => landing[id].resolve(read[id]));
        await tick(FRAME_WAIT_MS);
        expect(approve).toHaveFocus();
      }
      expect(approve).not.toHaveAttribute("aria-disabled");
      await user.keyboard("{Enter}");
      await tick(FRAME_WAIT_MS);
      expect(answerAsk).not.toHaveBeenCalled();
      expect(approve).toHaveFocus();

      await tick(1_000);
      await user.keyboard("{Enter}");
      await tick(FRAME_WAIT_MS);
      expect(answerAsk).toHaveBeenCalledTimes(1);
      await act(async () => approval.resolve({} as Ask));
      await tick(FRAME_WAIT_MS);
      expect(answered).toHaveLength(1);
      expect(client.isFetching()).toBe(0);
    } finally {
      view.unmount();
      stopFixup();
      answerAsk.mockRestore();
      getArtifactVersion.mockRestore();
      realClock();
    }
  });
}

const QUESTION_BACK = "Which section changed?";
const REPLY_REFUSED = "Dispatch refused this reply.";

const footButton = (name: string) => within(heldFoot()).getByRole("button", { name });

function refusalRetry(): HTMLElement {
  const said = within(screen.getByTestId("inbox-pane")).getByText(REPLY_REFUSED);
  const alert = said.closest<HTMLElement>('[role="alert"]');
  if (alert === null) throw new Error("the refusal is not an alert");
  return within(alert).getByRole("button", { name: "Retry" });
}

async function pressAt(
  target: Element,
  clientX: number,
  keys: "[MouseLeft]" | "[TouchA]" = "[MouseLeft]"
): Promise<void> {
  await userOnFakeClock().pointer([{ coords: { clientX, clientY: 200 }, keys, target }]);
  await tick(FRAME_WAIT_MS);
}

async function drawnOnTheClock(): Promise<void> {
  await tick(DOCUMENT_SETTLE_MS);
  await tick(FRAME_WAIT_MS);
}

async function approvalFootOnTheClock({
  opened = false,
  read,
  text,
}: {
  opened?: boolean;
  read: "held" | "seeded";
  text?: Promise<void>;
}) {
  await warmMarkdownRenderer();
  jest.useFakeTimers();
  const landing = Promise.withResolvers<Artifact>();
  if (read === "held") getArtifactWithVersions.mockImplementation(() => landing.promise);
  defaultGetArtifactVersion.mockImplementation(async (_artifactId: string, number: number) => {
    await text;
    return versionText(number, "# Spec\n");
  });
  const ask = approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS);
  const away = issueAsk({ id: "ask-z" });
  const reads = [ask, away];
  const getAsk = mockAskReads(reads);
  setAnswerDraft(ask.id, QUESTION_BACK);
  const pane = renderPane({
    ask: opened ? away : ask,
    createEditor: recordMarks("# Spec\n", []),
    seed: (client) => {
      if (read === "held") return;
      if (text === undefined) seedPhoneSpec(client, "awaiting");
      else client.setQueryData(["artifact", "artifact-1"], phoneSpec("awaiting"));
    },
  });
  if (opened) {
    await tick(FRAME_WAIT_MS);
    await pressAt(globalThis.document.body, 20);
    pane.rerender(ask);
  }
  await tick(DOCUMENT_SETTLE_MS);
  return {
    ...pane,
    close: () => {
      pane.view.unmount();
      getAsk.mockRestore();
      realClock();
    },
    leavesAndComesBack: async () => {
      pane.rerender(away);
      await tick(FRAME_WAIT_MS);
      pane.rerender(ask);
      await drawnOnTheClock();
    },
    movesTo5: () => {
      reads[0] = movedTo5(ask);
    },
    lands: async () => {
      await act(async () => landing.resolve(phoneSpec("awaiting")));
      await drawnOnTheClock();
    },
  };
}

test("a click on Approve like the click on Reply that asked back does not approve the request as its document lands within the second", async () => {
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const questionBack = Promise.withResolvers<Comment>();
  const posted = answerIssueComments().mockReturnValue(questionBack.promise);
  const { close, lands } = await approvalFootOnTheClock({ read: "held" });
  try {
    expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
    await pressAt(footButton("Reply"), 300);
    expect(posted).toHaveBeenCalledTimes(1);
    await act(async () => questionBack.resolve({} as Comment));
    await lands();
    expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");
    await pressAt(footButton("Approve"), 312);
    expect(answerAsk).not.toHaveBeenCalled();

    await tick(1_000);
    await pressAt(footButton("Approve"), 312);
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    close();
    answerAsk.mockRestore();
    posted.mockRestore();
  }
});

test.each([
  ["click", "[MouseLeft]", 312],
  ["tap", "[TouchA]", 380],
] as const)(
  "a %s on Approve like the one on Reply that asked back does not approve the request as the question back lands",
  async (_, keys, approveAt) => {
    const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
    const questionBack = Promise.withResolvers<Comment>();
    const posted = answerIssueComments().mockReturnValue(questionBack.promise);
    const { close } = await approvalFootOnTheClock({ read: "seeded" });
    try {
      expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");
      await pressAt(footButton("Reply"), 300, keys);
      expect(posted).toHaveBeenCalledTimes(1);
      expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
      await tick(300);
      await act(async () => questionBack.resolve({} as Comment));
      await tick(FRAME_WAIT_MS);
      expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");
      await pressAt(footButton("Approve"), approveAt, keys);
      expect(answerAsk).not.toHaveBeenCalled();

      await tick(1_000);
      await pressAt(footButton("Approve"), approveAt, keys);
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      close();
      answerAsk.mockRestore();
      posted.mockRestore();
    }
  }
);

test("the Retry of a question back that Dispatch refused works at once at the spot of Reply, and so does Reply after the request left and came back", async () => {
  const posted = answerIssueComments().mockRejectedValue(
    new ApiError(409, { error: REPLY_REFUSED })
  );
  const { close, leavesAndComesBack } = await approvalFootOnTheClock({ read: "seeded" });
  try {
    await pressAt(footButton("Reply"), 300);
    await pressAt(refusalRetry(), 300);
    expect(posted).toHaveBeenCalledTimes(2);

    await leavesAndComesBack();
    await pressAt(footButton("Reply"), 300);
    expect(posted).toHaveBeenCalledTimes(3);
  } finally {
    close();
    posted.mockRestore();
  }
});

test("Approve pressed again at once after Dispatch refused it sends again, also after the request left and came back", async () => {
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "Not a reviewer." })
  );
  const { close, leavesAndComesBack } = await approvalFootOnTheClock({ read: "seeded" });
  try {
    await pressAt(footButton("Approve"), 300);
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).toHaveBeenCalledTimes(2);

    await leavesAndComesBack();
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).toHaveBeenCalledTimes(3);
  } finally {
    close();
    answerAsk.mockRestore();
  }
});

test("the Retry of a question back that Dispatch refused while the document was read works at once as the document lands", async () => {
  const posted = answerIssueComments().mockRejectedValue(
    new ApiError(409, { error: REPLY_REFUSED })
  );
  const { close, lands } = await approvalFootOnTheClock({ opened: true, read: "held" });
  try {
    expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
    await pressAt(footButton("Reply"), 300);
    expect(posted).toHaveBeenCalledTimes(1);
    await lands();
    await pressAt(refusalRetry(), 300);
    expect(posted).toHaveBeenCalledTimes(2);
  } finally {
    close();
    posted.mockRestore();
  }
});

test("a click on Approve while an edited request's new document is read waits its second after the request left and came back with it read", async () => {
  const answerAsk = answerAskAnswers()
    .mockRejectedValueOnce(
      new ApiError(409, { code: "ASK_EDITED", error: "Approval request edited" })
    )
    .mockResolvedValue({} as Ask);
  const verification = Promise.withResolvers<Artifact>();
  getArtifactWithVersions.mockImplementation(async (id) =>
    id === "artifact-v" ? verification.promise : phoneSpec("awaiting")
  );
  const { close, rerender } = await approvalFootOnTheClock({ read: "seeded" });
  const edited: InboxRow = { ...twoDocumentApproval(EARLIER_APPROVAL), ...APPROVAL_OPTIONS };
  try {
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).toHaveBeenCalledTimes(1);
    rerender(edited);
    await tick(FRAME_WAIT_MS);
    expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
    await tick(300);
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).toHaveBeenCalledTimes(1);

    rerender(issueAsk({ id: "ask-z" }));
    await tick(FRAME_WAIT_MS);
    await act(async () => verification.resolve(verificationDocument()));
    await tick(FRAME_WAIT_MS);
    rerender(edited);
    await drawnOnTheClock();
    expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).toHaveBeenCalledTimes(1);

    await tick(1_000);
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).toHaveBeenCalledTimes(2);
  } finally {
    close();
    answerAsk.mockRestore();
  }
});

const MOVED_AT = "2026-10-09T00:00:00Z";
const CHANGES_REASON = "Name the step.";

test.each(["Approve", "Send request for changes"] as const)(
  "%s, pressed as soon as the first text of a request is drawn, sends at once",
  async (control) => {
    const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
    const text = Promise.withResolvers<void>();
    const { close } = await approvalFootOnTheClock({ read: "seeded", text: text.promise });
    const user = userOnFakeClock();
    try {
      expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
      await tick(3_000);
      await act(async () => text.resolve());
      await tick(FRAME_WAIT_MS);
      const drawnAt = performance.now();
      expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");
      if (control !== "Approve") {
        await pressAt(footButton("Request changes"), 420);
        const reason = within(heldFoot()).getByRole("textbox", { name: "Reason (required)" });
        act(() => reason.focus());
        await user.clear(reason);
        await user.keyboard(CHANGES_REASON);
      }
      await pressAt(footButton(control), control === "Approve" ? 300 : 500);
      expect(performance.now() - drawnAt).toBeLessThan(1_000);
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      close();
      answerAsk.mockRestore();
    }
  }
);

test.each([
  ["at the spot of one it refused sends nothing for a second", 300, 0],
  ["at another spot than one it refused sends at once", 360, 1],
] as const)(
  "a click on Approve, as the request's text is drawn long after its document, %s",
  async (_, refusedAt, sentAtOnce) => {
    const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
    const text = Promise.withResolvers<void>();
    const { close } = await approvalFootOnTheClock({ read: "seeded", text: text.promise });
    try {
      await tick(3_000);
      expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
      await pressAt(footButton("Approve"), refusedAt);
      await act(async () => text.resolve());
      await tick(FRAME_WAIT_MS);
      expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");
      await pressAt(footButton("Approve"), 312);
      expect(answerAsk).toHaveBeenCalledTimes(sentAtOnce);

      await tick(1_000);
      if (sentAtOnce === 0) await pressAt(footButton("Approve"), 312);
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      close();
      answerAsk.mockRestore();
    }
  }
);

function movedTo5(ask: InboxRow): InboxRow {
  const approval = ask.approval;
  if (approval === undefined || approval === null) throw new Error("the row is no approval");
  return {
    ...ask,
    approval: { ...approval, requested_version: 5, version: 5 },
    edited_at: MOVED_AT,
  };
}

const MOVE_PRESSES = [
  "a click like an earlier press within a second",
  "a click held down across the move",
  "a click held down from the older version until more than a second after the new one is drawn",
  "an Enter like an earlier press within a second",
  "a click more than 24 px from the earlier press at 300 ms",
  "a click more than 24 px away after a press elsewhere at 300 ms",
  "a click more than 24 px away after another key at 300 ms",
  "a click more than 24 px away after typing at 300 ms",
] as const;

for (const control of ["Approve", "Send request for changes"] as const) {
  for (const cause of ["Dispatch refused it", "a read alone moved it"] as const) {
    test.each([...MOVE_PRESSES])(
      `${control}: %s, after the request's new version is drawn because ${cause}, sends nothing, and a second later sends it once for that version`,
      async (kind) => {
        const refused = cause === "Dispatch refused it";
        const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
        const refusal = Promise.withResolvers<Ask>();
        if (refused) answerAsk.mockReturnValueOnce(refusal.promise);
        const { close, movesTo5, rerender } = await approvalFootOnTheClock({ read: "seeded" });
        const five = Promise.withResolvers<void>();
        getArtifactWithVersions.mockResolvedValue({
          ...phoneSpec("awaiting"),
          versions: [version(4), version(5)],
        });
        defaultGetArtifactVersion.mockImplementation(async (_artifactId, number) => {
          if (number === 5) await five.promise;
          return versionText(number, "# Spec\n");
        });
        const at = control === "Approve" ? 300 : 500;
        const user = userOnFakeClock();
        const far = kind.includes("more than 24 px");
        const whole = async (target = footButton(control)) => {
          if (kind === "an Enter like an earlier press within a second") {
            act(() => target.focus());
            await user.keyboard("{Enter}");
            await tick(FRAME_WAIT_MS);
          } else {
            await pressAt(target, far ? at + 60 : at);
          }
        };
        const earlier = far ? () => pressAt(footButton(control), at) : whole;
        const between = async () => {
          if (kind.includes("after a press elsewhere")) {
            await pressAt(screen.getByLabelText("Document version 5"), 900);
            return;
          }
          if (!kind.includes("after another key") && !kind.includes("after typing")) return;
          const box = within(heldFoot()).getByRole("textbox", {
            name: control === "Approve" ? "Note (optional)" : "Reason (required)",
          });
          act(() => box.focus());
          await user.keyboard(kind.includes("after typing") ? "x{Backspace}" : "{ArrowLeft}");
        };
        const down = () =>
          user.pointer([
            {
              coords: { clientX: at, clientY: 200 },
              keys: "[MouseLeft>]",
              target: footButton(control),
            },
          ]);
        const up = async () => {
          await user.pointer([
            {
              coords: { clientX: at, clientY: 200 },
              keys: "[/MouseLeft]",
              target: footButton(control),
            },
          ]);
          await tick(FRAME_WAIT_MS);
        };
        const heldLong = kind.startsWith("a click held down from");
        const held = heldLong || kind === "a click held down across the move";
        const sends = () => answerAsk.mock.calls.map(([, input]) => input.expected_edited_at);
        try {
          if (control !== "Approve") {
            await pressAt(footButton("Request changes"), 420);
            const reason = within(heldFoot()).getByRole("textbox", { name: "Reason (required)" });
            act(() => reason.focus());
            await user.clear(reason);
            await user.keyboard(CHANGES_REASON);
          }
          if (refused) {
            await earlier();
            expect(sends()).toEqual([null]);
            movesTo5();
            await act(async () =>
              refusal.reject(
                new ApiError(409, { code: "ASK_EDITED", error: "Approval request edited" })
              )
            );
            await tick(FRAME_WAIT_MS);
          }
          if (held) await down();
          rerender(movedTo5(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS)));
          await tick(FRAME_WAIT_MS);
          if (!refused) {
            expect(footButton(control)).toHaveAttribute("aria-disabled", "true");
            if (!held) await earlier();
            await tick(3_000);
          }
          await act(async () => five.resolve());
          await tick(FRAME_WAIT_MS);
          expect(screen.getByLabelText("Document version 5")).toBeInTheDocument();
          expect(footButton(control)).not.toHaveAttribute("aria-disabled");
          if (control !== "Approve") {
            expect(
              within(heldFoot()).getByRole("textbox", { name: "Reason (required)" })
            ).toHaveValue(CHANGES_REASON);
          }
          if (far) {
            await tick(100);
            await between();
            await tick(200 - FRAME_WAIT_MS);
          } else {
            await tick(heldLong ? 1_500 : 100);
          }
          if (held) await up();
          else await whole();
          const before = refused ? [null] : [];
          expect(sends()).toEqual(before);

          await tick(far ? 800 - FRAME_WAIT_MS : 1_000);
          const pressed = footButton(control);
          await whole(pressed);
          await whole(pressed);
          expect(sends()).toEqual([...before, MOVED_AT]);
          expect(answerAsk.mock.calls.at(-1)?.[1]).toEqual({
            expected_edited_at: MOVED_AT,
            selected: [control === "Approve" ? "Approve" : "Request changes"],
            text: control === "Approve" ? QUESTION_BACK : CHANGES_REASON,
          });
        } finally {
          close();
          answerAsk.mockRestore();
        }
      }
    );
  }
}

test("an Approve that is out while the request moves to version 5 and is refused sends nothing inside the second after version 5 is drawn, and once after it", async () => {
  const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
  const approving = Promise.withResolvers<Ask>();
  answerAsk.mockReturnValueOnce(approving.promise);
  const { close, movesTo5, rerender } = await approvalFootOnTheClock({ read: "seeded" });
  const five = Promise.withResolvers<void>();
  defaultGetArtifactVersion.mockImplementation(async (_artifactId, number) => {
    if (number === 5) await five.promise;
    return versionText(number, "# Spec\n");
  });
  const sends = () => answerAsk.mock.calls.map(([, input]) => input.expected_edited_at);
  try {
    await pressAt(footButton("Approve"), 300);
    expect(sends()).toEqual([null]);
    rerender(movedTo5(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS)));
    await tick(FRAME_WAIT_MS);
    movesTo5();
    await act(async () =>
      approving.reject(new ApiError(409, { code: "ASK_EDITED", error: "Approval request edited" }))
    );
    await tick(FRAME_WAIT_MS);
    expect(footButton("Approve")).toHaveAttribute("aria-disabled", "true");
    await tick(3_000);
    await act(async () => five.resolve());
    await tick(FRAME_WAIT_MS);
    expect(screen.getByLabelText("Document version 5")).toBeInTheDocument();
    expect(footButton("Approve")).not.toHaveAttribute("aria-disabled");

    await tick(100);
    await pressAt(footButton("Approve"), 300);
    expect(sends(), "a press 100 ms after the draw").toEqual([null]);
    await tick(1_000);
    await pressAt(footButton("Approve"), 300);
    expect(sends()).toEqual([null, MOVED_AT]);
  } finally {
    close();
    answerAsk.mockRestore();
  }
});

test("Approve pressed as only the request's text is edited says the request was edited, not that its document has a new version", async () => {
  const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
  const { close, rerender } = await approvalFootOnTheClock({ read: "seeded" });
  try {
    rerender({ ...approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS), edited_at: MOVED_AT });
    await tick(FRAME_WAIT_MS);
    expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
    await tick(100);
    await pressAt(footButton("Approve"), 300);
    expect(answerAsk).not.toHaveBeenCalled();
    expect(
      within(heldFoot()).getByText(
        "Not approved: the request was edited just as you pressed. Press again to approve."
      )
    ).toBeInTheDocument();
  } finally {
    close();
    answerAsk.mockRestore();
  }
});

test("Approve sends the note typed in the card's foot", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const ask = withSpecGate(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS));
  const { answered, client, view } = renderPane({
    ask,
    createEditor: recordMarks("# Spec\n", []),
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  try {
    await screen.findByLabelText("Document version 4");
    const foot = within(heldFoot());
    await user.type(foot.getByRole("textbox", { name: "Note (optional)" }), "Ship it on Friday.");
    await user.click(foot.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.slice(0, 2)).toEqual([
      ask.id,
      { expected_edited_at: ask.edited_at, selected: ["Approve"], text: "Ship it on Friday." },
    ]);
    await waitFor(() => expect(answered).toEqual([ask.id]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

const NOT_SENT =
  "Your reply was not sent, or Dispatch has not confirmed it. Retry it, or change the words before you send them.";
const MAYBE_NOT_SENT =
  "Your reply may not have been sent. Reply to send it again, or change the words before you send them.";

for (const { error, leaves, name, why } of [
  {
    error: new ApiError(403, { code: "FORBIDDEN", error: "Not a member." }),
    leaves: false,
    name: "Dispatch refused",
    why: NOT_SENT,
  },
  {
    error: new SendStoppedError(),
    leaves: false,
    name: "Dispatch has not confirmed",
    why: NOT_SENT,
  },
  {
    error: new ApiError(403, { code: "FORBIDDEN", error: "Not a member." }),
    leaves: true,
    name: "Dispatch refused before the reader left the item and came back",
    why: MAYBE_NOT_SENT,
  },
]) {
  test(`Approve refuses the words of a Reply that ${name}, says why, and sends them once they change`, async () => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const posted = answerIssueComments().mockRejectedValue(error);
    const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
    const ask = withSpecGate(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS));
    const { answered, client, rerender, view } = renderPane({
      ask,
      createEditor: recordMarks("# Spec\n", []),
      seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
    });
    const foot = () => within(heldFoot());
    const box = () => foot().getByRole("textbox", { name: "Note (optional)" });
    const approve = () => foot().getByRole("button", { name: "Approve" });
    const said = () => foot().queryByText(why, { ignore: ".sr-only" });
    try {
      await screen.findByLabelText("Document version 4");
      await user.type(box(), "Which release does it name?");
      expect(approve()).not.toHaveAttribute("aria-disabled");
      await user.click(foot().getByRole("button", { name: "Reply" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(box()).not.toHaveAttribute("readonly"));
      if (leaves) {
        rerender(issueAsk({ id: "ask-z" }));
        await screen.findByTestId("ask-ask-z");
        rerender(ask);
        await screen.findByLabelText("Document version 4");
      }
      expect(box()).toHaveValue("Which release does it name?");
      await waitFor(() => expect(approve()).toHaveAttribute("aria-disabled", "true"));
      expect(said()).toBeNull();
      await user.click(approve());
      expect(said()).toBeInTheDocument();
      expect(approve()).toHaveAccessibleDescription(why);
      expect(answerAsk).not.toHaveBeenCalled();

      await user.type(box(), " Ship it.");
      expect(said()).toBeNull();
      expect(approve()).not.toHaveAttribute("aria-disabled");
      await user.click(approve());
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      expect(answerAsk.mock.calls[0]?.[1]).toMatchObject({
        selected: ["Approve"],
        text: "Which release does it name? Ship it.",
      });
      await waitFor(() => expect(answered).toEqual([ask.id]));
      await waitFor(() => expect(client.isFetching()).toBe(0));
    } finally {
      view.unmount();
      posted.mockRestore();
      answerAsk.mockRestore();
    }
  });
}

test("Cancel after a refused request for changes takes its error and Retry away, keeps the reason, and Approve then sends only the approval", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockRejectedValueOnce(
    new ApiError(403, { code: "FORBIDDEN", error: "Not a reviewer." })
  );
  answerAsk.mockResolvedValue({} as Ask);
  const ask = withSpecGate(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS));
  const { answered, client, view } = renderPane({
    ask,
    createEditor: recordMarks("# Spec\n", []),
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  const reason = "Name the fall-back in step 3.";
  try {
    await screen.findByLabelText("Document version 4");
    const foot = within(heldFoot());
    await user.click(foot.getByRole("button", { name: "Request changes" }));
    await user.type(await foot.findByRole("textbox", { name: "Reason (required)" }), reason);
    await user.click(foot.getByRole("button", { name: "Send request for changes" }));
    expect(await foot.findByRole("alert")).toBeInTheDocument();
    expect(foot.getByRole("button", { name: "Retry" })).toBeInTheDocument();

    await user.click(foot.getByRole("button", { name: "Cancel" }));
    const approve = await foot.findByRole("button", { name: "Approve" });
    expect(foot.queryByRole("alert")).toBeNull();
    expect(foot.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(foot.getByRole("textbox", { name: "Note (optional)" })).toHaveValue(reason);
    expect(answerAsk).toHaveBeenCalledTimes(1);

    await user.click(approve);
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(answerAsk.mock.calls.map(([, input]) => input.selected)).toEqual([
      ["Request changes"],
      ["Approve"],
    ]);
    await waitFor(() => expect(client.isFetching()).toBe(0));
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("Cancel of Request changes keeps the error of an Approve that failed before it", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "Not a reviewer." })
  );
  const { view } = renderPane({
    ask: withSpecGate(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS)),
    createEditor: recordMarks("# Spec\n", []),
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  try {
    await screen.findByLabelText("Document version 4");
    const foot = within(heldFoot());
    await user.click(foot.getByRole("button", { name: "Approve" }));
    expect(await foot.findByRole("alert")).toHaveTextContent("Not a reviewer.");
    await user.click(foot.getByRole("button", { name: "Request changes" }));
    await user.click(await foot.findByRole("button", { name: "Cancel" }));
    await foot.findByRole("button", { name: "Approve" });
    expect(foot.getByRole("alert")).toHaveTextContent("Not a reviewer.");
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a document stays approved, with its text, when a later read gets no answer; a refusal takes both, and Approve and Request changes hold until it can be read", async () => {
  await warmMarkdownRenderer();
  const { client, view } = renderPane({
    ask: withSpecGate(approvalAsk(EARLIER_APPROVAL, APPROVAL_OPTIONS)),
    seed: (seeded) => seedPhoneSpec(seeded, "approved"),
  });
  const refetch = () =>
    act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", "artifact-1"] }));
  const decisions = () =>
    ["Approve", "Request changes"].flatMap((name) =>
      within(heldFoot())
        .queryAllByRole("button", { name })
        .map((button) => button.getAttribute("aria-disabled"))
    );
  const text = () => screen.queryByLabelText("Document version 4");
  try {
    await screen.findByLabelText("Document version 4");
    expect(decisions()).toEqual([]);

    getArtifactWithVersions.mockRejectedValue(noAnswer());
    await refetch();
    await screen.findByText("Could not refresh this document. Showing what was last loaded.");
    expect(decisions()).toEqual([]);
    expect(text()).toBeInTheDocument();

    getArtifactWithVersions.mockRejectedValue(refusal());
    await refetch();
    await waitFor(() => expect(decisions()).toEqual(["true", "true"]));
    expect(text()).toBeNull();

    getArtifactWithVersions.mockResolvedValue(phoneSpec("approved"));
    await refetch();
    await waitFor(() => expect(decisions()).toEqual([]));
    await screen.findByLabelText("Document version 4");
  } finally {
    view.unmount();
  }
});

test("a change of an answered ask keeps its box in the foot held at the column's bottom", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answer = {
    at: "2026-10-08T01:00:00Z",
    selected: ["Ship"],
    text: "First note",
    user: "alice",
  };
  const answered = issueAsk({
    answer,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "answered",
    thread: {
      answers: [answer],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    },
  });
  const { view } = renderPane({ ask: answered });
  try {
    await user.click(await screen.findByRole("button", { name: "Change answer" }));
    const box = await screen.findByRole("textbox", { name: "Your answer" });
    const card = screen.getByTestId("inbox-pane").querySelector(`[data-ask-card="${answered.id}"]`);
    const slot = card?.querySelector<HTMLElement>(":scope > [data-held-foot-slot]");
    if (slot == null) throw new Error("the card holds no foot slot under its scroller");
    expect(slot.contains(box)).toBe(true);
    expect(box.closest("[data-held-foot]")).not.toBeNull();
    expect(within(slot).getByRole("button", { name: "Save answer" })).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("an approval whose document could not be read keeps both of its decisions, a send and its link to the document on the card", async () => {
  const quiet = quietConsoleError();
  await warmMarkdownRenderer();
  const { view } = renderPane({ ask: approvalAsk(undefined, APPROVAL_OPTIONS) });
  try {
    const pane = within(await screen.findByTestId("inbox-pane"));
    expect(await pane.findByRole("radio", { name: /Approve/ })).toBeDefined();
    expect(pane.getByRole("radio", { name: /Request changes/ })).toBeDefined();
    expect(pane.getByRole("textbox", { name: "Ask a question back" })).toBeDefined();
    expect(pane.getByRole("button", { name: "Ask back" })).toBeDefined();
    expect(pane.getByRole("link", { name: "spec.md, version 4" })).toBeDefined();
  } finally {
    view.unmount();
    quiet.mockRestore();
  }
});

const SECOND_REQUEST: Partial<InboxRow> = {
  id: "ask-b",
  question: "Approve spec.md at version 4, after the rewrite?",
};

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

function versionTextWithoutTree(number: number, markdown: string): ArtifactVersionText {
  return { ...versionText(number, markdown), markdown_tree: undefined };
}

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
    expect(await within(drawn).findByText("Decision")).toBeDefined();
    expect(drawn.querySelector('[data-dispatch-ask-pill="high"]')).not.toBeNull();
  } finally {
    view.unmount();
  }
});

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
    expect(screen.queryByText(DOCUMENT_READ_FAILED)).toBeNull();
  } finally {
    view.unmount();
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
  const held = Promise.withResolvers<AskSnoozeMark>();
  const snoozeAsk = answerAskSnoozes().mockImplementation(() => held.promise);
  const { snoozesOut, view } = renderPane({ ask: issueAsk() });

  try {
    const snooze = await screen.findByLabelText("Snooze CORE-1: Which approach?");
    await pickIn(user, () => snooze, "Tomorrow");
    await waitFor(() => expect(snoozesOut.at(-1)).toEqual(["ask-a"]));
  } finally {
    held.resolve({ snoozed_until: "2026-10-31T09:00:00Z" });
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

function renderRepliedQuestion(): { ask: InboxRow; view: ReturnType<typeof render> } {
  const ask = issueAsk({ waiting_on_person: "" });
  const { view } = renderThread(askThread(ask), {
    seed: (client) => client.setQueryData(["ask-thread", ask.id], { ask, ...ask.thread }),
  });
  return { ask, view };
}

test("an open question the reader replied to offers Snooze, which snoozes the question", async () => {
  const user = userEvent.setup();
  const snoozeAsk = answerAskSnoozes().mockResolvedValue({ snoozed_until: "2026-10-31T09:00:00Z" });
  const { ask, view } = renderRepliedQuestion();
  try {
    const snooze = await screen.findByRole("button", { name: /^Snooze CORE-1/ });
    await pickIn(user, () => snooze, "Tomorrow");
    await waitFor(() => expect(snoozeAsk).toHaveBeenCalledTimes(1));
    expect(snoozeAsk.mock.calls[0]?.[0]).toBe(ask.id);
  } finally {
    view.unmount();
    snoozeAsk.mockRestore();
  }
});

test("an open question the reader replied to, which waits on nobody, offers Assign to me, which assigns its issue", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches().mockResolvedValue({} as never);
  const { view } = renderRepliedQuestion();
  try {
    await user.click(await screen.findByRole("button", { name: "Assign CORE-1 to me" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue.mock.calls[0]?.slice(0, 2)).toEqual(["CORE-1", { assignee: "alice" }]);
  } finally {
    view.unmount();
    patchIssue.mockRestore();
  }
});

test("the column's card hands on through the list's hand-on writes, so the list keeps the row the column is on", async () => {
  const user = userEvent.setup();
  const row = issueAsk({
    asked_of: "alice",
    issue: { assignee: "bob", key: "CORE-1", title: "Bob's issue" },
  });
  const held = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns().mockImplementation(() => held.promise);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const { handOnsOut, view } = renderPane({ ask: row });

  try {
    await user.click(await screen.findByRole("button", { name: "More actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Hand this question to…" }));
    const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
    await user.click(await within(picker).findByRole("option", { name: /^bob\b/ }));
    await waitFor(() => expect(handAskTo).toHaveBeenCalled());
    await waitFor(() => expect(handOnsOut.at(-1)).toEqual(["ask-a"]));
  } finally {
    held.resolve({ ...row, asked_of: null, waiting_on_person: "bob" });
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
  }
});

test("a project document's head names the project and the document, and Open page opens the ask's own page once the document draws its section", async () => {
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
    const owner = await waitFor(() => {
      const link = screen
        .getByTestId("inbox-pane")
        .querySelector<HTMLElement>("[data-ask-head-issue] a");
      if (link === null) throw new Error("the card's head names no owner");
      return link;
    });
    expect(owner).toHaveTextContent(/^CORE Design notes\b/);
    expect(screen.queryByRole("button", { name: /^Priority of / })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Assign / })).not.toBeInTheDocument();
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", "/projects/CORE/documents/design-notes?ask=ask-a");
  } finally {
    view.unmount();
  }
});

function openPage(): HTMLElement {
  const link = screen.getByTestId("inbox-pane").querySelector<HTMLElement>("[data-inbox-owner]");
  if (link === null) throw new Error("the pane's head holds no Open page");
  return link;
}

const TALK_NAMED: AskAnchorArtifact = {
  name: "talk.md",
  primary: false,
  project: "CORE",
  slug: "talk-md",
};

const DESIGN_NOTES_NAMED: AskAnchorArtifact = {
  name: "Design notes",
  primary: false,
  project: "CORE",
  slug: "design-notes",
};

const IN_DESIGN_NOTES: Partial<InboxRow> = {
  document: { name: "Design notes", project: "CORE", slug: "design-notes" },
  issue: undefined,
  issue_key: null,
};

function talkDecisionAsk(): InboxRow {
  return decisionAsk({ block_artifact: { id: "artifact-2", primary: false, slug: "talk-md" } });
}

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

function askThread(ask: InboxRow): MyReplyThreadRow {
  return threadRow({
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "ask",
    ref: `/issues/CORE-1/asks/${ask.id}`,
    thread_id: ask.id,
  });
}

for (const [item, opens, draw, name, to, reference] of [
  [
    "a question",
    "the question on its issue's page",
    () => renderPane({ ask: issueAsk() }),
    "CORE-1 Fix the thing",
    "/issues/CORE-1/asks/ask-a",
    "dispatch://CORE-1",
  ],
  [
    "a question on a project document",
    "the question in its document",
    () => renderPane({ ask: issueAsk({ ...IN_DESIGN_NOTES, artifact_id: "artifact-1" }) }),
    "CORE Design notes · Project document",
    "/projects/CORE/documents/design-notes?ask=ask-a",
    "dispatch://CORE/artifact/design-notes",
  ],
  [
    "a question's thread",
    "its issue",
    () =>
      renderThread(askThread(issueAsk()), {
        seed: (client) =>
          client.setQueryData(["ask-thread", "ask-a"], { ask: issueAsk(), ...issueAsk().thread }),
      }),
    "CORE-1 Fix the thing",
    "/issues/CORE-1",
    "dispatch://CORE-1",
  ],
] as const) {
  test(`the link in the card's head of ${item} opens ${opens} and has a preview`, async () => {
    const { view } = draw();
    try {
      const head = await waitFor(() => {
        const drawn = screen
          .getByTestId("inbox-pane")
          .querySelector<HTMLElement>("[data-ask-card-head]");
        if (drawn === null) throw new Error("the card draws no head");
        return drawn;
      });
      const link = await within(head).findByRole("link", { name });
      expect(link).toHaveAttribute("href", to);
      expect(link).toHaveAttribute("data-dispatch-ref", reference);
    } finally {
      view.unmount();
    }
  });
}

async function drawnAt(runtime: FakeDocumentRuntime, blockId: string): Promise<void> {
  await waitFor(() => expect(runtime.connections).toHaveLength(1));
  runtime.sync();
  await waitFor(() =>
    expect(
      screen.getByTestId("inbox-pane").querySelector(`[data-block-id="${blockId}"]`)
    ).not.toBeNull()
  );
}

const ASK_PAGE = "/issues/CORE-1/asks/ask-a";
const PROJECT_ASK_PAGE = "/projects/CORE/documents/design-notes?ask=ask-a";

test("Open page of a decision block in a second document opens the ask's own page before the column settles and once the document draws the block's section", async () => {
  const { opened, runtime, view } = renderPane({
    ask: talkDecisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    expect(opened).toEqual([]);
    expect(openPage()).toHaveAttribute("href", ASK_PAGE);
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", ASK_PAGE);
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block with no heading above it in a second document opens the ask's own page", async () => {
  const { runtime, view } = renderPane({
    ask: talkDecisionAsk(),
    createEditor: drawBlocks(SHIP_IT_BEFORE_ANY_HEADING),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", ASK_PAGE);
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block in the spec opens the ask's own page once the spec draws the block's section", async () => {
  const { runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", ASK_PAGE);
  } finally {
    view.unmount();
  }
});

test("Open page of a decision block in a second document the column cannot read opens the ask's own page", async () => {
  getArtifact.mockRejectedValue(new Error("DOCUMENT_UNLOADABLE"));
  const { view } = renderPane({ ask: talkDecisionAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toHaveAttribute("href", ASK_PAGE);
  } finally {
    view.unmount();
  }
});

for (const [shape, ask, href] of [
  [
    "an approval request for a second document",
    () => documentApprovalAsk("artifact-2", TALK_NAMED),
    ASK_PAGE,
  ],
  ["an approval request for the spec", () => approvalAsk(), ASK_PAGE],
  [
    "a question on text quoted from a second document",
    () =>
      issueAsk({
        anchor: anchor({ artifact_id: "artifact-2", block_id: "quoted" }),
        anchor_artifact: TALK_NAMED,
      }),
    ASK_PAGE,
  ],
  [
    "a question on text quoted from the spec",
    () =>
      issueAsk({
        anchor: anchor({ block_id: "quoted" }),
        anchor_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
      }),
    ASK_PAGE,
  ],
  [
    "a question on a quote that names no block",
    () =>
      issueAsk({
        anchor: anchor({ artifact_id: "artifact-2", block_id: null }),
        anchor_artifact: TALK_NAMED,
      }),
    ASK_PAGE,
  ],
  ["a question in no document", () => issueAsk(), ASK_PAGE],
  [
    "a decision block whose row names no document",
    () => issueAsk({ block_id: "ship_it" }),
    ASK_PAGE,
  ],
  [
    "a question on quoted text whose row names no document",
    () => issueAsk({ anchor: anchor({ block_id: "quoted" }) }),
    ASK_PAGE,
  ],
  [
    "an approval request whose row names no document",
    () => approvalAsk(undefined, { approval_artifact: undefined }),
    ASK_PAGE,
  ],
  [
    "an approval request for a project document",
    () => documentApprovalAsk("artifact-1", DESIGN_NOTES_NAMED, IN_DESIGN_NOTES),
    PROJECT_ASK_PAGE,
  ],
  [
    "a question on text quoted from a project document",
    () =>
      issueAsk({
        ...IN_DESIGN_NOTES,
        anchor: anchor({ block_id: "quoted" }),
        anchor_artifact: DESIGN_NOTES_NAMED,
      }),
    PROJECT_ASK_PAGE,
  ],
  [
    "a question in a project document with no block and no quote",
    () => issueAsk({ ...IN_DESIGN_NOTES, artifact_id: "artifact-1" }),
    PROJECT_ASK_PAGE,
  ],
] as const) {
  test(`Open page of ${shape} opens the ask's own page`, async () => {
    const { view } = renderPane({ ask: ask() });

    try {
      await screen.findByTestId("inbox-pane");
      await waitFor(() => expect(openPage()).toHaveAttribute("href", href));
    } finally {
      view.unmount();
    }
  });
}

test("Open page of a decision block's Reply thread stays the thread's own page, with no section, once the document draws the block's section", async () => {
  const ask = talkDecisionAsk();
  const getAsk = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, talkDocument()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    expect(openPage()).toHaveAttribute("href", ASK_PAGE);
    expect(openPage()).toHaveAttribute("data-inbox-owner");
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

test("a reply under an answered decision opens on the decision's question, and More shows its place in the document", async () => {
  const ask = decisionAsk({
    answer: { at: "2026-10-08T01:00:00Z", selected: ["Ship"], text: "", user: "alice" },
    options: [{ label: "Ship" }, { label: "Hold" }],
    state: "answered",
  });
  const getAsk = mockAskReads([ask]);
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await drawnAt(runtime, "ship_it");
    const card = screen.getByTestId(`ask-${ask.id}`);
    const inCard = within(card)
      .getAllByText(ask.question)
      .filter((words) => words.closest('[data-block-id="ship_it"]') === null);
    expect(inCard).toHaveLength(1);
    await userEvent.setup().click(screen.getByRole("button", { name: /^More/ }));
    expect(await screen.findByRole("menuitem", { name: "Show in the document" })).toBeDefined();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("a document that cannot be read falls back to the card, with Open page at the head", async () => {
  getArtifact.mockRejectedValue(new Error("DOCUMENT_UNLOADABLE"));
  const { opened, view } = renderPane({ ask: decisionAsk() });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toBeDefined();
    expect(opened).toEqual([]);
    expect(screen.queryByText(/Rebuild this document/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

function seedWithVersionsAlone(client: QueryClient): void {
  seedDocument(client, document());
  client.removeQueries({ exact: true, queryKey: artifactRowQuery("artifact-1").queryKey });
}

function seedAllButArtifact(client: QueryClient): void {
  seedWithVersionsAlone(client);
  client.removeQueries({ exact: true, queryKey: artifactQueryOptions("artifact-1").queryKey });
}

test("a document that the page holds with its versions is drawn at once, read again, and kept when that read fails", async () => {
  const read = Promise.withResolvers<ArtifactV2>();
  getArtifact.mockReturnValue(read.promise);
  const row = artifactRowQuery("artifact-1").queryKey;
  const { client, runtime, view } = renderPane({
    ask: decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] }),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (seeded) => {
      seedWithVersionsAlone(seeded);
      seeded.setQueryDefaults(row, { staleTime: APP_QUERY_DEFAULTS.staleTime });
      void seeded.invalidateQueries({
        exact: true,
        queryKey: artifactQueryOptions("artifact-1").queryKey,
        refetchType: "none",
      });
    },
  });
  try {
    await drawnAt(runtime, "ship_it");
    expect(getArtifact).toHaveBeenCalledWith("artifact-1");
    expect(client.getQueryState(row)?.fetchStatus).toBe("fetching");
    await act(async () => read.reject(new Error("the document is unread")));
    await waitFor(() => expect(client.getQueryState(row)?.status).toBe("error"));
    expect(view.container.querySelector('[data-block-id="ship_it"]')).not.toBeNull();
    expect(screen.queryByText("Could not open the document.")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a decision whose document cannot be read says so in its card with Retry, which draws the document and keeps the words typed meanwhile", async () => {
  const user = userEvent.setup();
  getArtifact.mockRejectedValue(new Error("the document is unread"));
  const { runtime, view } = renderPane({
    ask: decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] }),
    client: neverStale(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: seedAllButArtifact,
  });
  try {
    const failure = await screen.findByRole("alert");
    const card = screen.getByTestId("ask-ask-a");
    expect(card).toContainElement(failure);
    expect(failure).toHaveTextContent("Could not open the document.");
    expect(within(card).getAllByRole("radio")).toHaveLength(3);
    const box = within(heldFoot()).getByRole("textbox");
    await user.type(box, "Only after");

    const read = Promise.withResolvers<ArtifactV2>();
    getArtifact.mockReturnValue(read.promise);
    const reads = getArtifact.mock.calls.length;
    await user.click(within(failure).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(getArtifact.mock.calls.length).toBeGreaterThan(reads));
    await waitFor(() =>
      expect(within(failure).getByRole("button")).toHaveAttribute("aria-disabled", "true")
    );
    expect(box).toHaveValue("Only after");
    expect(box.isConnected).toBe(true);

    await act(async () => read.resolve(documentRow(document())));
    await drawnAt(runtime, "ship_it");
    expect(screen.getByTestId("ask-ask-a")).toBe(card);
    expect(card.querySelector('[data-block-id="ship_it"]')).not.toBeNull();
    expect(screen.queryByText("Could not open the document.")).toBeNull();
    expect(box).toHaveValue("Only after");
    expect(box.isConnected).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a decision whose document's text cannot be read names the document and reads only the text again on Retry", async () => {
  const user = userEvent.setup();
  getArtifactText.mockRejectedValue(new Error("the text is unread"));
  const { runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => {
      seedDocument(client, document());
      client.removeQueries({ exact: true, queryKey: ["artifact", "artifact-1", "text"] });
    },
  });
  try {
    const failure = await screen.findByRole("alert");
    expect(failure).toHaveTextContent("Could not open spec.md.");
    const reads = getArtifact.mock.calls.length;
    getArtifactText.mockResolvedValue({
      markdown: "",
      token: "",
      unsettled: true,
      version: null,
    });
    await user.click(within(failure).getByRole("button", { name: "Retry" }));
    await drawnAt(runtime, "ship_it");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(getArtifact.mock.calls.length).toBe(reads);
  } finally {
    view.unmount();
  }
});

test("a decision's document whose text could not be opened and was then refused offers no Retry, and the next read draws it", async () => {
  getArtifact.mockResolvedValue(documentRow(document()));
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  getArtifactText.mockRejectedValue(noAnswer());
  const { client, runtime, view } = renderPane({
    ask: decisionAsk(),
    client: neverStale(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (seeded) => seedDocument(seeded, document()),
  });
  try {
    await screen.findByText("Could not open spec.md.");
    getArtifactText.mockRejectedValue(refusal());
    const { queryKey } = liveTextQueryOptions("artifact-1");
    await act(() => client.refetchQueries({ exact: true, queryKey }));
    const failure = screen.getByRole("alert");
    expect(failure).toHaveTextContent("Could not open spec.md.");
    expect(within(failure).queryByRole("button", { name: "Retry" })).toBeNull();
    getArtifactText.mockResolvedValue({
      markdown: "",
      token: "",
      unsettled: true,
      version: null,
    });
    await act(() => client.refetchQueries({ exact: true, queryKey }));
    await drawnAt(runtime, "ship_it");
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    getArtifactBlocks.mockRestore();
  }
});

test("one press of Retry draws a decision's document whose text was refused and then could not be opened", async () => {
  const user = userEvent.setup();
  getArtifact.mockResolvedValue(documentRow(document()));
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  getArtifactText.mockRejectedValue(refusal());
  const { client, runtime, view } = renderPane({
    ask: decisionAsk(),
    client: neverStale(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (seeded) => seedDocument(seeded, document()),
  });
  try {
    await screen.findByText("Could not open spec.md.");
    getArtifactText.mockRejectedValue(noAnswer());
    const { queryKey } = liveTextQueryOptions("artifact-1");
    await act(() => client.refetchQueries({ exact: true, queryKey }));
    const failure = screen.getByRole("alert");
    expect(failure).toHaveTextContent("Could not open spec.md.");
    getArtifactText.mockResolvedValue({
      markdown: "",
      token: "",
      unsettled: true,
      version: null,
    });
    await user.click(within(failure).getByRole("button", { name: "Retry" }));
    await drawnAt(runtime, "ship_it");
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    getArtifactBlocks.mockRestore();
  }
});

test("a decision whose document was refused while an older text of it was cached offers no Retry and opens it on the next read", async () => {
  getArtifact.mockResolvedValue(documentRow(document()));
  getArtifactText.mockRejectedValue(
    new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: "the history cannot load" })
  );
  const getBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const { client, runtime, view } = renderPane({
    ask: decisionAsk(),
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: (client) => seedDocument(client, document()),
  });
  try {
    const failure = await screen.findByRole("alert");
    expect(failure).toHaveTextContent("Could not open spec.md.");
    expect(within(failure).queryByRole("button", { name: "Retry" })).toBeNull();
    getArtifactText.mockResolvedValue({
      markdown: "",
      token: "",
      unsettled: true,
      version: null,
    });
    await act(() => client.refetchQueries({ queryKey: ["artifact", "artifact-1", "text"] }));
    await drawnAt(runtime, "ship_it");
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    getBlocks.mockRestore();
  }
});

test("a reply to a decision whose document cannot be read says so in the decision's card with Retry, which draws the document", async () => {
  const user = userEvent.setup();
  const ask = decisionAsk({
    answer: { at: "2026-10-08T01:00:00Z", selected: ["Ship"], text: "", user: "alice" },
    options: [{ label: "Ship" }, { label: "Hold" }],
    state: "answered",
  });
  const getAsk = mockAskReads([ask]);
  getArtifact.mockRejectedValue(new Error("the document is unread"));
  const { runtime, view } = renderThread(askThread(ask), {
    createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
    seed: seedAllButArtifact,
  });
  try {
    const failure = await screen.findByRole("alert");
    expect(failure).toHaveTextContent("Could not open the document.");
    expect(screen.getByTestId("inbox-pane").querySelector("[data-ask-card]")).toContainElement(
      failure
    );
    getArtifact.mockResolvedValue(documentRow(document()));
    await user.click(within(failure).getByRole("button", { name: "Retry" }));
    await drawnAt(runtime, "ship_it");
    expect(screen.queryByText("Could not open the document.")).toBeNull();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

for (const { key, read } of [
  { key: artifactRowQuery("artifact-1").queryKey, read: "the document" },
  { key: ["artifact", "artifact-1", "text"], read: "the document's text" },
]) {
  test(`a later read of ${read} that fails keeps a decision's document and the box the reader types in`, async () => {
    const user = userEvent.setup();
    const { client, runtime, view } = renderPane({
      ask: decisionAsk({ options: [{ label: "Ship" }, { label: "Hold" }] }),
      createEditor: drawBlocks(SHIP_IT_UNDER_ROLLOUT),
      seed: (seeded) => seedDocument(seeded, document()),
    });
    try {
      await drawnAt(runtime, "ship_it");
      const box = within(heldFoot()).getByRole("textbox");
      await user.type(box, "Only after");
      getArtifact.mockRejectedValue(new Error("the document is unread"));
      getArtifactText.mockRejectedValue(new Error("the text is unread"));
      await act(() => client.refetchQueries({ exact: true, queryKey: key }));
      expect(client.getQueryState(key)?.status).toBe("error");
      expect(box).toHaveFocus();
      expect(box).toHaveValue("Only after");
      expect(view.container.querySelector('[data-block-id="ship_it"]')).not.toBeNull();
    } finally {
      view.unmount();
    }
  });
}

test("a document the editor is refused admission to leaves the column on the card, with no prompt", async () => {
  getArtifactText.mockRejectedValue(
    new ApiError(409, { code: "DOC_SCHEMA", error: "This document is outside the Proof schema." })
  );
  const { opened, view } = renderPane({
    ask: decisionAsk(),
    seed: (client) => seedDocument(client, document()),
  });

  try {
    expect(await screen.findByRole("article", { name: "Urgency: Medium" })).toBeDefined();
    expect(openPage()).toBeDefined();
    expect(
      screen.queryByText(/Upload markdown to replace and repair this document/)
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/Rebuild this document/)).not.toBeInTheDocument();
    expect(screen.queryByText(/This document is outside the Proof schema/)).not.toBeInTheDocument();
    expect(opened).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a question whose document Dispatch is too busy to open says so in its card, and Retry, the next question or the question's move to another document opens the document", async () => {
  const user = userEvent.setup();
  const { opened, rerender, runtime, view } = renderPane({
    ask: decisionAsk({ id: "ask-1" }),
    seed: (client) => {
      seedDocument(client, document());
      seedDocument(client, document({ id: "artifact-2", name: "notes.md", slug: "notes" }));
    },
  });

  try {
    await waitFor(() => expect(runtime.callbacks).toHaveLength(1));
    expect(screen.queryByRole("alert")).toBeNull();
    act(() => runtime.callbacks[0]?.onBusy(true));
    const failure = screen.getByRole("alert");
    expect(screen.getByTestId("ask-ask-1")).toContainElement(failure);
    expect(failure).toHaveTextContent("Could not open spec.md.");
    expect(runtime.connections[0]?.destroyed).toBe(true);

    await user.click(within(failure).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(opened).toEqual(["artifact-1", "artifact-1"]));
    expect(screen.queryByRole("alert")).toBeNull();

    act(() => runtime.callbacks[1]?.onBusy(true));
    expect(screen.getByRole("alert")).toBeDefined();
    rerender(decisionAsk({ id: "ask-2" }));
    await waitFor(() => expect(opened).toEqual(["artifact-1", "artifact-1", "artifact-1"]));
    expect(screen.queryByRole("alert")).toBeNull();

    act(() => runtime.callbacks[2]?.onBusy(true));
    expect(screen.getByRole("alert")).toHaveTextContent("Could not open spec.md.");
    rerender(
      decisionAsk({
        block_artifact: { id: "artifact-2", primary: false, slug: "notes" },
        id: "ask-2",
      })
    );
    await waitFor(() =>
      expect(opened).toEqual(["artifact-1", "artifact-1", "artifact-1", "artifact-2"])
    );
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a selection changed twice inside the settle opens the second document alone", async () => {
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
    await tick(DOCUMENT_SETTLE_MS * 2);
    expect(opened).toEqual(["artifact-2"]);
  } finally {
    realClock();
    view.unmount();
  }
});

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
    seed = () => {},
  }: {
    createEditor?: (inner: CreateEditor) => CreateEditor;
    seed?: (client: QueryClient) => void;
  } = {}
) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const runtime = runtimeWith(fake, createEditor);
  const client = createQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(client);
  const tree = (row: MyReplyRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <AnswerWrites>
              <HandOnWrites onOut={() => {}}>
                <SnoozeWrites>
                  <AskAssignWritesProvider>
                    <ReadingPane
                      onAnswered={() => {}}
                      row={{ kind: "thread", thread: row }}
                      viewer="alice"
                    />
                  </AskAssignWritesProvider>
                </SnoozeWrites>
              </HandOnWrites>
            </AnswerWrites>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread));
  return {
    client,
    rerender: (row: MyReplyRow) => view.rerender(tree(row)),
    runtime: fake,
    view,
  };
}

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
    const pane = screen.getByTestId("inbox-pane");
    expect(within(pane).getByText("CORE-1")).toBeTruthy();
    expect(openPage()).toHaveAttribute("href", "/issues/CORE-1?comment=comment-1");
    await waitFor(() => expect(getComment.mock.calls.map(([id]) => id)).toEqual(["comment-1"]));
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});

test("a read thread shows no subject line beside its root turn, which reads as deleted for a deleted root and marks an edited one", async () => {
  const rootTurn = async (overrides: Partial<Comment>) => {
    const getComment = mockCommentThreadReads([
      { comment: { ...rootComment("comment-1", "CORE-1"), ...overrides }, replies: [] },
    ]);
    const { view } = renderThread(threadRow({ issue: { key: "CORE-1", title: "Fix the thing" } }));
    try {
      const body = await paneBody();
      const turnText = await waitFor(() => {
        const turn = body.querySelector("[data-inbox-thread-turn]:has([data-reply-byline] time)");
        if (turn === null) throw new Error("the thread drew no root turn");
        return turn.textContent ?? "";
      });
      expect(within(body).queryByText("The retry budget", { ignore: ".sr-only" })).toBeNull();
      return turnText;
    } finally {
      view.unmount();
      getComment.mockRestore();
    }
  };
  const edited = await rootTurn({ edited_at: "2026-10-12T00:20:00Z" });
  expect(edited).toContain("The retry budget is too small.");
  expect(edited).toContain("edited");
  expect(await rootTurn({})).not.toContain("edited");
  const deleted = await rootTurn({
    body: "",
    deleted_at: "2026-10-12T00:40:00Z",
    deleted_by: { id: "alice", kind: "user" },
    edited_at: "2026-10-12T00:20:00Z",
  });
  expect(deleted).toContain("Deleted by alice");
  expect(deleted).not.toContain("edited");
});

test("an issue message conversation reads only its own conversation", async () => {
  const getMessage = spyOn(api, "getMessage").mockRejectedValue(
    new ApiError(404, { error: "no message seeded" })
  );
  const listIssueMessages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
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
    expect(listIssueMessages).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getMessage.mockRestore();
    listIssueMessages.mockRestore();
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
    expect(pane.querySelector("[data-copy-ref]")).toBeNull();
    expect(openPage()).toHaveAttribute("href", "/agents/planner/live");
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

test("an ask's thread whose later read fails keeps the card and the box the reader types in", async () => {
  const user = userEvent.setup();
  const ask = issueAsk({ id: "ask-a" });
  const getAsk = mockAskReads([ask]);
  const { client, view } = renderThread(askThread(ask));
  try {
    const box = await within(await screen.findByTestId("ask-ask-a")).findByRole("textbox");
    await user.type(box, "Only after");
    getAsk.mockRejectedValue(new Error("the thread is unread"));
    await act(() => client.refetchQueries({ exact: true, queryKey: ["ask-thread", "ask-a"] }));
    expect(client.getQueryState(["ask-thread", "ask-a"])?.status).toBe("error");
    expect(box).toHaveFocus();
    expect(box).toHaveValue("Only after");
    expect(screen.queryByText("Could not load this thread.")).toBeNull();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

for (const { ask, name } of [
  { ask: issueAsk({ id: "ask-a" }), name: "a question" },
  { ask: decisionAsk({ id: "ask-a" }), name: "a decision" },
]) {
  for (const from of ["the scroller", "the head's More", "nothing in the pane"] as const) {
    test(`the read of ${name}'s thread lands with the focus on ${from}: the pane keeps a focus it held, scrolls nothing and takes none it did not hold`, async () => {
      const read = Promise.withResolvers<AskRead>();
      const getAsk = spyOn(api, "getAsk").mockImplementation(() => read.promise);
      const { view } = renderThread(askThread(ask));
      const scrolls: WatchedScroll[] = [];
      const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
      const focus = spyOn(HTMLElement.prototype, "focus");
      try {
        const opening = screen.getByTestId("inbox-pane-scroller");
        if (from !== "nothing in the pane") {
          const held =
            from === "the scroller"
              ? opening
              : opening.querySelector<HTMLElement>("[data-ask-more]");
          if (held === null) throw new Error("the opening head draws no More");
          act(() => held.focus());
          expect(held).toHaveFocus();
        }
        focus.mockClear();
        await act(async () => {
          read.resolve({ ask, ...ask.thread });
          await read.promise;
        });
        await waitFor(() =>
          expect(view.container.querySelector('[data-ask-card="ask-a"]')).not.toBeNull()
        );
        await afterFrameAndTasks();
        expect(opening).not.toBeInTheDocument();
        if (from === "nothing in the pane") {
          expect(globalThis.document.body).toHaveFocus();
          expect(focus).not.toHaveBeenCalled();
        } else {
          expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
          expect(focus).toHaveBeenCalled();
          expect(focus.mock.calls.every(([options]) => options?.preventScroll === true)).toBe(true);
        }
        expect(scrolls).toEqual([]);
      } finally {
        focus.mockRestore();
        stopWatching();
        view.unmount();
        getAsk.mockRestore();
      }
    });
  }
}

for (const { draw, name } of [
  { draw: () => renderPane({ ask: decisionAsk() }), name: "a decision" },
  {
    draw: () =>
      renderThread(askThread(decisionAsk()), {
        seed: (client) => {
          const ask = decisionAsk();
          client.setQueryData(["ask-thread", ask.id], { ask, ...ask.thread });
        },
      }),
    name: "a decision's thread",
  },
  {
    draw: () =>
      renderThread(
        threadRow({
          anchor: anchor(),
          issue: { key: "CORE-1", title: "Fix the thing" },
        })
      ),
    name: "a comment's thread",
  },
]) {
  test(`${name} whose document cannot be read keeps the focus on the pane's scroller, and scrolls nothing`, async () => {
    const reading = Promise.withResolvers<never>();
    getArtifact.mockImplementation(() => reading.promise);
    const getComment = mockCommentThreadReads([]);
    const { view } = draw();
    const focus = spyOn(HTMLElement.prototype, "focus");
    try {
      await waitFor(() => expect(getArtifact).toHaveBeenCalled());
      expect(view.container.querySelector("[data-inbox-document-loading]")).not.toBeNull();
      act(() => screen.getByTestId("inbox-pane-scroller").focus());
      focus.mockClear();
      await act(async () => {
        reading.reject(new Error("DOCUMENT_UNLOADABLE"));
        await reading.promise.catch(() => {});
      });
      await waitFor(() =>
        expect(view.container.querySelector("[data-inbox-document-loading]")).toBeNull()
      );
      expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
      expect(focus.mock.calls.every(([options]) => options?.preventScroll === true)).toBe(true);
    } finally {
      focus.mockRestore();
      view.unmount();
      getComment.mockRestore();
    }
  });
}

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
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]")).toBeNull();
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});

test("an orphaned anchor falls back to the thread alone, with its quote", async () => {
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
    await tick(0);
    const body = await paneBody();
    expect(body).toHaveAttribute("data-inbox-pane-body", "document");
    expect(body.hasAttribute("data-inbox-pane-fallback")).toBe(true);
    expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
    expect(openPage()).toHaveAttribute("href", "/projects/CORE/documents/spec?comment=comment-1");
    await tick(DOCUMENT_SETTLE_MS * 2);
    expect(runtime.connections).toHaveLength(0);
  } finally {
    realClock();
    view.unmount();
    getComment.mockRestore();
  }
});

test("a comment thread whose document Dispatch is too busy to open shows the thread alone, with its quote", async () => {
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
    await waitFor(() => expect(runtime.callbacks).toHaveLength(1));
    expect((await paneBody()).hasAttribute("data-inbox-pane-fallback")).toBe(false);

    act(() => runtime.callbacks[0]?.onBusy(true));
    const body = await paneBody();
    expect(body.hasAttribute("data-inbox-pane-fallback")).toBe(true);
    expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
    expect(runtime.connections[0]?.destroyed).toBe(true);
  } finally {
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
    await act(async () => {});
    expect(
      screen.getByTestId("inbox-pane").querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)
    ).toBeNull();
    expect(screen.getByTestId("inbox-pane").querySelector("[data-inbox-pane-fallback]")).toBeNull();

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
      seed: (client) => client.setQueryData(["ask-thread", next.id], { ask: next, ...next.thread }),
    }
  );
  try {
    const card = await screen.findByTestId("ask-ask-x");
    await user.click(within(card).getByLabelText("Your answer"));
    await user.paste("JSON");
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    expect((await within(card).findByRole("alert")).textContent).toContain(
      "Dispatch refused this answer."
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

    await user.pointer([
      {
        coords: { clientX: 300, clientY: 200 },
        keys: "[MouseLeft]",
        target: within(nextCard).getByLabelText("Your answer"),
      },
    ]);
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

const shot = new File(["bytes"], "shot.png", { type: "image/png" });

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

test("text typed and not sent in a thread's reply box waits there for the reader's return, and never shows in another thread's", async () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const first = threadRow({ issue: { key: "CORE-1", title: "Fix the thing" }, unread: false });
  const { rerender, view } = renderThread(first, {
    seed: (client) => {
      client.setQueryData(["comment", "comment-1"], {
        comment: rootComment("comment-1", "CORE-1"),
        replies: [],
      });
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
    await user.click(await within(pane).findByRole("textbox", { name: "Reply" }));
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
    const next = within(pane).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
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

const MAY_BE_OLD =
  "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

const CHANGES_READS = [
  {
    key: ["artifact", "artifact-1", "version", 4],
    name: "the text shown",
    recovered: () => versionText(4, "# Spec\n"),
  },
  {
    key: ["artifact", "artifact-v"],
    name: "another document of the request",
    recovered: () => verificationDocument(),
  },
];

const SEND_CHANGES = "Send request for changes";

function reasonOf(control: HTMLElement): string | undefined {
  const id = control.getAttribute("aria-describedby") ?? "";
  const reason = globalThis.document.getElementById(id);
  return reason?.closest(".sr-only") === null ? (reason.textContent ?? "") : undefined;
}

test.each(
  CHANGES_READS.flatMap((read) => [
    {
      ...read,
      broken: refusal,
      how: "can no longer be read",
      why: /can no longer be read|could not be loaded/,
    },
    { ...read, broken: noAnswer, how: "got no answer", why: MAY_BE_OLD },
  ])
)(
  "the Inbox holds Request changes, the send of its written reason and the resend while $name $how, then sends",
  async ({ broken, key, recovered, why }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const answerAsk = answerAskAnswers().mockRejectedValue(new SendStoppedError());
    const client = neverStale();
    const { view } = renderPane({
      ask: { ...twoDocumentApproval(), ...APPROVAL_OPTIONS },
      client,
      seed: seedAwaitingPair,
    });
    const inSight = (words: RegExp | string) =>
      within(heldFoot())
        .queryAllByText(words)
        .filter((reason) => reason.closest(".sr-only") === null);
    try {
      await screen.findByRole("region", { name: "Document version 4" });
      await approveOnceShown();
      await readFor(client, key, () => Promise.reject(broken()));
      const changes = screen.getByRole("button", { name: "Request changes" });
      await user.click(changes);
      act(() => changes.focus());
      await user.keyboard("{Enter}");
      expect(reasonBox()).toBeNull();
      expect(changes).toHaveFocus();
      expect(changes).toHaveAccessibleDescription(why);
      expect(inSight(why)).not.toEqual([]);

      await readFor(client, key, async () => recovered());
      await waitFor(() => expect(changes).not.toHaveAttribute("aria-disabled"));
      await user.click(changes);
      const box = await screen.findByRole("textbox", { name: "Reason (required)" });
      await user.type(box, CHANGES_REASON);
      for (const [sent, name] of [SEND_CHANGES, "Retry"].entries()) {
        const control = () => within(heldFoot()).getByRole("button", { name });
        await readFor(client, key, () => Promise.reject(broken()));
        await user.click(control());
        act(() => box.focus());
        await user.keyboard("{Control>}{Enter}{/Control}");
        expect(answerAsk).toHaveBeenCalledTimes(sent);
        expect(box).toHaveValue(CHANGES_REASON);
        expect(control()).toHaveAccessibleDescription(why);
        expect(inSight(why)).not.toEqual([]);

        await readFor(client, key, async () => recovered());
        await waitFor(() => expect(control()).not.toHaveAttribute("aria-disabled"));
        await user.click(control());
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(sent + 1));
        await within(heldFoot()).findByRole("button", { name: "Retry" });
      }
      expect(answerAsk.mock.calls.map(([, input]) => [input.selected, input.text])).toEqual([
        [["Request changes"], CHANGES_REASON],
        [["Request changes"], CHANGES_REASON],
      ]);
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      answerAsk.mockRestore();
    }
  }
);

const UNREADABLE = /^This document can no longer be read\./;
const UNREADABLE_OTHER = /^A document of this request can no longer be read\./;

function reasonsInSight(words: RegExp): readonly HTMLElement[] {
  return within(heldFoot())
    .queryAllByText(words)
    .filter((reason) => reason.closest(".sr-only") === null);
}

function expectHeldFor(words: RegExp): void {
  for (const name of ["Approve", "Request changes"]) {
    const control = screen.getByRole("button", { name });
    expect(control).toHaveAttribute("aria-disabled", "true");
    expect(control).toHaveAccessibleDescription(words);
  }
  expect(reasonsInSight(words)).toHaveLength(1);
}

test("the Inbox holds Approve and Request changes, with the reason in sight, while Dispatch refuses the text of the version shown", async () => {
  await warmMarkdownRenderer();
  const client = neverStale();
  const { view } = renderPane({
    ask: { ...twoDocumentApproval(), ...APPROVAL_OPTIONS },
    client,
    seed: seedAwaitingPair,
  });
  const shownText = ["artifact", "artifact-1", "version", 4];
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await approveOnceShown();
    await readFor(client, shownText, () => Promise.reject(refusal()));
    expectHeldFor(UNREADABLE);

    await readFor(client, shownText, async () => versionText(4, "# Spec\n"));
    await approveOnceShown();
    expect(reasonsInSight(UNREADABLE)).toEqual([]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("the Inbox holds Approve and Request changes once Dispatch refuses the text of a document that the reader picks, also back on the first one, until that text is read", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const client = neverStale();
  const ask = { ...twoDocumentApproval(), ...APPROVAL_OPTIONS };
  const { rerender, view } = renderPane({
    ask,
    client,
    seed: seedAwaitingPair,
  });
  const pick = (name: RegExp) => user.click(screen.getByRole("tab", { name }));
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await approveOnceShown();
    const pickedText = ["artifact", "artifact-v", "version", 2];
    client.setQueryDefaults(pickedText, { gcTime: 0 });
    client.removeQueries({ queryKey: pickedText });
    defaultGetArtifactVersion.mockRejectedValue(refusal());
    await pick(/verification/);
    await screen.findByText("Could not open that version of the document.");
    expectHeldFor(UNREADABLE_OTHER);
    await user.click(screen.getByRole("button", { name: "Approve" }));

    await pick(/spec/);
    await waitFor(() =>
      expect(screen.queryByText("Could not open that version of the document.")).toBeNull()
    );
    await afterFrameAndTasks();
    rerender({ ...ask });
    expectHeldFor(UNREADABLE_OTHER);
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect(answerAsk).not.toHaveBeenCalled();

    defaultGetArtifactVersion.mockResolvedValue(versionText(2, "# Verification\n"));
    await pick(/verification/);
    await screen.findByRole("region", { name: "Document version 2" });
    await user.click(await approveOnceShown());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("guard: an older version that Dispatch refuses, picked from the list, leaves Approve free for the version still drawn", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const client = neverStale();
  const { view } = renderPane({
    ask: { ...twoDocumentApproval(), ...APPROVAL_OPTIONS },
    client,
    seed: (seeded) => {
      seedAwaitingPair(seeded);
      seeded.setQueryData(["artifact", "artifact-1"], {
        ...phoneSpec("awaiting"),
        versions: [version(3), version(4)],
      });
    },
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await approveOnceShown();
    defaultGetArtifactVersion.mockRejectedValue(refusal());
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    await screen.findByText("Could not open that version of the document.");
    expect(screen.getByRole("region", { name: "Document version 4" })).toBeInTheDocument();
    for (const name of ["Approve", "Request changes"])
      expect(screen.getByRole("button", { name })).not.toHaveAttribute("aria-disabled");
  } finally {
    view.unmount();
    client.clear();
  }
});

test.each(CHANGES_READS)(
  "guard: the Inbox still sends Approve, and holds only Request changes, while $name got no answer",
  async ({ key }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const client = neverStale();
    const { view } = renderPane({
      ask: { ...twoDocumentApproval(), ...APPROVAL_OPTIONS },
      client,
      seed: seedAwaitingPair,
    });
    try {
      await screen.findByRole("region", { name: "Document version 4" });
      await approveOnceShown();
      await readFor(client, key, () => Promise.reject(noAnswer()));
      const approve = await approveOnceShown();
      expect(approve).not.toHaveAccessibleDescription(MAY_BE_OLD);
      const changes = screen.getByRole("button", { name: "Request changes" });
      expect(changes).toHaveAttribute("aria-disabled", "true");
      expect(reasonOf(changes)).toBe(MAY_BE_OLD);
      await user.click(approve);
      expect(answerAsk).toHaveBeenCalledTimes(1);
      expect(answerAsk.mock.calls[0]?.[1]).toMatchObject({ selected: ["Approve"] });
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      answerAsk.mockRestore();
    }
  }
);

const readFor = (
  client: QueryClient,
  queryKey: readonly unknown[],
  queryFn: () => Promise<unknown>
) =>
  act(() => client.fetchQuery({ queryFn, queryKey, retry: false, staleTime: 0 }).catch(() => {}));

async function approveKeptAtReload(
  user: ReturnType<typeof userEvent.setup>,
  answers: ReturnType<typeof answerAskAnswers>
): Promise<{ readonly key: string; readonly kept: Record<string, unknown> }> {
  const client = neverStale();
  const { view } = renderPane({ ask: twoDocumentApproval(), client, seed: seedAwaitingPair });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answers.mock.calls.length).toBe(1));
    const key = answers.mock.calls[0]?.[2].key ?? "";
    return { key, kept: keptWriteOf(key) };
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
  }
}

function cornerRetry(): HTMLElement {
  return within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Retry" });
}

async function loadRequest(client: QueryClient): Promise<void> {
  await readFor(client, inboxQuery().queryKey, async () => [twoDocumentApproval()]);
  await readFor(client, ["artifact", "artifact-1"], async () => phoneSpec("awaiting"));
  await readFor(client, ["artifact", "artifact-1", "version", 4], async () =>
    versionText(4, "# Spec\n")
  );
  await readFor(client, ["artifact", "artifact-v"], async () => verificationDocument());
}

const listVersionFive = (client: QueryClient) =>
  readFor(client, ["artifact", "artifact-1"], async () => ({
    ...phoneSpec("awaiting"),
    versions: [version(4), version(5)],
  }));

async function drawRequestAtFive(client: QueryClient): Promise<void> {
  const { view } = renderPane({
    ask: twoDocumentApproval(undefined, 5),
    client,
    seed: (seeded) => seedAwaitingPair(seeded, 5),
  });
  await screen.findByRole("region", { name: "Document version 5" });
  await approveOnceShown();
  view.unmount();
}

async function refuseTheTextAtFive(client: QueryClient): Promise<void> {
  await listVersionFive(client);
  await readFor(client, ["artifact", "artifact-1", "version", 5], () => Promise.reject(refusal()));
}

test.each([
  {
    breaks: (client: QueryClient) =>
      readFor(client, ["artifact", "artifact-1"], () => Promise.reject(refusal())),
    heals: (client: QueryClient) =>
      readFor(client, ["artifact", "artifact-1"], async () => phoneSpec("awaiting")),
    name: "its document can no longer be read",
    why: "This document can no longer be read. You can approve it once it can be read again.",
  },
  {
    breaks: (client: QueryClient) =>
      readFor(client, ["artifact", "artifact-v"], () => Promise.reject(refusal())),
    heals: (client: QueryClient) =>
      readFor(client, ["artifact", "artifact-v"], async () => verificationDocument()),
    name: "another document of its request can no longer be read",
    why: "A document of this request can no longer be read. You can approve the request once it can be read again.",
  },
  {
    breaks: async (client: QueryClient) => {
      await readFor(client, ["artifact", "artifact-v"], async () =>
        verificationDocument({ versions: [version(1), version(2)] })
      );
      await readFor(client, ["artifact", "artifact-v", "version", 2], () =>
        Promise.reject(refusal())
      );
    },
    heals: (client: QueryClient) =>
      readFor(client, ["artifact", "artifact-v", "version", 2], async () =>
        versionText(2, "# Verification\n")
      ),
    name: "Dispatch refuses the text of another document of its request",
    why: "A document of this request can no longer be read. You can approve the request once it can be read again.",
  },
  {
    breaks: refuseTheTextAtFive,
    heals: (client: QueryClient) =>
      readFor(client, ["artifact", "artifact-1", "version", 5], async () =>
        versionText(5, "# Spec\n")
      ),
    name: "Dispatch refuses the text of its document's newest version",
    why: "This document can no longer be read. You can approve it once it can be read again.",
  },
  {
    breaks: (client: QueryClient) =>
      readFor(client, inboxQuery().queryKey, async () => [twoDocumentApproval(undefined, 5)]),
    heals: drawRequestAtFive,
    name: "its request names a newer version than the pane showed",
    stays: [listVersionFive],
    why: "This request is for a newer version than the text you approved. Open the request in your Inbox to read that version.",
  },
  {
    breaks: async (client: QueryClient) => {
      await act(async () => {
        client.setQueryData(inboxQuery("anyone").queryKey, [twoDocumentApproval(undefined, 5)], {
          updatedAt: Date.now() + 1,
        });
      });
    },
    heals: drawRequestAtFive,
    name: "its request, read last under Assignee everyone, names a newer version than the pane showed",
    why: "This request is for a newer version than the text you approved. Open the request in your Inbox to read that version.",
  },
])(
  "Pending changes holds an Inbox Approve kept through a reload while $name, then sends it under the same key",
  async ({ breaks, heals, stays = [], why }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await approveKeptAtReload(user, answers);
    const { client, writes } = reloadWith(key, kept);
    const corner = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    const expectHeld = async (reason: string) => {
      await user.click(cornerRetry());
      expect(answers.mock.calls.length).toBe(1);
      expect(reasonOf(cornerRetry())).toBe(reason);
    };
    try {
      expect(cornerRetry()).not.toHaveAttribute("aria-disabled");
      await loadRequest(client);
      await breaks(client);
      await expectHeld(why);
      for (const stay of stays) {
        await stay(client);
        await expectHeld(why);
      }

      await heals(client);
      await user.click(cornerRetry());
      await waitFor(() => expect(answers.mock.calls.length).toBe(2));
      expect(answers.mock.calls[1]?.[2].key).toBe(key);
    } finally {
      act(() => writes.clear());
      corner.unmount();
      client.clear();
      answers.mockRestore();
    }
  }
);

test.each([
  { fails: false, name: "has not drawn version 5 yet" },
  { fails: true, name: "cannot draw version 5" },
  {
    fails: true,
    first: approvalAsk(undefined, {
      approval: {
        artifact_id: "artifact-a",
        documents: null,
        name: "other.md",
        requested_version: 5,
        version: 5,
      },
      id: "ask-other",
      question: "Approve other.md (version 5)?",
    }),
    name: "cannot draw version 5, opened after a request whose own version 5 was drawn",
  },
])(
  "Pending changes holds a kept Inbox Approve of version 4 while the pane $name, and after that pane has closed",
  async ({ fails, first }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await approveKeptAtReload(user, answers);
    const { client, writes } = reloadWith(key, kept);
    await loadRequest(client);
    const ask = twoDocumentApproval(undefined, 5);
    await readFor(client, inboxQuery().queryKey, async () => [ask]);
    const corner = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    const drawn = Promise.withResolvers<void>();
    let opened = first === undefined;
    const { rerender, view } = renderPane({
      ask: first ?? ask,
      client,
      createEditor:
        (inner) =>
        async (...args) => {
          if (!opened) return inner(...args);
          await drawn.promise;
          throw new Error("no such block");
        },
      seed: (seeded) => {
        seedAwaitingPair(seeded, 5);
        seedDocument(
          seeded,
          document({ id: "artifact-a", name: "other.md", versions: [version(5)] }),
          { 5: "# Other\n" }
        );
      },
    });
    const expectHeld = async () => {
      await user.click(cornerRetry());
      expect(answers.mock.calls.length).toBe(1);
      expect(reasonOf(cornerRetry())).toBe(
        "This request is for a newer version than the text you approved. Open the request in your Inbox to read that version."
      );
    };
    try {
      await screen.findByRole("region", { name: "Document version 5" });
      if (first !== undefined) {
        await approveOnceShown();
        opened = true;
        rerender(ask);
      }
      if (fails) {
        await act(async () => drawn.resolve());
        await screen.findByText("This version could not be rendered: no such block");
      }
      await expectHeld();

      view.unmount();
      await expectHeld();
    } finally {
      act(() => writes.clear());
      view.unmount();
      corner.unmount();
      client.clear();
      answers.mockRestore();
    }
  }
);

test("an Inbox Approve kept through a reload is held in Pending changes while its open pane could not load the text, and is sent once the pane has closed", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await approveKeptAtReload(user, answers);
  const { client, writes } = reloadWith(key, kept);
  const corner = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  expect(cornerRetry()).not.toHaveAttribute("aria-disabled");
  defaultGetArtifactVersion.mockRejectedValue(noAnswer());
  const { view } = renderPane({
    ask: twoDocumentApproval(),
    client,
    seed: (seeded) => {
      seedAwaitingPair(seeded);
      seeded.removeQueries({ queryKey: ["artifact", "artifact-1", "version", 4] });
    },
  });
  try {
    await waitFor(() =>
      expect(reasonOf(cornerRetry())).toBe(
        "The text of this request could not be loaded. You can approve it once it is shown here."
      )
    );
    await user.click(cornerRetry());
    expect(answers.mock.calls.length).toBe(1);

    view.unmount();
    await waitFor(() => expect(cornerRetry()).not.toHaveAttribute("aria-disabled"));
    await user.click(cornerRetry());
    await waitFor(() => expect(answers.mock.calls.length).toBe(2));
    expect(answers.mock.calls[1]?.[2].key).toBe(key);
  } finally {
    act(() => writes.clear());
    view.unmount();
    corner.unmount();
    client.clear();
    answers.mockRestore();
  }
});

test.each([
  { does: "is sent again by itself", named: 4 },
  { does: "stops, and says why, instead of being sent again by itself", named: 5 },
])(
  "after a reload, a recent Inbox Approve of version 4 $does while its request names version $named",
  async ({ named }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await approveKeptAtReload(user, answers);
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
    const client = signedInClient();
    const writes = writesOf(client);
    await loadRequest(client);
    await listVersionFive(client);
    await readFor(client, inboxQuery().queryKey, async () => [
      twoDocumentApproval(undefined, named),
    ]);
    const corner = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      act(() => writes.resume("alice"));
      if (named === 4) {
        await waitFor(() => expect(answers.mock.calls.length).toBe(2));
        expect(answers.mock.calls[1]?.[2].key).toBe(key);
        return;
      }
      await waitFor(() => expect(writes.rows()[0]?.status).toBe("refused"));
      expect(answers.mock.calls.length).toBe(1);
      expect(reasonOf(cornerRetry())).toBe(
        "This request is for a newer version than the text you approved. Open the request in your Inbox to read that version."
      );
    } finally {
      act(() => writes.clear());
      corner.unmount();
      client.clear();
      answers.mockRestore();
    }
  }
);

test("an Inbox Approve is kept as a plain write beside the reads it covers", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  try {
    const { kept } = await approveKeptAtReload(user, answers);
    expect([kept.kind, kept.detail, kept.subject, kept.reviewScope]).toEqual([
      "write",
      null,
      "approval:ask-a",
      {
        others: [
          ["artifact", "artifact-v"],
          ["artifact", "artifact-1", "version", 4],
        ],
        read: ["artifact", "artifact-1"],
        requested: { artifactId: "artifact-1", version: 4 },
      },
    ]);
  } finally {
    answers.mockRestore();
  }
});

test("guard: the Retry of an Inbox Approve kept through a reload is sent from its pane and from Pending changes while its documents may only be old, also where the pane shows a version that came later", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await approveKeptAtReload(user, answers);
  const sends = async (retry: () => HTMLElement, count: number) => {
    await user.click(retry());
    await waitFor(() => expect(answers.mock.calls.length).toBe(count));
    expect(answers.mock.calls[count - 1]?.[2].key).toBe(key);
  };
  const { client, writes } = reloadWith(key, kept);
  const corner = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    await loadRequest(client);
    await readFor(client, ["artifact", "artifact-1"], () => Promise.reject(noAnswer()));
    await readFor(client, ["artifact", "artifact-v"], () => Promise.reject(noAnswer()));
    await sends(cornerRetry, 2);
  } finally {
    act(() => writes.clear());
    corner.unmount();
    client.clear();
  }

  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000 })
  );
  const later = neverStale();
  later.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  writesOf(later).resume("alice");
  const { view } = renderPane({
    ask: twoDocumentApproval(undefined, 5),
    client: later,
    seed: (seeded) => seedAwaitingPair(seeded, 5),
  });
  try {
    await screen.findByRole("region", { name: "Document version 5" });
    await sends(() => screen.getByRole("button", { name: "Retry" }), 3);
  } finally {
    act(() => writesOf(later).clear());
    view.unmount();
    later.clear();
    answers.mockRestore();
  }
});

test("guard: Pending changes still retries a request's answer, which names the revision it answers, while its document can no longer be read", async () => {
  const user = userEvent.setup();
  const ask = twoDocumentApproval();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: `Answer to “${ask.question}”`,
    request: answerAskRequest(ask.id, answerAskInput(ask, ["Approve"], "")),
    subject: `answer:${ask.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  const view = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    await act(() =>
      client
        .fetchQuery({
          queryFn: () => Promise.reject(refusal()),
          queryKey: ["artifact", "artifact-1"],
          retry: false,
        })
        .catch(() => {})
    );
    await user.click(
      within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk.mock.calls.length).toBe(2));
    expect(answerAsk.mock.calls[1]?.slice(0, 2)).toEqual([
      ask.id,
      { expected_edited_at: "2026-10-02T09:00:00Z", selected: ["Approve"] },
    ]);
  } finally {
    act(() => writes.clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});
