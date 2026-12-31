import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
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
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { pickIn } from "../../__tests__/issue-picks";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import {
  answerArtifactReviews,
  answerAskAnswers,
  answerAskHandOns,
  answerAskSnoozes,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { ApiError, answerAskRequest, api } from "../../api/client";
import { inboxQuery, issueDocumentAsksQuery, myAsksKey, myInboxKey } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Agent,
  Anchor,
  Artifact,
  ArtifactVersionContent,
  ArtifactVersionText,
  Ask,
  AskAnchorArtifact,
  AskSnooze,
  Comment,
  DisplayTree,
  InboxRow,
  IssueDetails,
  Message,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
  Version,
} from "../../api/types";
import { ApprovalChip } from "../doc/ApprovalChip";
import { CHANGED_BLOCK_CLASS, type ChangeBaseline, changeMarksAgainst } from "../doc/change-marks";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { agentRow, plannerAgentRow } from "../threads/replies-fixture";
import { SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { writesOf } from "../writes/write-store";
import { AskAssignWritesProvider } from "./AssignToMe";
import { answerAskInput } from "./answer-ask";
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
import { ReadingPaneHead } from "./ReadingPaneHead";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();
installInboxIssueAskReads("CORE-1");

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
  getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("no document seeded")
  );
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
    <ReadingViewSlotsContext
      value={{ closeMenu: () => {}, holdPanels: () => () => {}, mark, menu }}
    >
      {children}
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
                <ReadingPaneHead
                  artifact={artifact}
                  ask={ask}
                  onAnswered={onAnswered}
                  onNextChange={undefined}
                  onSkipToAnswer={undefined}
                  sectionBlockId={undefined}
                  text="drawn"
                  viewer="alice"
                />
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
    seed: (client) => seedDocument(client, document()),
  });

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    expect(opened).toEqual(["artifact-1"]);
    runtime.sync();
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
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

test("on a phone Approve keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  answerAskAnswers().mockResolvedValue({} as Ask);
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const stopFixup = emulateChromiumFocusFixup();
  const { menu, view } = renderPhonePane({
    ask: approvalAsk(),
    seed: (client) => seedPhoneSpec(client, "awaiting"),
  });
  try {
    await within(approvalItem()).findByRole("button", { name: "Awaiting approval" });
    const approve = within(menu).getByRole("button", { name: "Approve" });
    act(() => approve.focus());
    getArtifact.mockRejectedValue(noAnswer());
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
    screen.getByText("Could not load this document version.");
  } finally {
    view.unmount();
  }
});

test("an approval whose document Dispatch then refuses sends nothing by Approve or Request changes, and says why in sight, until the document can be read again", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const review = answerArtifactReviews();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const { view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  const readDocument = () =>
    act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", "artifact-1"] }));
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    getArtifact.mockRejectedValue(refusal());
    await readDocument();
    expect(screen.queryByRole("region", { name: "Document version 4" })).toBeNull();
    for (const [name, why] of [
      ["Approve", /This document can no longer be read\. You can approve it/],
      ["Request changes", /This document can no longer be read\. You can review it/],
    ] as const) {
      const button = screen.getByRole("button", { name });
      expect(screen.getByText(why).closest(".sr-only")).toBeNull();
      expect(button).toHaveAccessibleDescription(why);
      await user.click(button);
      act(() => button.focus());
      await user.keyboard("{Enter}");
      expect(button).toHaveFocus();
    }
    expect(screen.queryByRole("dialog")).toBeNull();
    expect([answerAsk.mock.calls, review.mock.calls]).toEqual([[], []]);

    getArtifact.mockResolvedValue(phoneSpec("awaiting"));
    await readDocument();
    expect(screen.queryByText(/can no longer be read/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    review.mockRestore();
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
    getArtifact.mockRejectedValue(error());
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
  getArtifact.mockRejectedValue(refusal());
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
  getArtifact.mockRejectedValue(noAnswer());
  defaultGetArtifactVersion.mockResolvedValue(versionText(4, "# Spec\n"));
  const client = neverStale();
  const { view } = renderPane({ ask: approvalAsk(), client, inMain: true });
  try {
    const alert = (await screen.findByText("Could not load spec.md.")).closest("[role=alert]");
    const retry = within(alert as HTMLElement).getByRole("button", { name: "Retry" });
    const again = Promise.withResolvers<Artifact>();
    getArtifact.mockClear();
    getArtifact.mockReturnValue(again.promise);
    await pressHeld(user, retry, { name: "Retry", sent: () => getArtifact.mock.calls.length });
    await act(async () => again.resolve(phoneSpec("awaiting")));
    await screen.findByRole("region", { name: "Document version 4" });
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(globalThis.document.activeElement).toHaveAccessibleName("Question body");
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

function twoDocumentApprovalWithGate(): InboxRow {
  return {
    ...twoDocumentApproval(),
    approval_gate: [
      {
        approval: { carries_version: null, latest_version: 2, state: "awaiting" },
        artifact_id: "artifact-v",
        step: "criteria",
      },
    ],
  };
}

test.each([
  {
    ask: approvalAsk(),
    lands: "Question body",
    name: "spec.md",
    reason: "This document can no longer be read. You can approve it once it can be read again.",
    refused: phoneSpec("awaiting"),
    seed: (client: QueryClient) => seedPhoneSpec(client, "awaiting"),
    text: false,
  },
  {
    ask: twoDocumentApprovalWithGate(),
    lands: "Question body",
    name: "verification.md",
    reason:
      "A document of this request can no longer be read. You can approve the request once it can be read again.",
    refused: verificationDocument({
      approval: { ask_id: "ask-1", carries_version: null, latest_version: 2, state: "awaiting" },
      versions: [version(1), version(2)],
    }),
    seed: seedTwoDocuments,
    text: true,
  },
])(
  "an approval whose $name Dispatch refuses draws an error with Retry, which brings back the document and a live Approve and keeps the focus in the pane",
  async ({ ask, lands, reason, refused, seed, text }) => {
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
      const gate = screen.queryByRole("list", { name: "Approvals" });
      if (text) {
        expect(gate).toHaveTextContent("Verification");
        expect(screen.getByTestId("pane-approval-question")).toHaveTextContent("verification.md");
        getArtifact.mockRejectedValue(noAnswer());
        await act(() =>
          client.refetchQueries({ exact: true, queryKey: ["artifact", "artifact-v"] })
        );
        const documents = screen.getByRole("list", { name: "Documents of this request" });
        expect(within(documents).getByText(/Awaiting approval/)).toBeInTheDocument();
      }
      getArtifact.mockRejectedValue(refusal());
      if (text) {
        await readFor(client, ["artifacts", "CORE-1", "verification-md"], () =>
          Promise.reject(refusal())
        );
        await waitFor(() => expect(gate).not.toBeInTheDocument());
        expect(screen.getByTestId("pane-approval-question")).toHaveTextContent(
          "Approve spec.md (version 4) and a document?"
        );
        expect(screen.queryByText(/verification\.md/)).toBeNull();
      } else {
        await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", refused.id] }));
      }
      expect(drawn()).toBe(text);
      const pane = screen.getByRole("region", { name: "Question body" });
      const alert = within(pane).getByText("Could not load a document.").closest("[role=alert]");
      const retry = within(alert as HTMLElement).getByRole("button", { name: "Retry" });
      const approve = screen.getByRole("button", { name: "Approve" });
      expect(approve).toHaveAccessibleDescription(reason);
      await user.click(approve);
      expect(answerAsk).not.toHaveBeenCalled();

      const again = Promise.withResolvers<Artifact>();
      getArtifact.mockClear();
      getArtifact.mockReturnValue(again.promise);
      await pressHeld(user, retry, {
        name: "Retry",
        sent: () => getArtifact.mock.calls.length,
      });
      expect(getArtifact).toHaveBeenCalledWith(refused.id);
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

test("an approval with a cold refusal on another issue's document keeps its readable lead and a held Approve", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const base = twoDocumentApprovalWithGate();
  const secondary = {
    address: { issue_key: "CORE-2", slug: "verification-md" },
    artifact_id: "artifact-v",
    name: "verification.md",
    requested_version: 1,
    version: 2,
  };
  const ask: InboxRow = {
    ...base,
    approval: {
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
        secondary,
      ],
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
  };
  await readFor(client, ["artifacts", "CORE-2", "verification-md"], () =>
    Promise.reject(refusal())
  );
  expect(client.getQueryData(["artifact", "artifact-v"])).toBeUndefined();
  const secondaryRead = Promise.withResolvers<Artifact>();
  getArtifact.mockImplementation((id) =>
    id === "artifact-v" ? secondaryRead.promise : Promise.resolve(phoneSpec("awaiting"))
  );
  const { view } = renderPane({
    ask,
    client,
    inMain: true,
    seed: (cache) => seedPhoneSpec(cache, "awaiting"),
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    expect(screen.getByTestId("pane-approval-question")).toHaveTextContent(
      "Approve spec.md (version 4) and a document?"
    );
    expect(screen.queryByRole("list", { name: "Approvals" })).toBeNull();
    expect(screen.queryByText(/verification\.md/)).toBeNull();
    const approve = screen.getByRole("button", { name: "Approve" });
    expect(approve).toHaveAccessibleDescription(
      "A document of this request can no longer be read. You can approve the request once it can be read again."
    );
    await user.click(approve);
    expect(answerAsk).not.toHaveBeenCalled();

    await act(async () =>
      secondaryRead.resolve(
        verificationDocument({
          approval: { carries_version: null, latest_version: 2, state: "awaiting" },
          issue_key: "CORE-2",
          ref_key: "CORE-2/verification-md",
          versions: [version(2)],
        })
      )
    );
    expect(await screen.findByRole("list", { name: "Approvals" })).toHaveTextContent(
      "Verification"
    );
    expect(screen.getByTestId("pane-approval-question")).toHaveTextContent("verification.md");
    await user.click(await approveOnceShown());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

const HELD = {
  loading:
    /^This request is for a newer version than the text shown here\. That version is loading now, and you can approve/,
  notRefreshed: /^This request is for a newer version than the text shown here, which could not/,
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
  expect(screen.getByText(HELD[reason]).closest(".sr-only") !== null).toBe(
    reason.startsWith("text")
  );
}

async function expectNoReviewDialog(why: string): Promise<void> {
  const open = screen.getByRole("button", { name: "Request changes" });
  await userEvent.setup().click(open);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(open).toHaveAccessibleDescription(why);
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
    seed: seedTwoDocuments,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    const document = Promise.withResolvers<Artifact>();
    getArtifact.mockReturnValue(document.promise);
    act(() => void client.invalidateQueries({ exact: true, queryKey: ["artifact", "artifact-1"] }));
    rerender(twoDocumentApproval(undefined, 5));
    screen.getByRole("region", { name: "Document version 4" });
    await expectApproveHeld(answerAsk, "loading");

    await act(async () =>
      document.resolve({ ...phoneSpec("awaiting"), versions: [version(4), version(5)] })
    );
    await screen.findByText("Loading version…");
    await expectApproveHeld(answerAsk, "textLoading");
    expect(getArtifact).toHaveBeenCalledTimes(1);

    rerender({ ...twoDocumentApproval(undefined, 5), id: "ask-9" });
    await act(async () => undefined);
    rerender(twoDocumentApproval(undefined, 5));
    await screen.findByText("Loading version…");
    await expectApproveHeld(answerAsk, "textLoading");

    await act(async () => text.reject(noAnswer()));
    await screen.findByText("Could not load this document version.");
    await expectApproveHeld(answerAsk, "textFailed");

    defaultGetArtifactVersion.mockResolvedValue(versionText(5, "# Spec\n"));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByRole("region", { name: "Document version 5" });
    const approve = screen.getByRole("button", { name: "Approve" });
    expect(approve).not.toHaveAccessibleDescription();
    await user.click(approve);
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval opened for the first time sends nothing until its text is there, and opened again sends at once", async () => {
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
    const approve = screen.getByRole("button", { name: "Approve" });
    expect(approve).not.toHaveAttribute("aria-disabled");
    await user.click(approve);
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
    ask: approvalAsk(),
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
    await expectNoReviewDialog(
      "You can request changes once the text of this request is shown here. It is still loading."
    );

    await act(async () => drawn.resolve());
    await screen.findByText("This version could not be rendered: no such block");
    await expectApproveHeld(answerAsk, "textFailed");
    await expectNoReviewDialog(
      "You can request changes once the text of this request is shown here. It could not be loaded."
    );
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("Request changes sends nothing while the request names a newer version than the pane draws, also from its open dialog", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const review = answerArtifactReviews().mockImplementation(() => new Promise<never>(() => {}));
  defaultGetArtifactVersion.mockImplementation(async (_id: string, number: number) =>
    versionText(number, "# Spec\n")
  );
  const newer = Promise.withResolvers<Artifact>();
  getArtifact.mockReturnValue(newer.promise);
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  const words =
    "This request is for a newer version than the text shown here. That version is loading now, and you can review it once it is shown here.";
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    const open = screen.getByRole("button", { name: "Request changes" });
    await user.click(open);
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.type(within(dialog).getByRole("textbox"), "Name the rollback step.");
    const base = approvalAsk();
    if (base.approval === undefined) throw new Error("the ask carries no approval");
    rerender({ ...base, approval: { ...base.approval, requested_version: 5, version: 5 } });

    const send = within(dialog).getByRole("button", { name: "Request changes" });
    expect(send).toHaveAccessibleDescription(words);
    await user.click(send);
    expect(review).not.toHaveBeenCalled();
    expect(open).toHaveAccessibleDescription(words);

    await act(async () =>
      newer.resolve({ ...phoneSpec("awaiting"), versions: [version(4), version(5)] })
    );
    await screen.findByRole("region", { name: "Document version 5" });
    await user.click(send);
    expect(review).toHaveBeenCalledTimes(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    review.mockRestore();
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
    await screen.findByText("Could not load this document version.");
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
    seed: seedTwoDocuments,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    expect(getArtifact).not.toHaveBeenCalled();
    const asked = Promise.withResolvers<Artifact>();
    getArtifact.mockReturnValue(asked.promise);
    rerender(twoDocumentApproval(undefined, 5));
    await expectApproveHeld(answerAsk, "loading");
    rerender(twoDocumentApproval(undefined, 5));
    await act(async () => undefined);
    expect(getArtifact.mock.calls.map(([id]) => id)).toEqual(["artifact-1"]);

    await act(async () => asked.reject(noAnswer()));
    await screen.findByText(/^Could not refresh this document\./);
    await expectApproveHeld(answerAsk, "notRefreshed");
    rerender(twoDocumentApproval(undefined, 5));
    await act(async () => undefined);
    expect(getArtifact).toHaveBeenCalledTimes(1);

    getArtifact.mockResolvedValue({
      ...phoneSpec("awaiting"),
      versions: [version(4), version(5)],
    });
    defaultGetArtifactVersion.mockResolvedValue(versionText(5, "# Spec\n"));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findByRole("region", { name: "Document version 5" });
    await user.click(screen.getByRole("button", { name: "Approve" }));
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
    seed: seedTwoDocuments,
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    const noMore = new Promise<never>(() => undefined);
    getArtifact.mockImplementation(() =>
      getArtifact.mock.calls.length > 20 ? noMore : Promise.resolve(phoneSpec("awaiting"))
    );
    for (let draw = 0; draw < 4; draw += 1) {
      rerender(twoDocumentApproval(undefined, 5));
      await afterFrameAndTasks();
    }
    expect(getArtifact).toHaveBeenCalledTimes(1);
    await expectApproveHeld(answerAsk, "loading");
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    answerAsk.mockRestore();
  }
});

test("an approval whose compared older version Dispatch then refuses draws the text with no change marked", async () => {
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
    await screen.findByRole("region", { name: "Document version 4" });
    await waitFor(() => expect(screen.queryByRole("button", { name: "Next change" })).toBeNull());
  } finally {
    view.unmount();
  }
});

test("an approval of two documents whose spec stays approved draws Approve", async () => {
  await warmMarkdownRenderer();
  const { view } = renderPane({ ask: twoDocumentApproval(), seed: seedTwoDocuments });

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
    await userEvent.setup().click(await approveOnceShown());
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
  }
});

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
    const block = await screen.findByTestId("pane-approval-question");
    expect(block).toHaveTextContent("Approve spec.md at version 4?");
    const drawn = await screen.findByLabelText("Document version 4");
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

test("an approval draws the replies on its ask from the row's own thread, with its reply box and no read of its own", async () => {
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
    const question = await screen.findByTestId("pane-approval-question");
    const thread = await screen.findByTestId("thread-ask-a");
    expect(await within(thread).findByText(PERSON_REPLY)).toBeDefined();
    expect(await within(thread).findByText(AGENT_REPLY)).toBeDefined();
    expect(within(thread).getByRole("textbox", { name: "Reply" })).toBeDefined();
    expect(within(thread).getByRole("button", { name: "Reply" })).toBeDefined();
    expect(
      question.compareDocumentPosition(thread) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeGreaterThan(0);
    const drawn = await screen.findByLabelText("Document version 4");
    expect(
      thread.compareDocumentPosition(drawn) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeGreaterThan(0);
    expect(screen.getByTestId("inbox-pane-scroller").contains(thread)).toBe(true);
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
    expect(screen.queryByText("Could not load this document version.")).toBeNull();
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
  const held = Promise.withResolvers<AskSnooze>();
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

function openPage(): HTMLElement {
  return within(screen.getByTestId("inbox-pane")).getByRole("link", { name: "Open page" });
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
    expect(opened).toEqual([]);
    expect(screen.queryByText(/Rebuild from the latest version/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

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
    expect(screen.getByRole("link", { name: "Open page" })).toBeDefined();
    expect(
      screen.queryByText(/Upload markdown to replace and repair this document/)
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/Rebuild from the latest version/)).not.toBeInTheDocument();
    expect(screen.queryByText(/This document is outside the Proof schema/)).not.toBeInTheDocument();
    expect(opened).toEqual([]);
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
            <ReadingPane
              onAnswered={() => {}}
              row={{ kind: "thread", thread: row }}
              viewer="alice"
            />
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

const MAY_BE_OLD =
  "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.";

const REVIEW_READ_FAILURES = [
  {
    error: noAnswer,
    key: ["artifact", "artifact-1", "version", 4],
    name: "the text shown got no answer",
    recovered: () => versionText(4, "# Spec\n"),
    why: MAY_BE_OLD,
  },
  {
    error: refusal,
    key: ["artifact", "artifact-1", "version", 4],
    name: "the text shown can no longer be read",
    recovered: () => versionText(4, "# Spec\n"),
    why: REFUSED_DOCUMENT,
  },
  {
    error: noAnswer,
    key: ["artifact", "artifact-v"],
    name: "another document of the request got no answer",
    recovered: () => verificationDocument(),
    why: MAY_BE_OLD,
  },
  {
    error: refusal,
    key: ["artifact", "artifact-v"],
    name: "another document of the request can no longer be read",
    recovered: () => verificationDocument(),
    why: REFUSED_DOCUMENT,
  },
];

const CHANGE_REQUEST = { reason: "Name the rollback step.", state: "changes_requested" };

function reasonOf(control: HTMLElement): string | undefined {
  const id = control.getAttribute("aria-describedby") ?? "";
  const reason = globalThis.document.getElementById(id);
  return reason?.closest(".sr-only") === null ? (reason.textContent ?? "") : undefined;
}

test.each(REVIEW_READ_FAILURES)(
  "the Inbox holds Request changes, its open dialog and the dialog's resend while $name, then sends",
  async ({ error, key, recovered, why }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
    const client = neverStale();
    const { view } = renderPane({ ask: twoDocumentApproval(), client, seed: seedTwoDocuments });
    const read = (queryFn: () => Promise<unknown>) =>
      act(() =>
        client.fetchQuery({ queryFn, queryKey: key, retry: false, staleTime: 0 }).catch(() => {})
      );
    const dialogOpen = () => screen.queryByRole("dialog", { name: "Request changes" }) !== null;
    try {
      await screen.findByRole("region", { name: "Document version 4" });
      const open = screen.getByRole("button", { name: "Request changes" });
      await read(() => Promise.reject(error()));
      await user.click(open);
      expect(dialogOpen()).toBe(false);
      act(() => open.focus());
      await user.keyboard("{Enter}");
      expect(dialogOpen()).toBe(false);
      expect(globalThis.document.activeElement === open).toBe(true);
      expect(reasonOf(open)).toBe(why);

      await read(async () => recovered());
      await user.click(open);
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
      const box = dialog.getByRole("textbox") as HTMLTextAreaElement;
      await user.type(box, CHANGE_REQUEST.reason);
      const send = dialog.getByRole("button", { name: "Request changes" });
      for (const sent of [0, 1]) {
        await read(() => Promise.reject(error()));
        await user.click(send);
        act(() => box.focus());
        await user.keyboard("{Control>}{Enter}{/Control}");
        expect(review.mock.calls.length).toBe(sent);
        expect(box.value).toBe(CHANGE_REQUEST.reason);
        expect(reasonOf(send)).toBe(why);

        await read(async () => recovered());
        await user.click(send);
        await waitFor(() => expect(review.mock.calls.length).toBe(sent + 1));
        await waitFor(() => expect(writesOf(client).rows().at(-1)?.status).toBe("refused"));
      }
      expect(review.mock.calls.map((call) => call.slice(0, 2))).toEqual([
        ["artifact-1", CHANGE_REQUEST],
        ["artifact-1", CHANGE_REQUEST],
      ]);
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      review.mockRestore();
    }
  }
);

test.each(REVIEW_READ_FAILURES)(
  "the Inbox holds a Request changes dialog that was open before $name",
  async ({ error, key, why }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
    const client = neverStale();
    const { view } = renderPane({ ask: twoDocumentApproval(), client, seed: seedTwoDocuments });
    try {
      await screen.findByRole("region", { name: "Document version 4" });
      await user.click(screen.getByRole("button", { name: "Request changes" }));
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
      const box = dialog.getByRole("textbox");
      await user.type(box, CHANGE_REQUEST.reason);
      await act(() =>
        client
          .fetchQuery({
            queryFn: () => Promise.reject(error()),
            queryKey: key,
            retry: false,
            staleTime: 0,
          })
          .catch(() => {})
      );
      const send = dialog.getByRole("button", { name: "Request changes" });
      await user.click(send);
      act(() => box.focus());
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(review.mock.calls.length).toBe(0);
      expect(reasonOf(send)).toBe(why);
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      review.mockRestore();
    }
  }
);

test.each([
  {
    line: "Could not load verification.md.",
    name: "never loaded",
    seed: (client: QueryClient) => seedPhoneSpec(client, "awaiting"),
  },
  {
    line: "Could not refresh a document of this request. Showing what was last loaded.",
    name: "got no answer",
    seed: seedTwoDocuments,
  },
])(
  "the Inbox holds Request changes while another document $name, and the pane's Retry releases it",
  async ({ line, seed }) => {
    await warmMarkdownRenderer();
    const user = userEvent.setup();
    getArtifact.mockRejectedValue(noAnswer());
    const client = neverStale();
    const { view } = renderPane({ ask: twoDocumentApproval(), client, seed });
    const dialogOpen = () => screen.queryByRole("dialog", { name: "Request changes" }) !== null;
    try {
      await screen.findByRole("region", { name: "Document version 4" });
      await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", "artifact-v"] }));
      const open = screen.getByRole("button", { name: "Request changes" });
      await user.click(open);
      expect(dialogOpen()).toBe(false);
      expect(reasonOf(open)).toBe(MAY_BE_OLD);

      getArtifact.mockResolvedValue(verificationDocument());
      const alert = screen.getByText(line).closest("[role=alert]") as HTMLElement;
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(screen.queryByText(line) === null).toBe(true));
      await user.click(open);
      expect(dialogOpen()).toBe(true);
    } finally {
      view.unmount();
      client.clear();
    }
  }
);

test("Pending changes holds a stopped change request while the Inbox shows an older version than its request names", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
  defaultGetArtifactVersion.mockImplementation(async (_id: string, number: number) =>
    versionText(number, "# Spec\n")
  );
  const newer = Promise.withResolvers<Artifact>();
  getArtifact.mockReturnValue(newer.promise);
  const client = neverStale();
  const { rerender, view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  const corner = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
    await user.type(dialog.getByRole("textbox"), CHANGE_REQUEST.reason);
    await user.click(dialog.getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(writesOf(client).rows()[0]?.status).toBe("refused"));
    await user.click(dialog.getByRole("button", { name: "Cancel" }));
    const base = approvalAsk();
    if (base.approval === undefined) throw new Error("the ask carries no approval");
    rerender({ ...base, approval: { ...base.approval, requested_version: 5, version: 5 } });

    const retry = within(corner.container).getByRole("button", { name: "Retry" });
    await user.click(retry);
    expect(review.mock.calls.length).toBe(1);
    expect(reasonOf(retry)).toBe(
      "This request is for a newer version than the text shown here. That version is loading now, and you can review it once it is shown here."
    );

    await act(() =>
      client
        .fetchQuery({
          queryFn: () => Promise.reject(noAnswer()),
          queryKey: ["artifact", "artifact-1", "version", 4],
          retry: false,
          staleTime: 0,
        })
        .catch(() => {})
    );
    expect(reasonOf(retry)).toBe(MAY_BE_OLD);

    await act(async () =>
      newer.resolve({ ...phoneSpec("awaiting"), versions: [version(4), version(5)] })
    );
    await screen.findByRole("region", { name: "Document version 5" });
    await user.click(within(corner.container).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(review.mock.calls.length).toBe(2));
    expect(review.mock.calls[1]?.slice(0, 2)).toEqual(["artifact-1", CHANGE_REQUEST]);
  } finally {
    act(() => writesOf(client).clear());
    corner.unmount();
    view.unmount();
    client.clear();
    review.mockRestore();
  }
});

test("Pending changes holds a change request made in the Inbox until all it covers loads after a reload, also beside the document's own chip", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
  const notLoaded =
    "What this review covers has not loaded here yet. Open the page where you made it, and you can retry once it loads.";
  const text = ["artifact", "artifact-1", "version", 4];
  const inbox = neverStale();
  const { view } = renderPane({
    ask: twoDocumentApproval(),
    client: inbox,
    seed: seedTwoDocuments,
  });
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
    await user.type(dialog.getByRole("textbox"), CHANGE_REQUEST.reason);
    await user.click(dialog.getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(writesOf(inbox).rows()[0]?.status).toBe("refused"));
    key = review.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    act(() => writesOf(inbox).clear());
    view.unmount();
    inbox.clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const own = ["artifact-ref", "CORE/spec"];
  const spec = phoneSpec("awaiting");
  const tree = (chip: boolean) => (
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
      <div data-testid="own-page">
        {chip ? <ApprovalChip artifact={spec} read={own} variant="header" /> : null}
      </div>
    </QueryClientProvider>
  );
  const after = render(tree(false));
  const retryIn = (place: string) =>
    within(screen.getByTestId(place)).getByRole("button", { name: "Retry" });
  const expectHeld = async (...places: string[]) => {
    for (const place of places) await user.click(retryIn(place));
    expect(review.mock.calls.length).toBe(1);
    expect(reasonOf(retryIn("pending-writes"))).toBe(notLoaded);
  };
  const loaded = (queryKey: readonly unknown[], data: unknown) =>
    act(async () => {
      client.setQueryData(queryKey, data);
    });
  try {
    await expectHeld("pending-writes");
    expect([kept.kind, kept.detail, kept.reviewScope]).toEqual([
      "write",
      null,
      {
        others: [["artifact", "artifact-v"], text],
        read: ["artifact", "artifact-1"],
        requested: { artifactId: "artifact-1", version: 4 },
      },
    ]);

    await loaded(own, spec);
    after.rerender(tree(true));
    await expectHeld("pending-writes", "own-page");
    expect(
      within(screen.getByTestId("own-page"))
        .queryAllByText(notLoaded)
        .some((line) => line.closest(".sr-only") === null)
    ).toBe(true);
    const amended = keptWriteOf(key);
    expect([amended.kind, amended.detail, amended.reviewScope]).toEqual([
      "write",
      null,
      {
        others: [["artifact", "artifact-v"], text],
        read: own,
        requested: { artifactId: "artifact-1", version: 4 },
      },
    ]);
    const again = reloadWith(key, amended);
    try {
      const refusalNow = () => again.writes.retryRefusal(again.writes.rows()[0]?.id ?? 0);
      again.client.setQueryData(["artifact", "artifact-1"], spec);
      again.client.setQueryData(text, versionText(4, "# Spec\n"));
      again.client.setQueryData(["artifact", "artifact-v"], verificationDocument());
      expect(refusalNow()).toBe(notLoaded);
      again.client.setQueryData(own, spec);
      expect(refusalNow()).toBeNull();
    } finally {
      again.writes.clear();
      again.client.clear();
    }

    after.rerender(tree(false));
    await loaded(["artifact", "artifact-1"], spec);
    await loaded(text, versionText(4, "# Spec\n"));
    await expectHeld("pending-writes");

    await loaded(["artifact", "artifact-v"], verificationDocument());
    await user.click(retryIn("pending-writes"));
    await waitFor(() => expect(review.mock.calls.length).toBe(2));
    expect(review.mock.calls[1]?.[2].key).toBe(key);
    expect(review.mock.calls[1]?.slice(0, 2)).toEqual(["artifact-1", CHANGE_REQUEST]);
  } finally {
    act(() => writes.clear());
    after.unmount();
    client.clear();
    review.mockRestore();
  }
});

test("a Request changes dialog open in the Inbox sends nothing while the text of a version that came in is still loading, keeps the reason, then sends it", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const review = answerArtifactReviews().mockImplementation(() => new Promise<never>(() => {}));
  const newer = Promise.withResolvers<ArtifactVersionText>();
  defaultGetArtifactVersion.mockImplementation((_id: string, number: number) =>
    number === 5 ? newer.promise : Promise.resolve(versionText(number, "# Spec\n"))
  );
  const client = neverStale();
  const { view } = renderPane({
    ask: approvalAsk(),
    client,
    seed: (seeded) => seedPhoneSpec(seeded, "awaiting"),
  });
  try {
    await screen.findByRole("region", { name: "Document version 4" });
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
    const box = dialog.getByRole("textbox");
    await user.type(box, CHANGE_REQUEST.reason);
    await act(async () => {
      client.setQueryData(["artifact", "artifact-1"], {
        ...phoneSpec("awaiting"),
        versions: [version(4), version(5)],
      });
    });

    const send = dialog.getByRole("button", { name: "Request changes" });
    await user.click(send);
    act(() => box.focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect(review.mock.calls.length).toBe(0);
    expect(reasonOf(send)).toBe(
      "You can request changes once the text of this request is shown here. It is still loading."
    );
    expect(box).toHaveValue(CHANGE_REQUEST.reason);

    await act(async () => newer.resolve(versionText(5, "# Spec\n\nThe rollback step.\n")));
    await screen.findByRole("region", { name: "Document version 5" });
    await user.click(send);
    await waitFor(() => expect(review.mock.calls.length).toBe(1));
    expect(review.mock.calls[0]?.slice(0, 2)).toEqual(["artifact-1", CHANGE_REQUEST]);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    review.mockRestore();
  }
});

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
  const { view } = renderPane({ ask: twoDocumentApproval(), client, seed: seedTwoDocuments });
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

async function drawRequestAtFive(client: QueryClient, shown: number): Promise<void> {
  const { view } = renderPane({
    ask: twoDocumentApproval(undefined, 5),
    client,
    seed: (seeded) => seedTwoDocuments(seeded, shown),
  });
  await screen.findByRole("region", { name: `Document version ${shown}` });
  if (shown === 5) await approveOnceShown();
  view.unmount();
}

async function refuseTheTextAtFive(client: QueryClient): Promise<void> {
  await listVersionFive(client);
  defaultGetArtifactVersion.mockImplementation(() => Promise.reject(refusal()));
  const { view } = renderPane({ ask: twoDocumentApproval(), client });
  await screen.findByText("Could not load this document version.");
  view.unmount();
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
    heals: (client: QueryClient) => drawRequestAtFive(client, 5),
    name: "its request names a newer version than the pane showed",
    stays: [(client: QueryClient) => drawRequestAtFive(client, 4), listVersionFive],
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
    heals: (client: QueryClient) => drawRequestAtFive(client, 5),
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
      await expectHeld(
        "The documents of this request have not loaded here yet. Open the request in your Inbox, and you can retry once they load."
      );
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
        seedTwoDocuments(seeded, 5);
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
    seed: (seeded) => seedTwoDocuments(seeded, 5),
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
