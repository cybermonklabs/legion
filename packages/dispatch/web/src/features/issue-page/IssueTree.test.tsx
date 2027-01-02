import { afterEach, beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  type Artifact,
  type Comment,
  type Decision,
  type DisplayTree,
  ID_AMBIGUOUS,
  type IDCandidate,
  type IssueDecisions,
  type IssueDetails,
  type MessageRead,
} from "@legion/contracts";
import { armListTabExit } from "@legion/proof-editor/list-tab-exit";
import { bindRemoteMarks } from "@legion/proof-editor/roots";
import {
  EditorState,
  EditorView,
  macBaseKeymap,
  prosemirrorJSONToYXmlFragment,
  Schema,
  TextSelection,
  Y,
} from "@legion/proof-editor/testing";
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
  type QueryKey,
} from "@tanstack/react-query";
import {
  act,
  type RenderResult,
  render,
  renderHook,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import {
  type CSSProperties,
  Profiler,
  type ReactNode,
  Suspense,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { codeHighlightsSettled } from "../../__tests__/code-highlights";
import { movedThreads } from "../../__tests__/comment-fixture";
import { correction } from "../../__tests__/correction-feed";
import { displayTree } from "../../__tests__/display-trees";
import { jump, realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrameWaits } from "../../__tests__/frames";
import { COMPOSING, KEY_CODE_229 } from "../../__tests__/input-method-keys";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRequests } from "../../__tests__/network";
import { answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import { primarySpec } from "../../api/issue-cache";
import {
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  issueStepsQuery,
  issueTimelineQuery,
  referenceTargetsQuery,
} from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { useKeymapScope } from "../../hooks/keymap";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { focusPageMain } from "../../lib/roving";
import { pageFocusedRow } from "../../theme/classes";
import { createEditor, type EditorHandle } from "../doc/editor";
import { compiledBlockSchema } from "../doc/schema";
import { writePin } from "../issue/pin-write";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import {
  type PublishedReferences,
  ReferenceNamesProvider,
  usePublishReferenceNames,
} from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { writesOf } from "../writes/useWrites";
import { decisionsRead, issueDetails } from "./decisions-filter/decisions-fixtures";
import {
  DetailsDrawerPane,
  DetailsDrawerShell,
  detailsDrawerClient,
} from "./details-drawer-fixture";
import { DetailsHistory } from "./details-more";
import { DocumentAdmissionProvider } from "./document-admission";
import { DocumentStage, DocumentStages } from "./document-stage";
import { type FocusedNode, FocusedNodeProvider, useFocusedNode } from "./focused-node";
import { IssueTree, landOnRow, ZOOMED_TREE_QUERY } from "./IssueTree";
import {
  CLEARANCE,
  FOOT_BOX_ATTRIBUTE,
  FOOT_BOX_TEST_ID,
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
} from "./identity-block";
import { issueAddress, presetPath } from "./issue-address";
import { buildIssueTree, type IssueTreeReads, type NodeChip, type TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import * as nodeCaret from "./node-caret";
import { EDITOR_BOX_ATTRIBUTE, MAC_PLATFORM } from "./node-caret";
import { lineOrKindWord } from "./node-line";
import {
  framesByHand,
  type HeldFrames,
  readComment,
  TWO_THREADS,
  waitInAct,
} from "./outline-fixtures";
import {
  OutlineRequestProvider,
  useAskOutline,
  useFocusBranch,
  useOutlineRequest,
} from "./outline-request";
import {
  LANDING_WAIT_MS,
  type Landing,
  type OutlineWriter,
  OutlineWriterProvider,
  useOutlineWriter,
} from "./outline-writer";
import { KEY_REPORTS } from "./page-structure";
import {
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  NODE_TYPE_NAMES,
  type NodeType,
  PRESET_ORDER,
  type Preset,
  STATE_LINES,
} from "./page-words";
import { nodeLineOf, Publisher, publishedNames, publishedTree } from "./projection-fixture";
import { FollowingReaderActsProvider, useFollowingReaderActs } from "./reader-acts";
import { EditorBox, ROW_EDITOR_UNDO } from "./StagedDocument";
import type { SlotProps } from "./slot-props";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { SLOT_FILLED, StageSlot, VIEW_SLOTS, type ViewSlots } from "./slots/stage";
import { timelineRead } from "./timeline/timeline-fixture";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "./tree-focus";
import { useIssueKeymap } from "./useIssueKeymap";
import type { OnEditing, RowEditorHandlers } from "./useNodeEditing";
import { overflowing } from "./words-scroll-fixtures";

const KEY = "CORE-1";

const specDocument: Artifact = {
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-spec",
  issue_key: KEY,
  kind: "doc",
  name: "Spec",
  primary: false,
  project: "CORE",
  ref_key: "artifact:artifact-spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

const decision: Decision = {
  asks: [],
  block_id: "d1",
  changed_at: null,
  changed_version: 1,
  heading: "Ship behind a flag",
  kept: null,
  kind: "agent",
  links: [],
  ref: `dispatch://${KEY}/spec#b-d1`,
  replaced: false,
  text: ":::decision{#d1}\n### Ship behind a flag\n\nWe ship it behind a flag.\n:::\n",
  text_sha256: "sha256:one",
  unsure: false,
  waiting_review: true,
};

function node(partial: Partial<TreeNode> & { id: string; type: NodeType }): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    question: false,
    replaced: false,
    text: partial.id,
    transcluded: false,
    waiting: false,
    ...partial,
  };
}

function setViewport(width: number): void {
  window.matchMedia = ((query: string) => {
    const max = /max-width:\s*([\d.]+)px/.exec(query)?.[1];
    const min = /min-width:\s*([\d.]+)rem/.exec(query)?.[1];
    const matched =
      max !== undefined ? width <= Number(max) : min !== undefined && width >= Number(min) * 16;
    return {
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query.startsWith("not all and ") ? !matched : matched,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    } as MediaQueryList;
  }) as typeof window.matchMedia;
}

const originalMatchMedia = window.matchMedia;
const boundsName = "getBoundingClientRect";
const originalBounds = Object.getOwnPropertyDescriptor(HTMLElement.prototype, boundsName);
afterEach(() => {
  window.matchMedia = originalMatchMedia;
  if (originalBounds === undefined) {
    Reflect.deleteProperty(HTMLElement.prototype, boundsName);
  } else {
    Object.defineProperty(HTMLElement.prototype, boundsName, originalBounds);
  }
});

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function readingOf(markdown: string): DisplayTree {
  const tree = displayTree(markdown);
  if (tree === undefined) throw new Error(`the engine read no tree of "${markdown}"`);
  return tree;
}

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function AddressProbe({ seen }: { seen: { path?: string } }): ReactNode {
  seen.path = useLocation().pathname;
  return null;
}

function FocusedNodeProbe({ seen }: { seen: { node?: FocusedNode } }): ReactNode {
  seen.node = useFocusedNode();
  return null;
}

function panelWords(focused: FocusedNode | undefined): string {
  return focused === undefined ? "" : lineOrKindWord(nodeLineOf(focused), focused.type);
}

type StandInEditor = ReactNode | ((handlers: RowEditorHandlers) => ReactNode);

const takesNoEditor: RowEditorHandlers = { constructed: () => {}, handle: () => {} };

function standInView(): EditorView {
  return new EditorView(null, {
    state: EditorState.create({
      schema: new Schema({ nodes: { doc: { content: "text*" }, text: {} } }),
    }),
  });
}

function HandedStandIn({
  children,
  handlers,
}: {
  children: ReactNode;
  handlers: RowEditorHandlers;
}): ReactNode {
  useEffect(() => {
    const view = standInView();
    handlers.handle({ view });
    return () => {
      view.destroy();
      handlers.handle(undefined);
    };
  }, [handlers]);
  return children;
}

function EditedDocument({
  editor,
  held,
}: {
  editor: StandInEditor;
  held: { set?: OnEditing };
}): ReactNode {
  const [edited, setEdited] = useState<
    { artifactId: string; handlers?: RowEditorHandlers } | undefined
  >(undefined);
  held.set = (artifactId, handlers) =>
    setEdited(artifactId === undefined ? undefined : { artifactId, handlers });
  const handlers = edited?.handlers ?? takesNoEditor;
  return edited === undefined ? null : (
    <DocumentStage artifactId={edited.artifactId}>
      <EditorBox takesTyping>
        {typeof editor === "function" ? (
          editor(handlers)
        ) : (
          <HandedStandIn handlers={handlers}>{editor}</HandedStandIn>
        )}
      </EditorBox>
    </DocumentStage>
  );
}

function renderTree(
  root: TreeNode,
  {
    artifacts = [],
    decisions,
    editor,
    emptyLine,
    isClosed = false,
    published,
    readsHeld = true,
    readsSettled = true,
    reveal,
  }: {
    artifacts?: Artifact[];
    decisions?: IssueDecisions;
    editor?: StandInEditor;
    emptyLine?: string;
    isClosed?: boolean;
    published?: PublishedReferences;
    readsHeld?: boolean;
    readsSettled?: boolean;
    reveal?: readonly TreeNode[];
  } = {}
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (decisions !== undefined) client.setQueryData(["decisions", KEY], decisions);
  const edited: (string | undefined)[] = [];
  const reads = { held: readsHeld, settled: readsSettled };
  const names = {
    follows: published === undefined,
    published: published ?? publishedTree(root),
  };
  const tree = { root };
  const editedDocument: { set?: OnEditing } = {};
  const seen: { path?: string } = {};
  const focused: { node?: FocusedNode } = {};
  const draw = () => (
    <MemoryRouter>
      <AddressProbe seen={seen} />
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <FocusedNodeProvider>
              <DocumentAdmissionProvider>
                <DocumentStages>
                  <IssueScope />
                  <FocusedNodeProbe seen={focused} />
                  <Publisher published={names.published} />
                  <IssueTree
                    artifacts={new Map(artifacts.map((artifact) => [artifact.slug, artifact]))}
                    context={new Set()}
                    emptyLine={emptyLine}
                    filtering={false}
                    focusReveal={reveal !== undefined}
                    holdsEscape={false}
                    isClosed={isClosed}
                    onEditing={(artifactId, handlers) => {
                      edited.push(artifactId);
                      editedDocument.set?.(artifactId, handlers);
                    }}
                    published={names.published}
                    readsHeld={reads.held}
                    readsSettled={reads.settled}
                    reveal={reveal}
                    root={tree.root}
                    rootRow
                  />
                  {editor === undefined ? null : (
                    <EditedDocument editor={editor} held={editedDocument} />
                  )}
                </DocumentStages>
              </DocumentAdmissionProvider>
            </FocusedNodeProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(), { wrapper: ReferenceNamesProvider });
  return {
    address: () => seen.path,
    edited,
    focusedNode: () => focused.node,
    holdReads: () => {
      reads.held = true;
      view.rerender(draw());
    },
    redraw: () => view.rerender(draw()),
    publish: (next: PublishedReferences) => {
      names.follows = false;
      names.published = next;
      view.rerender(draw());
    },
    reread: (next: TreeNode) => {
      tree.root = next;
      if (names.follows) names.published = publishedTree(next);
      view.rerender(draw());
    },
    settle: (next: TreeNode) => {
      tree.root = next;
      if (names.follows) names.published = publishedTree(next);
      reads.held = true;
      reads.settled = true;
      view.rerender(draw());
    },
    ...view,
  };
}

interface PageHold {
  acts?: PageActs;
  ask?: (id: string | undefined, focusBranch: boolean) => void;
  focusBranch?: (next: boolean) => void;
  show?: (shown: boolean) => void;
  writer?: OutlineWriter;
}

function FollowedTree({ children }: { children: (acts: PageActs) => ReactNode }): ReactNode {
  return children(useFollowingReaderActs());
}

type PageActs = ReturnType<typeof useFollowingReaderActs>;

function PageBody({
  committed,
  drawn,
  following = false,
  held,
}: {
  committed?: () => void;
  drawn: TreeNode;
  following?: boolean;
  held: PageHold;
}): ReactNode {
  held.ask = useAskOutline();
  held.focusBranch = useFocusBranch()[1];
  held.writer = useOutlineWriter();
  const request = useOutlineRequest();
  const [shown, setShown] = useState(true);
  held.show = setShown;
  const published = useMemo(() => publishedTree(drawn), [drawn]);
  usePublishReferenceNames(published);
  if (!shown) return null;
  const tree = (addressActs?: PageActs): ReactNode => {
    held.acts = addressActs;
    return (
      <IssueTree
        {...(addressActs === undefined ? {} : { addressActs })}
        artifacts={new Map()}
        context={new Set()}
        emptyLine="Nothing here."
        filtering={false}
        focusReveal={false}
        holdsEscape={false}
        isClosed={false}
        onEditing={() => {}}
        published={published}
        {...(request === undefined ? {} : { request })}
        reveal={undefined}
        root={drawn}
        rootRow
      />
    );
  };
  const drawnTree = following ? (
    <FollowingReaderActsProvider>
      <FollowedTree>{tree}</FollowedTree>
    </FollowingReaderActsProvider>
  ) : (
    tree()
  );
  return committed === undefined ? (
    drawnTree
  ) : (
    <Profiler id="outline" onRender={committed}>
      {drawnTree}
    </Profiler>
  );
}

function renderPageTree(
  root: TreeNode,
  reader = "alice",
  {
    comments = [],
    committed,
    following = false,
    messages = [],
  }: {
    readonly comments?: readonly Comment[];
    readonly committed?: () => void;
    readonly following?: boolean;
    readonly messages?: readonly MessageRead[];
  } = {}
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: reader });
  client.setQueryData(["asks", KEY], []);
  client.setQueryData(["comments", KEY], [...comments, ...movedThreads(messages)]);
  const held: PageHold = {};
  const draw = (drawn: TreeNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <OutlineWriterProvider issueKey={KEY} openAsks={[]}>
              <OutlineRequestProvider>
                <IssueScope />
                <PageBody
                  {...(committed === undefined ? {} : { committed })}
                  drawn={drawn}
                  following={following}
                  held={held}
                />
              </OutlineRequestProvider>
            </OutlineWriterProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(root), { wrapper: ReferenceNamesProvider });
  return {
    ask: (id: string | undefined, focusBranch: boolean) =>
      act(async () => held.ask?.(id, focusBranch)),
    focusBranch: (next: boolean) => act(async () => held.focusBranch?.(next)),
    land: (under: string, to: Landing["to"] = "newest", mayFocus?: () => boolean) =>
      act(async () => held.writer?.land({ mayFocus, to, under: { id: under, kind: "comment" } })),
    readerMoved: () => held.acts?.current?.signal.aborted,
    redraw: (drawn: TreeNode) => view.rerender(draw(drawn)),
    show: (shown: boolean) => act(async () => held.show?.(shown)),
    view,
    writer: () => held.writer,
  };
}

function rowReport(container: HTMLElement): string | undefined {
  return container.querySelector("[data-row-report]")?.textContent ?? undefined;
}

function reportsDrawn(container: HTMLElement): () => string[] {
  const drawn: string[] = [];
  const take = (records: MutationRecord[]): void => {
    for (const record of records) {
      for (const added of Array.from(record.addedNodes)) {
        if (!(added instanceof Element)) continue;
        const reports = added.matches("[data-row-report]")
          ? [added]
          : Array.from(added.querySelectorAll("[data-row-report]"));
        for (const report of reports) drawn.push(report.textContent ?? "");
      }
    }
  };
  const watch = new MutationObserver(take);
  watch.observe(container, { childList: true, subtree: true });
  return () => {
    take(watch.takeRecords());
    watch.disconnect();
    return drawn;
  };
}

function rowsFor(container: HTMLElement, nodeId: string): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(`[data-node-row][data-node-id="${nodeId}"]`)];
}

function focusedRow(container: HTMLElement): string | undefined {
  const active = document.activeElement;
  return [...container.querySelectorAll<HTMLElement>("[data-node-row]")]
    .find((row) => row.contains(active))
    ?.getAttribute("data-node-id") as string | undefined;
}

function addressedComment(id: string, text: string): TreeNode {
  return node({
    id,
    reference: buildDispatchReference({ id, key: KEY, kind: "comment" }),
    text,
    type: "comment",
  });
}

function controlOutside(): { readonly control: HTMLElement; readonly presses: () => number } {
  let presses = 0;
  const name = "A control outside the outline";
  const drawn = render(
    <button
      onClick={() => {
        presses += 1;
      }}
      type="button"
    >
      {name}
    </button>
  );
  return { control: drawn.getByRole("button", { name }), presses: () => presses };
}

function cardInDetails(): HTMLElement {
  const thread = "A thread on the statement";
  return render(
    <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <button type="button">{thread}</button>
    </aside>
  ).getByRole("button", { name: thread });
}

function boxAtFoot(): { readonly field: HTMLElement; readonly send: HTMLElement } {
  const drawn = render(
    <section {...{ [FOOT_BOX_ATTRIBUTE]: "" }} data-testid={FOOT_BOX_TEST_ID}>
      <textarea aria-label="Comment" />
      <button type="button">Send</button>
    </section>
  );
  return {
    field: drawn.getByRole("textbox", { name: "Comment" }),
    send: drawn.getByRole("button", { name: "Send" }),
  };
}

async function nextFrame(): Promise<void> {
  const frame = Promise.withResolvers<void>();
  requestAnimationFrame(() => frame.resolve());
  await act(async () => frame.promise);
}

function sizesByHand(): {
  readonly resized: (target?: Element) => Promise<void>;
  readonly restore: () => void;
} {
  const observing = new Map<
    object,
    { readonly callback: ResizeObserverCallback; readonly targets: Set<Element> }
  >();
  const RealResizeObserver = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    readonly #callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.#callback = callback;
    }
    observe(target: Element) {
      const held = observing.get(this) ?? { callback: this.#callback, targets: new Set() };
      held.targets.add(target);
      observing.set(this, held);
    }
    unobserve(target: Element) {
      observing.get(this)?.targets.delete(target);
    }
    disconnect() {
      observing.delete(this);
    }
  } as unknown as typeof ResizeObserver;
  return {
    resized: (target) =>
      act(async () => {
        for (const [observer, { callback, targets }] of observing) {
          if (target === undefined || targets.has(target)) callback([], observer as ResizeObserver);
        }
      }),
    restore: () => {
      globalThis.ResizeObserver = RealResizeObserver;
    },
  };
}

test("the whole tree is one tab stop, and the focused row's keys work its controls", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const kept = spyOn(api, "keepDecision").mockResolvedValue({
    ...decision,
    waiting_review: false,
  } as never);
  const root = node({
    children: [
      node({
        chips: [
          {
            answered: true,
            gone: false,
            reading: { taskComments: WHOLE_TEXT, tree: readingOf("The spec block") },
            ref: `dispatch://${KEY}/spec#b-r1`,
          },
        ],
        id: "spec#b-d1",
        reference: decision.ref,
        type: "decision",
        waiting: true,
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, {
    artifacts: [specDocument],
    decisions: decisionsRead([decision]),
  });
  try {
    const [row] = rowsFor(view.container, "spec#b-d1");
    if (row === undefined) throw new Error("the decision has no row");

    await act(async () => row.focus());
    await waitFor(() => expect(view.getByRole("button", { name: "Keep" })).toBeTruthy());
    const stops = [...view.container.querySelectorAll('[tabindex="0"]')];
    expect(stops.length).toBe(1);
    expect(stops[0]?.getAttribute("data-node-row")).toBe("");

    await user.keyboard("f");
    expect((document.activeElement as HTMLElement).textContent).toBe("The spec block");
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(row);

    await user.keyboard("{Shift>}K{/Shift}");
    await waitFor(() => expect(kept).toHaveBeenCalled());
    expect(kept.mock.calls[0]?.[1]).toBe(decision.block_id);

    await user.keyboard("{Shift>}C{/Shift}");
    const field = await view.findByRole("textbox", { name: "Your change" });
    await waitFor(() => expect(document.activeElement).toBe(field));
  } finally {
    kept.mockRestore();
  }
});

test("Enter sends the change the reader typed, instead of putting a caret in the row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const sent = answerIssueComments().mockResolvedValue({ id: "comment-1" } as never);
  const read = readSpecText();
  const root = node({
    children: [
      node({
        id: "spec#b-d1",
        reference: decision.ref,
        type: "decision",
        waiting: true,
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, {
    artifacts: [specDocument],
    decisions: decisionsRead([decision]),
  });
  try {
    const [row] = rowsFor(view.container, "spec#b-d1");
    await act(async () => row?.focus());
    await user.click(await view.findByRole("button", { name: "Change" }));
    await user.click(view.getByRole("textbox", { name: "Your change" }));
    await user.keyboard("Say more about the flag.");

    await act(async () => view.getByRole("button", { name: "Send change" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sent).toHaveBeenCalled());
    expect(sent.mock.calls[0]?.[0]).toBe(KEY);
    expect(view.edited.filter((artifactId) => artifactId !== undefined)).toEqual([]);
  } finally {
    sent.mockRestore();
    read.mockRestore();
  }
});

function decisionTree(): TreeNode {
  return node({
    children: [node({ id: "spec#b-d1", reference: decision.ref, type: "decision", waiting: true })],
    id: KEY,
    type: "issue",
  });
}

function readSpecText() {
  return spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: `## Decisions\n\n${decision.text}`,
    token: "sha256:spec-text",
    version: null,
    unsettled: true,
  });
}

test("Keep keeps the focus on its decision's row while its write is out, and after", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const kept = spyOn(api, "keepDecision").mockReturnValue(answer.promise);
  const view = renderTree(decisionTree(), {
    artifacts: [specDocument],
    decisions: decisionsRead([decision]),
  });
  try {
    const [row] = rowsFor(view.container, "spec#b-d1");
    if (row === undefined) throw new Error("the decision has no row");
    await act(async () => row.focus());
    const keep = await view.findByRole("button", { name: "Keep" });
    await user.click(keep);
    await waitFor(() => expect(kept).toHaveBeenCalled());
    await waitFor(() => expect(keep).toHaveAttribute("aria-disabled", "true"));
    expect(keep).toBeEnabled();
    expect(document.activeElement, "the focus stayed on Keep, which its write takes away").toBe(
      row
    );
    expect(row.querySelector("[data-node-body]"), "the decision's body closed").not.toBeNull();

    await act(async () => answer.resolve({ ...decision, waiting_review: false } as never));
    await waitFor(() => expect(view.queryByRole("button", { name: "Keep" })).toBeNull());
    expect(document.activeElement).toBe(row);
    expect(view.getByRole("button", { name: "Change" })).toBeTruthy();
  } finally {
    kept.mockRestore();
  }
});

test("Send change keeps the focus on its decision's row while the comment is out, and after", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const sent = answerIssueComments().mockReturnValue(answer.promise);
  const read = readSpecText();
  const view = renderTree(decisionTree(), {
    artifacts: [specDocument],
    decisions: decisionsRead([decision]),
  });
  try {
    const [row] = rowsFor(view.container, "spec#b-d1");
    if (row === undefined) throw new Error("the decision has no row");
    await act(async () => row.focus());
    await user.click(await view.findByRole("button", { name: "Change" }));
    await user.keyboard("Say more about the flag.");
    const send = view.getByRole("button", { name: "Send change" });
    await user.click(send);
    await waitFor(() => expect(sent).toHaveBeenCalled());
    await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
    expect(send).toBeEnabled();
    expect(
      document.activeElement,
      "the focus stayed on Send change, which its write takes away"
    ).toBe(row);
    expect(row.querySelector("[data-node-body]"), "the decision's body closed").not.toBeNull();

    await act(async () => answer.resolve({ id: "comment-1" } as never));
    await waitFor(() => expect(view.queryByRole("textbox", { name: "Your change" })).toBeNull());
    expect(document.activeElement).toBe(row);
    expect(view.getByRole("button", { name: "Change" })).toBeTruthy();
  } finally {
    sent.mockRestore();
    read.mockRestore();
  }
});

test("a Change the reader typed in comes back with its decision's body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "spec#b-d1", reference: decision.ref, type: "decision", waiting: true }),
      node({ id: "comment-1", text: "The next words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, {
    artifacts: [specDocument],
    decisions: decisionsRead([decision]),
  });
  const [row] = rowsFor(view.container, "spec#b-d1");
  if (row === undefined) throw new Error("the decision has no row");
  await act(async () => row.focus());
  await view.findByRole("button", { name: "Change" });
  await user.keyboard("{Shift>}C{/Shift}");
  const field = await view.findByRole("textbox", { name: "Your change" });
  await waitFor(() => expect(document.activeElement).toBe(field));
  await user.keyboard("Say more about the flag.");
  await user.keyboard("{Tab}{Escape}");
  expect(document.activeElement).toBe(row);

  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  expect(view.queryByRole("textbox", { name: "Your change" })).toBeNull();
  await user.keyboard("k");
  await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-d1"));
  const back = await view.findByRole("textbox", { name: "Your change" });
  expect((back as HTMLTextAreaElement).value).toBe("Say more about the flag.");
});

test("a press on a row draws nothing new until it ends, and then the row opens", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      addressedComment("comment-1", "The first words."),
      addressedComment("comment-2", "The words pressed on."),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const [first] = rowsFor(view.container, "comment-1");
  const [pressed] = rowsFor(view.container, "comment-2");
  const words = pressed?.querySelector<HTMLElement>("[data-node-words]");
  if (first === undefined || pressed === undefined || words == null) {
    throw new Error("the rows are not drawn");
  }
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());

  await user.pointer({ keys: "[MouseLeft>]", target: words });
  expect(focusedRow(view.container), "the press did not focus the row it went down on").toBe(
    "comment-2"
  );
  expect(pressed.querySelector("[data-node-body]"), "the held press opened a body").toBeNull();
  expect(pressed.querySelector("[data-row-acts]"), "the held press drew the row's acts").toBeNull();
  expect(first.querySelector("[data-node-body]"), "the held press closed a body").not.toBeNull();

  await user.pointer({ keys: "[/MouseLeft]" });
  await waitFor(() => expect(pressed.querySelector("[data-node-body]")).not.toBeNull());
  expect(pressed.querySelector("[data-row-acts]")).not.toBeNull();
  expect(first.querySelector("[data-node-body]")).toBeNull();
});

test("a press on a control outside the outline keeps the focused row's body through its click, and lets the row go once it ends", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        addressedComment("comment-1", "The first words."),
        addressedComment("comment-2", "The second words."),
      ],
      id: KEY,
      type: "issue",
    })
  );
  const outside = controlOutside();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const [first] = rowsFor(view.container, "comment-1");
  if (first === undefined) throw new Error("the first row is not drawn");
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());
  const drawnAtClick: boolean[] = [];
  outside.control.addEventListener("click", () =>
    drawnAtClick.push(first.querySelector("[data-node-body]") !== null)
  );

  await user.pointer({ keys: "[MouseLeft>]", target: outside.control });
  expect(document.activeElement, "the press did not focus the control it went down on").toBe(
    outside.control
  );
  expect(
    first.querySelector("[data-node-body]"),
    "the press on a control outside the outline closed the focused row's body"
  ).not.toBeNull();
  expect(
    first.querySelector("[data-row-acts]"),
    "the press on a control outside the outline took the focused row's acts away"
  ).not.toBeNull();
  await user.pointer({ keys: "[/MouseLeft]" });
  expect(outside.presses(), "the press did not fire the control").toBe(1);
  expect(drawnAtClick, "the body closed before the press's click landed").toEqual([true]);
  expect(view.focusedNode()).toBeUndefined();

  await waitFor(() =>
    expect(
      first.querySelector("[data-node-body]"),
      "the body stayed drawn after the press on a control outside the outline ended"
    ).toBeNull()
  );
  expect(first.querySelector("[data-row-acts]")).toBeNull();
  expect(first.querySelector("[data-node-card]")?.className).not.toContain(pageFocusedRow);
});

test("Tab out of the outline lets go of the row at once: no body, no focused look and no report", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        addressedComment("comment-1", "The first words."),
        addressedComment("comment-2", "The second words."),
      ],
      id: KEY,
      type: "issue",
    })
  );
  const outside = controlOutside();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const [first] = rowsFor(view.container, "comment-1");
  if (first === undefined) throw new Error("the first row is not drawn");
  await user.keyboard("w");
  await waitFor(() => expect(rowReport(view.container)).toBe(KEY_REPORTS.no_decision));
  expect(first.querySelector("[data-node-card]")?.className).toContain(pageFocusedRow);

  await user.tab();
  expect(document.activeElement).toBe(outside.control);
  await waitFor(() =>
    expect(rowReport(view.container), "Tab out of the outline left the key's report drawn").toBe(
      undefined
    )
  );
  expect(
    first.querySelector("[data-node-card]")?.className,
    "Tab out of the outline left the row it left looking focused"
  ).not.toContain(pageFocusedRow);
  expect(first.querySelector("[data-node-body]")).toBeNull();
  expect(first.querySelector("[data-row-acts]")).toBeNull();
});

test("Tab from a row into the box at the page's foot, through it and on into Details keeps the row's facts", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        addressedComment("comment-1", "The first words."),
        addressedComment("comment-2", "The second words."),
      ],
      id: KEY,
      type: "issue",
    })
  );
  const box = boxAtFoot();
  const card = cardInDetails();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  expect(view.focusedNode()?.id, "the panel holds no facts of the focused row").toBe("comment-1");

  await user.tab();
  expect(document.activeElement === box.field, "Tab from the row did not go to the box").toBe(true);
  expect(
    view.focusedNode()?.id,
    "the focus going from the row into the box at the page's foot let go of the row's facts"
  ).toBe("comment-1");
  await user.tab();
  expect(document.activeElement === box.send, "Tab did not go on to the box's Send").toBe(true);
  expect(
    view.focusedNode()?.id,
    "the focus moving inside the box at the page's foot let go of the row's facts"
  ).toBe("comment-1");
  await user.tab();
  expect(document.activeElement === card, "Tab from the box did not go on to Details").toBe(true);
  expect(
    view.focusedNode()?.id,
    "the focus going on from the box at the page's foot into Details let go of the row's facts"
  ).toBe("comment-1");
});

test("the focus leaving the box at the page's foot for a control outside Details lets go of the row's facts", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        addressedComment("comment-1", "The first words."),
        addressedComment("comment-2", "The second words."),
      ],
      id: KEY,
      type: "issue",
    })
  );
  const box = boxAtFoot();
  const outside = controlOutside();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));

  await user.tab();
  expect(document.activeElement === box.field, "Tab from the row did not go to the box").toBe(true);
  expect(
    view.focusedNode()?.id,
    "the focus going from the row into the box at the page's foot let go of the row's facts"
  ).toBe("comment-1");
  await user.tab();
  await user.tab();
  expect(
    document.activeElement === outside.control,
    "Tab from the box did not go on to the control outside Details"
  ).toBe(true);
  expect(
    view.focusedNode(),
    "the focus leaving the box at the page's foot for a control outside Details kept the row's facts"
  ).toBeUndefined();
});

test("Escape closes the body a press outside the outline keeps, from the page or from the outline", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        addressedComment("comment-1", "The first words."),
        addressedComment("comment-2", "The second words."),
      ],
      id: KEY,
      type: "issue",
    })
  );
  const outside = controlOutside();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const [first] = rowsFor(view.container, "comment-1");
  if (first === undefined) throw new Error("the first row is not drawn");
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());

  await user.pointer({ keys: "[MouseLeft>]", target: outside.control });
  expect(document.activeElement).toBe(outside.control);
  expect(
    first.querySelector("[data-node-body]"),
    "the press held on a control outside the outline closed the focused row's body"
  ).not.toBeNull();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(first.querySelector("[data-node-body]")).toBeNull());
  expect(first.querySelector("[data-row-acts]")).toBeNull();
  await user.pointer({ keys: "[/MouseLeft]" });

  await user.tab({ shift: true });
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(document.body);
  await waitFor(() => expect(first.querySelector("[data-node-body]")).toBeNull());
});

test("a press outside the outline that leaves the focus on no control keeps the body through its click, and a blur with no press lets it go at once", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        addressedComment("comment-1", "The first words."),
        addressedComment("comment-2", "The second words."),
      ],
      id: KEY,
      type: "issue",
    })
  );
  const words = "Words outside the outline";
  const plain = render(<p>{words}</p>).getByText(words);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const [first] = rowsFor(view.container, "comment-1");
  if (first === undefined) throw new Error("the first row is not drawn");
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());
  const blurredTo: (EventTarget | null)[] = [];
  first.addEventListener("focusout", (event) => blurredTo.push(event.relatedTarget));
  const drawnAtClick: boolean[] = [];
  plain.addEventListener("click", () =>
    drawnAtClick.push(first.querySelector("[data-node-body]") !== null)
  );

  await act(async () => first.blur());
  expect(blurredTo).toEqual([null]);
  await waitFor(() => expect(first.querySelector("[data-node-body]")).toBeNull());

  await act(async () => first.focus());
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());
  await user.pointer({ keys: "[MouseLeft>]", target: plain });
  expect(blurredTo, "the press did not blur the row to no element").toEqual([null, null]);
  expect(document.activeElement).toBe(document.body);
  expect(
    first.querySelector("[data-node-body]"),
    "the press outside the outline that left the focus on no control closed the row's body"
  ).not.toBeNull();
  await user.pointer({ keys: "[/MouseLeft]" });
  expect(drawnAtClick, "the body closed before the press's click landed").toEqual([true]);
  await waitFor(() =>
    expect(
      first.querySelector("[data-node-body]"),
      "the body stayed drawn after the press that left the focus on no control ended"
    ).toBeNull()
  );
  expect(first.querySelector("[data-row-acts]")).toBeNull();
  expect(first.querySelector("[data-node-card]")?.className).not.toContain(pageFocusedRow);
});

test("f steps through a row's chips, links and then the controls no key presses", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const writeText = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-7",
    project: "CORE",
    status: "in_progress",
    title: "Ship the flag",
  });
  const original = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const reference = buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" });
  const root = node({
    children: [
      node({
        answer: {
          at: "2026-11-16T09:00:00Z",
          by: { id: "alice", kind: "user" },
          selected: [],
          text: "Behind a flag.",
        },
        author: { id: "bob", kind: "user" },
        chips: [
          {
            answered: true,
            gone: false,
            reading: { taskComments: WHOLE_TEXT, tree: readingOf("The spec block") },
            ref: `dispatch://${KEY}/spec#b-r1`,
          },
        ],
        id: "ask-1",
        question: true,
        reference,
        state: "answered",
        text: "Do we ship it as dispatch://CORE-7 says?",
        type: "ask",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const stop = async (): Promise<string | null | undefined> => {
    await user.keyboard("f");
    return document.activeElement?.textContent;
  };
  try {
    const { container } = renderPageTree(root, "alice").view;
    await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));
    await waitFor(() =>
      expect(
        container.querySelector('a[aria-label="CORE-7, In progress, Ship the flag"]')
      ).not.toBeNull()
    );
    expect(await stop()).toBe("The spec block");
    expect(await stop()).toBe(" CORE-7");
    expect(document.activeElement?.getAttribute("aria-label")).toBe(
      "CORE-7, In progress, Ship the flag"
    );
    expect(document.activeElement?.querySelector("svg[data-status-glyph]")).not.toBeNull();
    expect(await stop()).toBe(CONTROL_LABELS.change_answer);
    expect(await stop()).toBe(CONTROL_LABELS.copy_reference);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(reference));
    expect(await stop()).toBe("The spec block");

    const change = [...container.querySelectorAll("button")].find(
      ({ textContent }) => textContent === CONTROL_LABELS.change_answer
    );
    change?.setAttribute("aria-disabled", "true");
    expect(await stop()).toBe(" CORE-7");
    expect(await stop(), "f stopped on a refused control").toBe(CONTROL_LABELS.copy_reference);
    change?.removeAttribute("aria-disabled");
    expect(await stop()).toBe("The spec block");
    await stop();
    expect(await stop()).toBe(CONTROL_LABELS.change_answer);
    change?.setAttribute("aria-disabled", "true");
    expect(await stop(), "f lost the place of the control it stood on").toBe(
      CONTROL_LABELS.copy_reference
    );
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: original });
    summary.mockRestore();
  }
});

test("an open question's option is reached by f and picked by Enter", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        author: { id: "bob", kind: "user" },
        id: "ask-1",
        options: [{ label: "1280 px" }, { label: "1024 px" }],
        question: true,
        reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
        state: "open",
        text: "At which width does the identity block condense?",
        type: "ask",
        waiting: true,
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root, "alice");
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));
  await user.keyboard("a");
  await waitFor(() => expect(tree.writer()?.answer?.nodeId).toBe("ask-1"));
  const stops = rowsFor(container, "ask-1")[0]?.querySelectorAll("a[href], button").length ?? 0;
  let option: HTMLElement | null = null;
  for (let press = 0; press < stops && option === null; press += 1) {
    await user.keyboard("f");
    option = document.activeElement?.closest<HTMLElement>("[data-pick-option]") ?? null;
  }
  if (option === null) throw new Error("f stepped over every option of the open question");
  const label = option.dataset.pickOption;
  if (label === undefined) throw new Error("the option f stopped on names no label");
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(tree.writer()?.answer).toEqual({
      askId: "ask-1",
      multiple: false,
      nodeId: "ask-1",
      selected: [label],
    })
  );
  expect(
    container.querySelector(`[data-pick-option="${label}"]`)?.getAttribute("aria-pressed")
  ).toBe("true");
});

test("Home from a chip of the first row brings the row back on screen after the reader scrolled it off", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        chips: [
          {
            answered: true,
            gone: false,
            reading: { taskComments: WHOLE_TEXT, tree: readingOf("The spec block") },
            ref: `dispatch://${KEY}/spec#b-r1`,
          },
        ],
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  let scrolledOff = false;
  const off = { bottom: -360, top: -400 };
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return scrolledOff && this.matches('[data-node-row][data-node-id="comment-1"]')
      ? new DOMRect(0, off.top, 800, off.bottom - off.top)
      : new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const { container } = renderTree(root);
    await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
    await user.keyboard("f");
    expect(document.activeElement?.textContent).toBe("The spec block");
    expect(focusedRow(container)).toBe("comment-1");

    scrolledOff = true;
    await user.keyboard("{Home}");
    expect(document.activeElement).toBe(rowsFor(container, "comment-1")[0]);
    expect(scrolled, "Home left the row the reader scrolled off the screen").toHaveBeenCalledTimes(
      1
    );
    const by = scrolled.mock.calls[0]?.[1] ?? 0;
    expect(off.top - by).toBeGreaterThanOrEqual(0);
    expect(off.bottom - by).toBeLessThanOrEqual(window.innerHeight);
  } finally {
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("on a block of the focused row that keeps its tab stop, the keys the browser scrolls by are left to it, and Escape gives the row back", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  await warmMarkdownRenderer();
  const text = [
    "Run it so:",
    "",
    "```sh",
    "bun run e2e --project=chromium --workers=1 --retries=0",
    "```",
    "",
    "| Where | What |",
    "| --- | --- |",
    "| [the notes](https://example.com/notes) | value |",
  ].join("\n");
  const root = node({
    children: [
      node({
        children: [node({ id: "reply-1", text: "A reply.", type: "comment" })],
        id: "comment-1",
        text,
        tree: displayTree(text),
        type: "comment",
      }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const scrollers = "[data-node-words] pre, [data-node-words] table";
  const sheet = document.createElement("style");
  sheet.textContent = `${scrollers} { overflow-x: auto; }`;
  document.head.append(sheet);
  const restoreOverflow = overflowing(scrollers);
  try {
    const { container } = renderTree(root);
    await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
    const [row] = rowsFor(container, "comment-1");
    if (row === undefined) throw new Error("the comment has no row");
    expect(row.getAttribute("aria-expanded"), "the comment's reply is drawn").toBe("false");
    const kept = (name: string): HTMLElement => {
      const block = row.querySelector<HTMLElement>(
        `[data-kept-scroller][tabindex="0"][aria-label="${name}"]`
      );
      if (block === null) throw new Error(`the focused row keeps no tab stop named "${name}"`);
      return block;
    };
    await waitFor(() => kept(SCROLLER_LABELS.code));
    await codeHighlightsSettled(row);
    const code = await waitFor(() => kept(SCROLLER_LABELS.code));
    const link = kept(SCROLLER_LABELS.table).querySelector<HTMLElement>("a[href]");
    if (link === null) throw new Error("the table draws no link");
    const drawn = (): string[] =>
      [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
        (one) => `${one.dataset.rowKey} ${one.getAttribute("aria-expanded")}`
      );
    const press = (key: string): KeyboardEvent => {
      const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
      act(() => {
        document.activeElement?.dispatchEvent(event);
      });
      return event;
    };
    const rows = drawn();
    const report = rowReport(container);
    for (const [on, what] of [
      [code, "the code block"],
      [link, "a link in the table"],
    ] as const) {
      act(() => code.focus());
      if (on === link) await user.keyboard("f");
      expect(document.activeElement, `the focus did not reach ${what}`).toBe(on);
      for (const key of [
        "ArrowRight",
        "ArrowLeft",
        "ArrowDown",
        "ArrowUp",
        "Home",
        "End",
        "PageUp",
        "PageDown",
        " ",
      ]) {
        const name = key === " " ? "Space" : key;
        expect(press(key).defaultPrevented, `the page took ${name} from ${what}`).toBe(false);
        expect(document.activeElement, `${name} moved the focus off ${what}`).toBe(on);
        expect(drawn(), `${name} on ${what} moved through the tree or folded it`).toEqual(rows);
        expect(rowReport(container), `${name} on ${what} said something`).toBe(report);
      }
      press("Escape");
      expect(document.activeElement, `Escape on ${what} did not give the row back`).toBe(row);
    }

    act(() => code.focus());
    expect(press("j").defaultPrevented, "j on the code block was left to the browser").toBe(true);
    expect(focusedRow(container), "j on the code block did not move to the next row").toBe(
      "comment-2"
    );
  } finally {
    sheet.remove();
    restoreOverflow();
  }
});

test("Escape leaves the caret for the placement it was taken from, not the node's first row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const shared = {
    id: "spec#b-c1",
    state: "no-result",
    text: "One check, under two requirements.",
    type: "check",
  };
  const root = node({
    children: [
      node({
        children: [node(shared as never)],
        id: "spec#b-r1",
        statement: true,
        type: "requirement",
      }),
      node({
        children: [node(shared as never)],
        id: "spec#b-r2",
        statement: true,
        type: "requirement",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, { artifacts: [specDocument] });
  const placements = rowsFor(view.container, "spec#b-c1");
  expect(placements.length).toBe(2);
  const second = placements[1];
  if (second === undefined) throw new Error("the check has one placement only");

  await act(async () => second.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(view.edited.at(-1)).toBe("artifact-spec"));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(view.edited.at(-1)).toBeUndefined());
  expect(document.activeElement).toBe(second);
});

function composingEscape(target: Element): void {
  target.dispatchEvent(
    new KeyboardEvent("keydown", { ...COMPOSING, bubbles: true, cancelable: true, key: "Escape" })
  );
}

test("an Escape that ends an input-method composition in a row's editor leaves the editing as it was, and a plain Escape ends it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        id: "spec#b-r1",
        statement: true,
        text: "A statement of the spec.",
        type: "requirement",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, { artifacts: [specDocument] });
  const [row] = rowsFor(view.container, "spec#b-r1");
  if (row === undefined) throw new Error("the statement's row is not drawn");
  await act(async () => row.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(view.edited.at(-1)).toBe("artifact-spec"));
  const focused = document.activeElement;
  await act(async () => composingEscape(focused ?? row));
  expect(view.edited.at(-1), "an Escape that ended a composition ended the editing").toBe(
    "artifact-spec"
  );
  expect(document.activeElement, "an Escape that ended a composition moved the focus").toBe(
    focused
  );
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(view.edited.at(-1), "a plain Escape did not end the editing").toBeUndefined()
  );
  expect(document.activeElement === row, "a plain Escape left the focus off the row").toBe(true);
});

test("an Escape that ends an input-method composition in a row's editor, sent unmarked with keyCode 229, leaves the editing as it was, and a plain Escape ends it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await caretInStatement(user);
  const row = editable.closest<HTMLElement>("[data-node-row]");
  if (row === null) throw new Error("the statement's row does not hold the editor");
  await act(async () => {
    pressIn(editable, "Escape", KEY_CODE_229);
  });
  await nextFrame();
  expect(view.edited.at(-1), "an Escape that ended a composition ended the editing").toBe(
    "artifact-spec"
  );
  expect(
    document.activeElement === editable,
    "an Escape that ended a composition moved the focus"
  ).toBe(true);
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(view.edited.at(-1), "a plain Escape did not end the editing").toBeUndefined()
  );
  expect(document.activeElement === row, "a plain Escape left the focus off the row").toBe(true);
});

test("a press on another row ends the editing, and Escape there leaves the outline rather than going back to the edited row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const [other] = rowsFor(view.container, "comment-1");
  const words = other?.querySelector<HTMLElement>("[data-node-words]");
  if (words === null || words === undefined) throw new Error("the comment's row is not drawn");

  await user.pointer({ keys: "[MouseLeft>]", target: words });
  expect(focusedRow(view.container), "the press did not focus the row it went down on").toBe(
    "comment-1"
  );
  await user.pointer({ keys: "[/MouseLeft]" });
  await waitInAct(0);
  await user.keyboard("{Escape}");
  expect(
    focusedRow(view.container),
    "Escape on the row the press focused left the focus on a row, not off the outline"
  ).toBeUndefined();
  expect(document.activeElement === document.body, "Escape left the focus on a control").toBe(true);
  await waitFor(() =>
    expect(view.edited.at(-1), "the press on another row did not end the editing").toBeUndefined()
  );
});

test("a press outside the outline, then Enter on the row being edited, puts the caret in its block again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const outside = "Words outside the outline";
  const plain = render(<p>{outside}</p>).getByText(outside);
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  if (statement === undefined) throw new Error("the statement's row is not drawn");

  await user.click(plain);
  expect(document.activeElement === document.body, "the press did not take the focus off").toBe(
    true
  );
  await waitInAct(0);
  expect(view.edited.at(-1), "the press outside the outline ended the editing").toBe(
    "artifact-spec"
  );
  await act(async () => statement.focus());
  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(
      statement.querySelector('[contenteditable="true"]') !== null,
      "the row took no editor"
    ).toBe(true)
  );
  const drawn = statement.querySelector<HTMLElement>('[contenteditable="true"]');
  if (drawn === null) throw new Error("the row took no editor");
  if (drawn.querySelector('[data-block-id="r1"]') === null) await drawStatementBlocks(drawn);
  await waitFor(() =>
    expect(
      document.activeElement === drawn && caretBlock() === "r1",
      "Enter on the row after a press outside the outline put no caret in its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing is not on").toBe("artifact-spec");
});

test("a press on a control in the row's editor box keeps the editing, and a press on the outline outside that box ends it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const inBox = "A control the editor draws in its box";
  const { editable, view } = await enterStatement(
    user,
    <>
      <div contentEditable suppressContentEditableWarning />
      <button type="button">{inBox}</button>
    </>
  );
  await drawStatementBlocks(editable);
  await waitFor(
    () =>
      expect(
        document.activeElement === editable && caretBlock() === "r1",
        "Enter did not put the caret in the statement"
      ).toBe(true),
    { timeout: 10_000 }
  );
  const control = view.getByRole("button", { name: inBox });
  const tree = view.container.querySelector<HTMLElement>('[role="tree"]');
  if (tree === null) throw new Error("the outline is not drawn");
  const statement = editable.closest<HTMLElement>("[data-node-row]");
  const editing = () => [
    view.edited.at(-1),
    statement?.querySelector('[contenteditable="true"]') != null,
  ];

  await user.click(control);
  await waitInAct(0);
  expect(editing(), "a press on a control in the editor's box ended the editing").toEqual([
    "artifact-spec",
    true,
  ]);
  expect(document.activeElement === control, "the press left the focus off its control").toBe(true);

  await user.click(tree);
  await waitFor(() =>
    expect(
      editing(),
      "a press on the outline outside the editor's box did not end the editing"
    ).toEqual([undefined, false])
  );
});

test("a press in Details keeps the row's editing, and a press on another row of the tree still ends it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const card = cardInDetails();
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  const words = rowsFor(view.container, "comment-1")[0]?.querySelector<HTMLElement>(
    "[data-node-words]"
  );
  if (statement === undefined || words === null || words === undefined) {
    throw new Error("the outline's rows are not drawn");
  }
  const editing = () => [
    view.edited.at(-1),
    statement.querySelector('[contenteditable="true"]') !== null,
  ];

  await user.click(card);
  await waitInAct(0);
  expect(editing(), "a press in Details ended the editing").toEqual(["artifact-spec", true]);
  expect(document.activeElement === card, "the press left the focus off the card").toBe(true);

  await user.click(words);
  await waitFor(() =>
    expect(editing(), "a press on another row of the tree did not end the editing").toEqual([
      undefined,
      false,
    ])
  );
  expect(focusedRow(view.container), "the focus left the row the press put it on").toBe(
    "comment-1"
  );
});

test("the focus given back to a row's editor after a press in Details brings the caret back where the reader left it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  await user.keyboard("{Shift}");
  await select(wordsOf(editable, "r1"), 5);
  const details = render(
    <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <h2>Details</h2>
      <button type="button">Close</button>
    </aside>
  );
  const heading = details.getByRole("heading", { name: "Details" });
  await act(async () => details.getByRole("button", { name: "Close" }).focus());
  await user.click(heading);
  await waitInAct(0);
  expect(
    [
      document.activeElement === document.body,
      heading.contains(window.getSelection()?.anchorNode ?? null),
    ],
    "the press on Details' heading left the focus off the page's body or the selection off its words"
  ).toEqual([true, true]);

  await focusByScript(editable);
  expect(document.activeElement === editable, "the focus did not come back to the editor").toBe(
    true
  );
  expect(selected(), "the caret came back elsewhere").toEqual(["r1:5", "r1:5"]);
  const { $head } = view.state.selection;
  expect(
    [$head.parent.attrs.blockId, $head.parentOffset],
    "the editor's own caret is not where the reader left it"
  ).toEqual(["r1", 5]);
});

async function focusByScript(editable: HTMLElement): Promise<void> {
  await act(async () => editable.focus({ preventScroll: true }));
  if (!editable.contains(window.getSelection()?.anchorNode ?? null)) await select(editable, 0);
  await waitInAct(30);
}

const COMING_BACK: readonly (readonly [
  name: string,
  comeBack: (user: UserEvent, row: HTMLElement, editable: HTMLElement) => Promise<void>,
])[] = [
  [
    "the focus Details' Close gives back to the row",
    async (_user, row) => {
      await act(async () => row.focus());
    },
  ],
  [
    "a press in the row's editor box",
    async (user, _row, editable) => {
      await user.click(editable);
    },
  ],
];
for (const [name, comeBack] of COMING_BACK) {
  test(`${name}, after a press in Details put off the row's caret, puts the caret in the node's block as Enter does`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const hold = await nodeCaret.loadEditsHold();
    const held = Promise.withResolvers<nodeCaret.EditsHold>();
    const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
    try {
      const { editable, view } = await enterBeforeDrawn(user);
      const [row] = rowsFor(view.container, "spec#b-r1");
      if (row === undefined) throw new Error("the statement's row is not drawn");
      await drawStatementBlocks(editable, BLOCKS_AROUND);
      await nextFrame();
      await user.click(cardInDetails());
      await waitInAct(0);
      await act(async () => held.resolve(hold));
      await nextFrame();

      await comeBack(user, row, editable);
      await waitFor(() =>
        expect(
          document.activeElement === editable && caretBlock() === "r1",
          `${name} put no caret in the statement`
        ).toBe(true)
      );
      expect(selected(), "the caret is not where Enter puts it").toEqual(["r1:0", "r1:0"]);
      expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
      await select(wordsOf(editable, "r2"), 3);
      expect(
        selected(),
        "a caret the editor moved below the statement before the reader acted did not go back to its start"
      ).toEqual(["r1:0", "r1:0"]);
    } finally {
      load.mockRestore();
    }
  });
}

test("a press on a control that keeps the focus where it was, as the fold control does, keeps the editing and the focus in the row's editor", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await caretInStatement(user, [
    node({
      children: [node({ id: "reply-2", text: "A reply to the second words.", type: "comment" })],
      id: "comment-2",
      text: "The second words.",
      type: "comment",
    }),
  ]);
  const fold = () =>
    rowsFor(view.container, "comment-2")[0]?.querySelector<HTMLElement>(
      "button[data-node-bullet]"
    ) ?? null;
  const control = fold();
  if (control === null) throw new Error("the second comment's row draws no fold control");
  const expanded = control.getAttribute("aria-expanded");
  const statement = editable.closest<HTMLElement>("[data-node-row]");

  await user.click(control);
  await waitInAct(0);
  expect(
    fold()?.getAttribute("aria-expanded"),
    "the press on the fold control did nothing"
  ).not.toBe(expanded);
  expect(
    [view.edited.at(-1), statement?.querySelector('[contenteditable="true"]') != null],
    "a press that left the focus in the row's editor ended the editing"
  ).toEqual(["artifact-spec", true]);
  expect(
    document.activeElement === editable,
    "the press on the fold control took the focus out of the row's editor"
  ).toBe(true);
});

test("Enter on the row being edited, the focus back on the row, puts the caret in its block again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await caretInStatement(user);
  const statement = editable.closest<HTMLElement>("[data-node-row]");
  if (statement === null) throw new Error("the editor is in no row");
  await user.keyboard("{Shift}");
  await act(async () => statement.focus());
  expect(view.edited.at(-1), "the focus on the row ended the editing").toBe("artifact-spec");

  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "Enter on the row being edited put no caret in its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "Enter ended the editing").toBe("artifact-spec");
});

test("an Escape on another row while a row is edited leaves the outline, and gives the edited row no focus", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const words = rowsFor(view.container, "comment-1")[0]?.querySelector<HTMLElement>(
    "[data-node-words]"
  );
  if (words === null || words === undefined) throw new Error("the comment's row is not drawn");
  await user.pointer({ keys: "[MouseLeft>]", target: words });
  expect(focusedRow(view.container), "the press did not focus the row it went down on").toBe(
    "comment-1"
  );
  expect(view.edited.at(-1), "the press ended the editing while it was held").toBe("artifact-spec");

  await user.keyboard("{Escape}");
  expect(
    focusedRow(view.container),
    "Escape on another row left the focus on a row, not off the outline"
  ).toBeUndefined();
  await user.pointer({ keys: "[/MouseLeft]" });
});

test("a script's focus on another row ends the editing, and a Tab out of the tree lets go of that row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const last = node({ id: "comment-2", text: "The last words.", type: "comment" });
  const { view } = await caretInStatement(user, [last]);
  const { control } = controlOutside();
  const row = rowsFor(view.container, "comment-2")[0];
  if (row === undefined) throw new Error("the last comment's row is not drawn");

  await act(async () => row.focus());
  await user.tab();
  expect(document.activeElement, "Tab did not leave the outline").toBe(control);
  await waitFor(() =>
    expect(rowLetGo(row), "the row Tab left kept its body or its focused look").toBe(true)
  );
  expect(view.focusedNode(), "the panel still holds the facts of the row Tab left").toBeUndefined();
  await waitFor(() =>
    expect(view.edited.at(-1), "the focus on another row left the editing on").toBeUndefined()
  );
  expect(
    document.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`),
    "the editor's box is still drawn"
  ).toBeNull();
});

test("a focus moved onto another row while a press in the row's editor is held ends the editing once the press is over, not before", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const last = node({ id: "comment-2", text: "The last words.", type: "comment" });
  const { editable, view } = await caretInStatement(user, [last]);
  const row = rowsFor(view.container, "comment-2")[0];
  if (row === undefined) throw new Error("the last comment's row is not drawn");

  await user.pointer({ keys: "[MouseLeft>]", target: editable });
  await act(async () => row.focus());
  expect(focusedRow(view.container), "the script's focus is not on the last comment's row").toBe(
    "comment-2"
  );
  await waitInAct(0);
  expect(
    view.edited.at(-1),
    "the focus on another row ended the editing while the press was held"
  ).toBe("artifact-spec");

  await user.pointer({ keys: "[/MouseLeft]" });
  await waitInAct(0);
  await waitFor(() =>
    expect(
      view.edited.at(-1),
      "the press's end left the editing on, the focus on another row"
    ).toBeUndefined()
  );
  expect(focusedRow(view.container), "the focus left the row the script put it on").toBe(
    "comment-2"
  );
});

test("Escape in an editor outside the outline, after a row's editing has ended, leaves the focus there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const elsewhere = render(
    <div contentEditable suppressContentEditableWarning />
  ).container.querySelector<HTMLElement>('[contenteditable="true"]');
  if (elsewhere === null) throw new Error("the editor outside the outline is not drawn");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(view.edited.at(-1), "Escape did not end the editing").toBeUndefined());

  await act(async () => elsewhere.focus());
  await user.keyboard("{Escape}");
  expect(
    focusedRow(view.container),
    "Escape in an editor outside the outline moved to a row"
  ).toBeUndefined();
  expect(document.activeElement === elsewhere, "Escape took the focus off the editor").toBe(true);
});

test("the row the reader is editing in places nothing of its own as it grows", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "spec#b-r1", text: "A statement of the spec.", type: "requirement" }),
    ],
    id: KEY,
    type: "issue",
  });
  let grown = false;
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches("[data-node-row]") && this.dataset.nodeId === "spec#b-r1"
      ? new DOMRect(0, 100, 800, grown ? 3 * window.innerHeight : 40)
      : new DOMRect();
  });
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const view = renderTree(root, { artifacts: [specDocument] });
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-r1"));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(view.edited.at(-1)).toBe("artifact-spec"));
    scrolled.mockClear();

    grown = true;
    await sizes.resized();
    expect(
      scrolled,
      "the row being edited was put back on screen as it grew"
    ).not.toHaveBeenCalled();
  } finally {
    sizes.restore();
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("the row's editor opens at the node's block, in a box that ends at the foot of the window", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "spec#b-r1", text: "A statement of the spec.", type: "requirement" }),
    ],
    id: KEY,
    type: "issue",
  });
  const layout: RowLayout = { above: 0, below: 0, drawn: 3000, stands: 200 };
  const page = pageAroundEditingRow(layout);
  const { floor, room, scrolled } = page;
  try {
    const view = renderTree(root, {
      artifacts: [specDocument],
      editor: <div contentEditable suppressContentEditableWarning />,
    });
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-r1"));
    const drawText = async (): Promise<void> => {
      let editable: HTMLElement | null | undefined;
      await waitFor(() => {
        editable = rowsFor(view.container, "spec#b-r1")[0]?.querySelector<HTMLElement>(
          '[contenteditable="true"]'
        );
        expect(editable, "the row took no editor").toBeTruthy();
      });
      if (editable === null || editable === undefined) throw new Error("the row took no editor");
      await nextFrame();
      expect(
        editable.closest<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`)?.style.maxHeight,
        "the editor was opened before it had drawn the document's text"
      ).toBe("");
      await drawStatementBlocks(editable);
    };
    const editorBox = async (): Promise<HTMLElement> => {
      let box: HTMLElement | null | undefined;
      await waitFor(() => {
        box = rowsFor(view.container, "spec#b-r1")[0]?.querySelector<HTMLElement>(
          `[${EDITOR_BOX_ATTRIBUTE}]`
        );
        expect(box?.style.maxHeight, "the row's editor was not held to the window").not.toBe("");
      });
      if (box === null || box === undefined) throw new Error("the row holds no editor");
      return box;
    };

    scrolled.mockClear();
    await user.keyboard("{Enter}");
    await drawText();
    const box = await editorBox();
    expect(box.style.maxHeight, "the box does not end at the foot of the window").toBe(
      `${floor - layout.stands}px`
    );
    expect(box.scrollTop, "the box was not scrolled to the statement's block").toBe(1500);
    expect(scrolled, "the page around the row moved").not.toHaveBeenCalled();
    expect(caretBlock(), "the caret is not in the statement's block").toBe("r1");

    await user.keyboard("{Escape}");
    await waitFor(() => expect(view.edited.at(-1)).toBeUndefined());
    layout.stands = floor - 40;
    await user.keyboard("{Enter}");
    await drawText();
    const low = await editorBox();
    const cap = Math.floor(room / 2);
    expect(low.style.maxHeight, "the box of a row low on the screen is not half the room").toBe(
      `${cap}px`
    );
    expect(scrolled, "the page did not bring the low row's box on screen").toHaveBeenCalledTimes(1);
    expect(
      scrolled.mock.calls[0]?.[1] ?? 0,
      "the page did not bring the low row's box over the foot"
    ).toBeGreaterThanOrEqual(layout.stands + cap - floor);
  } finally {
    page.restore();
  }
});

test("a row whose body stands under its editor's box is no taller than the room", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const layout: RowLayout = { above: 2, below: 120, drawn: 3000, stands: 62 };
  const page = pageAroundEditingRow(layout);
  try {
    const { box } = await heldEditorBox(user, page);
    expect(box.style.maxHeight, "the box leaves the row taller than the room").toBe(
      `${page.room - layout.above - layout.below}px`
    );
    expect(page.scrolled, "the page around the row moved").not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("a low row whose body stands under its editor's box takes half the room the row leaves it, and is brought on screen whole", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const layout: RowLayout = { above: 2, below: 120, drawn: 3000, stands: 0 };
  const page = pageAroundEditingRow(layout);
  layout.stands = page.floor - 40;
  try {
    const { box } = await heldEditorBox(user, page);
    const cap = Math.floor((page.room - layout.above - layout.below) / 2);
    expect(box.style.maxHeight, "the box of a low row is not half the room the row leaves it").toBe(
      `${cap}px`
    );
    expect(page.scrolled, "the page did not bring the low row on screen").toHaveBeenCalledTimes(1);
    expect(
      page.scrolled.mock.calls[0]?.[1] ?? 0,
      "the page did not bring the low row's body over the foot"
    ).toBeGreaterThanOrEqual(layout.stands + cap + layout.below - page.floor);
  } finally {
    page.restore();
  }
});

test("a row whose body is taller than the room still holds its editor's box to three of its lines", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const layout: RowLayout = { above: 2, below: 0, drawn: 3000, stands: 62 };
  const page = pageAroundEditingRow(layout);
  layout.below = page.room + 100;
  try {
    const { box } = await heldEditorBox(user, page);
    expect(
      box.style.maxHeight,
      "the box under a body taller than the room is not three of the editor's lines"
    ).toBe(`${3 * EDITOR_LINE}px`);
    expect(page.scrolled, "the page moved though the box was on screen").not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

test("a body grown by the time the editor's drawing settles is counted when the box is held again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const layout: RowLayout = { above: 2, below: 120, drawn: 3000, stands: 62 };
  const page = pageAroundEditingRow(layout);
  try {
    const { box, editable } = await heldEditorBox(user, page);
    layout.below = 180;
    layout.drawn = 3200;
    await page.resized(editable);
    await waitFor(
      () =>
        expect(box.style.maxHeight, "the box was not held again once the body grew").toBe(
          `${page.room - layout.above - layout.below}px`
        ),
      { timeout: 2_000 }
    );
    expect(page.scrolled, "the page around the row moved").not.toHaveBeenCalled();
  } finally {
    page.restore();
  }
});

interface RowLayout {
  above: number;
  below: number;
  drawn: number;
  stands: number;
}

const EDITOR_LINE = 24;

interface EditingPage {
  readonly floor: number;
  readonly resized: (target?: Element) => Promise<void>;
  readonly restore: () => void;
  readonly room: number;
  readonly scrolled: Mock<typeof window.scrollBy>;
}

function pageAroundEditingRow(layout: RowLayout): EditingPage {
  const boxRect = (box: HTMLElement) => {
    const cap = Number.parseFloat(box.style.maxHeight);
    return new DOMRect(0, layout.stands, 800, Number.isNaN(cap) ? layout.drawn : cap);
  };
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const held = this.matches("[data-node-row]")
      ? this.querySelector<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`)
      : null;
    if (held !== null) {
      const box = boxRect(held);
      return new DOMRect(0, box.top - layout.above, 800, layout.above + box.height + layout.below);
    }
    const box = this.closest<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
    if (box === null) return new DOMRect();
    if (box === this) return boxRect(box);
    if (this.matches('[contenteditable="true"]')) {
      return new DOMRect(0, layout.stands - box.scrollTop, 800, layout.drawn);
    }
    return this.dataset.blockId === "r1"
      ? new DOMRect(0, layout.stands + 1500 - box.scrollTop, 800, 24)
      : new DOMRect();
  });
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  const published = document.documentElement.style;
  published.setProperty(IDENTITY_HEIGHT_PROPERTY, "60px");
  published.setProperty(FOOT_HEIGHT_PROPERTY, "100px");
  const floor = window.innerHeight - 100;
  return {
    floor,
    resized: sizes.resized,
    restore: () => {
      sizes.restore();
      boxes.mockRestore();
      scrolled.mockRestore();
      published.removeProperty(IDENTITY_HEIGHT_PROPERTY);
      published.removeProperty(FOOT_HEIGHT_PROPERTY);
    },
    room: floor - 60,
    scrolled,
  };
}

async function heldEditorBox(
  user: UserEvent,
  page: EditingPage,
  style: CSSProperties = { lineHeight: `${EDITOR_LINE}px` }
): Promise<{ readonly box: HTMLElement; readonly editable: HTMLElement }> {
  const { editable } = await enterStatement(
    user,
    <div contentEditable style={style} suppressContentEditableWarning />
  );
  page.scrolled.mockClear();
  await drawStatementBlocks(editable);
  const box = editable.closest<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
  if (box === null) throw new Error("the row's editor stands in no box");
  await waitFor(() =>
    expect(box.style.maxHeight, "the row's editor was not held to the window").not.toBe("")
  );
  return { box, editable };
}

type StatementBlocks = readonly (readonly [id: string, words: string])[];

const STATEMENT_BLOCKS: StatementBlocks = [
  ["r0", "The words above the statement."],
  ["r1", "A statement of the spec."],
];

async function editStatement(
  user: UserEvent,
  editor: StandInEditor = <div contentEditable suppressContentEditableWarning />,
  blocks: StatementBlocks = STATEMENT_BLOCKS
): Promise<HTMLElement> {
  const { editable } = await enterStatement(user, editor);
  await drawStatementBlocks(editable, blocks);
  await waitFor(
    () =>
      expect(
        document.activeElement === editable && caretBlock() === "r1",
        "Enter did not put the caret in the statement"
      ).toBe(true),
    { timeout: 10_000 }
  );
  return editable;
}

async function caretInStatement(user: UserEvent, after: readonly TreeNode[] = []) {
  const entered = await enterStatement(
    user,
    <div contentEditable suppressContentEditableWarning />,
    after
  );
  await drawStatementBlocks(entered.editable);
  await waitFor(
    () =>
      expect(
        document.activeElement === entered.editable && caretBlock() === "r1",
        "Enter did not put the caret in the statement"
      ).toBe(true),
    { timeout: 10_000 }
  );
  return entered;
}

async function enterStatement(
  user: UserEvent,
  editor: StandInEditor,
  after: readonly TreeNode[] = []
) {
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "spec#b-r1", text: "A statement of the spec.", type: "requirement" }),
      ...after,
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, { artifacts: [specDocument], editor });
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-r1"));
  await user.keyboard("{Enter}");
  let found: HTMLElement | null | undefined;
  await waitFor(
    () => {
      found = rowsFor(view.container, "spec#b-r1")[0]?.querySelector<HTMLElement>(
        '[contenteditable="true"]'
      );
      expect(found, "the row took no editor").toBeTruthy();
    },
    { timeout: 10_000 }
  );
  return { editable: found as HTMLElement, view };
}

function drawStatementBlocks(
  editable: HTMLElement,
  blocks: StatementBlocks = STATEMENT_BLOCKS
): Promise<void> {
  return act(async () => appendBlocks(editable, blocks));
}

function appendBlocks(editable: HTMLElement, blocks: StatementBlocks = STATEMENT_BLOCKS): void {
  for (const [id, words] of blocks) {
    const block = document.createElement("p");
    block.dataset.blockId = id;
    block.textContent = words;
    editable.append(block);
  }
}

function caretBlock(): string | null | undefined {
  const anchor = window.getSelection()?.anchorNode;
  const element = anchor instanceof Element ? anchor : anchor?.parentElement;
  return element?.closest("[data-block-id]")?.getAttribute("data-block-id");
}

function remakeInPlace(editable: HTMLElement): Promise<void> {
  return act(async () => {
    const wrapper = document.createElement("div");
    editable.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
    editable.parentElement?.replaceChild(wrapper, editable);
    window.getSelection()?.collapse(wrapper, 0);
    wrapper.append(editable);
  });
}

function ReportReadingEditor({
  own,
}: {
  own: { block?: string | null; offset?: number };
}): ReactNode {
  const editable = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    const read = () => {
      if (document.activeElement !== editable.current) return;
      own.block = caretBlock();
      own.offset = window.getSelection()?.anchorOffset;
    };
    document.addEventListener("selectionchange", read);
    return () => document.removeEventListener("selectionchange", read);
  }, [own]);
  return <div contentEditable ref={editable} suppressContentEditableWarning />;
}

function dropSelectionReports(): () => void {
  const selection = window.getSelection();
  if (selection === null) throw new Error("happy-dom draws no selection");
  let moving = false;
  const move = (change: () => void) => {
    moving = true;
    try {
      change();
    } finally {
      moving = false;
    }
  };
  const collapse = selection.collapse.bind(selection);
  const setBaseAndExtent = selection.setBaseAndExtent.bind(selection);
  const spies = [
    spyOn(selection, "collapse").mockImplementation((node, offset) =>
      move(() => collapse(node, offset))
    ),
    spyOn(selection, "setBaseAndExtent").mockImplementation(
      (anchor, anchorOffset, focus, focusOffset) =>
        move(() => setBaseAndExtent(anchor, anchorOffset, focus, focusOffset))
    ),
  ];
  const drop = (event: Event) => {
    if (moving) event.stopImmediatePropagation();
  };
  document.addEventListener("selectionchange", drop, { capture: true });
  return () => {
    document.removeEventListener("selectionchange", drop, { capture: true });
    for (const spy of spies) spy.mockRestore();
  };
}

test("the editor takes Enter's caret in a statement as its own in the task that puts it there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const restore = dropSelectionReports();
  const own: { block?: string | null } = {};
  try {
    await editStatement(user, <ReportReadingEditor own={own} />);
    expect(own.block, "the editor's own selection is not in the statement's block").toBe("r1");
  } finally {
    restore();
  }
});

test("Enter on a statement whose block holds no text puts the caret in that block, as the editor's own", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const restore = dropSelectionReports();
  const own: { block?: string | null } = {};
  try {
    await editStatement(user, <ReportReadingEditor own={own} />, [
      ["r0", "The words above the statement."],
      ["r1", ""],
    ]);
    expect(own.block, "the editor's own selection is not in the empty statement's block").toBe(
      "r1"
    );
  } finally {
    restore();
  }
});

async function enterBeforeDrawn(
  user: UserEvent,
  editor: StandInEditor = <div contentEditable suppressContentEditableWarning />
) {
  const entered = await enterStatement(user, editor, [
    node({ id: "comment-2", text: "The last words.", type: "comment" }),
  ]);
  await nextFrame();
  return entered;
}

test("a key that takes the focus out of the row before its editor has drawn the document ends the editing, and the focus stays where the key put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
  await nextFrame();
  await drawStatementBlocks(editable);
  await nextFrame();
  expect(focusedRow(view.container), "the caret took the focus back from the row j moved to").toBe(
    "comment-2"
  );
  expect(
    document.activeElement?.closest('[contenteditable="true"]') ?? null,
    "an editor holds the focus"
  ).toBeNull();
  expect(view.edited.at(-1), "the editing did not end").toBeUndefined();
  expect(
    rowsFor(view.container, "spec#b-r1")[0]?.querySelector('[contenteditable="true"]') ?? null,
    "the statement's row still holds the editor"
  ).toBeNull();
});

test("a key that leaves the focus on the row before its editor has drawn the document still has the caret put in the node's block", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  await user.keyboard("{Delete}");
  expect(focusedRow(view.container), "Delete moved the focus off the row").toBe("spec#b-r1");
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "a Delete pressed before the editor drew the document kept the caret out of the statement"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
});

test("Enter puts no caret in the row's editor until it has drawn the node's own block, and then puts it there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  await drawStatementBlocks(editable, [["r0", "The words above the statement."]]);
  await nextFrame();
  expect(
    document.activeElement,
    "the focus left the row before the editor drew the statement's block"
  ).toBe(statement);
  expect(
    editable.contains(window.getSelection()?.anchorNode ?? null),
    "a caret was put in the editor before it drew the statement's block"
  ).toBe(false);
  await drawStatementBlocks(editable, [["r1", "A statement of the spec."]]);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "the caret did not go into the statement once the editor drew its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
});

test("a press out of the outline before the row's editor has drawn the document keeps the editing and the row, and no caret takes the focus from the control once the editor draws", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const hold = await nodeCaret.loadEditsHold();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    const { control } = controlOutside();
    const statement = rowsFor(view.container, "spec#b-r1")[0];
    if (statement === undefined) throw new Error("the statement's row is not drawn");
    expect(
      statement.querySelector("[data-node-body]"),
      "the statement's row drew no body as it was edited"
    ).not.toBeNull();
    await user.click(control);
    expect(document.activeElement === control, "the press did not focus the control").toBe(true);
    await nextFrame();
    await drawStatementBlocks(editable);
    await act(async () => held.resolve(hold));
    await nextFrame();
    await waitInAct(20);
    expect(document.activeElement === control, "the caret took the focus from the control").toBe(
      true
    );
    expect(
      editable.contains(window.getSelection()?.anchorNode ?? null),
      "a caret went into the editor while the focus was out of the outline"
    ).toBe(false);
    expect(view.edited.at(-1), "the press out of the outline ended the editing").toBe(
      "artifact-spec"
    );
    expect(
      statement.querySelector('[contenteditable="true"]') !== null,
      "the statement's row no longer holds the editor"
    ).toBe(true);
    expect(
      statement.querySelector("[data-node-body]"),
      "the statement's row no longer draws its body"
    ).not.toBeNull();
    expect(
      statement.querySelector("[data-node-card]")?.className,
      "the statement's row no longer looks focused"
    ).toContain(pageFocusedRow);
    expect(view.focusedNode()?.id, "the panel no longer holds the statement's facts").toBe(
      "spec#b-r1"
    );
  } finally {
    load.mockRestore();
  }
});

test("a press out of the outline keeps the editing of a row whose editor never draws the node's block, with the focus where the press put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await enterBeforeDrawn(user);
  const { control } = controlOutside();
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  if (statement === undefined) throw new Error("the statement's row is not drawn");
  await user.click(control);
  expect(document.activeElement === control, "the press did not focus the control").toBe(true);
  await waitInAct(20);
  await nextFrame();
  expect(view.edited.at(-1), "the press out of the outline ended the editing").toBe(
    "artifact-spec"
  );
  expect(document.activeElement === control, "the focus left the control pressed").toBe(true);
  expect(
    statement.querySelector("[data-node-body]"),
    "the statement's row no longer draws its body"
  ).not.toBeNull();
});

test("a key pressed while a press out of the outline is held before the row's caret is placed keeps the editing, and the caret is put off", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const hold = await nodeCaret.loadEditsHold();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    const { control } = controlOutside();
    await user.pointer({ keys: "[MouseLeft>]", target: control });
    expect(document.activeElement === control, "the press did not focus the control").toBe(true);
    await user.keyboard("{Shift}");
    await user.pointer({ keys: "[/MouseLeft]", target: control });
    await waitInAct(20);
    expect(
      view.edited.at(-1),
      "a key pressed while the press out of the outline was held ended the editing"
    ).toBe("artifact-spec");
    await drawStatementBlocks(editable);
    await act(async () => held.resolve(hold));
    await nextFrame();
    await waitInAct(20);
    expect(document.activeElement === control, "the caret took the focus from the control").toBe(
      true
    );
    expect(
      editable.contains(window.getSelection()?.anchorNode ?? null),
      "a caret went into the editor while the focus was out of the outline"
    ).toBe(false);
    expect(view.edited.at(-1), "the editing ended once the editor's hold was on").toBe(
      "artifact-spec"
    );
  } finally {
    load.mockRestore();
  }
});

test("a press on the row below before its editor has drawn the node's block lands on that row, and ends the editing once it is over", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const words = "Words below the outline";
  const below = render(<p>{words}</p>).getByText(words);
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  const next = rowsFor(view.container, "comment-2")[0]?.querySelector<HTMLElement>(
    "[data-node-words]"
  );
  if (statement === undefined || next === null || next === undefined) {
    throw new Error("the outline's rows are not drawn");
  }
  let clicks = 0;
  next.addEventListener("click", () => {
    clicks += 1;
  });
  await drawStatementBlocks(editable, [["r0", "The words above the statement."]]);
  await nextFrame();
  const underPointer = () =>
    statement.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`) === null ? below : next;

  await user.pointer({ keys: "[MouseLeft>]", target: next });
  expect(focusedRow(view.container), "the press did not focus the row below").toBe("comment-2");
  await nextFrame();
  await nextFrame();
  await user.pointer({ keys: "[/MouseLeft]", target: underPointer() });
  expect(
    clicks,
    "the editing ended while the press was held, and its click landed below the row"
  ).toBe(1);

  await waitFor(() => expect(view.edited.at(-1), "the editing did not end").toBeUndefined());
  expect(focusedRow(view.container), "the focus left the row pressed").toBe("comment-2");
});

test("a later act that takes the focus out of the outline ends the editing of a row whose editor never draws the node's block, and lets go of the row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const { control } = controlOutside();
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  if (statement === undefined) throw new Error("the statement's row is not drawn");
  await user.keyboard("{Shift}");
  expect(document.activeElement, "Shift moved the focus off the row").toBe(statement);
  await user.tab();
  expect(document.activeElement, "Tab from the row did not stop in its editor").toBe(editable);
  await user.tab();
  expect(document.activeElement, "Tab alone left the row's editor").toBe(editable);
  armListTabExit(editable);
  await user.tab();
  expect(document.activeElement, "Tab did not leave the outline").toBe(control);
  await waitFor(() => expect(view.edited.at(-1), "the editing went on").toBeUndefined());
  expect(document.activeElement, "the focus left the control Tab moved it to").toBe(control);
  await waitFor(() =>
    expect(
      statement.querySelector("[data-node-body]"),
      "the statement's row still draws its body"
    ).toBeNull()
  );
  expect(
    statement.querySelector("[data-node-card]")?.className,
    "the statement's row still looks focused"
  ).not.toContain(pageFocusedRow);
  expect(view.focusedNode(), "the panel still holds the statement's facts").toBeUndefined();
});

test("a key that takes the focus to a control inside the row before its editor draws ends the editing there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  const inner = statement?.querySelector<HTMLElement>("button");
  if (inner === null || inner === undefined)
    throw new Error("the statement's row draws no control");
  await user.keyboard("{Shift}");
  await act(async () => inner.focus());
  expect(document.activeElement, "the control inside the row did not take the focus").toBe(inner);
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() => expect(view.edited.at(-1), "the editing did not end").toBeUndefined());
  expect(document.activeElement, "the caret took the focus from the row's control").toBe(inner);
});

test("a press inside the row's editor before it has drawn the node's block keeps the editing on, and the caret goes into that block once it is drawn", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  await user.click(editable);
  expect(view.edited.at(-1), "the press inside the editor ended the editing").toBe("artifact-spec");
  expect(document.activeElement, "the press did not focus the editor").toBe(editable);
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "the caret did not go into the statement once the editor drew its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
});

test("a focus a script moves out of the row before its editor has drawn the document leaves the editing on, and the caret goes into the node's block", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const { control } = controlOutside();
  await act(async () => control.focus());
  expect(document.activeElement, "the script did not focus the control").toBe(control);
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "a focus a script moved before the editor drew the document kept the caret out of the statement"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
});

test("a caret the editor drops or moves goes back to the node's block until the reader acts", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const editable = await editStatement(user);
  const caretInStatement = () => document.activeElement === editable && caretBlock() === "r1";
  const selectAbove = () =>
    act(async () => {
      const words = editable.querySelector('[data-block-id="r0"]')?.firstChild;
      if (words === null || words === undefined) throw new Error("the editor draws no r0");
      window.getSelection()?.collapse(words, 0);
      document.dispatchEvent(new Event("selectionchange"));
    });

  await remakeInPlace(editable);
  expect(caretInStatement(), "the caret the editor dropped was not put back").toBe(true);
  await selectAbove();
  expect(caretInStatement(), "the caret the editor moved was not put back").toBe(true);

  await user.keyboard("{Shift}");
  const statement = wordsOf(editable, "r1");
  await select(statement, 5);
  expect(
    window.getSelection()?.anchorOffset,
    "the caret was moved back after the reader acted"
  ).toBe(5);
});

const BLOCKS_AROUND: StatementBlocks = [
  ["r0", "The words above the statement."],
  ["r1", "A statement of the spec."],
  ["r2", "The words below the statement."],
];

function wordsOf(editable: HTMLElement, id: string): Text {
  const words = editable.querySelector(`[data-block-id="${id}"]`)?.firstChild;
  if (!(words instanceof Text)) throw new Error(`the editor draws no ${id}`);
  return words;
}

function select(
  anchor: Node,
  anchorOffset: number,
  focus: Node = anchor,
  focusOffset: number = anchorOffset
): Promise<void> {
  return act(async () => {
    window.getSelection()?.setBaseAndExtent(anchor, anchorOffset, focus, focusOffset);
    document.dispatchEvent(new Event("selectionchange"));
  });
}

function selected(): [anchor: string, focus: string] {
  const selection = window.getSelection();
  const placeOf = (node: Node | null | undefined, offset: number | undefined) => {
    const element = node instanceof Element ? node : node?.parentElement;
    const block = element?.closest("[data-block-id]")?.getAttribute("data-block-id") ?? "-";
    return `${block}${node instanceof Text ? "" : "(element)"}:${offset}`;
  };
  return [
    placeOf(selection?.anchorNode, selection?.anchorOffset),
    placeOf(selection?.focusNode, selection?.focusOffset),
  ];
}

function pressIn(editable: HTMLElement, key: string, modifiers: KeyboardEventInit = {}): boolean {
  return editable.dispatchEvent(
    new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...modifiers })
  );
}

async function leaveByTab(user: UserEvent, editable: HTMLElement, shift = false): Promise<void> {
  pressIn(editable, "m", { ctrlKey: true });
  await user.tab({ shift });
}

const WAY_OUT_LINE = "To leave the text, press Control+M, then Tab.";

function wayOutLine(): string | null | undefined {
  return document.querySelector(".proof-tab-stays")?.textContent;
}

interface LiveBlock {
  readonly attrs?: Readonly<Record<string, string | number | readonly string[]>>;
  readonly content?: readonly (LiveBlock | LiveText)[];
  readonly type: string;
}

interface LiveText {
  readonly text: string;
  readonly type: "text";
}

function roomBlock(block: LiveBlock): Y.XmlElement {
  const element = new Y.XmlElement(block.type);
  const attributes = element as Y.XmlElement<Record<string, string | number | readonly string[]>>;
  for (const [name, value] of Object.entries(block.attrs ?? {})) {
    attributes.setAttribute(name, value);
  }
  element.insert(
    0,
    (block.content ?? []).map((child) =>
      "text" in child ? new Y.XmlText(child.text) : roomBlock(child)
    )
  );
  return element;
}

function paragraph(blockId: string, words: string): LiveBlock {
  return { attrs: { blockId }, content: [{ text: words, type: "text" }], type: "paragraph" };
}

function heading(blockId: string, level: number, words: string): LiveBlock {
  return { attrs: { blockId, level }, content: [{ text: words, type: "text" }], type: "heading" };
}

function liveBlocks(
  statement: LiveBlock = paragraph("r1", "A statement of the spec.")
): LiveBlock[] {
  return [
    paragraph("r0", "The words above the statement."),
    statement,
    paragraph("r2", "The words below the statement."),
  ];
}

interface LiveRoom {
  readonly browser: Y.Doc;
  editor?: EditorHandle;
  readonly server: Y.Doc;
}

function liveRoom(): LiveRoom {
  const browser = new Y.Doc();
  const server = new Y.Doc();
  for (const [from, to] of [
    [server, browser],
    [browser, server],
  ] as const) {
    from.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== "relay") Y.applyUpdate(to, update, "relay");
    });
  }
  return { browser, server };
}

function LiveEditor({
  blocks,
  handlers,
  room,
}: {
  blocks: readonly LiveBlock[];
  handlers: RowEditorHandlers;
  room: LiveRoom;
}): ReactNode {
  const root = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    const parent = root.current;
    if (parent === null) return;
    let live = true;
    let made: EditorHandle | undefined;
    let unbindMarks = () => {};
    const held = room.server.getXmlFragment("prosemirror");
    if (held.length === 0) held.insert(0, blocks.map(roomBlock));
    void createEditor(parent, {
      awareness: null,
      beforeBuild: (view) => {
        if (live) handlers.constructed({ view });
      },
      blockSchema: compiledBlockSchema,
      onAskBlockHosts: () => {},
      user: { color: "#f59e0b", name: "alice" },
      watchPicture: () => () => {},
      ydoc: room.browser,
    }).then((handle) => {
      if (!live) {
        void handle.destroy();
        return;
      }
      made = handle;
      room.editor = handle;
      handlers.handle(handle);
      unbindMarks = bindRemoteMarks(room.browser, handle);
    });
    return () => {
      live = false;
      if (made === undefined) return;
      unbindMarks();
      void made.destroy();
      handlers.handle(undefined);
    };
  }, [blocks, handlers, room]);
  return <div ref={root} />;
}

function madeEditor(room: LiveRoom, missing: string): Promise<EditorHandle> {
  return waitFor(() => {
    if (room.editor === undefined) throw new Error(missing);
    return room.editor;
  });
}

async function editLive(
  user: UserEvent,
  blocks: readonly LiveBlock[] = liveBlocks()
): Promise<{ editable: HTMLElement; room: LiveRoom; view: EditorView }> {
  const room = liveRoom();
  const editable = await editStatement(
    user,
    (handlers) => <LiveEditor blocks={blocks} handlers={handlers} room={room} />,
    []
  );
  const { view } = await madeEditor(room, "the row's editor was never made");
  return { editable, room, view };
}

function blocksOf(view: EditorView): string[] {
  const blocks: string[] = [];
  const { doc } = view.state;
  doc.descendants((node, position) => {
    if (!node.isBlock) return false;
    const id = typeof node.attrs.blockId === "string" ? node.attrs.blockId : "-";
    const type = node.type.name === "heading" ? `heading ${node.attrs.level}` : node.type.name;
    const depth = doc.resolve(position).depth;
    blocks.push(`${depth} ${id} ${type}${node.isTextblock ? `: ${node.textContent}` : ""}`);
    return true;
  });
  return blocks;
}

test("Ctrl+Home and Ctrl+End in a row's editor stop at the node's block's start and end, as the editor's own", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const restore = dropSelectionReports();
  const own: { block?: string | null; offset?: number } = {};
  try {
    const editable = await editStatement(user, <ReportReadingEditor own={own} />, BLOCKS_AROUND);
    const statement = wordsOf(editable, "r1");
    const end = statement.length;
    await select(statement, 5);
    for (const [key, modifiers, offset] of [
      ["End", { ctrlKey: true }, end],
      ["Home", { ctrlKey: true }, 0],
      ["End", { metaKey: true }, end],
      ["Home", { metaKey: true }, 0],
      ["ArrowDown", { metaKey: true }, end],
      ["ArrowUp", { metaKey: true }, 0],
    ] as const) {
      const name = `${Object.keys(modifiers)[0]}+${key}`;
      expect(pressIn(editable, key, modifiers), `${name} was left to the editor`).toBe(false);
      expect(selected(), `${name} put the caret elsewhere`).toEqual([
        `r1:${offset}`,
        `r1:${offset}`,
      ]);
      expect([own.block, own.offset], `the editor's own selection is not ${name}'s`).toEqual([
        "r1",
        offset,
      ]);
    }
    await select(statement, 5);
    expect(pressIn(editable, "End", { ctrlKey: true, shiftKey: true })).toBe(false);
    expect(selected(), "Shift+Ctrl+End did not extend the selection to the block's end").toEqual([
      "r1:5",
      `r1:${end}`,
    ]);
    expect(pressIn(editable, "Home", { ctrlKey: true, shiftKey: true })).toBe(false);
    expect(selected(), "Shift+Ctrl+Home did not extend the selection to the block's start").toEqual(
      ["r1:5", "r1:0"]
    );
  } finally {
    restore();
  }
});

test("Ctrl+A in a row's editor selects the node's block alone, and a Mac's is left to the editor", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const editable = await editStatement(user, undefined, BLOCKS_AROUND);
  const statement = wordsOf(editable, "r1");
  const whole: [string, string] = ["r1:0", `r1:${statement.length}`];
  for (const modifiers of [{ ctrlKey: true }, { metaKey: true }]) {
    await select(statement, 5);
    expect(pressIn(editable, "a", modifiers), "select-all was left to the editor").toBe(false);
    expect(selected(), "select-all selected other than the block's text").toEqual(whole);
  }
  Object.defineProperty(navigator, "platform", { configurable: true, value: "MacIntel" });
  try {
    await select(statement, 5);
    expect(pressIn(editable, "a", { ctrlKey: true }), "a Mac's Ctrl+A was not left to it").toBe(
      true
    );
    expect(selected(), "a Mac's Ctrl+A moved the caret itself").toEqual(["r1:5", "r1:5"]);
    expect(pressIn(editable, "a", { metaKey: true }), "a Mac's Meta+A was left to the editor").toBe(
      false
    );
    expect(selected(), "a Mac's Meta+A selected other than the block's text").toEqual(whole);
  } finally {
    Reflect.deleteProperty(navigator, "platform");
  }
});

function statementOnTwoLines(statement: Text): () => void {
  const boxes = spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
    const top = this.startContainer === statement && this.startOffset > 10 ? 120 : 100;
    return [new DOMRect(0, top, 0, 20)] as unknown as DOMRectList;
  });
  return () => boxes.mockRestore();
}

test("the keys that move past the node's block's edges stop at those edges", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const editable = await editStatement(user, undefined, BLOCKS_AROUND);
  const statement = wordsOf(editable, "r1");
  const end = statement.length;
  const lines = statementOnTwoLines(statement);
  try {
    for (const [at, key, modifiers, refused] of [
      [0, "ArrowUp", {}, true],
      [5, "ArrowUp", {}, true],
      [15, "ArrowUp", {}, false],
      [15, "ArrowDown", {}, true],
      [5, "ArrowDown", {}, false],
      [0, "ArrowLeft", {}, true],
      [0, "ArrowLeft", { ctrlKey: true }, true],
      [5, "ArrowLeft", {}, false],
      [end, "ArrowRight", {}, true],
      [5, "ArrowRight", {}, false],
      [5, "PageUp", {}, true],
      [5, "PageDown", {}, true],
    ] as const) {
      await select(statement, at);
      const name = `${Object.keys(modifiers).join("+")} ${key} at ${at}`;
      expect(!pressIn(editable, key, modifiers), `${name} refused: ${!refused}`).toBe(refused);
      expect(selected(), `${name} moved the caret`).toEqual([`r1:${at}`, `r1:${at}`]);
    }
    await select(statement, 5);
    expect(pressIn(editable, "ArrowUp", { shiftKey: true })).toBe(false);
    expect(selected(), "Shift+Up on the first line did not extend to the block's start").toEqual([
      "r1:5",
      "r1:0",
    ]);
    await select(statement, 15);
    expect(pressIn(editable, "ArrowDown", { shiftKey: true })).toBe(false);
    expect(selected(), "Shift+Down on the last line did not extend to the block's end").toEqual([
      "r1:15",
      `r1:${end}`,
    ]);
  } finally {
    lines();
  }
});

function typeInEditor(view: EditorView, text: string): void {
  act(() => {
    for (const letter of text) {
      const { from, to } = view.state.selection;
      const typed = () => view.state.tr.insertText(letter, from, to);
      const taken = view.someProp("handleTextInput", (handle) =>
        handle(view, from, to, letter, typed)
      );
      if (taken !== true) view.dispatch(typed());
    }
  });
}

function withWords(before: readonly string[], id: string, words: string): string[] {
  return before.map((line) =>
    line.startsWith(`0 ${id} `) ? line.replace(/: .*$/s, `: ${words}`) : line
  );
}

test("Backspace at the node's block's start and Delete at its end join nothing to the block beside it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  const end = wordsOf(editable, "r1").length;
  for (const [at, key, modifiers] of [
    [0, "Backspace", {}],
    [0, "Backspace", { ctrlKey: true }],
    [end, "Delete", {}],
    [end, "Delete", { ctrlKey: true }],
  ] as const) {
    await select(wordsOf(editable, "r1"), at);
    pressIn(editable, key, modifiers);
    const name = `${Object.keys(modifiers).join("+")} ${key} at ${at}`;
    expect(blocksOf(view), `${name} changed the document`).toEqual(before);
  }
  await select(wordsOf(editable, "r1"), 5);
  expect(pressIn(editable, "Backspace"), "Backspace inside the block was not the browser's").toBe(
    true
  );
  typeInEditor(view, "Y");
  expect(blocksOf(view), "a letter typed inside the block did not go in").toEqual(
    withWords(before, "r1", "A staYtement of the spec.")
  );
});

test("Enter in a row's editor is refused where it would split the node's block in two", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  await select(wordsOf(editable, "r1"), 5);
  pressIn(editable, "Enter");
  expect(blocksOf(view), "Enter split the node's block").toEqual(before);
  pressIn(editable, "Enter", { shiftKey: true });
  expect(blocksOf(view), "Shift+Enter put no line break in the paragraph").toEqual(
    withWords(before, "r1", "A sta\ntement of the spec.")
  );
});

test("Enter and a paste of two paragraphs in a typed block of a row's editor make paragraphs inside it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(
    user,
    liveBlocks({
      attrs: { blockId: "r1" },
      content: [
        { content: [{ text: "A statement of the spec.", type: "text" }], type: "paragraph" },
      ],
      type: "requirement",
    })
  );
  const before = blocksOf(view);
  const words = editable.querySelector('[data-block-id="r1"] p')?.firstChild;
  if (!(words instanceof Text)) throw new Error("the editor draws no words in the requirement");
  await select(words, 5);
  const inRequirement = () => {
    const requirement = view.state.doc.child(1);
    const inside: string[] = [];
    requirement.forEach((child) => {
      inside.push(child.textContent);
    });
    return [requirement.type.name, requirement.attrs.blockId, ...inside];
  };
  pressIn(editable, "Enter");
  expect(inRequirement(), "Enter made no paragraph inside the requirement").toEqual([
    "requirement",
    "r1",
    "A sta",
    "tement of the spec.",
  ]);
  pasteIn(editable, "Two\n\nparagraphs");
  expect(inRequirement(), "two paragraphs pasted did not go into the requirement").toEqual([
    "requirement",
    "r1",
    "A sta",
    "Two",
    "paragraphstement of the spec.",
  ]);
  expect(
    [blocksOf(view)[0], blocksOf(view).at(-1)],
    "an edit in the requirement changed the blocks beside it"
  ).toEqual([before[0], before.at(-1)]);
});

test("the keys that would change the node's heading's level or lines leave it as it was", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user, liveBlocks(heading("r1", 2, "A heading")));
  const before = blocksOf(view);
  for (const [key, modifiers] of [
    ["Delete", {}],
    ["Backspace", {}],
    ["0", { altKey: true, ctrlKey: true }],
    ["Enter", { shiftKey: true }],
  ] as const) {
    await select(wordsOf(editable, "r1"), 0);
    pressIn(editable, key, modifiers);
    const name = `${Object.keys(modifiers).join("+")} ${key}`;
    expect(blocksOf(view), `${name} at the heading's start changed the document`).toEqual(before);
  }
  await select(wordsOf(editable, "r1"), 0);
  typeInEditor(view, "# ");
  expect(blocksOf(view), "`# ` typed at the heading's start changed its level").toEqual(
    withWords(before, "r1", "#A heading")
  );
  expect(view.state.doc.child(1).attrs.id, "the heading's name did not follow its words").toBe(
    "#a-heading"
  );
});

test("the keys that would change a block inside the node's decision leave it as it was", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const blocks = liveBlocks({
    attrs: { blockId: "r1" },
    content: [
      {
        attrs: { level: 3 },
        content: [{ text: "Ship behind a flag", type: "text" }],
        type: "heading",
      },
      { content: [{ text: "We ship it behind a flag.", type: "text" }], type: "paragraph" },
    ],
    type: "decision",
  });
  const room = liveRoom();
  const { editable } = await enterStatement(user, (handlers) => (
    <LiveEditor blocks={blocks} handlers={handlers} room={room} />
  ));
  const caretInDecision = () => {
    const anchor = window.getSelection()?.anchorNode;
    const element = anchor instanceof Element ? anchor : anchor?.parentElement;
    return element?.closest('[data-block-id="r1"]') != null;
  };
  await waitFor(
    () =>
      expect(
        document.activeElement === editable && caretInDecision(),
        "Enter did not put the caret in the decision"
      ).toBe(true),
    { timeout: 10_000 }
  );
  const { view } = await madeEditor(room, "the row's editor was never made");
  const wordsIn = (tag: "h3" | "p"): Text => {
    const drawn = editable.querySelector(`[data-block-id="r1"] ${tag}`)?.firstChild;
    if (!(drawn instanceof Text)) throw new Error(`the editor draws no ${tag} in the decision`);
    return drawn;
  };
  const shapes = (lines: readonly string[]) => lines.map((line) => line.replace(/^1 \S+ /, "1 "));
  const before = blocksOf(view);
  const inside = (lines: readonly string[], type: string, text: string) =>
    lines.map((line) => (line.startsWith(`1 ${type}: `) ? `1 ${type}: ${text}` : line));
  for (const [tag, key, modifiers] of [
    ["h3", "Delete", {}],
    ["h3", "Backspace", {}],
    ["h3", "0", { altKey: true, ctrlKey: true }],
    ["p", "Backspace", {}],
    ["p", "1", { altKey: true, ctrlKey: true }],
  ] as const) {
    await select(wordsIn(tag), 0);
    pressIn(editable, key, modifiers);
    const name = `${Object.keys(modifiers).join("+")} ${key} at the ${tag}'s start`;
    expect(blocksOf(view), `${name} changed the document`).toEqual(before);
  }
  await select(wordsIn("p"), 0);
  typeInEditor(view, "# ");
  const typed = inside(shapes(before), "paragraph", "#We ship it behind a flag.");
  expect(shapes(blocksOf(view)), "`# ` typed at the words' start made them a heading").toEqual(
    typed
  );
  await select(wordsIn("h3"), 4);
  typeInEditor(view, "Y");
  expect(shapes(blocksOf(view)), "a letter typed in the heading did not go in").toEqual(
    inside(typed, "heading 3", "ShipY behind a flag")
  );
});

for (const [key, side, at, remaining] of [
  ["Backspace", "before", 0, "A heading"],
  ["Delete", "after", 1, "Y heading"],
] as const) {
  test(`${key} right after ArrowRight at the node's heading's start deletes the letter ${side} the caret`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const { editable, view } = await editLive(user, liveBlocks(heading("r1", 2, "YA heading")));
    const before = blocksOf(view);
    const restore = dropSelectionReports();
    try {
      const words = wordsOf(editable, "r1");
      const ownOffset = () => view.state.selection.$head.parentOffset;
      expect(
        [caretBlock(), ownOffset()],
        "the editor's own caret is not at the heading's start"
      ).toEqual(["r1", 0]);
      expect(pressIn(editable, "ArrowRight"), "ArrowRight was not left to the browser").toBe(true);
      window.getSelection()?.collapse(words, 1);
      expect(ownOffset(), "the editor read the move before the browser reported it").toBe(0);
      if (pressIn(editable, key)) {
        await changePage(() => {
          words.deleteData(at, 1);
          window.getSelection()?.collapse(words, at);
        });
      }
      expect(
        blocksOf(view),
        `${key} right after ArrowRight did not delete the letter ${side} the caret`
      ).toEqual(withWords(before, "r1", remaining));
    } finally {
      restore();
    }
  });
}

test("Ctrl+B right after Shift+ArrowRight in the node's paragraph bolds the letters selected", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, room, view } = await editLive(
    user,
    liveBlocks(paragraph("r1", "Bold the first two letters."))
  );
  const editor = room.editor;
  if (editor === undefined) throw new Error("the row's editor was never made");
  const before = editor.getMarkdown();
  const restore = dropSelectionReports();
  try {
    const words = wordsOf(editable, "r1");
    const ownSelection = () => {
      const { $anchor, $head } = view.state.selection;
      return [$anchor.parentOffset, $head.parentOffset];
    };
    expect(
      [caretBlock(), ...ownSelection()],
      "the editor's own caret is not at the paragraph's start"
    ).toEqual(["r1", 0, 0]);
    for (const end of [1, 2]) {
      expect(
        pressIn(editable, "ArrowRight", { shiftKey: true }),
        `Shift+ArrowRight to ${end} was not left to the browser`
      ).toBe(true);
      window.getSelection()?.setBaseAndExtent(words, 0, words, end);
    }
    expect(
      ownSelection(),
      "the editor read the last move before the browser reported it"
    ).not.toEqual([0, 2]);
    const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
    pressIn(editable, "b", { [mod]: true });
    expect(editor.getMarkdown(), "Ctrl+B did not bold the two letters selected").toBe(
      before.replace("Bold the", "**Bo**ld the")
    );
  } finally {
    restore();
  }
});

test("an input method's key has the row's editor read no caret, and a plain Backspace after it does", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user, liveBlocks(heading("r1", 2, "YA heading")));
  const before = blocksOf(view);
  const restore = dropSelectionReports();
  try {
    const words = wordsOf(editable, "r1");
    const ownOffset = () => view.state.selection.$head.parentOffset;
    expect(
      [caretBlock(), ownOffset()],
      "the editor's own caret is not at the heading's start"
    ).toEqual(["r1", 0]);
    expect(pressIn(editable, "ArrowRight"), "ArrowRight was not left to the browser").toBe(true);
    window.getSelection()?.collapse(words, 1);
    expect(ownOffset(), "the editor read the move before the browser reported it").toBe(0);
    for (const [key, modifiers] of [
      ["Process", KEY_CODE_229],
      ["a", { ...COMPOSING, keyCode: 229 }],
      ["Backspace", { ...COMPOSING, keyCode: 229 }],
      ["Backspace", KEY_CODE_229],
    ] as const) {
      pressIn(editable, key, modifiers);
      expect(ownOffset(), `${key} pressed in a composition had the editor read the caret`).toBe(0);
    }
    expect(ownOffset(), "the editor read the caret during the composition").toBe(0);
    if (pressIn(editable, "Backspace")) {
      await changePage(() => {
        words.deleteData(0, 1);
        window.getSelection()?.collapse(words, 0);
      });
    }
    expect(
      blocksOf(view),
      "Backspace after the composition did not delete the letter before the caret"
    ).toEqual(withWords(before, "r1", "A heading"));
  } finally {
    restore();
  }
});

test("Ctrl+C on a touch selection the row's editor holds leaves its action bar showing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const words = wordsOf(editable, "r1");
  await act(async () => {
    editable.dispatchEvent(new Event("touchstart", { bubbles: true }));
    editable.dispatchEvent(new Event("touchend", { bubbles: true }));
  });
  await select(words, 2, words, 11);
  const { $anchor, $head } = view.state.selection;
  expect(
    [$anchor.parentOffset, $head.parentOffset],
    "the editor did not take the reader's selection as its own"
  ).toEqual([2, 11]);
  const bar = () =>
    editable.parentElement?.querySelector<HTMLElement>(":scope > .dispatch-action-bar")?.style
      .display;
  await waitFor(
    () => expect(bar(), "the action bar did not show the touch selection").toBe("flex"),
    {
      timeout: 2_000,
    }
  );
  const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
  pressIn(editable, "c", { [mod]: true });
  expect(bar(), "Ctrl+C on the selection the editor holds hid the action bar").toBe("flex");
});

test("the editor's block shortcuts leave the node's paragraph, and the blocks around it, as they were", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  for (const [key, modifiers] of [
    ["1", { altKey: true, ctrlKey: true }],
    ["B", { code: "KeyB", ctrlKey: true, keyCode: 66, shiftKey: true }],
    ["7", { altKey: true, ctrlKey: true }],
    ["8", { altKey: true, ctrlKey: true }],
    ["c", { altKey: true, ctrlKey: true }],
  ] as const) {
    await select(wordsOf(editable, "r1"), 5);
    pressIn(editable, key, modifiers);
    const name = `${Object.keys(modifiers).join("+")} ${key}`;
    expect(blocksOf(view), `${name} changed the document`).toEqual(before);
  }
  await select(wordsOf(editable, "r1"), 0);
  typeInEditor(view, "# ");
  expect(blocksOf(view), "`# ` typed at the paragraph's start made it a heading").toEqual(
    withWords(before, "r1", "#A statement of the spec.")
  );
});

function listItem(blockId: string, block: LiveBlock): LiveBlock {
  return { attrs: { blockId }, content: [block], type: "list_item" };
}

test("Tab and Shift+Tab in a list item leave the node's block in its list item", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user, [
    {
      attrs: { blockId: "l" },
      content: [
        listItem("i0", paragraph("r0", "The item above the statement.")),
        listItem("i1", paragraph("r1", "A statement of the spec.")),
        listItem("i2", paragraph("r2", "The item below the statement.")),
      ],
      type: "bullet_list",
    },
  ]);
  const before = blocksOf(view);
  for (const [key, modifiers] of [
    ["Tab", {}],
    ["]", { ctrlKey: true }],
    ["[", { ctrlKey: true }],
    ["Tab", { shiftKey: true }],
  ] as const) {
    const name = `${Object.keys(modifiers).join("+")} ${key}`;
    await select(wordsOf(editable, "r1"), 5);
    expect(view.hasFocus(), `the editor was not focused for ${name}`).toBe(true);
    await act(async () => {
      pressIn(editable, key, modifiers);
    });
    expect(blocksOf(view), `${name} moved the list item`).toEqual(before);
    if (key === "Tab") {
      expect(wayOutLine(), `${name} did not name the way out`).toBe(WAY_OUT_LINE);
    }
  }
});

test("Tab right after the caret moved to the next item of the node's list sinks that item", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const item = (words: string): LiveBlock => ({
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "list_item",
  });
  const { editable, view } = await editLive(
    user,
    liveBlocks({
      attrs: { blockId: "r1" },
      content: [item("The first item."), item("The second item."), item("The third item.")],
      type: "bullet_list",
    })
  );
  const [, second, third] = Array.from(
    editable.querySelectorAll('[data-block-id="r1"] p'),
    (paragraph) => paragraph.firstChild
  );
  if (!(second instanceof Text) || !(third instanceof Text)) {
    throw new Error("the editor draws no three items in the node's list");
  }
  const ownItem = () => view.state.selection.$head.parent.textContent;
  const restore = dropSelectionReports();
  try {
    await select(second, 3);
    expect(ownItem(), "the editor's own caret is not in the second item").toBe("The second item.");
    window.getSelection()?.collapse(third, 3);
    expect(ownItem(), "the editor read the move before the browser reported it").toBe(
      "The second item."
    );
    pressIn(editable, "Tab");
    const outline = blocksOf(view).flatMap((line) => {
      const read = /^(\d+) \S+ paragraph: (.*)$/s.exec(line);
      return read === null ? [] : [`${read[1]} ${read[2]}`];
    });
    expect(outline, "Tab did not sink the item the caret moved to").toEqual([
      "0 The words above the statement.",
      "2 The first item.",
      "2 The second item.",
      "4 The third item.",
      "0 The words below the statement.",
    ]);
  } finally {
    restore();
  }
});

test("Tab and Shift+Tab sink an item of the node's numbered list and lift it back", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const item = (words: string): LiveBlock => ({
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "list_item",
  });
  const { editable, view } = await editLive(
    user,
    liveBlocks({
      attrs: { blockId: "r1", order: 4 },
      content: [item("The first item."), item("The second item.")],
      type: "ordered_list",
    })
  );
  const second = editable.querySelectorAll('[data-block-id="r1"] p')[1]?.firstChild;
  if (!(second instanceof Text)) throw new Error("the editor draws no second item in the list");
  const outline = () =>
    blocksOf(view).flatMap((line) => {
      const read = /^(\d+) \S+ paragraph: (.*)$/s.exec(line);
      return read === null ? [] : [`${read[1]} ${read[2]}`];
    });
  const top = [
    "0 The words above the statement.",
    "2 The first item.",
    "2 The second item.",
    "0 The words below the statement.",
  ];
  await select(second, 3);
  pressIn(editable, "Tab");
  expect(outline(), "Tab did not sink the second item").toEqual([
    "0 The words above the statement.",
    "2 The first item.",
    "4 The second item.",
    "0 The words below the statement.",
  ]);
  pressIn(editable, "Tab", { shiftKey: true });
  expect(outline(), "Shift+Tab did not lift the second item back into the node's list").toEqual(
    top
  );
  expect(view.state.doc.child(1).attrs.order, "the node's list numbers from another start").toBe(4);
});

function taskServing(blockId: string, words: string): LiveBlock {
  return {
    attrs: { blockId, serves: [`dispatch://${KEY}/spec#b-r0`] },
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "plan_task",
  };
}

function linkOf(editable: HTMLElement, blockId: string): HTMLElement {
  const link = editable.querySelector<HTMLElement>(`[data-block-id="${blockId}"] header a[href]`);
  if (link === null) throw new Error(`the editor draws no link in ${blockId}`);
  return link;
}

function rowLetGo(row: HTMLElement): boolean {
  return (
    row.querySelector('[contenteditable="true"]') === null &&
    row.querySelector("[data-node-body]") === null &&
    row.querySelector("[data-node-card]")?.className.includes(pageFocusedRow) !== true
  );
}

test("Tab alone stays in the row's editor, and after Control+M it goes past a control another block draws to the first tab stop after its box, and ends the editing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user, [
    paragraph("r0", "The words above the statement."),
    paragraph("r1", "A statement of the spec."),
    taskServing("t2", "The task below the statement."),
  ]);
  const outside = controlOutside();
  const link = linkOf(editable, "t2");
  const row = editable.closest<HTMLElement>("[data-node-row]");
  if (row === null) throw new Error("the statement's row does not hold the editor");
  const before = blocksOf(view);
  await user.tab();
  expect(document.activeElement === editable, "Tab alone left the row's editor").toBe(true);
  expect(wayOutLine(), "Tab alone did not name the way out").toBe(WAY_OUT_LINE);
  await leaveByTab(user, editable);
  expect(document.activeElement === link, "Tab stopped on the link the next block draws").toBe(
    false
  );
  expect(
    document.activeElement === outside.control,
    "Tab from the row's editor did not go to the first tab stop after its box"
  ).toBe(true);
  expect(blocksOf(view), "Tab changed the document").toEqual(before);
  await waitFor(() =>
    expect(rowLetGo(row), "the row kept its editing, its body or its focused look").toBe(true)
  );
});

test("Shift+Tab alone stays in the row's editor, and after Control+M it goes to the row past a control another block draws, and ends the editing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const row = editable.closest<HTMLElement>("[data-node-row]");
  const box = editable.closest<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
  if (row === null || box === null) throw new Error("the statement's row does not hold the editor");
  const aside = document.createElement("aside");
  aside.setAttribute("aria-label", "Block references");
  const above = document.createElement("button");
  above.type = "button";
  above.setAttribute("aria-label", "1 references on block r0");
  above.setAttribute("data-block-references", "r0");
  aside.append(above);
  box.prepend(aside);
  const before = blocksOf(view);
  await user.tab({ shift: true });
  expect(document.activeElement === editable, "Shift+Tab alone left the row's editor").toBe(true);
  await leaveByTab(user, editable, true);
  expect(
    document.activeElement === above,
    "Shift+Tab stopped on the references button of the block above"
  ).toBe(false);
  expect(
    document.activeElement === row,
    "Shift+Tab from the row's editor did not go to the row"
  ).toBe(true);
  expect(blocksOf(view), "Shift+Tab changed the document").toEqual(before);
  await waitFor(() =>
    expect(row.querySelector('[contenteditable="true"]') === null, "the editing did not end").toBe(
      true
    )
  );
  await nextFrame();
  expect(document.activeElement === row, "the focus left the row as the editing ended").toBe(true);
});

test.each([
  ["isComposing", COMPOSING],
  ["keyCode 229", KEY_CODE_229],
] as const)(
  "a Tab pressed in an input-method composition in the row's editor, marked by %s, leaves the editing and the focus as they were, and a Tab that the editor lets go ends the editing",
  async (_mark, modifiers) => {
    setViewport(1440);
    const user = userEvent.setup();
    const { editable, view } = await caretInStatement(user);
    const outside = controlOutside();
    await act(async () => {
      pressIn(editable, "Tab", modifiers);
    });
    await nextFrame();
    expect(
      document.activeElement === editable,
      "a Tab pressed in a composition moved the focus out of the row's editor"
    ).toBe(true);
    expect(view.edited.at(-1), "a Tab pressed in a composition ended the editing").toBe(
      "artifact-spec"
    );
    await act(async () => {
      pressIn(editable, "Tab");
    });
    expect(
      document.activeElement === outside.control,
      "a Tab that the editor let go did not leave the row for the first tab stop after its box"
    ).toBe(true);
    await waitFor(() =>
      expect(
        view.edited.at(-1),
        "a Tab that the editor let go did not end the editing"
      ).toBeUndefined()
    );
  }
);

test("Tab from the row's editor stops at a link the node's own block draws, and the editing stays", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable } = await editLive(user, [
    paragraph("r0", "The words above the statement."),
    taskServing("r1", "A statement of the spec."),
    taskServing("t2", "The task below the statement."),
  ]);
  const outside = controlOutside();
  const row = editable.closest<HTMLElement>("[data-node-row]");
  if (row === null) throw new Error("the statement's row does not hold the editor");
  await leaveByTab(user, editable);
  expect(
    document.activeElement === linkOf(editable, "r1"),
    "Tab did not stop at the link the node's block draws"
  ).toBe(true);
  await nextFrame();
  expect(
    row.querySelector('[contenteditable="true"]') === editable,
    "the editing ended at a link of the node's block"
  ).toBe(true);
  await user.tab();
  expect(
    document.activeElement === outside.control,
    "Tab from the node's link did not go to the first tab stop after the editor's box"
  ).toBe(true);
  await waitFor(() =>
    expect(rowLetGo(row), "the row kept its editing, its body or its focused look").toBe(true)
  );
});

test("Tab from the row's editor stops at each control of the action bar its selection shows, and the editing stays", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable } = await editLive(user, [
    paragraph("r0", "The words above the statement."),
    paragraph("r1", "A statement of the spec."),
    taskServing("t2", "The task below the statement."),
  ]);
  const outside = controlOutside();
  const row = editable.closest<HTMLElement>("[data-node-row]");
  if (row === null) throw new Error("the statement's row does not hold the editor");
  const words = wordsOf(editable, "r1");
  await act(async () => {
    editable.dispatchEvent(new Event("touchstart", { bubbles: true }));
    editable.dispatchEvent(new Event("touchend", { bubbles: true }));
  });
  await select(words, 2, words, 11);
  await waitFor(
    () =>
      expect(
        editable.parentElement?.querySelector<HTMLElement>(":scope > .dispatch-action-bar")?.style
          .display,
        "the action bar did not show the touch selection"
      ).toBe("flex"),
    { timeout: 2_000 }
  );
  pressIn(editable, "m", { ctrlKey: true });
  for (const name of ["Comment", "Suggest", "Ask"]) {
    await user.tab();
    const focused = document.activeElement;
    expect(
      focused?.closest(".dispatch-action-bar") !== null && focused?.textContent === name,
      `Tab did not stop at the action bar's ${name}`
    ).toBe(true);
    expect(
      row.querySelector('[contenteditable="true"]') === editable,
      `the editing ended at the action bar's ${name}`
    ).toBe(true);
  }
  await user.tab();
  expect(
    document.activeElement === outside.control,
    "Tab from the action bar did not go to the first tab stop after the editor's box"
  ).toBe(true);
  await waitFor(() =>
    expect(rowLetGo(row), "the row kept its editing, its body or its focused look").toBe(true)
  );
});

test("Tab from the row's editor stops at the references button of the node's own block, and at no other block's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable } = await editLive(user, [
    paragraph("r0", "The words above the statement."),
    paragraph("r1", "A statement of the spec."),
    taskServing("t2", "The task below the statement."),
  ]);
  const outside = controlOutside();
  const row = editable.closest<HTMLElement>("[data-node-row]");
  const box = editable.closest<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
  if (row === null || box === null) throw new Error("the statement's row does not hold the editor");
  const aside = document.createElement("aside");
  aside.setAttribute("aria-label", "Block references");
  for (const id of ["r0", "r1", "t2"]) {
    const button = document.createElement("button");
    button.type = "button";
    button.setAttribute("aria-label", `1 references on block ${id}`);
    button.setAttribute("data-block-references", id);
    aside.append(button);
  }
  box.append(aside);
  const focused = () => {
    const active = document.activeElement;
    if (active === editable) return "the editable";
    return active?.getAttribute("data-block-references") ?? "elsewhere";
  };

  await leaveByTab(user, editable);
  expect(focused(), "Tab did not stop at the node's block's references button").toBe("r1");
  await nextFrame();
  expect(
    row.querySelector('[contenteditable="true"]') === editable,
    "the editing ended at the node's block's references button"
  ).toBe(true);
  await user.tab({ shift: true });
  expect(
    focused(),
    "Shift+Tab from the node's references button did not go back to the editable"
  ).toBe("the editable");
  await leaveByTab(user, editable);
  expect(focused(), "Tab did not stop at the node's block's references button again").toBe("r1");
  await user.tab();
  expect(
    document.activeElement === outside.control,
    `Tab from the node's references button went to ${focused()}, not the first tab stop after the editor's box`
  ).toBe(true);
  await waitFor(() =>
    expect(rowLetGo(row), "the row kept its editing, its body or its focused look").toBe(true)
  );
});

test("a references button of a block inside the node's block is a tab stop of the row's editor, and one of a block beside it is not", () => {
  const row = document.createElement("div");
  const buttons = ["r0", "p1", "r1", "gone", "t2"]
    .map((id) => `<button data-block-references="${id}" type="button">1</button>`)
    .join("");
  row.innerHTML = `<div ${EDITOR_BOX_ATTRIBUTE}><div contenteditable="true"><p data-block-id="r0">Above.</p><section data-block-id="r1"><p data-block-id="p1">The statement.</p></section><p data-block-id="t2">Below.</p></div><aside>${buttons}</aside></div>`;
  document.body.append(row);
  try {
    const editable = row.querySelector('[contenteditable="true"]');
    if (editable === null) throw new Error("the stand-in draws no editable");
    const stops = nodeCaret.tabStopsFrom(row, "r1", editable, false) ?? [];
    expect(
      stops.flatMap((stop) => stop.getAttribute("data-block-references") ?? []),
      "the references buttons Tab stops at are not those of the node's block and the block in it"
    ).toEqual(["p1", "r1"]);
  } finally {
    row.remove();
  }
});

test("Retry of a refusal above the text is a tab stop of the row's editor, and one inside another block is not", () => {
  const row = document.createElement("div");
  const refusal = '<div role="alert"><button type="button">Retry</button></div>';
  row.innerHTML = `<div ${EDITOR_BOX_ATTRIBUTE}>${refusal}<div contenteditable="true"><p data-block-id="r1">The statement.</p><section contenteditable="false" data-block-id="t2">${refusal}</section></div></div>`;
  document.body.append(row);
  try {
    const editable = row.querySelector<HTMLElement>('[contenteditable="true"]');
    const [above, beside] = row.querySelectorAll("button");
    if (editable === null) throw new Error("the stand-in draws no editable");
    const stops = (from: Element, back: boolean) =>
      nodeCaret.tabStopsFrom(row, "r1", from, back) ?? [];
    expect(stops(editable, true)[0] === above, "Shift+Tab from the text passed by Retry").toBe(
      true
    );
    expect(stops(above, false)[0] === editable, "Tab from Retry passed by the text").toBe(true);
    expect(stops(editable, false).includes(beside), "Tab stopped in the other block").toBe(false);
  } finally {
    row.remove();
  }
});

test("a mermaid block's source toggle inside the node's block is a tab stop of the row's editor, and one beside it is not", () => {
  const row = document.createElement("div");
  const mermaid = `<div class="proof-code-block proof-mermaid-block"><div class="proof-mermaid-preview" contenteditable="false" hidden></div><div class="proof-mermaid-status" contenteditable="false" hidden></div><details class="proof-mermaid-source" open><summary class="proof-mermaid-source-summary" contenteditable="false">Mermaid source</summary><pre class="proof-code-block-pre" data-language="mermaid"><code>graph TD</code></pre></details></div>`;
  row.innerHTML = `<div ${EDITOR_BOX_ATTRIBUTE}><div contenteditable="true"><p data-block-id="r0">Above.</p><section data-block-id="r1"><p>The statement, after <a href="#b-r0">the words above</a>.</p>${mermaid}</section><section data-block-id="t2">${mermaid}</section></div></div>`;
  document.body.append(row);
  try {
    const editable = row.querySelector('[contenteditable="true"]');
    if (editable === null) throw new Error("the stand-in draws no editable");
    const stops = nodeCaret.tabStopsFrom(row, "r1", editable, false) ?? [];
    const named = stops
      .filter((stop) => row.contains(stop))
      .map((stop) => {
        const block = stop.closest("[data-block-id]")?.getAttribute("data-block-id");
        return `${stop.localName} in ${block ?? "no block"}`;
      });
    expect(
      named,
      "the stops Tab takes from the row's editor are not the source toggle of the node's block alone"
    ).toEqual(["summary in r1"]);
  } finally {
    row.remove();
  }
});

test("Backspace and Delete at the start of a list's first item leave the node's block in it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user, [
    paragraph("r0", "The words above the statement."),
    {
      attrs: { blockId: "l" },
      content: [
        listItem("i1", paragraph("r1", "A statement of the spec.")),
        listItem("i2", paragraph("r2", "The item below the statement.")),
      ],
      type: "bullet_list",
    },
  ]);
  const before = blocksOf(view);
  for (const key of ["Backspace", "Delete"]) {
    await select(wordsOf(editable, "r1"), 0);
    pressIn(editable, key);
    expect(blocksOf(view), `${key} at the item's start lifted it`).toEqual(before);
  }
});

test("a collaborator's edit outside the node's block applies, and the block is held where it moved to", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, room, view } = await editLive(user);
  act(() => {
    room.server.transact(() => {
      const fragment = room.server.getXmlFragment("prosemirror");
      const above = fragment.get(0);
      const words = above instanceof Y.XmlElement ? above.get(0) : undefined;
      if (words instanceof Y.XmlText) words.insert(0, "New: ");
      const added = new Y.XmlElement("paragraph");
      added.setAttribute("blockId", "rx");
      added.insert(0, [new Y.XmlText("A collaborator's words.")]);
      fragment.insert(1, [added]);
    });
  });
  const moved = [
    "0 r0 paragraph: New: The words above the statement.",
    "0 rx paragraph: A collaborator's words.",
    "0 r1 paragraph: A statement of the spec.",
    "0 r2 paragraph: The words below the statement.",
  ];
  expect(blocksOf(view), "the collaborator's edit did not apply").toEqual(moved);
  await select(wordsOf(editable, "r1"), 0);
  pressIn(editable, "Backspace");
  expect(blocksOf(view), "Backspace joined the moved block to the block now before it").toEqual(
    moved
  );
});

function wordsAboveMarked(mark: {
  readonly attrs: Readonly<Record<string, unknown>>;
  readonly type: string;
}) {
  return {
    attrs: { blockId: "r0" },
    content: [
      { text: "The ", type: "text" },
      { marks: [mark], text: "words above", type: "text" },
      { text: " the statement.", type: "text" },
    ],
    type: "paragraph",
  };
}

function marksDrawn(editable: HTMLElement, id: string): string[] {
  return [
    ...editable.querySelectorAll<HTMLElement>(`[data-block-id="${id}"] [data-proof][data-id]`),
  ].map((span) => `${span.dataset.proof} ${span.dataset.id}: ${span.textContent}`);
}

test("a mark set in the room over the words above the statement is drawn in the row's editor while the row is edited", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, room, view } = await editLive(user);
  const before = blocksOf(view);
  const comment = { attrs: { by: "human:bob", id: "comment-1" }, type: "proofComment" };
  act(() => {
    room.server.transact(() => {
      prosemirrorJSONToYXmlFragment(
        view.state.schema,
        { content: [wordsAboveMarked(comment), ...liveBlocks().slice(1)], type: "doc" },
        room.server.getXmlFragment("prosemirror")
      );
      room.server.getMap("marks").set("comment-1", {
        by: "human:bob",
        createdAt: "2026-11-05T00:00:00.000Z",
        kind: "comment",
        quote: "words above",
      });
    });
  });
  expect(marksDrawn(editable, "r0"), "the mark set in the room was not drawn").toEqual([
    "comment comment-1: words above",
  ]);
  expect(blocksOf(view), "the mark changed the document's words").toEqual(before);
  expect(caretBlock(), "the mark took the caret out of the statement").toBe("r1");
});

test("the span of a suggestion the room has accepted goes from the words above the statement while the row is edited", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, room, view } = await editLive(user);
  const before = blocksOf(view);
  const suggested = {
    by: "human:bob",
    content: "lines over",
    createdAt: "2026-11-05T00:00:00.000Z",
    kind: "replace",
    quote: "words above",
  };
  act(() => {
    room.server.transact(() => {
      prosemirrorJSONToYXmlFragment(
        view.state.schema,
        {
          content: [
            wordsAboveMarked({
              attrs: { by: "human:bob", id: "suggestion-1", kind: "replace" },
              type: "proofSuggestion",
            }),
            ...liveBlocks().slice(1),
          ],
          type: "doc",
        },
        room.server.getXmlFragment("prosemirror")
      );
      room.server.getMap("marks").set("suggestion-1", { ...suggested, status: "pending" });
    });
  });
  expect(marksDrawn(editable, "r0"), "the suggestion set in the room was not drawn").toEqual([
    "suggestion suggestion-1: words above",
  ]);
  act(() => {
    room.server.getMap("marks").set("suggestion-1", { ...suggested, status: "accepted" });
  });
  expect(
    marksDrawn(editable, "r0"),
    "the span of the suggestion the room accepted stayed in the row's editor"
  ).toEqual([]);
  expect(blocksOf(view), "the suggestion's span going changed the document's words").toEqual(
    before
  );
});

test("a selection moved out of the node's block comes back to the block's nearer end, as the editor's own", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const restore = dropSelectionReports();
  const own: { block?: string | null; offset?: number } = {};
  try {
    const editable = await editStatement(user, <ReportReadingEditor own={own} />, BLOCKS_AROUND);
    const above = wordsOf(editable, "r0");
    const statement = wordsOf(editable, "r1");
    const below = wordsOf(editable, "r2");
    const end = statement.length;
    await user.keyboard("{Shift}");
    await select(above, 5);
    expect(selected(), "a caret above the block did not come to its start").toEqual([
      "r1:0",
      "r1:0",
    ]);
    expect([own.block, own.offset], "the editor's own caret is not at the block's start").toEqual([
      "r1",
      0,
    ]);
    await select(below, 5);
    expect(selected(), "a caret below the block did not come to its end").toEqual([
      `r1:${end}`,
      `r1:${end}`,
    ]);
    expect([own.block, own.offset], "the editor's own caret is not at the block's end").toEqual([
      "r1",
      end,
    ]);
    await select(above, 3, below, 4);
    expect(selected(), "a selection across the block is not the block's text").toEqual([
      "r1:0",
      `r1:${end}`,
    ]);
    await select(statement, 5, below, 4);
    expect(selected(), "a selection from inside the block did not stop at its end").toEqual([
      "r1:5",
      `r1:${end}`,
    ]);
  } finally {
    restore();
  }
});

test("no key edits the document while the node's block of the row's editor is not the selection", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable } = await enterBeforeDrawn(user);
  await drawStatementBlocks(editable, [["r0", "The words above the statement."]]);
  await user.tab();
  expect(document.activeElement, "Tab from the row did not stop in its editor").toBe(editable);
  await select(wordsOf(editable, "r0"), 5);
  for (const [key, modifiers, refused] of [
    ["x", {}, true],
    [" ", {}, true],
    ["Backspace", {}, true],
    ["Delete", {}, true],
    ["Enter", {}, true],
    ["ArrowUp", {}, true],
    ["Home", {}, true],
    ["a", { ctrlKey: true }, true],
    ["z", { ctrlKey: true }, true],
    ["v", { ctrlKey: true }, true],
    ["b", { metaKey: true }, true],
    ["1", { altKey: true, ctrlKey: true }, true],
    ["f", { ctrlKey: true }, false],
    ["p", { ctrlKey: true }, false],
    ["l", { metaKey: true }, false],
    ["F5", {}, false],
    ["Shift", {}, false],
    ["Tab", {}, true],
    ["Tab", { shiftKey: true }, true],
  ] as const) {
    const name = `${Object.keys(modifiers).join("+")} ${key}`;
    expect(!pressIn(editable, key, modifiers), `${name} refused: ${!refused}`).toBe(refused);
  }
  const control = document.createElement("button");
  editable.append(control);
  expect(pressIn(control, "Tab"), "a control inside the editor keeps its own Tab").toBe(true);
});

test("the caret goes into the row's editor only once the editor holds its edits to the node's block", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const hold = await nodeCaret.loadEditsHold();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const room = liveRoom();
    const blocks = liveBlocks();
    const { editable } = await enterStatement(user, (handlers) => (
      <LiveEditor blocks={blocks} handlers={handlers} room={room} />
    ));
    const row = editable.closest<HTMLElement>("[data-node-row]");
    await waitFor(() => wordsOf(editable, "r1"));
    await nextFrame();
    await nextFrame();
    expect(
      document.activeElement === row,
      "the focus left the row before the editor held its edits"
    ).toBe(true);
    expect(
      editable.contains(window.getSelection()?.anchorNode ?? null),
      "a caret went into an editor that does not hold its edits yet"
    ).toBe(false);
    await select(wordsOf(editable, "r1"), 3);
    expect(pressIn(editable, "x"), "a key reached an editor that does not hold its edits yet").toBe(
      false
    );

    await act(async () => held.resolve(hold));
    await waitFor(() =>
      expect(
        document.activeElement === editable && caretBlock() === "r1",
        "no caret went into the statement once the editor held its edits"
      ).toBe(true)
    );
    expect(selected(), "the caret is not at the statement's start").toEqual(["r1:0", "r1:0"]);
    const { view } = await madeEditor(room, "the row's editor was never made");
    const before = blocksOf(view);
    pressIn(editable, "Backspace");
    expect(blocksOf(view), "the editor that took the caret does not hold its edits").toEqual(
      before
    );
  } finally {
    load.mockRestore();
  }
});

test("a hold let go changes none of its editor's plugins, and refuses no edit from then", async () => {
  const room = liveRoom();
  room.server.getXmlFragment("prosemirror").insert(0, liveBlocks().map(roomBlock));
  const root = document.createElement("div");
  document.body.append(root);
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    user: { color: "#f59e0b", name: "alice" },
    watchPicture: () => () => {},
    ydoc: room.browser,
  });
  const { view } = handle;
  const typeAtStart = (id: string) => {
    let at = -1;
    view.state.doc.descendants((node, position) => {
      if (node.attrs.blockId === id) at = position + 1;
      return at < 0;
    });
    const typed = view.state.tr.insertText("X", at);
    view.dispatch(typed.setSelection(TextSelection.create(typed.doc, at + 1)));
    return blocksOf(view);
  };
  try {
    const held = Promise.withResolvers<void>();
    const letGo = nodeCaret.holdEditsToBlock(
      view,
      () => "r1",
      nodeCaret.loadEditsHold(),
      held.resolve
    );
    await held.promise;
    const before = blocksOf(view);
    expect(before, "the editor did not draw the document").toHaveLength(3);
    expect(typeAtStart("r0"), "the hold let in an edit outside its block").toEqual(before);

    let changes = 0;
    const updateState = view.updateState.bind(view);
    const updates = spyOn(view, "updateState").mockImplementation((next) => {
      if (next.plugins !== view.state.plugins) changes += 1;
      updateState(next);
    });
    try {
      letGo();
      expect(typeAtStart("r0"), "the hold let go refused an edit outside its block").toEqual(
        withWords(before, "r0", "XThe words above the statement.")
      );
    } finally {
      updates.mockRestore();
    }
    expect(changes, "letting go of the hold changed the editor's plugins").toBe(0);
  } finally {
    await handle.destroy();
    root.remove();
  }
});

test("Mod+Z in a row's editor takes back that row's edit and none an earlier row made", async () => {
  const room = liveRoom();
  room.server.getXmlFragment("prosemirror").insert(0, liveBlocks().map(roomBlock));
  const root = document.createElement("div");
  document.body.append(root);
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    undo: ROW_EDITOR_UNDO,
    user: { color: "#f59e0b", name: "alice" },
    watchPicture: () => () => {},
    ydoc: room.browser,
  });
  const { view } = handle;
  let rowBlock = "r0";
  const typeInRow = () => {
    let at = -1;
    view.state.doc.descendants((node, position) => {
      if (node.attrs.blockId === rowBlock) at = position + 1;
      return at < 0;
    });
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    typeInEditor(view, "X");
  };
  const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
  try {
    const held = Promise.withResolvers<void>();
    nodeCaret.holdEditsToBlock(view, () => rowBlock, nodeCaret.loadEditsHold(), held.resolve);
    await held.promise;
    const before = blocksOf(view);
    expect(before, "the editor did not draw the document").toHaveLength(3);
    typeInRow();
    const rowA = withWords(before, "r0", "XThe words above the statement.");
    expect(blocksOf(view), "row A's edit did not go in").toEqual(rowA);
    rowBlock = "r1";
    typeInRow();
    expect(blocksOf(view), "row B's edit did not go in").toEqual(
      withWords(rowA, "r1", "XA statement of the spec.")
    );

    pressIn(view.dom, "z", { [mod]: true });
    expect(blocksOf(view), "Mod+Z in row B did not take back row B's edit alone").toEqual(rowA);
    pressIn(view.dom, "z", { [mod]: true });
    expect(blocksOf(view), "Mod+Z in row B took back row A's edit").toEqual(rowA);
  } finally {
    await handle.destroy();
    root.remove();
  }
});

test("Mod+Z, Mod+Shift+Z and Mod+Y in a row's editor whose own history is spent change nothing", async () => {
  const room = liveRoom();
  const roomDocument = room.server.getXmlFragment("prosemirror");
  roomDocument.insert(0, liveBlocks().map(roomBlock));
  const root = document.createElement("div");
  document.body.append(root);
  let rowBlock = "r0";
  const parts = nodeCaret.loadEditsHold();
  await parts;
  const held = Promise.withResolvers<void>();
  const handle = await createEditor(root, {
    awareness: null,
    beforeBuild: (view) => {
      nodeCaret.holdEditsToBlock(view, () => rowBlock, parts, held.resolve);
    },
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    undo: ROW_EDITOR_UNDO,
    user: { color: "#f59e0b", name: "alice" },
    watchPicture: () => () => {},
    ydoc: room.browser,
  });
  const { view } = handle;
  const typeInRow = () => {
    let at = -1;
    view.state.doc.descendants((node, position) => {
      if (node.attrs.blockId === rowBlock) at = position + 1;
      return at < 0;
    });
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    typeInEditor(view, "X");
  };
  const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
  const redoKeys = [
    ["Mod+Shift+Z", "Z", { keyCode: 90, shiftKey: true }],
    ["Mod+Y", "y", { keyCode: 89 }],
    ["Mod+Shift+Z read as key z", "z", { keyCode: 90, shiftKey: true }],
  ] as const;
  try {
    await held.promise;
    const before = blocksOf(view);
    expect(before, "the editor did not draw the document").toHaveLength(3);
    jest.useFakeTimers();
    try {
      typeInRow();
      expect(blocksOf(view), "row A's edit did not go in").toEqual(
        withWords(before, "r0", "XThe words above the statement.")
      );
      await jump(1000);
      pressIn(view.dom, "z", { [mod]: true });
      expect(blocksOf(view), "Mod+Z in row A did not take back row A's edit").toEqual(before);
      rowBlock = "r1";
      typeInRow();
      const rowB = withWords(before, "r1", "XA statement of the spec.");
      expect(blocksOf(view), "row B's edit did not go in").toEqual(rowB);
      const typed = roomDocument.toString();
      pressIn(view.dom, "z", { [mod]: true });
      expect(blocksOf(view), "Mod+Z in row B did not take back row B's edit").toEqual(before);
      const spent = roomDocument.toString();
      pressIn(view.dom, "z", { [mod]: true });
      expect(
        blocksOf(view),
        "Mod+Z in row B with its own history spent changed the document"
      ).toEqual(before);
      expect(
        roomDocument.toString(),
        "Mod+Z in row B with its own history spent changed the room's"
      ).toBe(spent);

      const [, redoKey, redoHeld] = redoKeys[0];
      pressIn(view.dom, redoKey, { [mod]: true, ...redoHeld });
      expect(blocksOf(view), "Mod+Shift+Z in row B did not redo row B's edit").toEqual(rowB);
      expect(
        roomDocument.toString(),
        "Mod+Shift+Z in row B left the room's document unlike row B's"
      ).toBe(typed);
      for (const [name, key, keyHeld] of redoKeys) {
        pressIn(view.dom, key, { [mod]: true, ...keyHeld });
        expect(blocksOf(view), `${name} with nothing left to redo changed the document`).toEqual(
          rowB
        );
        expect(
          roomDocument.toString(),
          `${name} with nothing left to redo changed the room's`
        ).toBe(typed);
      }
    } finally {
      realClock();
    }
  } finally {
    await handle.destroy();
    root.remove();
  }
});

for (const [name, modifiers] of [
  ["Tab", {}],
  ["Shift+Tab", { shiftKey: true }],
] as const) {
  test(`${name} in the row's editor before its hold is on moves no list item and stays, and Control+M lets it go`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const held = Promise.withResolvers<nodeCaret.EditsHold>();
    const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
    try {
      const room = liveRoom();
      const blocks: LiveBlock[] = [
        {
          attrs: { blockId: "l" },
          content: [
            {
              attrs: { blockId: "owner" },
              content: [
                paragraph("q-parent", "The parent item above the statement."),
                {
                  attrs: { blockId: "sublist" },
                  content: [
                    listItem("i0", paragraph("q0", "The first item above the statement.")),
                    listItem("i1", paragraph("q1", "The second item above the statement.")),
                  ],
                  type: "bullet_list",
                },
              ],
              type: "list_item",
            },
          ],
          type: "bullet_list",
        },
        paragraph("r1", "A statement of the spec."),
      ];
      const { editable } = await enterStatement(user, (handlers) => (
        <LiveEditor blocks={blocks} handlers={handlers} room={room} />
      ));
      await waitFor(() => wordsOf(editable, "r1"));
      await nextFrame();
      const { view } = await madeEditor(room, "the row's editor was never made");
      await user.tab();
      expect(document.activeElement, "Tab from the row did not stop in its editor").toBe(editable);
      await select(wordsOf(editable, "q1"), 3);
      expect(
        view.state.selection.$head.parent.textContent,
        "the editor's own caret is not in the sublist's second item"
      ).toBe("The second item above the statement.");
      const before = blocksOf(view);
      expect(pressIn(editable, "Tab", modifiers), `${name} was left to the browser`).toBe(false);
      pressIn(editable, "m", { ctrlKey: true });
      expect(pressIn(editable, "Tab", modifiers), `${name} after Control+M was kept`).toBe(true);
      expect(blocksOf(view), `${name} moved the list item`).toEqual(before);
    } finally {
      load.mockRestore();
    }
  });
}

function failLoad(reject: (reason: Error) => void): Promise<void> {
  return waitInAct(20, () => reject(new Error("the hold's parts did not load")));
}

test("a row whose editor's hold fails to load ends the editing and says its editor could not open", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    const [row] = rowsFor(view.container, "spec#b-r1");
    await drawStatementBlocks(editable);
    await nextFrame();
    expect(view.edited.at(-1), "the editing ended while the hold was still loading").toBe(
      "artifact-spec"
    );
    expect(
      document.activeElement === row,
      "the focus left the row while the hold was still loading"
    ).toBe(true);

    await failLoad(held.reject);
    await waitFor(() =>
      expect(
        rowReport(view.container),
        "the row whose hold failed to load did not say its editor could not open"
      ).toBe(KEY_REPORTS.editor_closed)
    );
    expect(
      row?.querySelector("[data-row-report]") != null,
      "the report is not at the statement's row"
    ).toBe(true);
    expect(view.edited.at(-1), "the editing did not end").toBeUndefined();
    await waitFor(() =>
      expect(
        row?.querySelector('[contenteditable="true"]') == null,
        "the row still holds the editor"
      ).toBe(true)
    );
    expect(document.activeElement === row, "the focus is not on the statement's row").toBe(true);

    load.mockRestore();
    await user.keyboard("{Enter}");
    const again = await waitFor(() => {
      const found = row?.querySelector<HTMLElement>('[contenteditable="true"]');
      if (found == null) throw new Error("the second Enter put no editor in the row");
      return found;
    });
    await drawStatementBlocks(again);
    await waitFor(() =>
      expect(
        document.activeElement === again && caretBlock() === "r1",
        "the second Enter put no caret in the statement"
      ).toBe(true)
    );
  } finally {
    load.mockRestore();
  }
});

test("a hold that fails to load before the row is handed an editor ends the editing too", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { view } = await enterBeforeDrawn(user, () => (
      <div contentEditable suppressContentEditableWarning />
    ));
    const [row] = rowsFor(view.container, "spec#b-r1");
    await failLoad(held.reject);
    await waitFor(() =>
      expect(
        rowReport(view.container),
        "the row whose hold failed to load did not say its editor could not open"
      ).toBe(KEY_REPORTS.editor_closed)
    );
    expect(view.edited.at(-1), "the editing did not end").toBeUndefined();
    expect(document.activeElement === row, "the focus is not on the statement's row").toBe(true);
  } finally {
    load.mockRestore();
  }
});

test("a second Enter on the row while its editor's hold is loading starts no new look for the caret: a focus moved off the row after it ends the editing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    const { control } = controlOutside();
    const [row] = rowsFor(view.container, "spec#b-r1");
    await drawStatementBlocks(editable);
    await nextFrame();
    expect(
      document.activeElement === row,
      "the focus left the row while the hold was still loading"
    ).toBe(true);

    await user.keyboard("{Enter}");
    expect(view.edited.at(-1), "the second Enter ended the editing").toBe("artifact-spec");
    await act(async () => control.focus());
    await waitFor(() =>
      expect(
        view.edited.at(-1),
        "the focus moved off the row after the second Enter left the editing on"
      ).toBeUndefined()
    );
    expect(document.activeElement, "the focus left the control it was moved to").toBe(control);
  } finally {
    load.mockRestore();
  }
});

test("a press in Details while the row's editor is still loading keeps the editing, and no caret takes the focus back from Details", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const hold = await nodeCaret.loadEditsHold();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const room = liveRoom();
    const blocks = liveBlocks();
    const { editable, view } = await enterStatement(user, (handlers) => (
      <LiveEditor blocks={blocks} handlers={handlers} room={room} />
    ));
    const row = editable.closest<HTMLElement>("[data-node-row]");
    await waitFor(() => wordsOf(editable, "r1"));
    await nextFrame();
    await nextFrame();
    expect(
      document.activeElement === row,
      "the focus left the row before the editor held its edits"
    ).toBe(true);
    const card = cardInDetails();

    await user.click(card);
    await waitInAct(0);
    expect(
      view.edited.at(-1),
      "a press in Details while the editor was loading ended the editing"
    ).toBe("artifact-spec");
    expect(document.activeElement === card, "the press left the focus off the card").toBe(true);

    await act(async () => held.resolve(hold));
    await nextFrame();
    await nextFrame();
    expect(
      document.activeElement === card,
      "the caret took the focus back from Details once the editor held its edits"
    ).toBe(true);
  } finally {
    load.mockRestore();
  }
});

test("a hold that fails to load while a press in Details has put off the row's caret ends the editing, and leaves the focus in Details", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    const [row] = rowsFor(view.container, "spec#b-r1");
    if (row === undefined) throw new Error("the statement's row is not drawn");
    await drawStatementBlocks(editable);
    await nextFrame();
    const card = cardInDetails();
    await user.click(card);
    await waitInAct(0);
    expect(
      view.edited.at(-1),
      "a press in Details while the editor's hold was loading ended the editing"
    ).toBe("artifact-spec");
    expect(document.activeElement === card, "the press left the focus off the card").toBe(true);

    await failLoad(held.reject);
    await waitFor(() =>
      expect(
        view.edited.at(-1),
        "the editing went on once the hold failed to load while the caret was put off"
      ).toBeUndefined()
    );
    await waitFor(() =>
      expect(
        row.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`),
        "the row still draws its editor's box"
      ).toBeNull()
    );
    await nextFrame();
    expect(document.activeElement === card, "the editing's end took the focus from Details").toBe(
      true
    );
    expect(
      rowReport(view.container),
      "a row says its editor could not open, with the focus out of the tree"
    ).toBeUndefined();
    expect(
      editable.contains(window.getSelection()?.anchorNode ?? null),
      "a caret went into the editor whose hold failed to load"
    ).toBe(false);
  } finally {
    load.mockRestore();
  }
});

test("a page that hands the row no editor gets no caret: the editing ends and the row says its editor could not open", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user, () => (
    <div contentEditable suppressContentEditableWarning />
  ));
  const [row] = rowsFor(view.container, "spec#b-r1");
  expect(view.edited.at(-1), "the editing ended before the editor had drawn the node's block").toBe(
    "artifact-spec"
  );
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      rowReport(view.container),
      "the row handed no editor did not say its editor could not open"
    ).toBe(KEY_REPORTS.editor_closed)
  );
  expect(view.edited.at(-1), "the editing did not end").toBeUndefined();
  expect(
    editable.contains(window.getSelection()?.anchorNode ?? null),
    "a caret went into an editor the row was never handed"
  ).toBe(false);
  expect(document.activeElement === row, "the focus is not on the statement's row").toBe(true);
});

test("a page that hands the row no editor, drawing the node's block after a press in Details put off the caret, ends the editing and leaves the focus in Details", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user, () => (
    <div contentEditable suppressContentEditableWarning />
  ));
  const [row] = rowsFor(view.container, "spec#b-r1");
  if (row === undefined) throw new Error("the statement's row is not drawn");
  const card = cardInDetails();
  await user.click(card);
  await waitInAct(0);
  expect(view.edited.at(-1), "a press in Details ended the editing").toBe("artifact-spec");

  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      view.edited.at(-1),
      "the editing went on with an editor the page never handed over while the caret was put off"
    ).toBeUndefined()
  );
  await waitFor(() =>
    expect(
      row.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`),
      "the row still draws its editor's box"
    ).toBeNull()
  );
  await nextFrame();
  expect(document.activeElement === card, "the editing's end took the focus from Details").toBe(
    true
  );
  expect(
    rowReport(view.container),
    "a row says its editor could not open, with the focus out of the tree"
  ).toBeUndefined();
  expect(
    editable.contains(window.getSelection()?.anchorNode ?? null),
    "a caret went into an editor the row was never handed"
  ).toBe(false);
});

test("a hold that fails to load while a press on another row is held, after a press in Details put off the caret, ends the editing with that press, and the row pressed says nothing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    const words = rowsFor(view.container, "comment-2")[0]?.querySelector<HTMLElement>(
      "[data-node-words]"
    );
    if (words == null) throw new Error("the last comment's row is not drawn");
    await drawStatementBlocks(editable);
    await nextFrame();
    const card = cardInDetails();
    await user.click(card);
    await waitInAct(0);
    expect(
      view.edited.at(-1),
      "a press in Details while the editor's hold was loading ended the editing"
    ).toBe("artifact-spec");

    await user.pointer({ keys: "[MouseLeft>]", target: words });
    expect(focusedRow(view.container), "the press did not focus the row it went down on").toBe(
      "comment-2"
    );
    await failLoad(held.reject);
    expect(view.edited.at(-1), "the editing ended while the press was held").toBe("artifact-spec");
    await user.pointer({ keys: "[/MouseLeft]", target: words });
    await waitInAct(0);
    await waitFor(() =>
      expect(view.edited.at(-1), "the editing did not end once the press was over").toBeUndefined()
    );
    await nextFrame();
    expect(
      rowReport(view.container),
      "the row the press focused says its editor could not open"
    ).toBeUndefined();
    expect(focusedRow(view.container), "the focus left the row pressed").toBe("comment-2");
  } finally {
    load.mockRestore();
  }
});

test("a hold that fails to load after a press on words outside the tree put off the row's caret leaves the focus on the page's body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const held = Promise.withResolvers<nodeCaret.EditsHold>();
  const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
  const text = "Words outside the outline";
  const outside = render(<p>{text}</p>).getByText(text);
  try {
    const { editable, view } = await enterBeforeDrawn(user);
    await drawStatementBlocks(editable);
    await nextFrame();
    await user.click(outside);
    await waitInAct(0);
    expect(
      view.edited.at(-1),
      "a press outside the tree while the editor's hold was loading ended the editing"
    ).toBe("artifact-spec");
    expect(document.activeElement, "the press left the focus on an element").toBe(document.body);

    const reports = reportsDrawn(view.container);
    await failLoad(held.reject);
    await waitFor(() =>
      expect(
        view.edited.at(-1),
        "the editing went on once the hold failed to load while the caret was put off"
      ).toBeUndefined()
    );
    await nextFrame();
    await nextFrame();
    expect(
      focusedRow(view.container),
      "the editing's end took the focus from the page's body to a row"
    ).toBeUndefined();
    expect(document.activeElement, "the editing's end took the focus from the page's body").toBe(
      document.body
    );
    expect(
      rowReport(view.container),
      "a row says its editor could not open, with the focus out of the tree"
    ).toBeUndefined();
    expect(
      reports(),
      "a row said its editor could not open as the editing ended, with the focus out of the tree"
    ).toEqual([]);
  } finally {
    load.mockRestore();
  }
});

for (const blur of [true, false]) {
  const name = blur ? "blur" : "focus on a control out of the outline";
  test(`a hold that fails to load after a script's ${name} took the focus out of the tree before the reader acted ends the editing, and no row says its editor could not open`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const held = Promise.withResolvers<nodeCaret.EditsHold>();
    const load = spyOn(nodeCaret, "loadEditsHold").mockReturnValue(held.promise);
    try {
      const { editable, view } = await enterBeforeDrawn(user);
      const { control } = controlOutside();
      const [row] = rowsFor(view.container, "spec#b-r1");
      if (row === undefined) throw new Error("the statement's row is not drawn");
      await drawStatementBlocks(editable);
      await nextFrame();
      await act(async () => (blur ? row.blur() : control.focus()));
      expect(
        view.container.contains(document.activeElement),
        `the script's ${name} left the focus in the tree`
      ).toBe(false);
      await waitInAct(0);
      expect(view.edited.at(-1), `the script's ${name} ended the editing`).toBe("artifact-spec");

      const reports = reportsDrawn(view.container);
      await failLoad(held.reject);
      await waitFor(() =>
        expect(
          view.edited.at(-1),
          "the editing went on once the hold failed to load"
        ).toBeUndefined()
      );
      await nextFrame();
      await nextFrame();
      expect(
        reports(),
        "a row said its editor could not open as the editing ended, with the focus out of the tree"
      ).toEqual([]);
    } finally {
      load.mockRestore();
    }
  });
}

test("an editor that has drawn the node's block microtasks before the page hands it over takes the caret", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let handOver: RowEditorHandlers | undefined;
  const { editable, view } = await enterBeforeDrawn(user, (handlers) => {
    handOver = handlers;
    return <div contentEditable suppressContentEditableWarning />;
  });
  const handed = standInView();
  try {
    await act(async () => {
      appendBlocks(editable);
      await Promise.resolve();
      await Promise.resolve();
      handOver?.handle({ view: handed });
    });
    await waitFor(() =>
      expect(
        document.activeElement === editable && caretBlock() === "r1",
        "the editor handed over in the task it drew the block in took no caret"
      ).toBe(true)
    );
    await waitInAct(20);
    expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
    expect(rowReport(view.container), "the row said its editor could not open").toBeUndefined();
  } finally {
    handOver?.handle(undefined);
    handed.destroy();
  }
});

interface Remake {
  again?: () => void;
  gone?: () => void;
}

function RemadeStandIn({ remake }: { remake: Remake }): ReactNode {
  const [made, setMade] = useState({ count: 0, drawn: true });
  remake.again = () => setMade(({ count }) => ({ count: count + 1, drawn: true }));
  remake.gone = () => setMade(({ count }) => ({ count, drawn: false }));
  return made.drawn ? (
    <div contentEditable key={made.count} suppressContentEditableWarning />
  ) : null;
}

test("an editor made again while the row is edited takes the caret back only once it holds its edits", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let handOver: RowEditorHandlers | undefined;
  const remake: Remake = {};
  const { editable, view } = await enterBeforeDrawn(user, (handlers) => {
    handOver = handlers;
    return <RemadeStandIn remake={remake} />;
  });
  const [row] = rowsFor(view.container, "spec#b-r1");
  const first = standInView();
  const second = standInView();
  const caretIn = (editor: HTMLElement) =>
    document.activeElement === editor && caretBlock() === "r1";
  try {
    await act(async () => handOver?.handle({ view: first }));
    await drawStatementBlocks(editable);
    await waitFor(() =>
      expect(caretIn(editable), "Enter put no caret in the statement").toBe(true)
    );

    await act(async () => {
      handOver?.handle(undefined);
      remake.again?.();
    });
    const again = row?.querySelector<HTMLElement>('[contenteditable="true"]');
    if (again == null || again === editable) throw new Error("the editor was not made again");
    await drawStatementBlocks(again);
    await nextFrame();
    expect(caretIn(again), "a caret went into an editor that does not hold its edits yet").toBe(
      false
    );

    await act(async () => handOver?.handle({ view: second }));
    await waitFor(() =>
      expect(caretIn(again), "the editor made again took no caret once it held its edits").toBe(
        true
      )
    );
  } finally {
    handOver?.handle(undefined);
    first.destroy();
    second.destroy();
  }
});

test("an editor that draws the node's block and goes unhanded leaves the row waiting for the next one, which takes the caret", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let handOver: RowEditorHandlers | undefined;
  const remake: Remake = {};
  const { editable, view } = await enterBeforeDrawn(user, (handlers) => {
    handOver = handlers;
    return <RemadeStandIn remake={remake} />;
  });
  const [row] = rowsFor(view.container, "spec#b-r1");
  const handed = standInView();
  const aTaskOn = () => waitInAct(20);
  try {
    appendBlocks(editable);
    await Promise.resolve();
    await Promise.resolve();
    act(() => remake.gone?.());
    expect(
      row?.querySelector('[contenteditable="true"]') == null,
      "the editor that went unhanded is still in the row"
    ).toBe(true);
    await aTaskOn();
    expect(
      rowReport(view.container),
      "the row said its editor could not open, of an editor that drew the block and went"
    ).toBeUndefined();
    expect(view.edited.at(-1), "the editing ended with the next editor still to come").toBe(
      "artifact-spec"
    );

    await act(async () => remake.again?.());
    const next = row?.querySelector<HTMLElement>('[contenteditable="true"]');
    if (next == null || next === editable) throw new Error("the next editor was not made");
    await act(async () => {
      appendBlocks(next);
      await Promise.resolve();
      await Promise.resolve();
      handOver?.handle({ view: handed });
    });
    await waitFor(() =>
      expect(
        document.activeElement === next && caretBlock() === "r1",
        "the next editor, handed over, took no caret"
      ).toBe(true)
    );
    await aTaskOn();
    expect(rowReport(view.container), "the row said its editor could not open").toBeUndefined();
    expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
  } finally {
    handOver?.handle(undefined);
    handed.destroy();
  }
});

async function changePage(change: () => void): Promise<void> {
  await waitInAct(50, change);
}

test("no edit of the editor's own goes in while its document holds no block of the node's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const room = liveRoom();
  const blocks = [paragraph("r0", "The words above the statement.")];
  const { editable } = await enterStatement(user, (handlers) => (
    <LiveEditor blocks={blocks} handlers={handlers} room={room} />
  ));
  const view = await waitFor(() => {
    const drawn = room.editor?.view;
    if (drawn === undefined) throw new Error("the row's editor was never made");
    wordsOf(drawn.dom, "r0");
    return drawn;
  });
  const before = blocksOf(view);
  await changePage(() => {
    wordsOf(editable, "r0").data = "The words above the statement, edited.";
  });
  expect(blocksOf(view), "a change to the page went into the document").toEqual(before);
  act(() => {
    room.server.transact(() => {
      const statement = new Y.XmlElement("paragraph");
      statement.setAttribute("blockId", "r1");
      statement.insert(0, [new Y.XmlText("A statement of the spec.")]);
      room.server.getXmlFragment("prosemirror").insert(1, [statement]);
    });
  });
  await waitFor(() => expect(caretBlock(), "the caret never went into the statement").toBe("r1"));
  typeInEditor(view, "Y");
  expect(blocksOf(view), "a letter typed in the statement did not go in").toEqual([
    ...before,
    "0 r1 paragraph: YA statement of the spec.",
  ]);
});

test("an edit the browser makes in the row's editor past the node's block is put back", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  await select(wordsOf(editable, "r1"), 5);
  await changePage(() => {
    wordsOf(editable, "r0").data = "The words above the";
  });
  expect(blocksOf(view), "a delete in the words above went into the document").toEqual(before);
  expect(wordsOf(editable, "r0").data, "the page still shows the delete the editor refused").toBe(
    "The words above the statement."
  );
  await changePage(() => {
    wordsOf(editable, "r1").data = "A statement of the spec, edited.";
  });
  expect(blocksOf(view), "an edit of the statement's words did not go in").toEqual(
    withWords(before, "r1", "A statement of the spec, edited.")
  );
});

function pasteIn(editable: HTMLElement, text: string, html?: string): void {
  const clipboardData = new DataTransfer();
  clipboardData.setData("text/plain", text);
  if (html !== undefined) clipboardData.setData("text/html", html);
  act(() => {
    editable.dispatchEvent(
      new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
    );
  });
}

test("a paste into the row's paragraph is refused where it would make blocks beside it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  await select(wordsOf(editable, "r1"), 5);
  pasteIn(editable, "Two\n\nparagraphs");
  expect(blocksOf(view), "two paragraphs pasted made a block").toEqual(before);
  pasteIn(editable, "A heading\n\nwords", "<h2>A heading</h2><p>words</p>");
  expect(blocksOf(view), "a heading pasted made a block").toEqual(before);
  pasteIn(editable, "pasted");
  expect(blocksOf(view), "words pasted inside the block did not go in").toEqual(
    withWords(before, "r1", "A stapastedtement of the spec.")
  );
  pasteIn(editable, "Two\nlines");
  expect(blocksOf(view), "two lines pasted inside the paragraph did not go in").toEqual(
    withWords(before, "r1", "A stapastedTwo\nlinestement of the spec.")
  );
});

test("a paste of two lines into the row's heading is refused, and one line goes in", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user, liveBlocks(heading("r1", 2, "A heading")));
  const before = blocksOf(view);
  await select(wordsOf(editable, "r1"), 0);
  pasteIn(editable, "Two\nlines");
  expect(blocksOf(view), "two lines pasted at the heading's start went in").toEqual(before);
  pasteIn(editable, "Pasted");
  expect(blocksOf(view), "one line pasted at the heading's start did not go in").toEqual(
    withWords(before, "r1", "PastedA heading")
  );
});

test("a drop into the row's editor outside the node's block, and a drag of its words out of it, leave the document as it was", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  const inBlock = (id: string, offset: number) => {
    let start = -1;
    view.state.doc.descendants((node, position) => {
      if (node.attrs.blockId === id) start = position + 1;
      return start < 0;
    });
    return start + offset;
  };
  let pointed = inBlock("r0", 4);
  const points = spyOn(view, "posAtCoords").mockImplementation(() => ({
    inside: -1,
    pos: pointed,
  }));
  const drag = (type: string, id: string, dataTransfer: DataTransfer) => {
    const event = new MouseEvent(type, { bubbles: true, cancelable: true });
    Object.defineProperty(event, "dataTransfer", { value: dataTransfer });
    act(() => {
      editable.querySelector(`[data-block-id="${id}"]`)?.dispatchEvent(event);
    });
  };
  try {
    const outside = new DataTransfer();
    outside.setData("text/plain", "Dropped words");
    drag("drop", "r0", outside);
    expect(blocksOf(view), "a drop on the words above went in").toEqual(before);
    await select(wordsOf(editable, "r1"), 0, wordsOf(editable, "r1"), 5);
    pointed = inBlock("r1", 2);
    const dragged = new DataTransfer();
    drag("dragstart", "r1", dragged);
    pointed = inBlock("r0", 4);
    drag("drop", "r0", dragged);
    expect(blocksOf(view), "words dragged out of the statement moved").toEqual(before);
    await waitInAct(50);
  } finally {
    points.mockRestore();
  }
});

test("on a Mac, Ctrl+H, Ctrl+D and Alt+D in a row's editor join nothing to the block beside it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  const before = blocksOf(view);
  const end = wordsOf(editable, "r1").length;
  const runAt = async (at: number, binding: string) => {
    await select(wordsOf(editable, "r1"), at);
    let taken: boolean | undefined;
    act(() => {
      taken = macBaseKeymap[binding]?.(view.state, view.dispatch, view);
    });
    return taken;
  };
  for (const [at, binding] of [
    [0, "Ctrl-h"],
    [end, "Ctrl-d"],
    [end, "Alt-d"],
  ] as const) {
    await runAt(at, binding);
    expect(blocksOf(view), `${binding} at ${at} changed the document`).toEqual(before);
  }
  for (const binding of ["Ctrl-h", "Ctrl-d"]) {
    expect(await runAt(5, binding), `${binding} inside the block was not the browser's`).toBe(
      false
    );
  }
});

test("the frame after Escape gives the row back a focus the editor dropped, and leaves it where the reader or a script put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { control } = controlOutside();
  const outside = "Words outside the outline";
  const plain = render(<p>{outside}</p>).getByText(outside);
  const editable = await editStatement(user);
  const statement = editable.closest<HTMLElement>("[data-node-row]");
  const tree = statement?.closest<HTMLElement>('[role="tree"]');
  if (statement === null || tree === null || tree === undefined) {
    throw new Error("the editor is in no row of a tree");
  }
  const editThenEscape = async () => {
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(
        statement.querySelector('[contenteditable="true"]'),
        "Enter put no editor in the row"
      ).toBeTruthy()
    );
    await user.keyboard("{Escape}");
    expect(document.activeElement, "Escape left the focus off the row").toBe(statement);
  };
  const frames = framesByHand();
  try {
    await user.keyboard("{Escape}");
    expect(document.activeElement, "Escape left the focus off the row").toBe(statement);
    await user.keyboard("k");
    expect(focusedRow(tree)).toBe("comment-1");
    await frames.run();
    expect(
      focusedRow(tree),
      "the frame after Escape took the focus back from the row k moved it to"
    ).toBe("comment-1");

    await user.keyboard("j");
    await editThenEscape();
    await act(async () => control.focus());
    await frames.run();
    expect(
      document.activeElement,
      "the frame after Escape took the focus back from the control a script focused"
    ).toBe(control);

    await act(async () => statement.focus());
    await editThenEscape();
    await user.keyboard("{Escape}");
    expect(document.activeElement, "the second Escape did not leave the outline").toBe(
      document.body
    );
    await frames.run();
    expect(
      document.activeElement,
      "the frame after Escape took the focus back from where a second Escape left it"
    ).toBe(document.body);

    await act(async () => statement.focus());
    await editThenEscape();
    await user.pointer({ keys: "[MouseLeft>]", target: plain });
    await user.pointer({ keys: "[/MouseLeft]" });
    expect(document.activeElement, "the press did not take the focus off the row").toBe(
      document.body
    );
    await frames.run();
    expect(
      document.activeElement,
      "the frame after Escape took the focus back from where a press on blank space left it"
    ).toBe(document.body);

    await act(async () => statement.focus());
    await editThenEscape();
    await act(async () => statement.blur());
    await frames.run();
    expect(
      document.activeElement,
      "the frame after Escape left the focus the editor dropped on the page"
    ).toBe(statement);
  } finally {
    frames.restore();
  }
});

test("q reaches every open question while the tree is read one node at a time", async () => {
  setViewport(1000);
  expect(window.matchMedia(ZOOMED_TREE_QUERY).matches).toBe(true);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        children: [node({ id: "ask-1", question: true, text: "Which flag?", type: "ask" })],
        id: "spec",
        type: "document",
      }),
      node({
        children: [node({ id: "ask-2", question: true, text: "Who ships it?", type: "ask" })],
        id: "CORE-2",
        type: "child_issue",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);

  await user.keyboard("q");
  await waitFor(() => expect(focusedRow(view.container)).toBe("ask-1"));
  await user.keyboard("q");
  await waitFor(() => expect(focusedRow(view.container)).toBe("ask-2"));
  expect(rowReport(view.container)).toBeUndefined();
});

function twoCommentsTree(): TreeNode {
  return node({
    children: [
      node({
        children: [node({ id: "comment-1a", text: "Under the first.", type: "comment" })],
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
}

test("a zoom into a row taller than the window places its crumb line, and the row keeps its top under it until the reader acts", async () => {
  setViewport(390);
  const user = userEvent.setup();
  const band = 60;
  let scrolledTo = 0;
  let tall = 2 * window.innerHeight;
  let tallRow = "comment-1";
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    if (this.matches("p") && this.querySelector("[data-crumb]") !== null) {
      return new DOMRect(0, 10 - scrolledTo, 390, 20);
    }
    const row = this.closest<HTMLElement>("[data-node-row]");
    if (row?.dataset.nodeId !== tallRow) return new DOMRect();
    return this === row
      ? new DOMRect(0, 40 - scrolledTo, 390, tall)
      : this.matches("[data-node-bullet]")
        ? new DOMRect(0, 42 - scrolledTo, 18, 24)
        : new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  const sizes = sizesByHand();
  const published = document.documentElement.style;
  published.setProperty(IDENTITY_HEIGHT_PROPERTY, `${band}px`);
  const placed = () => ({
    line: 10 - scrolledTo >= band,
    row: 40 - scrolledTo >= band && 40 - scrolledTo < window.innerHeight,
  });
  const root = node({
    children: [
      node({
        children: [
          node({
            children: [node({ id: "comment-1b", text: "Under the reply.", type: "comment" })],
            id: "comment-1a",
            text: "Under the first.",
            type: "comment",
          }),
        ],
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  try {
    const view = renderTree(root);
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard(".");
    await waitFor(() =>
      expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull()
    );
    await waitFor(() => expect(scrolled).toHaveBeenCalled());
    expect(placed(), "the zoom left the line under the band or the row off the screen").toEqual({
      line: true,
      row: true,
    });
    const after = scrolledTo;

    tall = 3 * window.innerHeight;
    await sizes.resized();
    expect(scrolledTo, "the zoomed row was put back at its top as it grew").toBe(after);

    await user.keyboard("{Shift}");
    tall = 4 * window.innerHeight;
    await sizes.resized();
    expect(
      40 - scrolledTo,
      "the zoomed row was not placed as it grew once the reader had acted"
    ).toBe(band + CLEARANCE);

    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1a"));
    await user.keyboard(".");
    await waitFor(() =>
      expect(view.container.querySelector('[data-crumb="comment-1"]')).not.toBeNull()
    );
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1b"));
    tallRow = "comment-1a";
    tall = 2 * window.innerHeight;
    await user.keyboard(",");
    await waitFor(() =>
      expect(view.container.querySelector('[data-crumb="comment-1"]')).toBeNull()
    );
    expect(focusedRow(view.container)).toBe("comment-1a");
    expect(
      placed(),
      "the row , took the focus to placed itself, and left the line under the band"
    ).toEqual({ line: true, row: true });
    const out = scrolledTo;
    tall = 3 * window.innerHeight;
    await sizes.resized();
    expect(scrolledTo, "the row , took the focus to was put back at its top as it grew").toBe(out);
  } finally {
    sizes.restore();
    boxes.mockRestore();
    scrolled.mockRestore();
    published.removeProperty(IDENTITY_HEIGHT_PROPERTY);
  }
});

test(", from the row . zoomed into brings that row on screen and holds it there as the page grows", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let scrolledTo = 0;
  let given = { height: 40, id: "comment-2", top: 300 };
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches("[data-node-row]") && this.dataset.nodeId === given.id
      ? new DOMRect(0, given.top - scrolledTo, 800, given.height)
      : new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  const sizes = sizesByHand();
  try {
    const view = renderTree(twoCommentsTree());
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard("{End}");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
    await user.keyboard(".");
    await waitFor(() =>
      expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull()
    );
    scrolled.mockClear();

    given = { ...given, top: scrolledTo + window.innerHeight + 2000 };
    await user.keyboard(",");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
    expect(focusedRow(view.container), "the key back out moved the focus off the row").toBe(
      "comment-2"
    );
    expect(
      scrolled,
      "the key back out of the row . zoomed into left that row off screen"
    ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);

    given = { ...given, top: given.top + 500 };
    await sizes.resized(document.body);
    expect(
      scrolled,
      "the row was not held on screen as the rows above it grew"
    ).toHaveBeenLastCalledWith(0, 500);

    await user.keyboard("{Home}");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard(".");
    await waitFor(() =>
      expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull()
    );
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1a"));
    scrolled.mockClear();
    given = {
      height: 2 * window.innerHeight,
      id: "comment-1",
      top: scrolledTo + window.innerHeight + 2000,
    };
    await user.keyboard(",");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
    expect(focusedRow(view.container)).toBe("comment-1");
    expect(scrolled, "the row , moved the focus to was placed twice").toHaveBeenCalledTimes(1);
    expect(scrolled).toHaveBeenCalledWith(0, window.innerHeight + 2000 - CLEARANCE);
  } finally {
    sizes.restore();
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test(", from a row under the zoom's root places the root's row alone, not the row the focus left", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let scrolledTo = 0;
  let tops: Readonly<Record<string, number>> = {};
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const top = this.matches("[data-node-row]") ? tops[this.dataset.nodeId ?? ""] : undefined;
    return top === undefined ? new DOMRect() : new DOMRect(0, top - scrolledTo, 800, 40);
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  try {
    const view = renderTree(twoCommentsTree());
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard(".");
    await waitFor(() =>
      expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull()
    );
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1a"));
    scrolled.mockClear();

    const below = scrolledTo + window.innerHeight + 2000;
    tops = { "comment-1": below, "comment-1a": below + 100 };
    await user.keyboard(",");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
    expect(focusedRow(view.container)).toBe("comment-1");
    await nextFrame();
    expect(scrolled, "the zoom out placed two rows").toHaveBeenCalledTimes(1);
    expect(
      scrolled,
      "the zoom out brought on screen the row the focus left, not the row it is on"
    ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);
  } finally {
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("a press on a crumb zooms out with the focus left on the row the reader is on, and brings that row on screen", async () => {
  const user = userEvent.setup();
  let scrolledTo = 0;
  let top: number | undefined;
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const row = this.closest<HTMLElement>("[data-node-row]");
    if (top === undefined || row?.dataset.nodeId !== "comment-1a") return new DOMRect();
    if (this === row) return new DOMRect(0, top - scrolledTo, 800, 40);
    return this.matches("[data-node-bullet]")
      ? new DOMRect(0, top + 8 - scrolledTo, 18, 24)
      : new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  try {
    for (const width of [1440, 390]) {
      setViewport(width);
      top = undefined;
      const view = renderTree(twoCommentsTree());
      const { container } = view;
      await waitFor(() => expect(focusedRow(container), `at ${width} px`).toBe("comment-1"));
      await user.keyboard(".");
      await waitFor(() =>
        expect(container.querySelector(`[data-crumb="${KEY}"]`), `at ${width} px`).not.toBeNull()
      );
      await user.keyboard("j");
      await waitFor(() => expect(focusedRow(container), `at ${width} px`).toBe("comment-1a"));
      await user.keyboard(".");
      await waitFor(() =>
        expect(container.querySelector('[data-crumb="comment-1"]'), `at ${width} px`).not.toBeNull()
      );
      const press = async (id: string) => {
        const crumb = container.querySelector<HTMLElement>(`[data-crumb="${id}"]`);
        if (crumb === null) throw new Error(`at ${width} px the crumb of ${id} is not drawn`);
        await user.pointer({ keys: "[MouseLeft>]", target: crumb });
        scrolled.mockClear();
        top = scrolledTo + window.innerHeight + 2000;
        await user.pointer({ keys: "[/MouseLeft]" });
        await waitFor(() =>
          expect(
            crumb.isConnected,
            `at ${width} px the press on ${id}'s crumb zoomed nowhere`
          ).toBe(false)
        );
      };

      await press("comment-1");
      expect(container.querySelector(`[data-crumb="${KEY}"]`), `at ${width} px`).not.toBeNull();
      expect(
        focusedRow(container),
        `at ${width} px the press on the thread's crumb took the focus off the reply's row`
      ).toBe("comment-1a");
      expect(
        scrolled,
        `at ${width} px the zoom out to the thread left the reply's row off screen`
      ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);

      await press(KEY);
      expect(container.querySelector("[data-crumb]"), `at ${width} px`).toBeNull();
      expect(
        focusedRow(container),
        `at ${width} px the press on the issue's crumb took the focus off the reply's row`
      ).toBe("comment-1a");
      expect(
        scrolled,
        `at ${width} px the zoom out to the issue left the reply's row off screen`
      ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);
      view.unmount();
    }
  } finally {
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("a press on a crumb keeps the row the reader is on drawn and focused where the zoom out folds the branch above it", async () => {
  const user = userEvent.setup();
  let scrolledTo = 0;
  let placed: { readonly id: string; readonly top: number } | undefined;
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const row = this.closest<HTMLElement>("[data-node-row]");
    if (placed === undefined || row?.dataset.nodeId !== placed.id) return new DOMRect();
    if (this === row) return new DOMRect(0, placed.top - scrolledTo, 800, 40);
    return this.matches("[data-node-bullet]")
      ? new DOMRect(0, placed.top + 8 - scrolledTo, 18, 24)
      : new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  try {
    for (const width of [1440, 390]) {
      setViewport(width);
      placed = undefined;
      const view = renderTree(
        node({
          children: [
            node({
              children: [
                node({
                  children: [node({ id: "comment-1b", text: "Under the reply.", type: "comment" })],
                  id: "comment-1a",
                  text: "Under the first.",
                  type: "comment",
                }),
              ],
              id: "comment-1",
              text: "The first words.",
              type: "comment",
            }),
            node({ id: "comment-2", text: "The second words.", type: "comment" }),
          ],
          id: KEY,
          type: "issue",
        })
      );
      const { container } = view;
      const press = async (id: string, on: string) => {
        const crumb = container.querySelector<HTMLElement>(`[data-crumb="${id}"]`);
        if (crumb === null) throw new Error(`at ${width} px the crumb of ${id} is not drawn`);
        await user.pointer({ keys: "[MouseLeft>]", target: crumb });
        scrolled.mockClear();
        placed = { id: on, top: scrolledTo + window.innerHeight + 2000 };
        await user.pointer({ keys: "[/MouseLeft]" });
        await waitFor(() =>
          expect(
            crumb.isConnected,
            `at ${width} px the press on ${id}'s crumb zoomed nowhere`
          ).toBe(false)
        );
      };
      await waitFor(() => expect(focusedRow(container), `at ${width} px`).toBe("comment-1"));

      await user.keyboard(".");
      await waitFor(() =>
        expect(container.querySelector(`[data-crumb="${KEY}"]`), `at ${width} px`).not.toBeNull()
      );
      await user.keyboard("j");
      await waitFor(() => expect(focusedRow(container), `at ${width} px`).toBe("comment-1a"));
      await press(KEY, "comment-1a");
      expect(container.querySelector("[data-crumb]"), `at ${width} px`).toBeNull();
      expect(
        focusedRow(container),
        `at ${width} px the press on the issue's crumb took the focus off the reply's row`
      ).toBe("comment-1a");
      expect(
        rowsFor(container, "comment-1a"),
        `at ${width} px the zoom out to the issue drew the reply's row nowhere`
      ).toHaveLength(1);
      expect(
        scrolled,
        `at ${width} px the zoom out to the issue left the reply's row off screen`
      ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);

      await user.keyboard(".");
      await waitFor(() =>
        expect(container.querySelector('[data-crumb="comment-1"]'), `at ${width} px`).not.toBeNull()
      );
      await user.keyboard("j");
      await waitFor(() => expect(focusedRow(container), `at ${width} px`).toBe("comment-1b"));
      await press("comment-1", "comment-1b");
      expect(container.querySelector(`[data-crumb="${KEY}"]`), `at ${width} px`).not.toBeNull();
      expect(
        focusedRow(container),
        `at ${width} px the press on the thread's crumb took the focus off the reply's reply`
      ).toBe("comment-1b");
      expect(
        rowsFor(container, "comment-1b"),
        `at ${width} px the zoom out to the thread drew the reply's reply nowhere`
      ).toHaveLength(1);
      expect(
        scrolled,
        `at ${width} px the zoom out to the thread left the reply's reply off screen`
      ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);
      view.unmount();
    }
  } finally {
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("z holds the focused row on screen as the page grows, with the focus on a chip of the row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({
        chips: [
          {
            answered: true,
            gone: false,
            reading: { taskComments: WHOLE_TEXT, tree: readingOf("The spec block") },
            ref: `dispatch://${KEY}/spec#b-r1`,
          },
        ],
        id: "comment-2",
        text: "The second words.",
        type: "comment",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  let top = 300;
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches("[data-node-row]") && this.dataset.nodeId === "comment-2"
      ? new DOMRect(0, top, 800, 40)
      : new DOMRect();
  });
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const view = renderTree(root);
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
    await user.keyboard("f");
    expect(document.activeElement?.textContent).toBe("The spec block");
    await user.keyboard("z");
    expect(document.activeElement?.textContent, "z took the focus off the chip").toBe(
      "The spec block"
    );
    scrolled.mockClear();

    top = window.innerHeight + 400;
    await sizes.resized(document.body);
    expect(
      scrolled,
      "the row the focus is in was not brought back on screen as the page grew"
    ).toHaveBeenCalledWith(0, 448);
  } finally {
    sizes.restore();
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("Right on the row the tree is zoomed to moves to its first child, or says nothing is under it", async () => {
  setViewport(390);
  const user = userEvent.setup();
  const view = renderTree(twoCommentsTree());
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard(".");
  await waitFor(() => expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull());
  expect(focusedRow(view.container)).toBe("comment-1");
  await user.keyboard("{ArrowRight}");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1a"));
  expect(rowReport(view.container)).toBeUndefined();

  await user.keyboard(",");
  await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
  await user.keyboard("{End}");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
  await user.keyboard(".");
  await waitFor(() => expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull());
  await user.keyboard("{ArrowRight}");
  await waitFor(() => expect(rowReport(view.container)).toBe(KEY_REPORTS.nothing_under));
  expect(focusedRow(view.container)).toBe("comment-2");
});

test("Left on a child of the row the tree is zoomed to says the tree is zoomed to its parent", async () => {
  setViewport(390);
  const user = userEvent.setup();
  const view = renderTree(twoCommentsTree());
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(rowReport(view.container)).toBe(KEY_REPORTS.whole_tree));
  expect(focusedRow(view.container)).toBe("comment-1");

  await user.keyboard(".");
  await waitFor(() => expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull());
  await user.keyboard("{ArrowRight}");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1a"));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(rowReport(view.container)).toBe(KEY_REPORTS.parent_zoomed));
  expect(focusedRow(view.container)).toBe("comment-1a");
  expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull();

  await user.keyboard("{ArrowUp}");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
  expect(rowReport(view.container)).toBeUndefined();
});

function childrenTree(): TreeNode {
  return node({
    children: [
      node({
        children: [node({ id: "comment-1a", text: "Under the first.", type: "comment" })],
        held: 1,
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "CORE-2", text: "The first child", type: "child_issue" }),
      node({ id: "CORE-3", text: "The second child", type: "child_issue" }),
    ],
    id: KEY,
    type: "issue",
  });
}

test("t h puts the focus on the first child's row, and again after the reader moved on", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(childrenTree());
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));

  await user.keyboard("th");
  await waitFor(() => expect(focusedRow(view.container)).toBe("CORE-2"));
  expect(view.address()).toBe(buildIssuePath({ key: KEY, kind: "children" }));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("CORE-3"));
  await user.keyboard("th");
  await waitFor(() => expect(focusedRow(view.container)).toBe("CORE-2"));
});

test("t h from a zoom into a node puts the focus on the first child's row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(childrenTree());
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard(".");
  await waitFor(() => expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull());
  expect(rowsFor(view.container, "CORE-2")).toHaveLength(0);

  await user.keyboard("th");
  await waitFor(() => expect(focusedRow(view.container)).toBe("CORE-2"));
  expect(view.container.querySelector("[data-crumb]")).toBeNull();
});

test("t h on an issue with no children changes nothing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const before = view.address();

  await user.keyboard("th");
  expect(view.address()).toBe(before);
  expect(focusedRow(view.container)).toBe("comment-1");
  expect(rowReport(view.container)).toBeUndefined();
});

test(". zooms into the focused node while the tree is read one node at a time", async () => {
  setViewport(1000);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        children: [node({ id: "spec#b-r1", type: "requirement" })],
        id: "spec",
        type: "document",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  const [row] = rowsFor(view.container, "spec");
  if (row === undefined) throw new Error("the document has no row");

  await act(async () => row.focus());
  await user.keyboard(".");
  await waitFor(() => expect(rowsFor(view.container, "spec#b-r1").length).toBe(1));
  expect(rowsFor(view.container, KEY).length).toBe(0);
  expect(view.getByRole("button", { name: KEY })).toBeTruthy();

  await user.keyboard(".");
  expect(rowsFor(view.container, "spec#b-r1").length).toBe(1);
  expect(rowsFor(view.container, KEY).length).toBe(0);
});

test("on a phone a branch's counted line opens its nodes in place", async () => {
  setViewport(390);
  const user = userEvent.setup();
  const turn = (id: string, children: TreeNode[] = []) =>
    node({
      children,
      held: children.reduce((total, child) => total + child.held + 1, 0),
      id,
      reference: buildDispatchReference({ id, key: KEY, kind: "comment" }),
      text: `Turn ${id}.`,
      type: "comment",
    });
  const root = node({
    children: [turn("head", [turn("first", [turn("second", [turn("third")])])])],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  const head = rowsFor(view.container, "head")[0]?.querySelector<HTMLButtonElement>(
    'button[aria-label="Unfold"]'
  );
  if (head === null || head === undefined) throw new Error("the head has no Unfold");

  await user.click(head);
  const line = await waitFor(() => {
    const found = view.container.querySelector<HTMLElement>("[data-branch-more]");
    if (found === null) throw new Error("no branch is one line counting its nodes");
    return found;
  });
  expect(line.textContent).toContain("3");
  expect(rowsFor(view.container, "head")).toHaveLength(1);
  expect(rowsFor(view.container, "first")).toHaveLength(0);

  const open = line.querySelector("button");
  if (open === null) throw new Error("the counted line opens nothing");
  act(() => line.focus());
  await user.keyboard("f");
  expect(document.activeElement, "f did not reach the counted line's button").toBe(open);
  await user.keyboard("{Escape}");
  expect(document.activeElement, "Escape did not give the counted line back").toBe(line);
  await user.click(open);
  await waitFor(() => expect(rowsFor(view.container, "first")).toHaveLength(1));
  expect(rowsFor(view.container, "head")).toHaveLength(1);
  expect(view.container.querySelector("[data-crumb]")).toBeNull();
});

test.each(["pointer", "key"] as const)(
  "a branch's counted line opened by %s gives its focus to the first row it opens, not to a control in that row",
  async (by) => {
    setViewport(390);
    const user = userEvent.setup();
    const turn = (id: string, children: TreeNode[] = []) =>
      node({
        children,
        held: children.reduce((total, child) => total + child.held + 1, 0),
        id,
        reference: buildDispatchReference({ id, key: KEY, kind: "comment" }),
        text: `Turn ${id}.`,
        type: "comment",
      });
    const view = renderTree(
      node({
        children: [turn("head", [turn("first", [turn("second", [turn("third")])])])],
        id: KEY,
        type: "issue",
      })
    );
    await user.click(
      within(rowsFor(view.container, "head")[0] as HTMLElement).getByRole("button", {
        name: "Unfold",
      })
    );
    const open = await waitFor(() => view.getByRole("button", { name: /more rows below$/ }));
    if (by === "pointer") await user.click(open);
    else {
      await act(async () => open.focus());
      await user.keyboard("{Enter}");
    }
    await afterFrameAndTasks();
    expect(open.isConnected).toBe(false);
    expect(rowsFor(view.container, "first")).toHaveLength(1);
    expect(document.activeElement).toBe(rowsFor(view.container, "first")[0] ?? null);
  }
);

test("a row keeps its key, and its pin, through a zoom in and back out", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        children: [node({ id: "verification#b-c1", state: "no-result", type: "check" })],
        id: "spec#b-r1",
        statement: true,
        type: "requirement",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  const [check] = rowsFor(view.container, "verification#b-c1");
  const [requirement] = rowsFor(view.container, "spec#b-r1");
  if (check === undefined || requirement === undefined) throw new Error("the tree drew no rows");
  const keyOfCheck = check.getAttribute("data-row-key");

  await act(async () => check.focus());
  await user.keyboard("o");
  await waitFor(() => expect(check.querySelector("[data-pinned]")).toBeTruthy());

  await act(async () => requirement.focus());
  await user.keyboard(".");
  await waitFor(() => expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull());
  const [zoomedCheck] = rowsFor(view.container, "verification#b-c1");
  expect(zoomedCheck?.getAttribute("data-row-key")).toBe(keyOfCheck);
  expect(zoomedCheck?.querySelector("[data-pinned]")).toBeTruthy();

  await user.keyboard("o");
  await waitFor(() =>
    expect(rowsFor(view.container, "spec#b-r1")[0]?.querySelector("[data-pinned]")).toBeTruthy()
  );
  await user.keyboard(",");
  await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
  expect(rowsFor(view.container, "spec#b-r1")[0]?.querySelector("[data-pinned]")).toBeTruthy();
  expect(
    rowsFor(view.container, "verification#b-c1")[0]?.querySelector("[data-pinned]")
  ).toBeTruthy();
});

test("the outline draws no row of the issue, and opens with the focus on its first row", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "ask-1", question: true, text: "Which flag?", type: "ask" }),
    ],
    id: KEY,
    text: "The issue's own title",
    type: "issue",
  });
  const view = renderTree(root);
  expect(rowsFor(view.container, KEY)).toHaveLength(0);
  const rows = [...view.container.querySelectorAll("[data-node-row]")];
  expect(rows.map((row) => row.getAttribute("data-node-id"))).toEqual(["comment-1", "ask-1"]);
  expect(rows.map((row) => row.getAttribute("aria-level"))).toEqual(["1", "1"]);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
});

test("a focused row whose node has no words names it by its kind, not its id", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words. And more.", type: "comment" }),
      node({ id: "plan#b-t1", text: "", type: "plan_task" }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  expect(panelWords(view.focusedNode())).toBe("The first words.");

  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("plan#b-t1"));
  expect(view.focusedNode()?.id).toBe("plan#b-t1");
  expect(panelWords(view.focusedNode())).toBe("plan task");
});

test("the page opens with the focus on the first open question that waits on the reader", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({
        children: [
          node({ id: "ask-theirs", question: true, text: "Not yours?", type: "ask" }),
          node({ id: "ask-mine", question: true, text: "Yours?", type: "ask", waiting: true }),
        ],
        held: 2,
        id: "comment-2",
        text: "A thread.",
        type: "comment",
      }),
      node({ id: "ask-later", question: true, text: "Also yours?", type: "ask", waiting: true }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("ask-mine"));
});

test("the open question the page opens on is held on screen as the page grows, until the reader acts", async () => {
  setViewport(1440);
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const root = node({
      children: [
        node({ id: "comment-1", text: "The first words.", type: "comment" }),
        node({ id: "ask-mine", question: true, text: "Yours?", type: "ask", waiting: true }),
      ],
      id: KEY,
      type: "issue",
    });
    const { container } = renderTree(root);
    await waitFor(() => expect(focusedRow(container)).toBe("ask-mine"));
    const [question] = rowsFor(container, "ask-mine");
    if (question === undefined) throw new Error("the tree draws no row for ask-mine");
    spyOn(question, "getBoundingClientRect").mockReturnValue(
      new DOMRect(0, window.innerHeight + 400, 600, 28)
    );
    scrolled.mockClear();
    await sizes.resized(document.body);
    expect(scrolled).toHaveBeenCalledWith(0, 436);

    await act(async () => window.dispatchEvent(new Event("wheel")));
    scrolled.mockClear();
    await sizes.resized(document.body);
    expect(scrolled).not.toHaveBeenCalled();
  } finally {
    sizes.restore();
    scrolled.mockRestore();
  }
});

for (const { from, key, to } of [
  { from: "comment-1", key: "j", to: "ask-other" },
  { from: "ask-other", key: "k", to: "comment-1" },
  { from: "comment-1", key: "{End}", to: "ask-other" },
  { from: "ask-other", key: "{End}", to: "ask-other" },
  { from: "comment-1", key: "q", to: "ask-other" },
]) {
  test(`the row ${key} moves to from ${from} is held on screen as the page grows, until the reader acts`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const sizes = sizesByHand();
    const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
    try {
      const { container } = renderTree(
        node({
          children: [
            node({ id: "comment-1", text: "The first words.", type: "comment" }),
            node({ id: "ask-other", question: true, text: "Theirs?", type: "ask" }),
          ],
          id: KEY,
          type: "issue",
        })
      );
      await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
      if (from !== "comment-1") await user.keyboard("j");
      await waitFor(() => expect(focusedRow(container)).toBe(from));
      await user.keyboard(key);
      await waitFor(() => expect(focusedRow(container)).toBe(to));
      const [row] = rowsFor(container, to);
      if (row === undefined) throw new Error(`the tree draws no row for ${to}`);
      spyOn(row, "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, window.innerHeight + 400, 600, 28)
      );
      scrolled.mockClear();
      await sizes.resized(document.body);
      expect(scrolled, `the row ${key} moved to was pushed off screen`).toHaveBeenCalledWith(
        0,
        436
      );

      await act(async () => window.dispatchEvent(new Event("wheel")));
      scrolled.mockClear();
      await sizes.resized(document.body);
      expect(scrolled, "the page took back a scroll of the reader's").not.toHaveBeenCalled();
    } finally {
      sizes.restore();
      scrolled.mockRestore();
    }
  });
}

for (const key of ["j", "q"]) {
  test(`the hold of the row ${key} moves to ends at a scroll that leaves no part of the row on screen, and at no other scroll`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const sizes = sizesByHand();
    const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
    let bodyHeight = 2000;
    const bodyBox = spyOn(document.body, "getBoundingClientRect").mockImplementation(
      () => new DOMRect(0, 0, 1440, bodyHeight)
    );
    try {
      const { container } = renderTree(
        node({
          children: [
            node({ id: "comment-1", text: "The first words.", type: "comment" }),
            node({ id: "ask-other", question: true, text: "Theirs?", type: "ask" }),
          ],
          id: KEY,
          type: "issue",
        })
      );
      await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
      await user.keyboard(key);
      await waitFor(() => expect(focusedRow(container)).toBe("ask-other"));
      const [row] = rowsFor(container, "ask-other");
      if (row === undefined) throw new Error("the tree draws no row for ask-other");
      const stands = spyOn(row, "getBoundingClientRect");
      const scrollTakesTheRowTo = async (top: number) => {
        stands.mockReturnValue(new DOMRect(0, top, 600, 28));
        await act(async () => window.dispatchEvent(new Event("scroll")));
      };
      const bodyGrows = async () => {
        scrolled.mockClear();
        await sizes.resized(document.body);
      };

      await scrollTakesTheRowTo(window.innerHeight - 10);
      await bodyGrows();
      expect(
        scrolled,
        "a scroll that left part of the row on screen ended the hold"
      ).toHaveBeenCalledWith(0, 26);

      bodyHeight += 0.25;
      await scrollTakesTheRowTo(window.innerHeight + 400);
      await bodyGrows();
      expect(
        scrolled,
        "a scroll event between the growth of the rows above and the page's answer to it ended the hold"
      ).toHaveBeenCalledWith(0, 436);

      await scrollTakesTheRowTo(-400);
      bodyHeight += 100;
      await bodyGrows();
      expect(scrolled, "the page took back a scroll no key or press made").not.toHaveBeenCalled();
    } finally {
      bodyBox.mockRestore();
      sizes.restore();
      scrolled.mockRestore();
    }
  });
}

for (const branch of [false, true]) {
  test(`a request from elsewhere on the page ${branch ? "for a branch" : "for a row"} focuses its row and holds it nowhere as the page grows`, async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const sizes = sizesByHand();
    const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
    try {
      const page = renderPageTree(
        node({
          children: [
            node({ id: "comment-1", text: "The first words.", type: "comment" }),
            node({ id: "comment-2", text: "The second words.", type: "comment" }),
          ],
          id: KEY,
          type: "issue",
        })
      );
      const { container } = page.view;
      await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
      await user.keyboard("{Shift}");
      await page.ask("comment-2", branch);
      await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
      const [row] = rowsFor(container, "comment-2");
      if (row === undefined) throw new Error("the tree draws no row for comment-2");
      spyOn(row, "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, window.innerHeight + 400, 600, 28)
      );
      scrolled.mockClear();
      await sizes.resized(document.body);
      expect(scrolled, "the page scrolled to a row no key moved to").not.toHaveBeenCalled();
    } finally {
      sizes.restore();
      scrolled.mockRestore();
    }
  });
}

async function framesPass(count = 3): Promise<void> {
  for (let frame = 0; frame < count; frame += 1) {
    await act(() => new Promise<void>((done) => requestAnimationFrame(() => done())));
  }
}

test("the page's first focus waits for the reads and lands once, on the first row they order", async () => {
  setViewport(1440);
  const child = node({ id: "comment-2", text: "The child's words.", type: "comment" });
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const focusedRows: string[] = [];
  const note = (event: FocusEvent) => {
    const row = (event.target as HTMLElement).closest?.("[data-node-row]");
    if (row !== null && row !== undefined) focusedRows.push(row.getAttribute("data-node-id") ?? "");
  };
  document.addEventListener("focusin", note);
  try {
    const view = renderTree(node({ children: [child], id: KEY, type: "issue" }), {
      readsHeld: false,
      readsSettled: false,
    });
    await waitFor(() => expect(rowsFor(view.container, "comment-2").length).toBe(1));
    await framesPass();
    expect(focusedRows, "the page focused a row before its reads had answered").toEqual([]);
    view.settle(node({ children: [first, child], id: KEY, type: "issue" }));
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    view.reread(
      node({
        children: [
          first,
          child,
          node({ id: "ask-1", question: true, text: "Which flag?", type: "ask", waiting: true }),
        ],
        id: KEY,
        type: "issue",
      })
    );
    await waitFor(() => expect(rowsFor(view.container, "ask-1").length).toBe(1));
    await framesPass();
    expect(focusedRows, "the page's first focus moved after it landed").toEqual(["comment-1"]);
    view.unmount();
  } finally {
    document.removeEventListener("focusin", note);
  }
});

test("a read that draws the first row's node nowhere gives the focus to the row now at its place", async () => {
  setViewport(1440);
  const reply = node({ id: "comment-2", text: "A reply.", type: "comment" });
  const later = node({ id: "comment-9", text: "Later words.", type: "comment" });
  const tree = renderPageTree(node({ children: [reply, later], id: KEY, type: "issue" }));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));

  tree.redraw(
    node({
      children: [
        node({
          children: [reply],
          held: 1,
          id: "comment-1",
          text: "The first words.",
          type: "comment",
        }),
        later,
      ],
      id: KEY,
      type: "issue",
    })
  );
  expect(rowsFor(container, "comment-1")).toHaveLength(1);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
});

test("a focus a redraw drops while the page opens goes back to the same node's new row", async () => {
  setViewport(1440);
  const theirs = node({ id: "ask-theirs", question: true, text: "Not yours?", type: "ask" });
  const later = node({ id: "comment-9", text: "Later words.", type: "comment" });
  const tree = renderPageTree(node({ children: [theirs, later], id: KEY, type: "issue" }));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("ask-theirs"));
  const theirsKey = rowsFor(container, "ask-theirs")[0]?.dataset.rowKey;

  tree.redraw(
    node({
      children: [
        node({
          children: [theirs],
          held: 1,
          id: "comment-1",
          text: "The first words.",
          type: "comment",
        }),
        later,
      ],
      id: KEY,
      type: "issue",
    })
  );
  const drawnAgain = rowsFor(container, "ask-theirs").map((row) => row.dataset.rowKey);
  expect(drawnAgain).toHaveLength(1);
  expect(drawnAgain).not.toContain(theirsKey);
  await waitFor(() =>
    expect(focusedRow(container), "the row drawn again lost the focus").toBe("ask-theirs")
  );
});

test("a focus taken off the opening's row while the row stays on the page ends the opening", async () => {
  setViewport(1440);
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const tree = renderPageTree(node({ children: [first], id: KEY, type: "issue" }));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await act(async () => (document.activeElement as HTMLElement | null)?.blur());
  tree.redraw(
    node({
      children: [node({ id: "comment-0", text: "Older words.", type: "comment" }), first],
      id: KEY,
      type: "issue",
    })
  );
  expect(rowsFor(container, "comment-0")).toHaveLength(1);
  expect(document.activeElement).toBe(document.body);
});

test("the question the page opened on takes back a focus a redraw drops, and keeps it", async () => {
  const question = (open: boolean) =>
    node({ id: "ask-mine", question: open, text: "Yours?", type: "ask", waiting: open });
  const later = node({
    id: "ask-later",
    question: true,
    text: "Also yours?",
    type: "ask",
    waiting: true,
  });
  const placedUnder = (open: boolean) =>
    node({
      children: [
        node({
          children: [question(open)],
          held: 1,
          id: "comment-1",
          text: "The first words.",
          type: "comment",
        }),
        later,
      ],
      id: KEY,
      type: "issue",
    });
  for (const width of [1440, 390]) {
    setViewport(width);
    const tree = renderPageTree(
      node({ children: [question(true), later], id: KEY, type: "issue" })
    );
    const { container } = tree.view;
    await waitFor(() => expect(focusedRow(container), `at ${width} px`).toBe("ask-mine"));
    const questionKey = rowsFor(container, "ask-mine")[0]?.dataset.rowKey;

    tree.redraw(placedUnder(true));
    const drawnAgain = rowsFor(container, "ask-mine").map((row) => row.dataset.rowKey);
    expect(drawnAgain).toHaveLength(1);
    expect(drawnAgain).not.toContain(questionKey);
    await waitFor(() =>
      expect(
        focusedRow(container),
        `at ${width} px the question's row drawn again lost the focus`
      ).toBe("ask-mine")
    );

    tree.redraw(placedUnder(false));
    await nextFrame();
    expect(
      focusedRow(container),
      `at ${width} px the answer moved the focus off the question`
    ).toBe("ask-mine");
    expect(
      container.querySelector("[data-crumb]"),
      `at ${width} px the answer zoomed the outline into the question's thread`
    ).toBeNull();
    tree.view.unmount();
  }
});

test("the question the opening unfolded again after its answer keeps the focus through a later read", async () => {
  setViewport(1440);
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const thread = (open: boolean) =>
      node({
        children: [
          node({ id: "ask-mine", question: open, text: "Yours?", type: "ask", waiting: open }),
        ],
        held: 1,
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      });
    const tree = renderPageTree(node({ children: [thread(true)], id: KEY, type: "issue" }));
    const { container } = tree.view;
    await waitFor(() => expect(focusedRow(container)).toBe("ask-mine"));

    tree.redraw(node({ children: [thread(false)], id: KEY, type: "issue" }));
    await nextFrame();
    expect(focusedRow(container), "the answer moved the focus off the question").toBe("ask-mine");
    const unfolded = rowsFor(container, "ask-mine")[0];
    if (unfolded === undefined) throw new Error("the answer's unfolding drew no row for ask-mine");
    spyOn(unfolded, "getBoundingClientRect").mockReturnValue(
      new DOMRect(0, window.innerHeight + 400, 600, 28)
    );
    scrolled.mockClear();
    await sizes.resized(document.body);
    expect(
      scrolled,
      "the question's row the answer unfolded again was not held on screen"
    ).toHaveBeenCalledWith(0, 436);

    tree.redraw(
      node({
        children: [
          node({
            children: [thread(false)],
            held: 2,
            id: "comment-0",
            text: "Older words.",
            type: "comment",
          }),
        ],
        id: KEY,
        type: "issue",
      })
    );
    await nextFrame();
    expect(
      rowsFor(container, "ask-mine"),
      "the later read left the question folded away: the answer's unfolding ended the opening"
    ).toHaveLength(1);
    expect(rowsFor(container, "ask-mine")[0], "the later read kept the question's row").not.toBe(
      unfolded
    );
    expect(
      focusedRow(container),
      "the later read left the focus off the question: the answer's unfolding ended the opening"
    ).toBe("ask-mine");
  } finally {
    sizes.restore();
    scrolled.mockRestore();
  }
});

test("a question the page opened on that leaves the tree is gone back to once, not at every render", async () => {
  setViewport(1440);
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  const reported = console.error;
  const loop = spyOn(console, "error").mockImplementation((...said: unknown[]) => {
    if (String(said[0]).startsWith("Maximum update depth exceeded")) {
      throw new Error("the outline drew itself again from its own effect without end");
    }
    reported.apply(console, said);
  });
  try {
    const tree = renderPageTree(node({ children: [first, question], id: KEY, type: "issue" }));
    const { container } = tree.view;
    await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));

    for (let read = 0; read < 3; read += 1) {
      tree.redraw(node({ children: [first], id: KEY, type: "issue" }));
      await nextFrame();
    }
    expect(rowsFor(container, "ask-1")).toHaveLength(0);
    expect(rowsFor(container, "comment-1")).toHaveLength(1);
  } finally {
    loop.mockRestore();
  }
});

test("an address's node takes the focus back until the reader acts, and not after", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const named = node({ id: "comment-2", text: "The second words.", type: "comment" });
  const root = node({
    children: [node({ id: "comment-1", text: "The first words.", type: "comment" }), named],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, { reveal: [root, named] });
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));

  await act(async () => (document.activeElement as HTMLElement | null)?.blur());
  view.redraw();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));

  await user.keyboard("{Shift}");
  expect(focusedRow(view.container)).toBe("comment-2");
  await act(async () => (document.activeElement as HTMLElement | null)?.blur());
  view.redraw();
  expect(document.activeElement, "a tree drawn after the reader acted took the focus back").toBe(
    document.body
  );
});

test("the page opens on its question, or its first row, with the focus on what holds the tree", async () => {
  setViewport(1440);
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  for (const [children, opensOn] of [
    [[first], "comment-1"],
    [[first, question], "ask-1"],
  ] as const) {
    const tree = renderPageTree(node({ id: KEY, type: "issue" }));
    const { container } = tree.view;
    container.tabIndex = -1;
    await act(async () => container.focus());
    expect(document.activeElement).toBe(container);
    tree.redraw(node({ children: [...children], id: KEY, type: "issue" }));
    await waitFor(() =>
      expect(
        focusedRow(container),
        `the page opened with the focus on no row, not on ${opensOn}, with the focus on what holds the tree`
      ).toBe(opensOn)
    );
    tree.view.unmount();
  }
});

test("an address's node takes the focus back from what holds the tree", async () => {
  setViewport(1440);
  const named = node({ id: "comment-2", text: "The second words.", type: "comment" });
  const root = node({
    children: [node({ id: "comment-1", text: "The first words.", type: "comment" }), named],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root, { reveal: [root, named] });
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));

  view.container.tabIndex = -1;
  await act(async () => view.container.focus());
  view.redraw();
  await waitFor(() =>
    expect(
      focusedRow(view.container),
      "the address's node left the focus on what holds the tree"
    ).toBe("comment-2")
  );
});

test("a tree drawn again before an address's landing frame leaves the landing to that frame", async () => {
  setViewport(1440);
  const named = node({ id: "comment-2", text: "The second words.", type: "comment" });
  const root = node({
    children: [node({ id: "comment-1", text: "The first words.", type: "comment" }), named],
    id: KEY,
    type: "issue",
  });
  const frames = framesByHand();
  try {
    const view = renderTree(root, { reveal: [root, named] });
    const first = frames.asked();
    view.redraw();
    view.redraw();
    await frames.run(first);
    expect(
      focusedRow(view.container),
      "the address's row took no focus in the frame its landing first asked for"
    ).toBe("comment-2");
  } finally {
    frames.restore();
  }
});

test("a tree drawn again before the opening's first-row frame leaves the focus to that frame", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const frames = framesByHand();
  try {
    const view = renderTree(root);
    const first = frames.asked();
    view.redraw();
    view.redraw();
    await frames.run(first);
    expect(
      focusedRow(view.container),
      "the first row took no focus in the frame the opening first asked for"
    ).toBe("comment-1");
  } finally {
    frames.restore();
  }
});

test("a tree drawn again before the landing on the question the page opens on leaves the landing to its frame", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "ask-1", question: true, text: "Which flag?", type: "ask", waiting: true }),
    ],
    id: KEY,
    type: "issue",
  });
  const frames = framesByHand();
  try {
    const view = renderTree(root);
    const first = frames.asked();
    view.redraw();
    view.redraw();
    await frames.run(first);
    expect(
      focusedRow(view.container),
      "the question took no focus in the frame its landing first asked for"
    ).toBe("ask-1");
  } finally {
    frames.restore();
  }
});

test("a question whose read answers before the first row's frame takes the focus, and the opening goes on", async () => {
  setViewport(1440);
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  const frames = framesByHand();
  try {
    const tree = renderPageTree(node({ children: [first], id: KEY, type: "issue" }));
    const { container } = tree.view;
    tree.redraw(node({ children: [first, question], id: KEY, type: "issue" }));
    await frames.run();
    expect(focusedRow(container), "the question whose read answered took no focus").toBe("ask-1");

    tree.redraw(
      node({
        children: [
          first,
          node({
            children: [question],
            held: 1,
            id: "comment-2",
            text: "A thread.",
            type: "comment",
          }),
        ],
        id: KEY,
        type: "issue",
      })
    );
    await frames.run();
    expect(
      focusedRow(container),
      "the question's row drawn again lost the focus: the first row's frame ended the opening"
    ).toBe("ask-1");
  } finally {
    frames.restore();
  }
});

test("a focus a script puts on a control before the question's landing frame stays there, through a redraw of the question's row", async () => {
  setViewport(1440);
  const { control } = controlOutside();
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  const frames = framesByHand();
  try {
    const tree = renderPageTree(node({ children: [question], id: KEY, type: "issue" }));
    const { container } = tree.view;
    const asked = rowsFor(container, "ask-1")[0];
    await act(async () => control.focus());
    tree.redraw(
      node({
        children: [
          node({
            children: [question],
            held: 1,
            id: "comment-1",
            text: "The first words.",
            type: "comment",
          }),
        ],
        id: KEY,
        type: "issue",
      })
    );
    expect(rowsFor(container, "ask-1"), "the read drew the question's row nowhere").toHaveLength(1);
    expect(rowsFor(container, "ask-1")[0], "the read kept the question's row").not.toBe(asked);
    await frames.run();
    expect(
      document.activeElement,
      "the question's row drawn again took the focus from the control a script focused"
    ).toBe(control);
  } finally {
    frames.restore();
  }
});

function questionThread(open: boolean): TreeNode {
  return node({
    children: [
      node({ id: "ask-mine", question: open, text: "Yours?", type: "ask", waiting: open }),
    ],
    held: 1,
    id: "comment-1",
    text: "The first words.",
    type: "comment",
  });
}

function questionNestedClosed(): TreeNode {
  return node({
    children: [
      node({
        children: [questionThread(false)],
        held: 2,
        id: "comment-0",
        text: "Older words.",
        type: "comment",
      }),
    ],
    id: KEY,
    type: "issue",
  });
}

test("a question the opening opens a closed branch for again takes the focus the reader left free", async () => {
  setViewport(1440);
  const frames = framesByHand();
  try {
    const tree = renderPageTree(
      node({ children: [questionThread(true)], id: KEY, type: "issue" }),
      "alice",
      {
        following: true,
      }
    );
    const { container } = tree.view;
    await frames.run();
    expect(focusedRow(container), "the page did not open on the question").toBe("ask-mine");

    tree.redraw(questionNestedClosed());
    await frames.run();
    expect(
      rowsFor(container, "ask-mine"),
      "the opening did not open the question's branch again"
    ).toHaveLength(1);
    expect(
      focusedRow(container),
      "the question the opening opened its branch for again took no focus"
    ).toBe("ask-mine");
  } finally {
    frames.restore();
  }
});

test("a question the opening opens a closed branch for again takes no focus once the reader has taken the focus and let it go", async () => {
  setViewport(1440);
  const { control } = controlOutside();
  const frames = framesByHand();
  const reader: { container?: HTMLElement; armed: boolean; acted: boolean } = {
    acted: false,
    armed: false,
  };
  try {
    const tree = renderPageTree(
      node({ children: [questionThread(true)], id: KEY, type: "issue" }),
      "alice",
      {
        committed: () => {
          const container = reader.container;
          if (!reader.armed || reader.acted || container === undefined) return;
          if (rowsFor(container, "ask-mine").length === 0) return;
          reader.acted = true;
          control.focus();
          control.blur();
        },
        following: true,
      }
    );
    const { container } = tree.view;
    reader.container = container;
    await frames.run();
    expect(focusedRow(container), "the page did not open on the question").toBe("ask-mine");

    reader.armed = true;
    tree.redraw(questionNestedClosed());
    await frames.run();
    expect(reader.acted, "no commit drew the question's opened branch").toBe(true);
    expect(
      rowsFor(container, "ask-mine"),
      "the opening did not open the question's branch again, so this row reads nothing"
    ).toHaveLength(1);
    expect(
      focusedRow(container),
      "the question the opening opened its branch for again took the focus the reader had let go"
    ).toBeUndefined();
  } finally {
    frames.restore();
  }
});

test("the first row's queued placement gives way to a reader who took the focus and let it go", async () => {
  setViewport(1440);
  const { control } = controlOutside();
  const frames = framesByHand();
  try {
    const tree = renderPageTree(
      node({
        children: [
          node({ id: "comment-1", text: "The first words.", type: "comment" }),
          node({ id: "comment-2", text: "The second words.", type: "comment" }),
        ],
        id: KEY,
        type: "issue",
      }),
      "alice",
      { following: true }
    );
    const { container } = tree.view;
    expect(
      frames.asked().length,
      "the opening queued no placement for its first row"
    ).toBeGreaterThan(0);
    await act(async () => control.focus());
    await act(async () => control.blur());
    expect(document.activeElement, "the reader's blur left the focus somewhere").toBe(
      document.body
    );

    await frames.run();
    expect(
      focusedRow(container),
      "the first row took the focus the reader had taken and let go"
    ).toBeUndefined();
  } finally {
    frames.restore();
  }
});

test("reads that draw the tree again while the question's landing waits end nothing, and the opening goes on", async () => {
  setViewport(1440);
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  const frames = framesByHand();
  try {
    const asking = node({ children: [first, question], id: KEY, type: "issue" });
    const tree = renderPageTree(asking);
    const { container } = tree.view;
    tree.redraw(asking);
    tree.redraw(asking);
    await frames.run();
    expect(focusedRow(container), "the question that waits took no focus").toBe("ask-1");

    tree.redraw(
      node({
        children: [
          first,
          node({
            children: [question],
            held: 1,
            id: "comment-2",
            text: "A thread.",
            type: "comment",
          }),
        ],
        id: KEY,
        type: "issue",
      })
    );
    await frames.run();
    expect(
      focusedRow(container),
      "the question's row drawn again lost the focus: a redraw while its landing waited ended the opening"
    ).toBe("ask-1");
  } finally {
    frames.restore();
  }
});

test("a focus on the question's own row while its landing waits is still the opening's", async () => {
  setViewport(1440);
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  const frames = framesByHand();
  try {
    const tree = renderPageTree(node({ children: [question], id: KEY, type: "issue" }));
    const { container } = tree.view;
    const asked = rowsFor(container, "ask-1")[0];
    await act(async () => asked?.focus());
    expect(focusedRow(container), "the script's focus is not on the question's row").toBe("ask-1");

    tree.redraw(node({ children: [question], id: KEY, type: "issue" }));
    tree.redraw(
      node({
        children: [
          node({
            children: [question],
            held: 1,
            id: "comment-1",
            text: "A thread.",
            type: "comment",
          }),
        ],
        id: KEY,
        type: "issue",
      })
    );
    expect(rowsFor(container, "ask-1"), "the read drew the question's row nowhere").toHaveLength(1);
    expect(rowsFor(container, "ask-1")[0], "the read kept the question's row").not.toBe(asked);
    await frames.run();
    expect(
      focusedRow(container),
      "the question's row drawn again lost the focus: the focus on it while its landing waited ended the opening"
    ).toBe("ask-1");
  } finally {
    frames.restore();
  }
});

test("a row the page lands on takes the focus in the next frame, without a scroll, unless a key or a script's focus came first", async () => {
  setViewport(1440);
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const named = node({ id: "comment-2", text: "The second words.", type: "comment" });
  const question = node({
    id: "ask-1",
    question: true,
    text: "Which flag?",
    type: "ask",
    waiting: true,
  });
  const addressed = node({ children: [first, named], id: KEY, type: "issue" });
  const asking = node({ children: [first, question], id: KEY, type: "issue" });
  const landings = [
    ["the node an address names", addressed, [addressed, named], "comment-2"],
    ["the open question the page opens on", asking, undefined, "ask-1"],
    ["the first row the page opens on", addressed, undefined, "comment-1"],
  ] as const;
  const realFocus = HTMLElement.prototype.focus;
  const focuses: { readonly element: HTMLElement; readonly options: FocusOptions | undefined }[] =
    [];
  const focus = spyOn(HTMLElement.prototype, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    focuses.push({ element: this, options });
    realFocus.call(this, options);
  });
  const focusesOf = (row: HTMLElement | undefined) =>
    focuses.filter(({ element }) => element === row).map(({ options }) => options);
  try {
    for (const [what, root, reveal, landsOn] of landings) {
      focuses.length = 0;
      const view = renderTree(root, reveal === undefined ? {} : { reveal });
      const row = rowsFor(view.container, landsOn)[0];
      expect(row, `${what} draws no row`).toBeDefined();
      expect(focusesOf(row), `${what} took the focus in the commit that drew it`).toEqual([]);
      expect(document.activeElement).toBe(document.body);

      await nextFrame();
      expect(focusedRow(view.container), `${what} has no focus after the next frame`).toBe(landsOn);
      expect(focusesOf(row), `${what} was focused with a scroll, or more than once`).toEqual([
        { preventScroll: true },
      ]);
      view.unmount();
    }

    focuses.length = 0;
    const tree = renderPageTree(node({ children: [first], id: KEY, type: "issue" }));
    const { container } = tree.view;
    const asked = rowsFor(container, "comment-1")[0];
    tree.redraw(
      node({
        children: [node({ id: "comment-0", text: "Older words.", type: "comment" }), first],
        id: KEY,
        type: "issue",
      })
    );
    expect(asked?.isConnected, "the read took the first row it was asked for off the page").toBe(
      true
    );
    await nextFrame();
    expect(focusedRow(container), "the row first when the frame came has no focus").toBe(
      "comment-0"
    );
    expect(focusesOf(asked), "the row the frame was first asked for took the focus").toEqual([]);
    expect(focusesOf(rowsFor(container, "comment-0")[0])).toEqual([{ preventScroll: true }]);
    tree.view.unmount();

    const { control } = controlOutside();
    const pressShift = () => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Shift" }));
    };
    for (const [what, root, reveal, landsOn] of landings) {
      for (const [came, run, stays] of [
        ["a key that moves no focus", pressShift, document.body],
        ["a script's focus on a control", () => control.focus(), control],
      ] as const) {
        focuses.length = 0;
        const view = renderTree(root, reveal === undefined ? {} : { reveal });
        expect(document.activeElement).toBe(document.body);
        await act(async () => run());
        await nextFrame();
        expect(document.activeElement, `${what} took the focus from where ${came} left it`).toBe(
          stays
        );
        expect(
          focusesOf(rowsFor(view.container, landsOn)[0]),
          `${what} was focused after ${came}`
        ).toEqual([]);
        view.unmount();
        await act(async () => control.blur());
      }
    }
  } finally {
    focus.mockRestore();
  }
});

test("the first row the page opens on scrolls nothing, and the first j places the next row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const tall = 2 * window.innerHeight;
  const second = { bottom: 100 + tall + 40, top: 100 + tall };
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const id = this.matches("[data-node-row]") ? this.dataset.nodeId : undefined;
    if (id === "comment-1") return new DOMRect(0, 100, 800, tall);
    if (id === "comment-2") return new DOMRect(0, second.top, 800, second.bottom - second.top);
    return new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    const { container } = renderTree(root);
    await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
    expect(scrolled, "the first row's focus at load scrolled the page").not.toHaveBeenCalled();

    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
    expect(scrolled).toHaveBeenCalledTimes(1);
    const by = scrolled.mock.calls[0]?.[1] ?? 0;
    expect(second.top - by).toBeGreaterThanOrEqual(0);
    expect(second.bottom - by).toBeLessThanOrEqual(window.innerHeight);
  } finally {
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

test("a key with nowhere to go says so at its row, until the next move", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("w");
  await waitFor(() => expect(rowReport(view.container)).toBe(KEY_REPORTS.no_decision));
  const [first] = rowsFor(view.container, "comment-1");
  expect(first?.querySelector("[data-row-report]")).not.toBeNull();
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
  expect(rowReport(view.container)).toBeUndefined();
});

async function expectNowhereToGo({
  key,
  next,
  on,
  report,
  to,
  widths = [1440, 390],
  zoomed = false,
}: {
  readonly key: string;
  readonly next: string;
  readonly on: string;
  readonly report: string;
  readonly to?: string;
  readonly widths?: readonly number[];
  readonly zoomed?: boolean;
}): Promise<void> {
  for (const width of widths) {
    setViewport(width);
    const user = userEvent.setup();
    const view = renderTree(twoCommentsTree());
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    if (to !== undefined) await user.keyboard(to);
    if (zoomed) {
      await waitFor(() => expect(view.container.querySelector("[data-crumb]")).not.toBeNull());
    }
    await waitFor(() => expect(focusedRow(view.container)).toBe(on));
    await user.keyboard(key);
    await waitFor(() =>
      expect(rowReport(view.container), `${key} on ${on} at ${width} px`).toBe(report)
    );
    expect(focusedRow(view.container), `${key} on ${on} at ${width} px moved the focus`).toBe(on);
    expect(
      view.container.querySelectorAll("[data-row-report]").length,
      `${key} at ${width} px said it at more than one place`
    ).toBe(1);
    expect(
      rowsFor(view.container, on)[0]?.querySelector("[data-row-report]"),
      `${key} at ${width} px said it away from the row it was pressed on`
    ).not.toBeNull();
    await user.keyboard(next);
    await waitFor(() => expect(focusedRow(view.container)).not.toBe(on));
    expect(rowReport(view.container), `the move after ${key} at ${width} px`).toBeUndefined();
    view.unmount();
  }
}

test("Home on the first row says it is the first row", async () => {
  await expectNowhereToGo({
    key: "{Home}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.first_row,
  });
});

test("k on the first row says it is the first row", async () => {
  await expectNowhereToGo({ key: "k", next: "j", on: "comment-1", report: KEY_REPORTS.first_row });
});

test("Up on the first row says it is the first row", async () => {
  await expectNowhereToGo({
    key: "{ArrowUp}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.first_row,
  });
});

test("End on the last row says it is the last row", async () => {
  await expectNowhereToGo({
    key: "{End}",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.last_row,
    to: "{End}",
  });
});

test("j on the last row says it is the last row", async () => {
  await expectNowhereToGo({
    key: "j",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.last_row,
    to: "j",
  });
});

test("Down on the last row says it is the last row", async () => {
  await expectNowhereToGo({
    key: "{ArrowDown}",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.last_row,
    to: "j",
  });
});

test("Right on a row with nothing under it says so, the whole tree drawn or read one node at a time", async () => {
  await expectNowhereToGo({
    key: "{ArrowRight}",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.nothing_under,
    to: "j",
  });
});

test("Left on a top-level row of the whole tree with nothing to fold says the whole issue is drawn", async () => {
  await expectNowhereToGo({
    key: "{ArrowLeft}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.whole_tree,
  });
});

test(". on the row the tree is zoomed to says the tree is zoomed to it already", async () => {
  await expectNowhereToGo({
    key: ".",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.already_zoomed,
    to: ".",
    zoomed: true,
  });
});

test("Left on the row the tree is zoomed to, the whole tree drawn, says the tree is zoomed to it already", async () => {
  await expectNowhereToGo({
    key: "{ArrowLeft}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.already_zoomed,
    to: ".",
    widths: [1440],
    zoomed: true,
  });
});

test("Left and , on a tree that no longer holds its zoom say the whole issue is drawn", async () => {
  for (const width of [1440, 390]) {
    setViewport(width);
    const user = userEvent.setup();
    const view = renderTree(twoCommentsTree());
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard(".");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).not.toBeNull());
    view.reread(
      node({
        children: [node({ id: "comment-2", text: "The second words.", type: "comment" })],
        id: KEY,
        type: "issue",
      })
    );
    await waitFor(() => expect(rowsFor(view.container, "comment-1").length).toBe(0));
    expect(document.activeElement, "the read that dropped the zoom's row moved the focus").toBe(
      document.body
    );
    await user.tab();
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
    for (const key of ["{ArrowLeft}", ","]) {
      await user.keyboard(key);
      await waitFor(() =>
        expect(rowReport(view.container), `${key} at ${width} px`).toBe(KEY_REPORTS.whole_tree)
      );
      expect(focusedRow(view.container), `${key} at ${width} px moved the focus`).toBe("comment-2");
      await user.keyboard("k");
    }
    view.unmount();
  }
});

function twoBranchesTree(): TreeNode {
  return node({
    children: [
      node({
        children: [node({ id: "reply-1", text: "Under the first.", type: "comment" })],
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({
        children: [node({ id: "reply-2", text: "Under the second.", type: "comment" })],
        id: "comment-2",
        text: "The second words.",
        type: "comment",
      }),
    ],
    id: KEY,
    type: "issue",
  });
}

async function inEverythingState(container: HTMLElement, user: UserEvent): Promise<void> {
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  await user.keyboard("{ArrowRight}");
  await waitFor(() => expect(rowsFor(container, "reply-1").length).toBe(1));
  await user.keyboard("zz");
  await waitFor(() => expect(rowsFor(container, "reply-2").length).toBe(1));
  expect(focusedRow(container)).toBe("comment-1");
}

async function expectFoldKept(container: HTMLElement, user: UserEvent, how: string): Promise<void> {
  await waitFor(() =>
    expect(rowsFor(container, "reply-1").length, `${how} drew the branch still open`).toBe(0)
  );
  expect(rowsFor(container, "reply-2").length, `${how} folded another branch`).toBe(1);
  expect(rowsFor(container, "comment-1")[0]?.getAttribute("aria-expanded")).toBe("false");
  await user.keyboard("z");
  await waitFor(() => expect(rowsFor(container, "reply-2").length).toBe(0));
  expect(
    rowsFor(container, "reply-1").length,
    `the cycle's first state lost the fold ${how} made`
  ).toBe(0);
}

test("Left on an open row in the cycle's last state folds that branch at once and the fold stays", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(twoBranchesTree());
  await inEverythingState(view.container, user);
  await user.keyboard("{ArrowLeft}");
  expect(focusedRow(view.container), "Left moved off the row it folded").toBe("comment-1");
  await expectFoldKept(view.container, user, "Left");
  view.unmount();
});

test("a row's fold control in the cycle's last state folds that branch at once and the fold stays", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(twoBranchesTree());
  await inEverythingState(view.container, user);
  const control = rowsFor(view.container, "comment-1")[0]?.querySelector<HTMLElement>(
    "button[data-node-bullet]"
  );
  expect(control?.getAttribute("aria-label")).toBe(CONTROL_LABELS.fold);
  await user.click(control as HTMLElement);
  await expectFoldKept(view.container, user, "the fold control");
  view.unmount();
});

test("in the cycle's last state Right opens a branch folded there, and coming back to the state draws every branch again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(twoBranchesTree());
  await inEverythingState(view.container, user);
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(rowsFor(view.container, "reply-1").length).toBe(0));
  await user.keyboard("{ArrowRight}");
  await waitFor(() =>
    expect(rowsFor(view.container, "reply-1").length, "Right drew the branch still folded").toBe(1)
  );
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(rowsFor(view.container, "reply-1").length).toBe(0));
  await user.keyboard("zzz");
  await waitFor(() =>
    expect(
      rowsFor(view.container, "reply-1").length,
      "the cycle's last state, come back to, drew a fold made the last time"
    ).toBe(1)
  );
  expect(rowsFor(view.container, "reply-2").length).toBe(1);
  view.unmount();
});

test("q to a question under a branch folded in the cycle's last state opens that branch and lands on the question", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(
    node({
      children: [
        node({
          children: [
            node({ id: "ask-1", question: true, text: "Which flag?", type: "ask", waiting: true }),
          ],
          id: "comment-1",
          text: "The first words.",
          type: "comment",
        }),
        node({ id: "comment-2", text: "The second words.", type: "comment" }),
      ],
      id: KEY,
      type: "issue",
    })
  );
  await waitFor(() => expect(focusedRow(view.container)).toBe("ask-1"));
  await user.keyboard("zz");
  await user.keyboard("k");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(rowsFor(view.container, "ask-1").length).toBe(0));
  await user.keyboard("q");
  await waitFor(() =>
    expect(focusedRow(view.container), "q found no row for the question").toBe("ask-1")
  );
  expect(rowReport(view.container)).toBeUndefined();
  view.unmount();
});

test("the row the tree is zoomed to draws no fold control and stays expanded, and gets it back out of the zoom", async () => {
  for (const width of [1440, 390]) {
    setViewport(width);
    const user = userEvent.setup();
    const view = renderTree(twoBranchesTree());
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    const control = () =>
      rowsFor(view.container, "comment-1")[0]?.querySelector("button[data-node-bullet]") ?? null;
    expect(
      control(),
      `comment-1 draws no fold control before the zoom at ${width} px`
    ).not.toBeNull();
    await user.keyboard(".");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).not.toBeNull());
    await waitFor(() => expect(rowsFor(view.container, "reply-1").length).toBe(1));
    expect(control(), `the zoom's own row draws a fold control at ${width} px`).toBeNull();
    expect(
      rowsFor(view.container, "comment-1")[0]?.getAttribute("aria-expanded"),
      `the zoom's own row does not say it is expanded at ${width} px`
    ).toBe("true");
    await user.keyboard(",");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
    await waitFor(() =>
      expect(
        control(),
        `comment-1 lost its fold control out of the zoom at ${width} px`
      ).not.toBeNull()
    );
    view.unmount();
  }
});

function renderAddressedBranches(): ReturnType<typeof renderTree> {
  const root = node({
    children: [
      node({
        children: [
          node({
            children: [node({ id: "reply-1a", text: "Under the reply.", type: "comment" })],
            id: "reply-1",
            text: "Under the first.",
            type: "comment",
          }),
        ],
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({
        children: [node({ id: "reply-2", text: "Under the second.", type: "comment" })],
        id: "comment-2",
        text: "The second words.",
        type: "comment",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const first = root.children[0] as TreeNode;
  return renderTree(root, { reveal: [root, first, first.children[0] as TreeNode] });
}

test("Left on a branch of the address's own path folds it at once after the landing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderAddressedBranches();
  await waitFor(() => expect(focusedRow(view.container)).toBe("reply-1"));
  await user.keyboard("k");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() =>
    expect(
      rowsFor(view.container, "reply-1").length,
      "Left drew the branch the address goes through still open"
    ).toBe(0)
  );
  expect(rowsFor(view.container, "comment-1")[0]?.getAttribute("aria-expanded")).toBe("false");
  expect(focusedRow(view.container), "Left moved off the row it folded").toBe("comment-1");
  view.unmount();
});

test("the Fold control of the address's own node folds it at once at 390 px", async () => {
  setViewport(390);
  const user = userEvent.setup();
  const view = renderAddressedBranches();
  await waitFor(() => expect(focusedRow(view.container)).toBe("reply-1"));
  await waitFor(() => expect(rowsFor(view.container, "reply-1a").length).toBe(1));
  const control = rowsFor(view.container, "reply-1")[0]?.querySelector<HTMLElement>(
    "button[data-node-bullet]"
  );
  expect(control?.getAttribute("aria-label")).toBe(CONTROL_LABELS.fold);
  await user.click(control as HTMLElement);
  await waitFor(() =>
    expect(
      rowsFor(view.container, "reply-1a").length,
      "the Fold control drew the address's own node still open"
    ).toBe(0)
  );
  expect(rowsFor(view.container, "reply-1")[0]?.getAttribute("aria-expanded")).toBe("false");
  view.unmount();
});

test("in the cycle's last state Left on a branch of the address's own path folds it at once", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderAddressedBranches();
  await waitFor(() => expect(focusedRow(view.container)).toBe("reply-1"));
  await user.keyboard("zz");
  await waitFor(() => expect(rowsFor(view.container, "reply-2").length).toBe(1));
  await user.keyboard("k");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("{ArrowLeft}");
  await waitFor(() =>
    expect(
      rowsFor(view.container, "reply-1").length,
      "Left drew the branch the address goes through still open"
    ).toBe(0)
  );
  expect(rowsFor(view.container, "reply-2").length, "Left folded another branch").toBe(1);
  view.unmount();
});

test("q and w say there is nowhere to go only once the reads the tree is built from are held", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  for (const [key, report, says] of [
    ["q", KEY_REPORTS.no_next_question, "there is no next question"],
    ["w", KEY_REPORTS.no_decision, "no decision is behind the row"],
  ] as const) {
    const view = renderTree(root, { readsHeld: false });
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    await user.keyboard(key);
    expect(focusedRow(view.container), `${key} moved with nowhere to go`).toBe("comment-1");
    expect(
      rowReport(view.container),
      `${key} said ${says} before the tree's reads held an answer`
    ).toBeUndefined();

    view.holdReads();
    await user.keyboard(key);
    await waitFor(() => expect(rowReport(view.container)).toBe(report));
    view.unmount();
  }
});

test("an ask of the Contents pane is acted on once, across the tree being drawn again", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root);
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  await tree.ask("comment-2", false);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
  await tree.show(false);
  await tree.show(true);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
});

test("a request sent with useAskOutline takes the outline to a node, or to its branch alone", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({
        children: [node({ id: "comment-1a", text: "Under the first.", type: "comment" })],
        held: 1,
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root);
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await tree.ask("comment-2", false);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));

  await tree.ask("comment-1", true);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  expect(rowsFor(container, "comment-2")).toHaveLength(0);
  expect(container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull();

  await tree.ask("comment-2", false);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
  expect(container.querySelector("[data-crumb]")).toBeNull();
});

test("an outline drawn again while Focus branch is on draws the last request's branch alone", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({
        children: [node({ id: "comment-1a", text: "Under the first.", type: "comment" })],
        held: 1,
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root);
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await tree.focusBranch(true);
  await tree.ask("comment-1", true);
  await waitFor(() => expect(rowsFor(container, "comment-2")).toHaveLength(0));
  const branch = [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
    (row) => row.dataset.nodeId
  );

  const control = document.createElement("button");
  document.body.append(control);
  try {
    await tree.show(false);
    await act(async () => control.focus());
    await tree.show(true);
    expect(
      [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
        (row) => row.dataset.nodeId
      )
    ).toEqual(branch);
    expect(rowsFor(container, "comment-2")).toHaveLength(0);
    expect(container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull();
    expect(document.activeElement, "drawing the outline again moved the focus").toBe(control);

    await tree.focusBranch(false);
    await tree.ask("comment-1", false);
    await waitFor(() => expect(rowsFor(container, "comment-2")).toHaveLength(1));
    expect(container.querySelector("[data-crumb]")).toBeNull();
  } finally {
    control.remove();
  }
});

test("an outline drawn again on Focus branch's node opens on that node, not on a question outside it", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({
        children: [node({ id: "comment-1a", text: "Under the first.", type: "comment" })],
        held: 1,
        id: "comment-1",
        text: "The first words.",
        type: "comment",
      }),
      node({ id: "ask-1", question: true, text: "Which flag?", type: "ask", waiting: true }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root);
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));
  await tree.focusBranch(true);
  await tree.ask("comment-1", true);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  expect(rowsFor(container, "ask-1")).toHaveLength(0);

  await tree.show(false);
  await act(async () => (document.activeElement as HTMLElement | null)?.blur());
  expect(document.activeElement).toBe(document.body);
  await tree.show(true);
  await waitFor(() =>
    expect(focusedRow(container), "the outline drawn again opened on another row").toBe("comment-1")
  );
  expect(
    [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map((row) => row.dataset.nodeId)
  ).toEqual(["comment-1", "comment-1a"]);
  expect(rowsFor(container, "ask-1")).toHaveLength(0);
  expect(container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull();
});

test("a write that lands under a folded branch unfolds it and gives the reader's new row the focus", async () => {
  setViewport(1440);
  const thread = (replies: TreeNode[]) =>
    node({
      children: [
        node({
          children: replies,
          held: replies.length,
          id: "comment-1",
          text: "A thread.",
          type: "comment",
        }),
        node({ id: "comment-9", text: "After the thread.", type: "comment" }),
      ],
      id: KEY,
      type: "issue",
    });
  const theirs = node({
    author: { id: "bob", kind: "user" },
    id: "comment-2",
    text: "Bob's reply.",
    type: "comment",
  });
  const mine = node({
    at: "2026-11-16T09:00:00Z",
    author: { id: "alice", kind: "user" },
    id: "comment-3",
    text: "My reply.",
    type: "comment",
  });
  const tree = renderPageTree(thread([theirs]), "alice");
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  expect(rowsFor(container, "comment-2")).toHaveLength(0);

  await tree.land("comment-1");
  tree.redraw(thread([theirs, mine]));
  await waitFor(() => expect(focusedRow(container)).toBe("comment-3"));
  expect(rowsFor(container, "comment-2")).toHaveLength(1);
  expect(tree.writer()?.landing).toBeUndefined();
});

test("a write that lands after a live update drew its row gives that row the focus at once", async () => {
  setViewport(1440);
  const comment = (id: string) =>
    node({ author: { id: "alice", kind: "user" }, id, text: id, type: "comment" });
  const root = node({
    children: [comment("comment-1"), comment("comment-2")],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root, "alice");
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  tree.redraw({
    ...root,
    children: [...root.children, comment("comment-3"), comment("comment-4")],
  });
  await act(async () =>
    tree.writer()?.land({
      made: "comment-3",
      to: "newest",
      under: undefined,
    })
  );
  await waitFor(() => expect(focusedRow(container)).toBe("comment-3"));
  expect(tree.writer()?.landing).toBeUndefined();
});

test("a write's landing leaves the focus where the reader moved before its new row was drawn", async () => {
  setViewport(1440);
  const comment = (id: string) =>
    node({ author: { id: "alice", kind: "user" }, id, text: id, type: "comment" });
  const root = node({
    children: [comment("comment-1"), comment("comment-2")],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root);
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  const { result, unmount } = renderHook(() => useLeavingWatch());
  const from = rowsFor(container, "comment-1")[0];
  if (from === undefined) throw new Error("the first row was not drawn");
  result.current.start(true, (node) => from.contains(node));
  await tree.land(KEY, "newest", () => result.current.held() !== undefined);
  await userEvent.keyboard("j");
  expect(focusedRow(container)).toBe("comment-2");
  tree.redraw({ ...root, children: [...root.children, comment("comment-3")] });
  await waitFor(() => expect(tree.writer()?.landing).toBeUndefined());
  expect(focusedRow(container)).toBe("comment-2");
  unmount();
});

test("a landing made while the outline was not drawn moves no focus when the outline is drawn", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({
        children: [
          node({
            at: "2026-11-16T09:00:00Z",
            author: { id: "alice", kind: "user" },
            id: "comment-3",
            text: "My reply.",
            type: "comment",
          }),
        ],
        held: 1,
        id: "comment-2",
        text: "A thread.",
        type: "comment",
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root, "alice");
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await tree.show(false);
  await tree.land("comment-2", "self");
  await tree.show(true);
  expect(focusedRow(container)).not.toBe("comment-2");
  expect(tree.writer()?.landing).toBeUndefined();
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await tree.show(false);
  await tree.land("comment-2");
  jest.useFakeTimers();
  try {
    await tree.show(true);
    expect(tree.writer()?.landing).toBeUndefined();
    await jump(LANDING_WAIT_MS);
    expect(focusedRow(container)).toBe("comment-1");
    expect(rowsFor(container, "comment-3")).toHaveLength(0);
  } finally {
    realClock();
  }
});

test("a landing's late fallback leaves the focus where the reader moved it", async () => {
  setViewport(1440);
  const root = node({
    children: [
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "comment-2", text: "The second words.", type: "comment" }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root, "alice");
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    await tree.land("comment-1");
    await user.keyboard("j");
    expect(focusedRow(container)).toBe("comment-2");
    await jump(LANDING_WAIT_MS);
    expect(focusedRow(container)).toBe("comment-2");
    expect(tree.writer()?.landing).toBeUndefined();
  } finally {
    realClock();
  }
});

test("a reader who moves to another field before their written row is drawn in the outline keeps the focus and the words typed there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const thread = (replies: TreeNode[]) =>
    node({
      children: [node({ children: replies, id: "comment-1", text: "A thread.", type: "comment" })],
      id: KEY,
      type: "issue",
    });
  const mine = node({
    at: "2026-11-16T09:00:00Z",
    author: { id: "alice", kind: "user" },
    id: "comment-3",
    text: "My reply.",
    type: "comment",
  });
  const tree = renderPageTree(thread([]), "alice");
  const { container } = tree.view;
  const elsewhere = render(<input aria-label="Elsewhere" />).getByRole("textbox", {
    name: "Elsewhere",
  });
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  const { result, unmount } = renderHook(() => useLeavingWatch());
  const from = rowsFor(container, "comment-1")[0];
  if (from === undefined) throw new Error("the first row was not drawn");
  result.current.start(true, (node) => from.contains(node));
  try {
    await tree.land("comment-1", "newest", () => result.current.held() !== undefined);
    await user.click(elsewhere);
    await user.keyboard("ab");
    await act(async () => tree.redraw(thread([mine])));
    await nextFrame();
    expect(
      document.activeElement,
      "the read that drew the reader's new row took the focus from the other field"
    ).toBe(elsewhere);
    expect(elsewhere).toHaveValue("ab");
    expect(
      tree.writer()?.landing,
      "the landing outlived the read that drew its row"
    ).toBeUndefined();
  } finally {
    unmount();
  }
});

test("a landing under a turn of the history is left to the history, and one under a row of the outline is still the outline's", async () => {
  setViewport(1440);
  const daemon: MessageRead = {
    message: {
      author: { id: "legion-daemon:CORE", kind: "session" },
      body: "The planner's session was replaced; its claim moves to the new one.",
      broadcast_id: null,
      created_at: "2026-11-16T08:00:00Z",
      deliveries: [],
      ...messageCorrectionFields(),
      id: "m-daemon",
      in_reply_to: null,
      issue_key: KEY,
      reply_block: null,
      target: null,
    },
    replies: [],
  };
  const thread = (replies: TreeNode[]) =>
    node({
      children: [
        node({
          children: replies,
          held: replies.length,
          id: "comment-1",
          text: "A thread.",
          type: "comment",
        }),
        node({ id: "comment-9", text: "After the thread.", type: "comment" }),
      ],
      id: KEY,
      type: "issue",
    });
  const mine = node({
    at: "2026-11-16T09:00:00Z",
    author: { id: "alice", kind: "user" },
    id: "comment-3",
    text: "My reply.",
    type: "comment",
  });
  const tree = renderPageTree(thread([]), "alice", { messages: [daemon] });
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await act(async () =>
    tree.writer()?.land({ to: "newest", under: { id: "m-daemon", kind: "message" } })
  );
  tree.redraw(thread([]));
  expect(
    tree.writer()?.landing,
    "the outline took a landing under a turn of the history"
  ).toMatchObject({ in: "history", under: { id: "m-daemon" } });
  expect(
    focusedRow(container),
    "a landing under a turn of the history moved the outline's focus"
  ).toBe("comment-1");

  await tree.land("comment-1");
  expect(
    tree.writer()?.landing?.in,
    "a landing under a row of the outline is not the outline's"
  ).toBe("outline");
  tree.redraw(thread([mine]));
  await waitFor(() =>
    expect(focusedRow(container), "the outline did not take the reader to their new row").toBe(
      "comment-3"
    )
  );
  expect(tree.writer()?.landing).toBeUndefined();
});

test("a reply that takes an agents' comment thread out of the history lands on the reply's row under the comment, once a read draws both", async () => {
  setViewport(1440);
  const planner = { id: "planner", kind: "session" } as const;
  const agent = {
    anchor: null,
    ask_id: null,
    author: planner,
    id: "comment-agent",
    reply_to: null,
  } as Comment;
  const issue = (thread: TreeNode[]) =>
    node({
      children: [node({ id: "comment-1", text: "The first words.", type: "comment" }), ...thread],
      id: KEY,
      type: "issue",
    });
  const mine = node({
    at: "2026-11-16T09:00:00Z",
    author: { id: "alice", kind: "user" },
    id: "comment-mine",
    text: "My reply.",
    type: "comment",
  });
  const tree = renderPageTree(issue([]), "alice", { comments: [agent] });
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await tree.land(agent.id);
  tree.redraw(issue([]));
  expect(
    tree.writer()?.landing,
    "the outline gave up the landing before a read drew the comment it answers"
  ).toBeDefined();
  expect(
    tree.writer()?.landing?.in,
    "a person's reply to an agents' comment thread is not the outline's to land"
  ).toBe("outline");
  expect(
    tree.writer()?.landing?.leavesHistory,
    "the writer did not mark the reply as taking the agent's comment out of the history"
  ).toBe(true);

  tree.redraw(
    issue([
      node({
        author: planner,
        children: [mine],
        held: 1,
        id: agent.id,
        text: "Status: the plan is drafted and waits on its review.",
        type: "comment",
      }),
    ])
  );
  await waitFor(() =>
    expect(
      focusedRow(container),
      "the outline did not take the reader to their reply under the agent's comment"
    ).toBe("comment-mine")
  );
  expect(rowsFor(container, agent.id), "the agent's comment is not drawn").toHaveLength(1);
  expect(tree.writer()?.landing).toBeUndefined();
});

test("a landing under a node the outline draws no row of, which the reply does not take out of the history, ends at once with the focus where it was", async () => {
  setViewport(1440);
  const bob = { id: "bob", kind: "user" } as const;
  const alice = { id: "alice", kind: "user" } as const;
  const theirs = { anchor: null, ask_id: null, author: bob, id: "comment-2", reply_to: null };
  const earlier = { ...theirs, author: alice, id: "comment-3", reply_to: theirs.id };
  const issue = (thread: TreeNode[]) =>
    node({
      children: [node({ id: "comment-1", text: "The first words.", type: "comment" }), ...thread],
      id: KEY,
      type: "issue",
    });
  const tree = renderPageTree(issue([]), "alice", { comments: [theirs, earlier] as Comment[] });
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  await tree.land(theirs.id);
  expect(
    tree.writer()?.landing,
    "the outline did not end a landing under a node it draws no row of"
  ).toBeUndefined();
  expect(focusedRow(container), "the landing moved the focus").toBe("comment-1");

  tree.redraw(
    issue([
      node({
        author: bob,
        children: [
          node({
            at: "2026-11-15T09:00:00Z",
            author: alice,
            id: earlier.id,
            text: "My earlier reply.",
            type: "comment",
          }),
        ],
        held: 1,
        id: theirs.id,
        text: "Bob's words.",
        type: "comment",
      }),
    ])
  );
  await waitFor(() => expect(rowsFor(container, theirs.id)).toHaveLength(1));
  expect(
    focusedRow(container),
    "the row drawn again took the reader to their earlier reply under it"
  ).toBe("comment-1");
});

test("r and a on the focused row set the page's writer", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const bob = { id: "bob", kind: "user" } as const;
  const root = node({
    children: [
      node({
        author: bob,
        id: "comment-1",
        reference: buildDispatchReference({ id: "comment-1", key: KEY, kind: "comment" }),
        text: "The first words.",
        type: "comment",
      }),
      node({
        author: bob,
        id: "ask-1",
        question: true,
        reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
        state: "open",
        text: "Which flag?",
        type: "ask",
        waiting: true,
      }),
    ],
    id: KEY,
    type: "issue",
  });
  const tree = renderPageTree(root, "alice");
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));

  await user.keyboard("k");
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  await user.keyboard("r");
  await waitFor(() =>
    expect(tree.writer()?.reply).toMatchObject({
      actor: bob,
      excerpt: "The first words.",
      id: "comment-1",
      parentKind: "comment",
      to: buildIssuePath({ id: "comment-1", key: KEY, kind: "comment" }),
    })
  );
  expect(tree.writer()?.answer).toBeUndefined();

  const reply = tree.writer()?.reply;
  await user.keyboard("a");
  expect(tree.writer()?.reply).toBe(reply);
  expect(tree.writer()?.answer).toBeUndefined();
  expect(rowReport(container)).toBeUndefined();

  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));
  await user.keyboard("a");
  await waitFor(() =>
    expect(tree.writer()?.answer).toEqual({
      askId: "ask-1",
      multiple: false,
      nodeId: "ask-1",
      selected: [],
    })
  );
  expect(tree.writer()?.reply).toBeNull();
});

test("a crumb is its node's first line cut at a word, and the issue's is its key", async () => {
  setViewport(1000);
  const user = userEvent.setup();
  const long =
    "A first sentence that runs on well past the hundred characters a first line may hold so it is cut at a word boundary";
  const root = node({
    children: [
      node({
        children: [node({ id: "comment-2", text: "Under it.", type: "comment" })],
        held: 1,
        id: "comment-1",
        text: long,
        type: "comment",
      }),
    ],
    id: KEY,
    text: "The issue's own title",
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard(".");
  await waitFor(() => expect(rowsFor(view.container, "comment-2")).toHaveLength(1));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
  await user.keyboard(".");
  const crumbs = await waitFor(() => {
    const found = [...view.container.querySelectorAll<HTMLElement>("[data-crumb]")];
    if (found.length < 2) throw new Error("the breadcrumb holds no crumb of the comment");
    return found;
  });
  expect(crumbs[0]?.textContent).toBe(KEY);
  const crumb = crumbs[1]?.textContent ?? "";
  expect(crumb.endsWith("…")).toBe(true);
  expect(long.startsWith(crumb.slice(0, -1))).toBe(true);
  expect(long.charAt(crumb.length - 1)).toBe(" ");
  expect(crumbs[1]?.className).not.toContain("truncate");
});

test("a crumb of a node with no words is its kind's word, not its id", async () => {
  setViewport(1000);
  const user = userEvent.setup();
  const root = node({
    children: [
      node({
        children: [node({ id: "comment-2", text: "Under it.", type: "comment" })],
        held: 1,
        id: "plan#b-t1",
        text: "",
        type: "plan_task",
      }),
    ],
    id: KEY,
    text: "The issue's own title",
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("plan#b-t1"));
  await user.keyboard(".");
  await waitFor(() => expect(rowsFor(view.container, "comment-2")).toHaveLength(1));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
  await user.keyboard(".");
  const crumbs = await waitFor(() => {
    const found = [...view.container.querySelectorAll<HTMLElement>("[data-crumb]")];
    if (found.length < 2) throw new Error("the breadcrumb holds no crumb of the plan task");
    return found;
  });
  expect(crumbs[1]?.textContent).toBe(NODE_TYPE_NAMES.plan_task);
});

test("a crumb reads a reference in its node's line as its target's name, and as its author's words until it resolves", async () => {
  setViewport(1000);
  const user = userEvent.setup();
  const address = "dispatch://CORE-2/spec#b-r1";
  const name = "the queue's drain";
  const words = `See ${address} first.`;
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const root = node({
    children: [
      node({
        children: [node({ id: "comment-2", text: "Under it.", type: "comment" })],
        held: 1,
        id: "comment-1",
        text: words,
        type: "comment",
      }),
    ],
    id: KEY,
    text: "The issue's own title",
    type: "issue",
  });
  const view = renderTree(root, { published: publishedNames(new Map(), { asked: [address] }) });
  const crumb = () => view.container.querySelector<HTMLElement>('[data-crumb="comment-1"]');
  try {
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
    expect(view.focusedNode()?.text, "the panel is handed a line cut from the node's words").toBe(
      words
    );
    await user.keyboard(".");
    await waitFor(() => expect(rowsFor(view.container, "comment-2")).toHaveLength(1));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
    await user.keyboard(".");
    await waitFor(() => expect(crumb()).not.toBeNull());
    expect(crumb()?.textContent, "the crumb was drawn blank, to fill in later").toBe(words);
    view.publish(publishedNames(new Map([[address, name]])));
    await waitFor(() =>
      expect(crumb()?.textContent, "the crumb did not name the target").toBe(`See ${name} first.`)
    );
    expect(getReferences, "the crumb read the reference the page asks for").not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a row of the outline waits on the page's read for a reference the page asks for, and draws the page's name in the render that draws it", async () => {
  setViewport(1440);
  const address = "dispatch://CORE-2/spec#b-r1";
  const name = "the queue's drain";
  const words = `See ${address} first.`;
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const comment = (id: string) => node({ id, text: words, type: "comment" });
  const tree = (...children: TreeNode[]) => node({ children, id: KEY, type: "issue" });
  const view = renderTree(tree(comment("comment-1")), {
    published: publishedNames(new Map(), { asked: [address] }),
  });
  const rowWords = (id: string) => rowsFor(view.container, id)[0]?.textContent ?? "";
  try {
    await waitFor(() =>
      expect(rowWords("comment-1")).toContain(`See ${NODE_TYPE_NAMES.document} first.`)
    );
    expect(getReferences, "a row read the reference the page asks for").not.toHaveBeenCalled();
    view.publish(publishedNames(new Map([[address, name]])));
    await waitFor(() => expect(rowWords("comment-1")).toContain(`See ${name} first.`));
    view.reread(tree(comment("comment-1"), comment("comment-2")));
    expect(rowWords("comment-2"), "a row drawn after the name came drew it later").toContain(
      `See ${name} first.`
    );
    expect(getReferences, "a row read the reference the page named").not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a chip drawn once the store holds its block's line draws it in the render that draws it", async () => {
  setViewport(1440);
  const chip: NodeChip = {
    answered: true,
    gone: false,
    reading: { taskComments: WHOLE_TEXT, tree: readingOf("## Keep it\n\nKeep the model pure.") },
    ref: `dispatch://${KEY}/spec#b-r1`,
  };
  const row = (id: string) => node({ chips: [chip], id, text: "The words.", type: "comment" });
  const tree = (...children: TreeNode[]) => node({ children, id: KEY, type: "issue" });
  const view = renderTree(tree(row("comment-1")));
  const chipOf = (id: string) =>
    rowsFor(view.container, id)[0]?.querySelector("[data-chip-name]")?.textContent;
  try {
    await waitFor(() => expect(chipOf("comment-1"), "the chip drew no line").toBe("Keep it"));
    view.reread(tree(row("comment-1"), row("comment-2")));
    expect(chipOf("comment-2"), "a chip drawn after its line came drew it later").toBe("Keep it");
  } finally {
    view.unmount();
  }
});

test("a crumb of a deleted comment draws its deleted line, and an edited one's says edited", async () => {
  setViewport(1000);
  const user = userEvent.setup();
  const deletedAt = "2026-11-05T12:00:00Z";
  const root = node({
    children: [
      node({
        children: [
          node({
            children: [node({ id: "comment-3", text: "Under it.", type: "comment" })],
            editedAt: "2026-11-05T13:00:00Z",
            held: 1,
            id: "comment-2",
            text: "Ship it.",
            type: "comment",
          }),
        ],
        deletedAt,
        deletedBy: { id: "alice", kind: "user" },
        held: 2,
        id: "comment-1",
        text: `Deleted by alice · ${deletedAt}`,
        type: "comment",
      }),
    ],
    id: KEY,
    text: `${KEY} The issue's own title`,
    type: "issue",
  });
  const view = renderTree(root);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  for (const next of ["comment-2", "comment-3"]) {
    await user.keyboard(".");
    await waitFor(() => expect(rowsFor(view.container, next)).toHaveLength(1));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(view.container)).toBe(next));
  }
  await user.keyboard(".");
  const crumbs = await waitFor(() => {
    const found = [...view.container.querySelectorAll<HTMLElement>("[data-crumb]")];
    if (found.length < 3) throw new Error("the breadcrumb holds no crumb of both comments");
    return found;
  });
  const deleted = crumbs[1];
  expect({
    deletedLine: deleted
      ?.querySelector("[data-post-deleted]")
      ?.textContent?.startsWith("Deleted by alice · "),
    edited: crumbs[2]?.textContent,
    storedTime: deleted?.textContent?.includes(deletedAt),
  }).toEqual({ deletedLine: true, edited: "Ship it. · edited", storedTime: false });
});

function seedBodyReads(
  client: QueryClient,
  { comments }: { readonly comments?: readonly Comment[] } = {}
): void {
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(issueCoverageQuery(KEY).queryKey, { requirements: [] } as never);
  client.setQueryData(issueResultsQuery(KEY).queryKey, { checks: [] } as never);
  client.setQueryData(["decisions", KEY], decisionsRead([]));
  client.setQueryData(["asks", KEY], []);
  if (comments !== undefined) client.setQueryData(["comments", KEY], comments);
  client.setQueryData(issueTimelineQuery(KEY).queryKey, timelineRead());
}

test("the outline says the issue holds nothing only once the reads its nodes come from have answered", async () => {
  setViewport(1440);
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: KEY, kind: "issue" } as const;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seedBodyReads(client);
  const held = Promise.withResolvers<never[]>();
  const comments = spyOn(api, "listComments").mockReturnValue(held.promise as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <MarginProvider>
              <FollowingReaderActsProvider>
                <ProvidersSlot issue={issue} route={route}>
                  <BodySlot issue={issue} route={route} />
                </ProvidersSlot>
              </FollowingReaderActsProvider>
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(comments).toHaveBeenCalled());
    expect(
      view.container.textContent,
      "the outline said the issue holds nothing with its comments' read still out"
    ).not.toContain(EMPTY_STATE_LINES.conversation);

    await act(async () => held.resolve([]));
    await waitFor(() =>
      expect(
        view.container.textContent,
        "the outline does not say the issue holds nothing once every read has answered empty"
      ).toContain(EMPTY_STATE_LINES.conversation)
    );
  } finally {
    comments.mockRestore();
    names.mockRestore();
  }
});

const SPEC_BLOCK = buildDispatchReference({
  block: { id: "t1" },
  key: KEY,
  kind: "artifact",
  slug: "spec",
});

function spyOnSpecBlock(type: string) {
  return spyOn(api, "getArtifactBlocks").mockImplementation(
    (id: string) =>
      Promise.resolve(
        id === specDocument.id
          ? [
              {
                attributes: [],
                from: 0,
                id: "t1",
                references: { asks: 0, comments: 0 },
                to: 1,
                token: "t1",
                type,
              },
            ]
          : []
      ) as never
  );
}

test("under a words filter the outline does not say nothing holds the words while the names read is out, and draws the rows that match them once it has answered", async () => {
  setViewport(1440);
  const blocks = spyOnSpecBlock("plan_task");
  const held = Promise.withResolvers<never>();
  const names = spyOn(api, "getReferenceTargets").mockReturnValue(held.promise);
  try {
    const { view } = renderAddressedBody(
      `${buildIssuePath({ key: KEY, kind: "issue" })}?q=lanterns`,
      [],
      BodySlot,
      issueDetails()
    );
    await waitFor(() => expect(names, "the names were never read").toHaveBeenCalled());
    await nextFrame();
    expect(
      view.container.textContent,
      "the outline said nothing holds the words with the names read still out"
    ).not.toContain(EMPTY_STATE_LINES.no_match);

    await act(async () =>
      held.resolve({
        targets: [
          { gone: false, kind: "block", name: "Hang the lanterns first.", ref: SPEC_BLOCK },
        ],
      } as never)
    );
    await waitFor(() =>
      expect(
        rowsFor(view.container, "spec#b-t1"),
        "the step its words match was not drawn once the names read had answered"
      ).toHaveLength(1)
    );
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.no_match);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("under a words filter the outline says nothing holds the words once the names read has answered with words that do not hold them", async () => {
  setViewport(1440);
  const blocks = spyOnSpecBlock("plan_task");
  const held = Promise.withResolvers<never>();
  const names = spyOn(api, "getReferenceTargets").mockReturnValue(held.promise);
  try {
    const { view } = renderAddressedBody(
      `${buildIssuePath({ key: KEY, kind: "issue" })}?q=lanterns`,
      [],
      BodySlot,
      issueDetails()
    );
    await waitFor(() => expect(names, "the names were never read").toHaveBeenCalled());
    await nextFrame();
    expect(
      view.container.textContent,
      "the outline said nothing holds the words with the names read still out"
    ).not.toContain(EMPTY_STATE_LINES.no_match);

    await act(async () =>
      held.resolve({
        targets: [{ gone: false, kind: "block", name: "Sweep the hall first.", ref: SPEC_BLOCK }],
      } as never)
    );
    await waitFor(() =>
      expect(
        view.container.textContent,
        "the outline did not say nothing holds the words once the names read had answered"
      ).toContain(EMPTY_STATE_LINES.no_match)
    );
    expect(
      rowsFor(view.container, "spec#b-t1"),
      "the step was drawn though its words do not hold the filter's"
    ).toHaveLength(0);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("with no filter the outline says the issue holds nothing while the names read is out", async () => {
  setViewport(1440);
  const blocks = spyOnSpecBlock("callout");
  const names = spyOn(api, "getReferenceTargets").mockReturnValue(
    Promise.withResolvers<never>().promise
  );
  try {
    const { client, view } = renderAddressedBody(
      buildIssuePath({ key: KEY, kind: "issue" }),
      [],
      BodySlot,
      issueDetails()
    );
    await waitFor(() => expect(names, "the names were never read").toHaveBeenCalled());
    await waitFor(() =>
      expect(
        view.container.textContent,
        "the outline did not say the issue holds nothing with no filter on and the names read out"
      ).toContain(EMPTY_STATE_LINES.conversation)
    );
    expect(
      client.isFetching({ queryKey: ["reference-targets"] }),
      "the names read is not out"
    ).toBe(1);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("a tree given no empty line draws none for an issue that holds nothing", () => {
  setViewport(1440);
  const given = renderTree(node({ id: KEY, type: "issue" }), { emptyLine: "Nothing here." });
  expect(given.getByRole("tree").nextElementSibling?.textContent).toBe("Nothing here.");
  given.unmount();

  const none = renderTree(node({ id: KEY, type: "issue" }));
  expect(
    none.getByRole("tree").nextElementSibling,
    "a tree given no empty line drew one with no words"
  ).toBeNull();
});

test("an outline drawn after the reader acted since following its address opens on no row", async () => {
  setViewport(1440);
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: KEY, kind: "issue" } as const;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seedBodyReads(client, { comments: TWO_THREADS });
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const draw = (shown: boolean) => (
    <MemoryRouter initialEntries={[buildIssuePath(route)]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <FollowingReaderActsProvider>
              <ProvidersSlot issue={issue} route={route}>
                {shown ? <BodySlot issue={issue} route={route} /> : null}
              </ProvidersSlot>
            </FollowingReaderActsProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const unacted = render(draw(false));
    unacted.rerender(draw(true));
    await waitFor(() =>
      expect(
        focusedRow(unacted.container),
        "the outline drawn before the reader acted opened on no row"
      ).toBe("head-a")
    );
    unacted.unmount();

    const view = render(draw(false));
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Shift" }));
    });
    view.rerender(draw(true));
    await waitFor(() => expect(rowsFor(view.container, "head-a")).not.toEqual([]));
    await nextFrame();
    await nextFrame();
    expect(
      document.activeElement,
      "the page's opening took the focus after the reader acted before the outline was drawn"
    ).toBe(document.body);
  } finally {
    names.mockRestore();
  }
});

function AddressedBody({
  details = false,
  held,
  issue,
  Slot,
}: {
  details?: boolean;
  held: { navigate?: NavigateFunction };
  issue: IssueDetails;
  Slot: (props: SlotProps) => ReactNode;
}): ReactNode {
  const { pathname, search } = useLocation();
  held.navigate = useNavigate();
  const route = parseIssuePath(pathname, search) ?? ({ key: KEY, kind: "issue" } as const);
  return (
    <FollowingReaderActsProvider>
      <ProvidersSlot issue={issue} route={route}>
        <IssueScope />
        <Slot issue={issue} route={route} />
        {details ? (
          <DetailsDrawerPane>
            <DetailsHistory issue={issue} state={undefined} />
          </DetailsDrawerPane>
        ) : null}
      </ProvidersSlot>
    </FollowingReaderActsProvider>
  );
}

function renderAddressedBody(
  path: string,
  comments: readonly Comment[] | undefined,
  Slot: (props: SlotProps) => ReactNode = BodySlot,
  issue: IssueDetails = { ...issueDetails(), artifacts: [] },
  unread: readonly QueryKey[] = []
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seedBodyReads(client, { comments });
  for (const queryKey of unread) client.removeQueries({ queryKey });
  answerRequests(
    http.get("/api/v1/issues/:key/steps", ({ params }) =>
      Response.json({ issue: params.key, tasks: [] })
    )
  );
  const held: { navigate?: NavigateFunction } = {};
  let drawn = issue;
  const draw = () => (
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <AddressedBody held={held} issue={drawn} Slot={Slot} />
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw());
  return {
    back: () =>
      act(async () => {
        await held.navigate?.(-1);
      }),
    client,
    follow: (to: string) =>
      act(async () => {
        await held.navigate?.(to);
      }),
    redraw: (next: IssueDetails = drawn) => {
      drawn = next;
      view.rerender(draw());
    },
    reopen: () => {
      view.unmount();
      return render(draw());
    },
    view,
  };
}

test("Back to an address after a fold on its path draws its node again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderAddressedBody(`/issues/${KEY}`, TWO_THREADS);
    const { container } = body.view;
    await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
    await body.follow(buildIssuePath({ id: "reply-b", key: KEY, kind: "comment" }));
    await waitFor(() => expect(focusedRow(container)).toBe("reply-b"));
    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(focusedRow(container)).toBe("head-b"));
    await user.keyboard("{ArrowLeft}");
    await waitFor(() => expect(rowsFor(container, "reply-b").length).toBe(0));

    await body.follow(`/issues/${KEY}`);
    await body.back();
    await waitFor(() =>
      expect(
        rowsFor(container, "reply-b").length,
        "Back to the address drew its node nowhere, folded under the branch"
      ).toBe(1)
    );
    expect(rowsFor(container, "head-b")[0]?.getAttribute("aria-expanded")).toBe("true");
  } finally {
    names.mockRestore();
  }
});

test("Back to the address a kept outline opened on opens it on its row again, and a redraw after the reader acted does not", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const address = `/issues/${KEY}/conversation`;
  try {
    const body = renderAddressedBody(address, TWO_THREADS);
    const { container } = body.view;
    container.tabIndex = -1;
    await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
    const row = rowsFor(container, "head-a")[0];
    const actThenHoldFocus = async () => {
      await user.keyboard("{Shift}");
      act(() => container.focus());
    };

    await actThenHoldFocus();
    body.redraw();
    await framesPass();
    expect(document.activeElement, "a redraw opened the outline again").toBe(container);

    await body.follow(address);
    await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
    await actThenHoldFocus();
    await body.back();
    await waitFor(() =>
      expect(focusedRow(container), "Back left the focus on what holds the outline").toBe("head-a")
    );
    expect(rowsFor(container, "head-a")[0], "Back drew the outline anew").toBe(row);

    await actThenHoldFocus();
    body.redraw();
    await framesPass();
    expect(document.activeElement, "a redraw after Back opened the outline again").toBe(container);
    body.view.unmount();
  } finally {
    names.mockRestore();
  }
});

test("a folded question the page opens on is held and taken back under the page's reader watch", async () => {
  setViewport(1440);
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  const replaced = (id: string, child: TreeNode) =>
    node({
      children: [child],
      held: 1,
      id,
      replaced: true,
      text: `Words of ${id}.`,
      type: "comment",
    });
  const question = node({
    id: "ask-mine",
    question: true,
    text: "Yours?",
    type: "ask",
    waiting: true,
  });
  const page = (child: TreeNode) => node({ children: [child], id: KEY, type: "issue" });
  const tree = renderPageTree(page(replaced("comment-1", question)), "alice", { following: true });
  const { container } = tree.view;
  try {
    await waitFor(() => expect(focusedRow(container)).toBe("ask-mine"));
    const expectHeld = async (when: string) => {
      const row = rowsFor(container, "ask-mine")[0];
      if (row === undefined) throw new Error(`${when} drew no row for ask-mine`);
      expect(tree.readerMoved(), `${when} was taken for the reader's move`).toBe(false);
      spyOn(row, "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, window.innerHeight + 400, 600, 28)
      );
      scrolled.mockClear();
      await sizes.resized(document.body);
      expect(scrolled, `${when} left the question off the screen`).toHaveBeenCalledWith(0, 436);
      return row;
    };
    const opened = await expectHeld("the opening");

    tree.redraw(page(replaced("comment-0", replaced("comment-1", question))));
    await nextFrame();
    expect(rowsFor(container, "ask-mine")[0], "the read kept the question's row").not.toBe(opened);
    expect(focusedRow(container), "the read left the focus off the question").toBe("ask-mine");
    await expectHeld("the read");
  } finally {
    tree.view.unmount();
    sizes.restore();
    scrolled.mockRestore();
  }
});

function Suspending({ hold }: { hold: { pending?: Promise<void>; set?: () => void } }): null {
  const [, set] = useState(0);
  hold.set = () => set((count) => count + 1);
  if (hold.pending !== undefined) throw hold.pending;
  return null;
}

function ShellMain({
  children,
  landing,
}: {
  children: ReactNode;
  landing: { land?: (blurAfterFocus?: boolean) => void };
}): ReactNode {
  const main = useRef<HTMLElement>(null);
  const [arrival, setArrival] = useState<{ readonly blurAfterFocus: boolean }>();
  landing.land = (blurAfterFocus = false) => setArrival({ blurAfterFocus });
  useEffect(() => {
    const page = main.current;
    if (arrival === undefined || page === null) return;
    focusPageMain(page);
    if (arrival.blurAfterFocus) {
      expect(document.activeElement).toBe(page);
      page.blur();
      expect(document.activeElement).toBe(document.body);
    }
  }, [arrival]);
  return (
    <main data-testid="page-main" ref={main} tabIndex={-1}>
      {children}
    </main>
  );
}

function renderBodyUnderFallback(
  path: string,
  comments: readonly Comment[] | undefined,
  { details = false } = {}
) {
  const client = details
    ? detailsDrawerClient()
    : new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
  if (details) {
    if (comments === undefined) client.removeQueries({ exact: true, queryKey: ["comments", KEY] });
    client.setQueryData(issueStepsQuery(KEY).queryKey, { issue: KEY, tasks: [] });
  }
  seedBodyReads(client, { comments });
  answerRequests(
    http.get("/api/v1/issues/:key/steps", ({ params }) =>
      Response.json({ issue: params.key, tasks: [] })
    )
  );
  const held: { navigate?: NavigateFunction } = {};
  const hold: { pending?: Promise<void>; set?: () => void } = {};
  const landing: { land?: () => void } = {};
  let release: (() => void) | undefined;
  const issue = { ...issueDetails(), artifacts: [] };
  const MarginShell = details ? DetailsDrawerShell : MarginProvider;
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginShell>
            <ShellMain landing={landing}>
              <Suspense fallback={<p data-testid="fallback">Loading</p>}>
                <AddressedBody details={details} held={held} issue={issue} Slot={BodySlot} />
                <Suspending hold={hold} />
              </Suspense>
            </ShellMain>
          </MarginShell>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const main = view.getByTestId("page-main");
  return {
    client,
    hide: () =>
      act(async () => {
        const pending = Promise.withResolvers<void>();
        hold.pending = pending.promise;
        release = pending.resolve;
        hold.set?.();
      }),
    main,
    reveal: ({ arrival }: { readonly arrival: boolean }) =>
      act(async () => {
        hold.pending = undefined;
        release?.();
        hold.set?.();
        if (arrival) landing.land?.();
      }),
    view,
  };
}

test("a page hidden and drawn again with no navigation opens nothing once the reader has acted", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const page = renderBodyUnderFallback(`/issues/${KEY}/conversation`, TWO_THREADS);
    const { main } = page;
    await waitFor(() => expect(focusedRow(main), "the page opened on no row").toBe("head-a"));
    await user.keyboard("{Shift}");
    act(() => main.focus());

    await page.hide();
    expect(page.view.queryByTestId("fallback"), "the boundary drew no fallback").not.toBeNull();
    await page.reveal({ arrival: false });
    await framesPass();
    expect(page.view.queryByTestId("fallback"), "the page was not drawn again").toBeNull();
    expect(
      document.activeElement,
      "a page drawn again with no navigation took the focus the reader had left on main"
    ).toBe(main);
  } finally {
    names.mockRestore();
  }
});

test("a page hidden and drawn again where the shell lands the reader on main opens on its row again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const page = renderBodyUnderFallback(`/issues/${KEY}/conversation`, TWO_THREADS);
    const { main } = page;
    await waitFor(() => expect(focusedRow(main), "the page opened on no row").toBe("head-a"));
    for (const left of ["nobody", "main"] as const) {
      await user.keyboard("{Shift}");
      await page.hide();
      act(() =>
        left === "main" ? main.focus() : (document.activeElement as HTMLElement | null)?.blur()
      );
      await page.reveal({ arrival: true });
      await waitFor(() =>
        expect(
          focusedRow(main),
          `the page the reader came back to, with the focus on ${left}, opened on no row`
        ).toBe("head-a")
      );
    }
  } finally {
    names.mockRestore();
  }
});

test("the shell's landing on main for a page drawn again gives way to a blur, not to a window switch", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const page = renderBodyUnderFallback(`/issues/${KEY}/conversation`, TWO_THREADS);
  const { main } = page;
  let frames: ReturnType<typeof framesByHand> | undefined;
  try {
    await waitFor(() => expect(focusedRow(main), "the page opened on no row").toBe("head-a"));
    await user.keyboard("{Shift}");
    frames = framesByHand();
    const comeBack = async () => {
      await page.hide();
      act(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.reveal({ arrival: true });
      expect(document.activeElement, "the shell's landing put the focus elsewhere").toBe(main);
    };

    await comeBack();
    await act(async () => main.blur());
    await frames.run();
    expect(document.activeElement, "the opening took the focus after the reader blurred main").toBe(
      document.body
    );

    await comeBack();
    await act(async () => {
      main.blur();
      main.focus();
    });
    await frames.run();
    expect(
      document.activeElement,
      "a blur taken back in the same task did not end the opening"
    ).toBe(main);

    await comeBack();
    await act(async () => {
      main.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
    });
    expect(document.activeElement).toBe(main);
    await frames.run();
    expect(focusedRow(main), "a switch to another window ended the opening").toBe("head-a");
  } finally {
    frames?.restore();
    page.view.unmount();
    names.mockRestore();
  }
});

test.each([
  ["leaves focus on the fallback heading while the visit is open", false],
  ["leaves focus on the body after main blurred", true],
] as const)("a missing comment after Back %s", async (_name, blur) => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<Comment[]>();
  const listed = spyOn(api, "listComments").mockReturnValue(answer.promise as never);
  const missing = spyOn(api, "getComment").mockRejectedValue(noSuchComment());
  const page = renderBodyUnderFallback(
    buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
    undefined
  );
  const { main } = page;
  try {
    await waitFor(() => expect(listed).toHaveBeenCalled());
    await page.hide();
    expect(page.view.queryByTestId("fallback")).not.toBeNull();
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.reveal({ arrival: true });
    expect(document.activeElement, "the shell did not land on main").toBe(main);
    expect(page.view.queryByRole("heading", { name: "Comment not found" })).toBeNull();
    if (blur) {
      act(() => main.blur());
      expect(document.activeElement).toBe(document.body);
    }
    await act(async () => answer.resolve([...TWO_THREADS]));
    const heading = await page.view.findByRole("heading", { name: "Comment not found" });
    expect(missing).toHaveBeenCalledWith(GONE_COMMENT);
    await framesPass();
    expect(document.activeElement, "the missing-comment heading changed the visit's focus").toBe(
      blur ? document.body : heading
    );
  } finally {
    page.view.unmount();
    missing.mockRestore();
    listed.mockRestore();
    names.mockRestore();
  }
});

type MainBlurLanding =
  | "the first row"
  | "the waiting question"
  | "the failed read's Retry"
  | "the addressed comment";

function MainBlurOutline({
  landing,
  navigation,
  targetPending,
}: {
  readonly landing: MainBlurLanding;
  readonly navigation: { navigate?: NavigateFunction };
  readonly targetPending: boolean;
}): ReactNode {
  const acts = useFollowingReaderActs();
  const { key, pathname, search } = useLocation();
  navigation.navigate = useNavigate();
  const route = parseIssuePath(pathname, search);
  const first = node({ id: "head-a", type: "comment" });
  const addressed = node({ id: "head-b", type: "comment" });
  const question = node({ id: "ask-1", question: true, type: "ask", waiting: true });
  const children = [first];
  if (landing === "the waiting question") children.push(question);
  if (!targetPending) children.push(addressed);
  const root = node({ children, id: KEY, type: "issue" });
  const target =
    landing === "the addressed comment" && route?.kind === "comment"
      ? children.find((child) => child.id === route.id)
      : undefined;
  return (
    <IssueTree
      addressActs={acts}
      addressKey={key}
      artifacts={new Map()}
      context={new Set()}
      failedReads={
        landing === "the failed read's Retry"
          ? [
              {
                bringsQuestions: true,
                failure: 1,
                key: "asks",
                message: STATE_LINES.asks_unreadable,
                placesRows: true,
                retry: () => {},
                retrying: false,
                speaks: true,
              },
            ]
          : []
      }
      filtering={false}
      focusReveal
      holdsEscape={false}
      isClosed={false}
      onEditing={() => {}}
      published={publishedTree(root)}
      readsSettled={!targetPending}
      reveal={target === undefined ? undefined : [root, target]}
      root={root}
      rootRow
    />
  );
}

function renderMainBlurOutline(landing: MainBlurLanding, startsPending = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seedBodyReads(client, { comments: TWO_THREADS });
  const path =
    landing === "the addressed comment"
      ? buildIssuePath({ id: "head-b", key: KEY, kind: "comment" })
      : `/issues/${KEY}/conversation`;
  const hold: { pending?: Promise<void>; set?: () => void } = {};
  const shell: { land?: (blurAfterFocus?: boolean) => void } = {};
  const navigation: { navigate?: NavigateFunction } = {};
  const draw = (targetPending = false) => (
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <ReferenceNamesProvider>
              <OutlineWriterProvider issueKey={KEY} openAsks={[]}>
                <OutlineRequestProvider>
                  <IssueScope />
                  <ShellMain landing={shell}>
                    <Suspense fallback={<p data-testid="fallback">Loading</p>}>
                      <FollowingReaderActsProvider>
                        <MainBlurOutline
                          landing={landing}
                          navigation={navigation}
                          targetPending={targetPending}
                        />
                      </FollowingReaderActsProvider>
                      <Suspending hold={hold} />
                    </Suspense>
                  </ShellMain>
                </OutlineRequestProvider>
              </OutlineWriterProvider>
            </ReferenceNamesProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(startsPending));
  const main = view.getByTestId("page-main");
  return {
    back: () =>
      act(async () => {
        await navigation.navigate?.(-1);
      }),
    async comeBack(heldOn?: HTMLElement, { blurInShell = false, targetPending = false } = {}) {
      const pending = Promise.withResolvers<void>();
      await act(async () => {
        hold.pending = pending.promise;
        hold.set?.();
      });
      expect(view.queryByTestId("fallback")).not.toBeNull();
      act(() =>
        heldOn === undefined
          ? (document.activeElement as HTMLElement | null)?.blur()
          : heldOn.focus()
      );
      const focus =
        heldOn === undefined ? undefined : spyOn(main, "focus").mockImplementation(() => {});
      try {
        await act(async () => {
          hold.pending = undefined;
          pending.resolve();
          hold.set?.();
          if (targetPending) view.rerender(draw(true));
          shell.land?.(blurInShell);
        });
      } finally {
        focus?.mockRestore();
      }
      expect(view.queryByTestId("fallback")).toBeNull();
      expect(document.activeElement).toBe(blurInShell ? document.body : (heldOn ?? main));
    },
    drawTarget: () => act(async () => view.rerender(draw())),
    follow: (to: string) =>
      act(async () => {
        await navigation.navigate?.(to);
      }),
    main,
    unmount() {
      view.unmount();
      client.clear();
    },
  };
}

const mainBlurLandings = [
  ["the first row", '[data-node-row][data-node-id="head-a"]'],
  ["the waiting question", '[data-node-row][data-node-id="ask-1"]'],
  ["the failed read's Retry", FAILED_READ_RETRY],
  ["the addressed comment", '[data-node-row][data-node-id="head-b"]'],
] as const;

test.each(mainBlurLandings)(
  "the shell's landing on main gives way to a blur before %s takes focus",
  async (landing, selector) => {
    setViewport(1440);
    const user = userEvent.setup();
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const frames = framesByHand();
    const page = renderMainBlurOutline(landing);
    const { main } = page;
    try {
      const tree = main.querySelector('[role="tree"]');
      expect(tree).not.toBeNull();
      const expectLanding = () => {
        const target = main.querySelector(selector);
        expect(target, `${landing} was not drawn`).not.toBeNull();
        expect(document.activeElement, `${landing} did not take focus`).toBe(target);
      };
      await frames.run();
      await frames.run();
      expectLanding();

      await user.keyboard("{Shift}");
      await page.comeBack();
      expect(main.querySelector('[role="tree"]')).toBe(tree);
      await frames.run();
      await frames.run();
      expectLanding();

      await user.keyboard("{Shift}");
      await page.comeBack();
      expect(main.querySelector('[role="tree"]')).toBe(tree);
      act(() => main.blur());
      expect(document.activeElement).toBe(document.body);
      await frames.run();
      await frames.run();
      expect(document.activeElement, `${landing} took focus after the blur`).toBe(document.body);
    } finally {
      page.unmount();
      frames.restore();
      names.mockRestore();
    }
  }
);

test.each(mainBlurLandings)(
  "a shell landing whose focus on main did not hold leaves %s to the focus it found",
  async (landing, selector) => {
    setViewport(1440);
    const user = userEvent.setup();
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const frames = framesByHand();
    const page = renderMainBlurOutline(landing);
    const outside = document.createElement("button");
    document.body.append(outside);
    try {
      await frames.run();
      await frames.run();
      expect(document.activeElement, `${landing} did not take focus`).toBe(
        page.main.querySelector(selector)
      );

      await user.keyboard("{Shift}");
      await page.comeBack(outside);
      await frames.run();
      await frames.run();
      expect(
        document.activeElement,
        `${landing} took the focus from the control the reader was on`
      ).toBe(outside);
    } finally {
      outside.remove();
      page.unmount();
      frames.restore();
      names.mockRestore();
    }
  }
);

test.each(["in the shell effect", "before the addressed row is drawn"] as const)(
  "Back leaves focus on the body after a blur %s",
  async (when) => {
    setViewport(1440);
    const user = userEvent.setup();
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const frames = framesByHand();
    const page = renderMainBlurOutline("the addressed comment");
    const { main } = page;
    const targetPending = when === "before the addressed row is drawn";
    const targetSelector = '[data-node-row][data-node-id="head-b"]';
    try {
      const tree = main.querySelector('[role="tree"]');
      expect(tree).not.toBeNull();
      const expectTargetFocused = () => {
        const target = main.querySelector(targetSelector);
        expect(target, "the addressed row was not drawn").not.toBeNull();
        expect(document.activeElement, "the addressed row did not take focus").toBe(target);
      };
      await frames.run();
      await frames.run();
      expectTargetFocused();

      for (const blur of [false, true]) {
        await user.keyboard("{Shift}");
        await page.comeBack(undefined, { blurInShell: blur && !targetPending, targetPending });
        expect(main.querySelector('[role="tree"]')).toBe(tree);
        if (targetPending) {
          expect(main.querySelector(targetSelector)).toBeNull();
          if (blur) {
            act(() => main.blur());
            expect(document.activeElement).toBe(document.body);
          }
          await page.drawTarget();
          expect(main.querySelector('[role="tree"]')).toBe(tree);
          expect(
            main.querySelector(targetSelector),
            "the pending addressed row was not drawn"
          ).not.toBeNull();
        }
        await frames.run();
        await frames.run();
        if (blur) {
          expect(document.activeElement, "the addressed row took focus after the blur").toBe(
            document.body
          );
        } else {
          expectTargetFocused();
        }
      }
    } finally {
      page.unmount();
      frames.restore();
      names.mockRestore();
    }
  }
);

test.each([
  [
    "a blur on the return to the addressed comment ends only that following: following B lands, and Back to A lands again",
    false,
  ],
  [
    "a blur while the addressed comment is pending does not stop a following to another drawn comment",
    true,
  ],
] as const)("%s", async (_name, targetPending) => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const frames = framesByHand();
  const page = renderMainBlurOutline("the addressed comment");
  const { main } = page;
  const addressA = "head-b";
  const addressB = "head-a";
  try {
    const tree = main.querySelector('[role="tree"]');
    expect(tree).not.toBeNull();
    await frames.run();
    await frames.run();
    expect(focusedRow(main), "the initial address A did not land").toBe(addressA);

    for (const blur of [false, true]) {
      await user.keyboard("{Shift}");
      await page.comeBack(undefined, { targetPending });
      expect(main.querySelector('[role="tree"]')).toBe(tree);
      if (targetPending) {
        expect(rowsFor(main, addressA), "address A was already drawn").toHaveLength(0);
        expect(rowsFor(main, addressB), "address B was also pending").toHaveLength(1);
      }
      if (blur) {
        act(() => main.blur());
        expect(document.activeElement).toBe(document.body);
      }
      await frames.run();
      await frames.run();
      if (blur) {
        expect(document.activeElement).toBe(document.body);
      } else if (targetPending) {
        expect(document.activeElement).toBe(main);
      } else {
        expect(focusedRow(main), "returning without blur did not land on A").toBe(addressA);
      }

      await page.follow(buildIssuePath({ id: addressB, key: KEY, kind: "comment" }));
      await frames.run();
      await frames.run();
      expect(main.querySelector('[role="tree"]')).toBe(tree);
      expect(focusedRow(main), `following address B did not land (blur: ${blur})`).toBe(addressB);

      if (targetPending) await page.drawTarget();
      await page.back();
      await frames.run();
      await frames.run();
      expect(main.querySelector('[role="tree"]')).toBe(tree);
      expect(focusedRow(main), `Back from B did not land on A (blur: ${blur})`).toBe(addressA);
    }
  } finally {
    page.unmount();
    frames.restore();
    names.mockRestore();
  }
});

test.each([
  ["after an uninterrupted return", false],
  ["after main blurred before the row could take focus", true],
] as const)("Back from an undrawn comment restores the earlier comment %s", async (_name, blur) => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const frames = framesByHand();
  const page = renderMainBlurOutline("the addressed comment");
  const { main } = page;
  try {
    await frames.run();
    await frames.run();
    expect(focusedRow(main), "the first visit to comment A did not land").toBe("head-b");

    await user.keyboard("{Shift}");
    await page.comeBack();
    if (blur) {
      act(() => main.blur());
      expect(document.activeElement).toBe(document.body);
    }
    await frames.run();
    await frames.run();
    if (!blur) {
      expect(focusedRow(main)).toBe("head-b");
      act(() => (document.activeElement as HTMLElement | null)?.blur());
    }

    await page.follow(buildIssuePath({ id: "head-z", key: KEY, kind: "comment" }));
    await frames.run();
    await frames.run();
    expect(rowsFor(main, "head-z"), "comment B must stay undrawn").toHaveLength(0);
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement, "Back must start with no focused control").toBe(document.body);
    await page.back();
    await frames.run();
    await frames.run();
    expect(focusedRow(main), "Back from undrawn B did not land on comment A").toBe("head-b");
  } finally {
    page.unmount();
    frames.restore();
    names.mockRestore();
  }
});

test.each([
  ["already drawn", false],
  ["drawn after the first read answers", true],
] as const)("outside focus survives Back with the comment %s", async (_name, pending) => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const frames = framesByHand();
  const page = renderMainBlurOutline("the addressed comment", pending);
  const { control } = controlOutside();
  try {
    await frames.run();
    await frames.run();
    if (pending) {
      expect(
        rowsFor(page.main, "head-b"),
        "the first read must leave the comment undrawn"
      ).toHaveLength(0);
    } else {
      expect(focusedRow(page.main)).toBe("head-b");
      await user.keyboard("{Shift}");
    }
    await page.comeBack(control, { targetPending: pending });
    if (pending) {
      expect(rowsFor(page.main, "head-b")).toHaveLength(0);
      await page.drawTarget();
    }
    await frames.run();
    await frames.run();
    expect(rowsFor(page.main, "head-b"), "the addressed comment did not draw").toHaveLength(1);
    expect(document.activeElement, "the comment took focus from the outside control").toBe(control);
  } finally {
    page.unmount();
    frames.restore();
    names.mockRestore();
  }
});

test.each([
  ["lands on main", false],
  ["leaves focus outside", true],
] as const)("late phone Details after a shell landing that %s", async (_name, outside) => {
  setViewport(390);
  const id = "agents-1";
  const answer = Promise.withResolvers<Comment[]>();
  const reads = [
    spyOn(api, "listComments").mockReturnValue(answer.promise),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
  ];
  const { control } = controlOutside();
  const page = renderBodyUnderFallback(
    buildIssuePath({ id, key: KEY, kind: "comment" }),
    undefined,
    { details: true }
  );
  try {
    await waitFor(() =>
      expect(page.client.isFetching({ exact: true, queryKey: ["comments", KEY] })).toBe(1)
    );
    const drawer = page.view.getByTestId("desktop-margin-shell");
    const markedTurn = `[data-history-item="${id}"][aria-current="true"]`;
    const tree = page.view.getByRole("tree");
    expect(drawer).toHaveAttribute("hidden");
    expect(drawer.querySelector(markedTurn)).toBeNull();
    await page.hide();
    expect(page.view.getByTestId("fallback")).toBeVisible();
    act(() => control.focus());
    const focus = outside ? spyOn(page.main, "focus").mockImplementation(() => {}) : undefined;
    try {
      await page.reveal({ arrival: true });
      expect(document.activeElement, "the shell landing missed its fixture precondition").toBe(
        outside ? control : page.main
      );
    } finally {
      focus?.mockRestore();
    }
    expect(page.view.getByRole("tree")).toBe(tree);
    expect(drawer).toHaveAttribute("hidden");
    expect(drawer.querySelector(markedTurn)).toBeNull();

    const agent = { id: "session-1", kind: "session" } as const;
    await act(async () => answer.resolve([...TWO_THREADS, readComment(id, 5, null, agent)]));
    await waitFor(() => {
      expect(
        drawer.querySelector(markedTurn),
        "the read did not resolve to a turn in History"
      ).not.toBeNull();
    });
    await framesPass();
    if (outside) {
      expect(
        drawer,
        "the late History turn opened a phone modal over the outside control"
      ).toHaveAttribute("hidden");
      expect(drawer).not.toHaveAttribute("aria-modal");
      expect(document.activeElement).toBe(control);
      await userEvent.keyboard("tv");
      expect(await page.view.findByRole("dialog", { name: "Details" })).toBeVisible();
    } else {
      expect(page.view.getByRole("dialog", { name: "Details" })).toBeVisible();
      expect(drawer).toHaveAttribute("aria-modal", "true");
    }
  } finally {
    page.view.unmount();
    page.client.clear();
    for (const read of reads) read.mockRestore();
  }
});

async function mainRedrawOpensNothing(before: "no act" | "a key"): Promise<void> {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  let page: ReturnType<typeof renderBodyUnderFallback> | undefined;
  try {
    page = renderBodyUnderFallback(`/issues/${KEY}/conversation`, TWO_THREADS);
    const { client, main } = page;
    await waitFor(() => expect(focusedRow(main), "the page opened on no row").toBe("head-a"));
    if (before === "a key") await user.keyboard("{Shift}");
    act(() => main.focus());

    const later = readComment("head-c", 9);
    await act(async () => client.setQueryData(["comments", KEY], [...TWO_THREADS, later]));
    await waitFor(() =>
      expect(rowsFor(main, later.id).length, "the read drew no row of its own").toBe(1)
    );
    await framesPass();
    expect(
      document.activeElement,
      `a read drawn after ${before}, with the focus on main, took the focus from main`
    ).toBe(main);
  } finally {
    page?.view.unmount();
    names.mockRestore();
  }
}

test("a read that draws the outline again while the focus is on main opens nothing, the reader having made no act", async () => {
  await mainRedrawOpensNothing("no act");
});

test("a read that draws the outline again while the focus is on main opens nothing after the reader's Shift", async () => {
  await mainRedrawOpensNothing("a key");
});

test("a comment's address followed while the reader is zoomed into another branch leaves the zoom and lands on the comment's row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderAddressedBody(`/issues/${KEY}`, TWO_THREADS);
    const { container } = body.view;
    await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
    await user.keyboard(".");
    await waitFor(() => expect(container.querySelector("[data-crumb]")).not.toBeNull());
    expect(rowsFor(container, "reply-b"), "the zoom into head-a drew the other thread").toEqual([]);

    await body.follow(buildIssuePath({ id: "reply-b", key: KEY, kind: "comment" }));
    await waitFor(() =>
      expect(
        focusedRow(container),
        "the comment's address, followed from a zoom into another branch, landed nowhere"
      ).toBe("reply-b")
    );
    expect(
      container.querySelector("[data-crumb]"),
      "the zoom into the other branch stood after the following"
    ).toBeNull();
  } finally {
    names.mockRestore();
  }
});

test("the same address followed twice lands both times, and a redraw of it after the reader moved lands no more", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const address = buildIssuePath({ id: "reply-b", key: KEY, kind: "comment" });
  try {
    const body = renderAddressedBody(address, TWO_THREADS);
    const { container } = body.view;
    await waitFor(() => expect(focusedRow(container)).toBe("reply-b"));
    await user.keyboard("k");
    await waitFor(() => expect(focusedRow(container)).not.toBe("reply-b"));
    const moved = focusedRow(container);
    expect(moved, "k left the focus on no row").toBeDefined();

    await body.follow(address);
    await waitFor(() =>
      expect(focusedRow(container), "the same address followed a second time landed nowhere").toBe(
        "reply-b"
      )
    );

    await user.keyboard("k");
    await waitFor(() => expect(focusedRow(container)).toBe(moved));
    body.redraw();
    await nextFrame();
    await nextFrame();
    expect(focusedRow(container), "a redraw of the same following landed on the node again").toBe(
      moved
    );
  } finally {
    names.mockRestore();
  }
});

const GONE_COMMENT = "0b6e3f51-9c55-4d9e-8a3e-5b8cfa2c7d10";

function noSuchComment(): ApiError {
  return new ApiError(404, { code: "NOT_FOUND", error: "no such comment" });
}

function serverDown(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "the server is down" });
}

test("an address naming an item no node holds draws the item's failure once the reads are held, with the focus on its line", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValue(noSuchComment());
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const heading = await waitFor(() =>
      body.view.getByRole("heading", { name: "Comment not found" })
    );
    expect(read).toHaveBeenCalledWith(GONE_COMMENT);
    await waitFor(() =>
      expect(document.activeElement, "the failure's line does not hold the focus").toBe(heading)
    );
    expect(heading.parentElement?.textContent).toContain(
      `That link doesn't name a comment on ${KEY} — it may have been deleted.`
    );
    expect(body.view.queryByRole("tree"), "the outline is drawn beside the failure").toBeNull();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("an item's failed line stays drawn, with the focus on it and the same alert, while a document added to the issue has its blocks read", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValue(serverDown());
  const blocksOut = Promise.withResolvers<never[]>();
  const blocks = spyOn(api, "getArtifactBlocks").mockReturnValue(blocksOut.promise as never);
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const heading = await waitFor(() =>
      body.view.getByRole("heading", { name: "Couldn't load this comment" })
    );
    await waitFor(() =>
      expect(document.activeElement, "the failure's line does not hold the focus").toBe(heading)
    );
    const alert = body.view.getByRole("alert");

    body.redraw(issueDetails());
    await waitFor(() =>
      expect(blocks, "the added documents' blocks were never read").toHaveBeenCalled()
    );
    await nextFrame();
    expect(
      heading.isConnected,
      "the item's failed line left the page while the added documents' blocks were read"
    ).toBe(true);

    await act(async () => blocksOut.resolve([]));
    await nextFrame();
    expect(
      heading.isConnected,
      "the item's failed line was drawn anew once the added documents' blocks answered"
    ).toBe(true);
    expect(document.activeElement, "the focus left the item's failed line").toBe(heading);
    expect(
      body.view.getByRole("alert"),
      "the item's alert was drawn again, which says a failure again that came only once"
    ).toBe(alert);
    expect(read, "the item was read again as the reads went out").toHaveBeenCalledTimes(1);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
    read.mockRestore();
  }
});

test("an address naming a turn of a thread the history holds lands on its nearest drawn ancestor and says there the thread is in the history", async () => {
  setViewport(1440);
  const agent = { id: "session-1", kind: "session" } as const;
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment");
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: "agents-1", key: KEY, kind: "comment" }),
      [...TWO_THREADS, readComment("agents-1", 5, null, agent)]
    );
    const { container } = body.view;
    await waitFor(() =>
      expect(rowReport(container), "no row says the thread is in the history").toBe(
        KEY_REPORTS.agents_thread
      )
    );
    expect(focusedRow(container), "the landing is not on the outline's tab stop").toBe("head-a");
    expect(
      rowsFor(container, "head-a")[0]?.querySelector("[data-row-report]"),
      "the report is not drawn at the row the address landed on"
    ).not.toBeNull();
    expect(rowsFor(container, "agents-1"), "the outline drew the agents' turn").toEqual([]);
    expect(
      read,
      "the agents' turn was read as an item the issue may not hold"
    ).not.toHaveBeenCalled();
    expect(body.view.queryByRole("heading", { name: "Comment not found" })).toBeNull();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("an agents-only turn's landing on the issue, kept while a document added to the issue has its blocks read, leaves the reader's zoom after it standing", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const agent = { id: "session-1", kind: "session" } as const;
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const blocksOut = Promise.withResolvers<never[]>();
  const blocks = spyOn(api, "getArtifactBlocks").mockReturnValue(blocksOut.promise as never);
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: "agents-1", key: KEY, kind: "comment" }),
      [...TWO_THREADS, readComment("agents-1", 5, null, agent)]
    );
    const { container } = body.view;
    await waitFor(() =>
      expect(rowReport(container), "no row says the thread is in the history").toBe(
        KEY_REPORTS.agents_thread
      )
    );
    expect(focusedRow(container), "the landing is not on the outline's tab stop").toBe("head-a");
    await user.keyboard(".");
    await waitFor(() =>
      expect(container.querySelector("[data-crumb]"), "the zoom key zoomed nowhere").not.toBeNull()
    );
    const zoomedOn = focusedRow(container);
    expect(zoomedOn, "the zoom left the focus on no row").toBeDefined();

    body.redraw(issueDetails());
    await waitFor(() =>
      expect(blocks, "the added documents' blocks were never read").toHaveBeenCalled()
    );
    await nextFrame();
    expect(
      container.querySelector("[data-crumb]"),
      "the reader's zoom was left while the added documents' blocks were read"
    ).not.toBeNull();

    await act(async () => blocksOut.resolve([]));
    await nextFrame();
    await nextFrame();
    expect(
      container.querySelector("[data-crumb]"),
      "the reader's zoom was left once the added documents' blocks answered, as by a new landing"
    ).not.toBeNull();
    expect(
      focusedRow(container),
      "the focus left the row the reader zoomed to once the added documents' blocks answered"
    ).toBe(zoomedOn);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("an item's failure drawn after the reader pressed a key leaves the focus where they put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const address = buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" });
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never>();
  const read = spyOn(api, "getComment").mockReturnValue(answer.promise);
  const outside = controlOutside();
  try {
    const body = renderAddressedBody(address, TWO_THREADS);
    await waitFor(() => expect(read).toHaveBeenCalledWith(GONE_COMMENT));
    await act(async () => outside.control.focus());
    await user.keyboard("{Shift}");
    await act(async () => answer.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    await nextFrame();
    expect(
      document.activeElement,
      "the failure's line took the focus from the control the reader pressed a key on"
    ).toBe(outside.control);

    await body.follow(address);
    await waitFor(() =>
      expect(
        document.activeElement,
        "the same address followed again, with no act since, left the focus off the failure's line"
      ).toBe(body.view.getByRole("heading", { name: "Comment not found" }))
    );
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("an item's failure drawn after the reader left the focus on the page's body leaves it there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment");
  const outside = controlOutside();
  const words = "Words outside the outline";
  const blank = render(<p>{words}</p>).getByText(words);
  const paths = [
    [
      "a press on a control, then on blank space",
      async () => {
        await user.click(outside.control);
        await user.click(blank);
      },
    ],
    [
      "Tab from a row of the outline, the last tab stop",
      async (container: HTMLElement) => {
        await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
        await user.keyboard("{Tab}");
      },
    ],
  ] as const;
  try {
    for (const [what, leave] of paths) {
      const answer = Promise.withResolvers<never>();
      read.mockReturnValue(answer.promise);
      const body = renderAddressedBody(
        buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
        TWO_THREADS
      );
      await waitFor(() => expect(read).toHaveBeenCalledWith(GONE_COMMENT));
      await leave(body.view.container);
      expect(document.activeElement, `${what} left the focus on an element`).toBe(document.body);

      await act(async () => answer.reject(noSuchComment()));
      await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
      await nextFrame();
      expect(
        document.activeElement,
        `the line that names no comment, drawn after ${what}, took the focus`
      ).toBe(document.body);
      body.view.unmount();
      read.mockClear();
    }
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

async function moveOnFromFirstRow(user: UserEvent, container: HTMLElement): Promise<void> {
  await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(container)).not.toBe("head-a"));
  expect(focusedRow(container), "j left the focus on no row").toBeDefined();
}

test("an item's failure drawn in place of the outline after the reader moved to a row leaves the focus on the body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never>();
  const read = spyOn(api, "getComment").mockReturnValue(answer.promise);
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    await waitFor(() => expect(read).toHaveBeenCalledWith(GONE_COMMENT));
    await moveOnFromFirstRow(user, body.view.container);

    await act(async () => answer.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    expect(body.view.queryByRole("tree"), "the outline stayed beside the line").toBeNull();
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no comment, drawn in place of the outline the reader had moved in, took the focus off the page's body"
    ).toBe(document.body);
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a line drawn after a read took away the outline's row the reader moved to leaves the focus on the body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never>();
  const read = spyOn(api, "getComment").mockReturnValue(answer.promise);
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const { container } = body.view;
    await waitFor(() => expect(read).toHaveBeenCalledWith(GONE_COMMENT));
    await moveOnFromFirstRow(user, container);
    const moved = focusedRow(container);
    if (moved === undefined) throw new Error("j left the focus on no row");

    await act(async () => {
      body.client.setQueryData(["comments", KEY], []);
    });
    await waitFor(() => expect(rowsFor(container, moved)).toEqual([]));
    expect(body.view.queryByRole("tree"), "the outline left the page with the row").not.toBeNull();
    expect(
      document.activeElement,
      "the row's leaving left the focus on an element, not the page's body"
    ).toBe(document.body);

    await act(async () => answer.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no comment, drawn after a read took away the row the reader had moved to, took the focus off the page's body"
    ).toBe(document.body);
    body.view.unmount();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a line drawn after the reader's row left the outline and they pressed a control outside it leaves the focus on that control", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never>();
  const read = spyOn(api, "getComment").mockReturnValue(answer.promise);
  const outside = controlOutside();
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const { container } = body.view;
    await waitFor(() => expect(read).toHaveBeenCalledWith(GONE_COMMENT));
    await moveOnFromFirstRow(user, container);
    const moved = focusedRow(container);
    if (moved === undefined) throw new Error("j left the focus on no row");

    await act(async () => {
      body.client.setQueryData(["comments", KEY], []);
    });
    await waitFor(() => expect(rowsFor(container, moved)).toEqual([]));
    expect(body.view.queryByRole("tree"), "the outline left the page with the row").not.toBeNull();
    expect(
      document.activeElement,
      "the row's leaving left the focus on an element, not the page's body"
    ).toBe(document.body);
    await user.click(outside.control);
    expect(document.activeElement).toBe(outside.control);

    await act(async () => answer.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no comment, drawn after the reader's row left the outline and they pressed a control outside it, took the focus from that control"
    ).toBe(outside.control);
    body.view.unmount();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("the line that names no row of a block, drawn in place of the outline after the reader moved to a row, leaves the focus on the body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never[]>();
  const asks = spyOn(api, "listIssueAsks").mockReturnValue(answer.promise as never);
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}#b-no-such-block`,
      TWO_THREADS,
      BodySlot,
      undefined,
      [["asks", KEY]]
    );
    await waitFor(() => expect(asks).toHaveBeenCalled());
    await user.tab();
    await moveOnFromFirstRow(user, view.container);

    await act(async () => answer.resolve([]));
    await waitFor(() => view.getByRole("heading", { name: "No row for this block" }));
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no row of the block, drawn in place of the outline the reader had moved in, took the focus off the page's body"
    ).toBe(document.body);
    view.unmount();
  } finally {
    names.mockRestore();
    asks.mockRestore();
  }
});

test("a line drawn after the focus left a portal inside the outline's box for a control outside it takes no focus", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never>();
  const read = spyOn(api, "getComment").mockReturnValue(answer.promise);
  const outside = controlOutside();
  const stage = document.createElement("div");
  const name = "A control a portal draws";
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS,
      (props) => (
        <>
          <BodySlot {...props} />
          {createPortal(<button type="button">{name}</button>, stage)}
        </>
      )
    );
    const { container } = body.view;
    await waitFor(() => expect(read).toHaveBeenCalledWith(GONE_COMMENT));
    await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
    const box = container.querySelector<HTMLElement>("[data-issue-body]");
    if (box === null) throw new Error("the body's box is not drawn");
    await act(async () => box.append(stage));
    const portalled = body.view.getByRole("button", { name });
    await user.click(portalled);
    expect(document.activeElement, "the press left the focus off the portal's control").toBe(
      portalled
    );
    await user.click(outside.control);
    expect(document.activeElement).toBe(outside.control);

    await act(async () => answer.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no comment, drawn after the focus left a portal inside the outline's box for a control outside it, took the focus from that control"
    ).toBe(outside.control);
    body.view.unmount();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a line drawn in place of the failure whose Retry the reader pressed takes the focus though taking out the focused Retry fires focusout, as Chromium does", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValueOnce(serverDown());
  const removeChild = Node.prototype.removeChild;
  let fired = 0;
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const retry = await waitFor(() =>
      body.view.getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise);
    await user.click(retry);
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    expect(document.activeElement, "the Retry pressed lost the focus").toBe(retry);

    const removals = spyOn(Node.prototype, "removeChild").mockImplementation(function (
      this: Node,
      child: Node
    ) {
      const focused = document.activeElement;
      if (focused !== null && focused !== document.body && child.contains(focused)) {
        fired += 1;
        focused.dispatchEvent(new FocusEvent("blur", { relatedTarget: null }));
        focused.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
      }
      return removeChild.call(this, child);
    } as typeof Node.prototype.removeChild);
    let heading: HTMLElement;
    try {
      await act(async () => again.reject(noSuchComment()));
      heading = await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    } finally {
      removals.mockRestore();
    }
    expect(fired, "taking the failure out of the page fired no focusout at the focused Retry").toBe(
      1
    );
    await waitFor(() =>
      expect(
        document.activeElement,
        "the line that names no comment, drawn in place of the failure whose focused Retry fired focusout as it was taken out, left the focus on the page's body"
      ).toBe(heading)
    );
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("an item whose read failed draws a Retry that is busy while it reads again, and says a second failure again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValueOnce(serverDown());
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const retry = await waitFor(() =>
      body.view.getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const first = body.view.getByRole("alert");
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise);
    await user.click(retry);
    await waitFor(() =>
      expect(retry, "the Retry is not busy while its read runs again").toHaveAttribute(
        "aria-busy",
        "true"
      )
    );
    expect(retry, "the Retry is disabled while its read runs again").not.toBeDisabled();
    await act(async () => again.reject(serverDown()));
    await waitFor(() =>
      expect(retry, "the Retry is still busy once its read failed again").not.toHaveAttribute(
        "aria-busy"
      )
    );
    expect(read).toHaveBeenCalledTimes(2);
    expect(
      body.view.getByRole("alert"),
      "the second failure left the first failure's alert standing, which says nothing again"
    ).not.toBe(first);
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

const WAITING_QUESTION = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "planner", kind: "session" },
  block_id: null,
  created_at: "2026-11-05T00:00:00Z",
  edited_at: null,
  id: "ask-waiting",
  issue_key: KEY,
  kind: "question",
  multiple: false,
  options: [],
  question: "Which flag?",
  state: "open",
  urgency: "med",
  waiting_on: "human",
  waiting_on_person: "alice",
} as const;

function drawnRowIds(container: HTMLElement): (string | undefined)[] {
  return [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
    (row) => row.dataset.nodeId
  );
}

const OWN_WORDS = { onTimeout: (error: Error) => error };

async function failedLines(container: HTMLElement, count: number, read: string) {
  await waitFor(
    () =>
      expect(
        container.querySelectorAll("[data-failed-read]").length,
        `the failed ${read} read drew no line`
      ).toBe(count),
    OWN_WORDS
  );
  const line = container.querySelector<HTMLElement>("[data-failed-read]");
  const tree = container.querySelector('[role="tree"]');
  if (line === null || tree === null) throw new Error("the page drew no line or no tree");
  const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
  if (retry === null) throw new Error(`the failed ${read} read's line drew no Retry`);
  return {
    inTree: tree.contains(line),
    line,
    overTree: (line.compareDocumentPosition(tree) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
    retry,
  };
}

async function failedLinesGone(container: HTMLElement, read: string): Promise<void> {
  await waitFor(
    () =>
      expect(
        container.querySelectorAll("[data-failed-read]").length,
        `the failed ${read} read's line stayed once it answered`
      ).toBe(0),
    OWN_WORDS
  );
}

async function focusOnTabStopRow(container: HTMLElement, read: string): Promise<void> {
  await waitFor(
    () =>
      expect(
        focusPlace(container),
        `the focus the failed ${read} read's Retry held did not go to the tree's tab-stop row as its line left`
      ).toBe(
        container.querySelector<HTMLElement>(TAB_STOP_ROW)?.dataset.nodeId ?? "the tab-stop row"
      ),
    OWN_WORDS
  );
}

test("a failed names read draws its line over the tree with every row drawn, and its Retry reads the names again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  names.mockRejectedValueOnce(serverDown());
  const comments = spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS] as never);
  try {
    const { view } = renderAddressedBody(`/issues/${KEY}`, TWO_THREADS);
    const { container } = view;
    const { inTree, line, overTree, retry } = await failedLines(container, 1, "names");
    expect(line.querySelector('[role="alert"]')?.textContent).toBe(STATE_LINES.names_unreadable);
    expect({ inTree, overTree }, "the names' line is not drawn over the tree").toEqual({
      inTree: false,
      overTree: true,
    });
    await waitFor(
      () =>
        expect(focusedRow(container), "a failed names read moved the page's first focus").toBe(
          "head-a"
        ),
      OWN_WORDS
    );
    const drawn = drawnRowIds(container);
    expect(drawn, "the failed names read took rows off the outline").toEqual(
      expect.arrayContaining(["head-a", "head-b"])
    );

    await user.click(retry);
    await failedLinesGone(container, "names");
    expect(names.mock.calls.length, "the Retry did not ask the names again").toBe(2);
    expect(comments.mock.calls.length, "the names' Retry asked another read again").toBe(0);
    expect(drawnRowIds(container), "the rows changed once the names answered").toEqual(drawn);
  } finally {
    names.mockRestore();
    comments.mockRestore();
  }
});

test("a names line that stands again for a failure it counted is drawn without speaking", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  names.mockRejectedValueOnce(serverDown());
  const out = Promise.withResolvers<never>();
  try {
    const body = renderAddressedBody(`/issues/${KEY}`, TWO_THREADS);
    const { container } = body.view;
    await failedLines(container, 1, "names");
    await act(async () => {
      body.client.setQueryData(
        ["comments", KEY],
        TWO_THREADS.filter((comment) => comment.id !== "reply-b")
      );
    });
    await failedLinesGone(container, "names");
    names.mockReturnValueOnce(out.promise as never);
    await act(async () => {
      body.client.setQueryData(["comments", KEY], TWO_THREADS);
    });
    await failedLines(container, 1, "names");
    expect(
      body.view.getByText(STATE_LINES.names_unreadable),
      "the names' line said again a failure it had counted"
    ).not.toHaveAttribute("role");
    expect(body.view.queryByRole("alert"), "a line standing again spoke").toBeNull();
  } finally {
    await act(async () => out.resolve({ targets: [] } as never));
    names.mockRestore();
  }
});

test("a failed asks read draws its line over the tree and opens the page on its Retry, which draws the question", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  asks.mockRejectedValueOnce(serverDown());
  const comments = spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS] as never);
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    const { container } = view;
    const { inTree, line, overTree, retry } = await failedLines(container, 1, "asks");
    expect(line.querySelector('[role="alert"]')?.textContent).toBe(STATE_LINES.asks_unreadable);
    expect({ inTree, overTree }, "the asks' line is not drawn over the tree").toEqual({
      inTree: false,
      overTree: true,
    });
    expect(drawnRowIds(container), "the failed asks read took the comments' rows away").toEqual(
      expect.arrayContaining(["head-a", "head-b"])
    );
    const onRetry = () =>
      expect(
        document.activeElement === retry,
        `the page's first focus is on ${focusedRow(container) ?? "no row"} and not on the asks' Retry`
      ).toBe(true);
    await waitFor(onRetry, OWN_WORDS);
    await framesPass();
    onRetry();

    await user.click(retry);
    await failedLinesGone(container, "asks");
    expect(asks.mock.calls.length, "the Retry did not ask the asks again").toBe(2);
    expect(comments.mock.calls.length, "the asks' Retry asked another read again").toBe(0);
    expect(rowsFor(container, WAITING_QUESTION.id).length, "the question drew no row").toBe(1);
    await focusOnTabStopRow(container, "asks");
  } finally {
    asks.mockRestore();
    comments.mockRestore();
    names.mockRestore();
  }
});

test("the page's landing on a failed read's Retry gives way to a reader who took the focus and let it go before its frame", async () => {
  setViewport(1440);
  const { control } = controlOutside();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockRejectedValue(serverDown());
  const comments = spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS] as never);
  let frames: ReturnType<typeof framesByHand> | undefined;
  try {
    frames = framesByHand();
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    const { retry } = await failedLines(view.container, 1, "asks");
    expect(document.activeElement, "the Retry took the focus before its frame").not.toBe(retry);

    await act(async () => control.focus());
    await act(async () => control.blur());
    expect(document.activeElement, "the reader's blur left the focus somewhere").toBe(
      document.body
    );

    await frames.run();
    await frames.run();
    expect(
      document.activeElement === retry,
      "the Retry took the focus the reader had taken and let go"
    ).toBe(false);
  } finally {
    frames?.restore();
    asks.mockRestore();
    comments.mockRestore();
    names.mockRestore();
  }
});

async function landingWhoseFocusHandler(
  handler: "does nothing" | "ends the following" | "takes the focus away"
): Promise<void> {
  const frames = framesByHand();
  const away = document.createElement("button");
  const box = document.createElement("aside");
  const held: { current: AbortController | undefined } = { current: undefined };
  try {
    document.body.append(away);
    box.setAttribute(DETAILS_ATTRIBUTE, "");
    const row = document.createElement("div");
    row.tabIndex = -1;
    box.append(row);
    document.body.append(box);
    let scrolls = 0;
    row.scrollIntoView = () => {
      scrolls += 1;
    };
    const following = new AbortController();
    row.addEventListener(
      "focus",
      () => {
        if (handler === "ends the following") following.abort();
        if (handler === "takes the focus away") {
          away.focus();
          away.blur();
        }
      },
      { once: true }
    );
    let landed = 0;
    const landing = landOnRow(
      row,
      held,
      () => {
        landed += 1;
      },
      following.signal
    );
    await frames.run();
    const placed = handler === "does nothing";
    expect(
      { held: held.current !== landing, landed, scrolls },
      `a landing whose focus handler ${handler}`
    ).toEqual({ held: placed, landed: placed ? 1 : 0, scrolls: placed ? 1 : 0 });
  } finally {
    held.current?.abort();
    box.remove();
    away.remove();
    frames.restore();
  }
}

test("a landing whose focus runs a handler that does nothing brings its row on screen and holds it", async () => {
  await landingWhoseFocusHandler("does nothing");
});

test("a landing whose focus runs a handler that ends the following brings nothing on screen and holds nothing after it", async () => {
  await landingWhoseFocusHandler("ends the following");
});

test("a landing whose focus runs a handler that takes the focus away brings nothing on screen and holds nothing after it", async () => {
  await landingWhoseFocusHandler("takes the focus away");
});

async function namesLineOverView(preset: "plan" | "verification", view: string): Promise<void> {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  names.mockRejectedValueOnce(serverDown());
  try {
    const body = renderAddressedBody(presetPath(KEY, preset), TWO_THREADS, StageSlot);
    const { container } = body.view;
    const lineSelector = `[data-${preset}-body] [data-${preset}-unreadable="names"]`;
    const line = await waitFor(() => {
      const drawn = container.querySelector<HTMLElement>(lineSelector);
      expect(drawn, `the ${view} drew no line for the names read`).not.toBeNull();
      return drawn as HTMLElement;
    }, OWN_WORDS);
    expect(line.querySelector('[role="alert"]')?.textContent).toBe(STATE_LINES.names_unreadable);
    const tree = container.querySelector(`[data-${preset}-body] [role="tree"]`);
    if (tree === null) throw new Error(`the ${view} drew no tree`);
    expect(
      (line.compareDocumentPosition(tree) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
      `the ${view}'s names line is not drawn over its tree`
    ).toBe(true);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error(`the ${view}'s names line drew no Retry`);

    await user.click(retry);
    await waitFor(
      () =>
        expect(
          container.querySelector(lineSelector),
          `the ${view}'s names line stayed once the names answered`
        ).toBeNull(),
      OWN_WORDS
    );
    expect(names.mock.calls.length, "the Retry did not ask the names again").toBe(2);
  } finally {
    names.mockRestore();
  }
}

test("under the Verification view, a failed names read draws the outline's names line over the view, and its Retry reads the names again", async () => {
  const results = spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never);
  try {
    await namesLineOverView("verification", "Verification view");
  } finally {
    results.mockRestore();
  }
});

test("under the Plan view, a failed names read draws the outline's names line over the view, and its Retry reads the names again", async () => {
  await namesLineOverView("plan", "Plan view");
});

function focusPlace(container: HTMLElement): string {
  const line = document.activeElement?.closest("[data-failed-read]");
  if (line != null) return onRetryOf(line.querySelector('[role="alert"]')?.textContent ?? "");
  return focusedRow(container) ?? "no row";
}

function onRetryOf(message: string): string {
  return `the Retry of the line "${message}"`;
}

test("a failed read's line stays drawn, busy, with the focus on its Retry while its read is out again, and goes once the read answers", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  asks.mockRejectedValueOnce(serverDown());
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    const { container } = view;
    const { line, retry } = await failedLines(container, 1, "asks");
    await waitFor(
      () =>
        expect(focusPlace(container), "the page did not open on the asks' Retry").toBe(
          onRetryOf(STATE_LINES.asks_unreadable)
        ),
      OWN_WORDS
    );
    await framesPass();
    const heldOut = async (run: string, reads: number) => {
      await waitFor(
        () => expect(asks.mock.calls.length, `the ${run} Retry did not read the asks`).toBe(reads),
        OWN_WORDS
      );
      expect(
        [container.querySelectorAll("[data-failed-read]").length, retry.isConnected],
        `the asks' line left the page while the ${run} Retry's read was out`
      ).toEqual([1, true]);
      await waitFor(
        () =>
          expect(
            retry.getAttribute("aria-busy"),
            `the Retry is not busy while the ${run} Retry's read is out`
          ).toBe("true"),
        OWN_WORDS
      );
      expect(
        focusPlace(container),
        `the focus left the Retry while the ${run} Retry's read was out`
      ).toBe(onRetryOf(STATE_LINES.asks_unreadable));
    };

    const failing = Promise.withResolvers<never>();
    asks.mockReturnValueOnce(failing.promise as never);
    const firstAlert = line.querySelector('[role="alert"]');
    await user.click(retry);
    await heldOut("first", 2);
    await act(async () => failing.reject(serverDown()));
    await waitFor(
      () =>
        expect(
          retry.getAttribute("aria-busy"),
          "the Retry is still busy once its read failed again"
        ).toBeNull(),
      OWN_WORDS
    );
    expect(
      [container.querySelectorAll("[data-failed-read]").length, retry.isConnected],
      "the asks' line left the page when their read failed again"
    ).toEqual([1, true]);
    expect(focusPlace(container), "the second failure took the focus off the Retry").toBe(
      onRetryOf(STATE_LINES.asks_unreadable)
    );
    expect(
      line.querySelector('[role="alert"]'),
      "the second failure left the first failure's alert standing, which says nothing again"
    ).not.toBe(firstAlert);

    const answering = Promise.withResolvers<never>();
    asks.mockReturnValueOnce(answering.promise as never);
    await user.click(retry);
    await heldOut("second", 3);
    await act(async () => answering.resolve([WAITING_QUESTION] as never));
    await failedLinesGone(container, "asks");
    expect(rowsFor(container, WAITING_QUESTION.id).length, "the question drew no row").toBe(1);
    await focusOnTabStopRow(container, "asks");
  } finally {
    asks.mockRestore();
    names.mockRestore();
  }
});

test("a read whose refresh failed while it holds its answer draws no line, and a page opened after that opens on the question", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  try {
    const body = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    await waitFor(
      () =>
        expect(focusPlace(body.view.container), "the page did not open on the question").toBe(
          WAITING_QUESTION.id
        ),
      OWN_WORDS
    );

    asks.mockRejectedValue(serverDown());
    await act(async () => {
      await body.client.invalidateQueries({ queryKey: ["asks", KEY] });
    });
    expect(body.client.getQueryState(["asks", KEY])?.status, "the asks' refresh did not fail").toBe(
      "error"
    );
    expect(
      body.view.container.querySelectorAll("[data-failed-read]").length,
      "the asks' refresh that failed drew a line, though the read holds its answer"
    ).toBe(0);
    expect(
      rowsFor(body.view.container, WAITING_QUESTION.id).length,
      "the asks' refresh that failed took the question's row away"
    ).toBe(1);

    const { container } = body.reopen();
    await waitFor(
      () =>
        expect(
          focusPlace(container),
          "the page opened after the asks' refresh failed did not open on the question"
        ).toBe(WAITING_QUESTION.id),
      OWN_WORDS
    );
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      WAITING_QUESTION.id
    );
    expect(
      container.querySelectorAll("[data-failed-read]").length,
      "the page opened after the asks' refresh failed drew a line, though the read holds its answer"
    ).toBe(0);
  } finally {
    asks.mockRestore();
    names.mockRestore();
  }
});

function failedLineSaying(container: HTMLElement, message: string): HTMLElement {
  const line = [...container.querySelectorAll<HTMLElement>("[data-failed-read]")].find(
    (each) => each.querySelector('[role="alert"]')?.textContent === message
  );
  if (line === undefined) throw new Error(`the page drew no line that says "${message}"`);
  return line;
}

test("a failed results read draws its line over the tree, and the page opens on the question that waits", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  const results = spyOn(api, "getIssueResults").mockRejectedValue(serverDown());
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY], issueResultsQuery(KEY).queryKey]
    );
    const { container } = view;
    const { inTree, line, overTree } = await failedLines(container, 1, "results");
    expect(line.querySelector('[role="alert"]')?.textContent).toBe(STATE_LINES.results_unreadable);
    expect({ inTree, overTree }, "the results' line is not drawn over the tree").toEqual({
      inTree: false,
      overTree: true,
    });
    await waitFor(
      () =>
        expect(
          focusPlace(container),
          "the page with the results' read failed did not open on the question that waits"
        ).toBe(WAITING_QUESTION.id),
      OWN_WORDS
    );
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      WAITING_QUESTION.id
    );
  } finally {
    asks.mockRestore();
    names.mockRestore();
    results.mockRestore();
  }
});

test("with the asks and the results reads failed, the page opens on the asks' Retry", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockRejectedValue(serverDown());
  const results = spyOn(api, "getIssueResults").mockRejectedValue(serverDown());
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY], issueResultsQuery(KEY).queryKey]
    );
    const { container } = view;
    await failedLines(container, 2, "asks and results");
    expect(
      [...container.querySelectorAll("[data-failed-read] [role='alert']")].map(
        (alert) => alert.textContent
      ),
      "the lines are not drawn in the order the reads are given"
    ).toEqual([STATE_LINES.results_unreadable, STATE_LINES.asks_unreadable]);
    await waitFor(
      () =>
        expect(focusPlace(container), "the page did not open on the asks' Retry").toBe(
          onRetryOf(STATE_LINES.asks_unreadable)
        ),
      OWN_WORDS
    );
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      onRetryOf(STATE_LINES.asks_unreadable)
    );
  } finally {
    asks.mockRestore();
    names.mockRestore();
    results.mockRestore();
  }
});

test("with the asks read failed, the page opens on a question that waits on the reader from the issue's own read, not on the asks' Retry", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockRejectedValue(serverDown());
  const issue: IssueDetails = {
    ...issueDetails(),
    artifacts: [],
    open_asks: [{ ...WAITING_QUESTION, last_reply: null, options: [] }],
  };
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      issue,
      [["asks", KEY]]
    );
    const { container } = view;
    const { line } = await failedLines(container, 1, "asks");
    expect(line.querySelector('[role="alert"]')?.textContent).toBe(STATE_LINES.asks_unreadable);
    await waitFor(
      () =>
        expect(
          focusPlace(container),
          "the page with the asks' read failed did not open on the question the issue's read holds"
        ).toBe(WAITING_QUESTION.id),
      OWN_WORDS
    );
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      WAITING_QUESTION.id
    );
  } finally {
    asks.mockRestore();
    names.mockRestore();
  }
});

test("a failed asks read that answers with a question that waits before its Retry's frame hands the opening on to the question, not to another failed read's Retry", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockRejectedValue(serverDown());
  const results = spyOn(api, "getIssueResults").mockRejectedValue(serverDown());
  const frames = framesByHand();
  try {
    const body = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY], issueResultsQuery(KEY).queryKey]
    );
    const { container } = body.view;
    await failedLines(container, 2, "asks and results");
    expect(
      focusPlace(container),
      "the page took a focus before the frame of the asks' Retry came"
    ).toBe("no row");

    asks.mockResolvedValue([WAITING_QUESTION] as never);
    await act(async () => {
      await body.client.refetchQueries({ queryKey: ["asks", KEY] });
    });
    await waitFor(
      () =>
        expect(
          [
            container.querySelectorAll("[data-failed-read]").length,
            rowsFor(container, WAITING_QUESTION.id).length,
          ],
          "the asks' answer did not take its line away and draw the question"
        ).toEqual([1, 1]),
      OWN_WORDS
    );
    await frames.run();
    await frames.run();
    expect(
      focusPlace(container),
      "the asks' line that left before its frame handed the opening on elsewhere than to the question that waits"
    ).toBe(WAITING_QUESTION.id);
  } finally {
    frames.restore();
    asks.mockRestore();
    names.mockRestore();
    results.mockRestore();
  }
});

test("a failed comments read opens the page on its Retry where no question waits on the reader", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const elsewhere = { ...WAITING_QUESTION, waiting_on_person: "bob" };
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([elsewhere] as never);
  const comments = spyOn(api, "listComments").mockRejectedValue(serverDown());
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      undefined,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    const { container } = view;
    const { line } = await failedLines(container, 1, "comments");
    expect(line.querySelector('[role="alert"]')?.textContent).toBe(STATE_LINES.comments_unreadable);
    await waitFor(
      () =>
        expect(
          rowsFor(container, elsewhere.id).length,
          "the question that waits on somebody else drew no row"
        ).toBe(1),
      OWN_WORDS
    );
    await waitFor(
      () =>
        expect(focusPlace(container), "the page did not open on the comments' Retry").toBe(
          onRetryOf(STATE_LINES.comments_unreadable)
        ),
      OWN_WORDS
    );
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      onRetryOf(STATE_LINES.comments_unreadable)
    );
  } finally {
    asks.mockRestore();
    comments.mockRestore();
    names.mockRestore();
  }
});

test("a failed names read's line stays drawn, with the focus on its Retry, while the failed asks read runs again", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  names.mockRejectedValueOnce(serverDown());
  const asks = spyOn(api, "listIssueAsks").mockRejectedValueOnce(serverDown());
  const out = Promise.withResolvers<never>();
  try {
    const body = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    const { container } = body.view;
    await failedLines(container, 2, "asks and names");
    await waitFor(
      () =>
        expect(focusPlace(container), "the page did not open on the asks' Retry").toBe(
          onRetryOf(STATE_LINES.asks_unreadable)
        ),
      OWN_WORDS
    );
    await framesPass();
    const line = failedLineSaying(container, STATE_LINES.names_unreadable);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error("the names' line drew no Retry");
    const alert = line.querySelector('[role="alert"]');
    await act(async () => retry.focus());
    expect(focusPlace(container), "the names' Retry took no focus").toBe(
      onRetryOf(STATE_LINES.names_unreadable)
    );

    asks.mockReturnValueOnce(out.promise as never);
    await act(async () => {
      void body.client.invalidateQueries({ queryKey: ["asks", KEY] });
    });
    await waitFor(
      () => expect(asks.mock.calls.length, "the asks read did not run again").toBe(2),
      OWN_WORDS
    );
    expect(
      body.client.getQueryState(["asks", KEY])?.status,
      "the asks read running again is not pending"
    ).toBe("pending");
    await framesPass();
    expect(line.isConnected, "the names' line left the page while the asks read ran again").toBe(
      true
    );
    expect(
      focusPlace(container),
      "the focus left the names' Retry while the asks read ran again"
    ).toBe(onRetryOf(STATE_LINES.names_unreadable));
    expect(
      line.querySelector('[role="alert"]'),
      "the names' alert was drawn again, which says a failure again that came only once"
    ).toBe(alert);
    expect(
      retry.getAttribute("aria-busy"),
      "the names' Retry reads busy while only the asks read runs"
    ).toBeNull();
    expect(names.mock.calls.length, "the names were read again while the asks read ran").toBe(1);
  } finally {
    await act(async () => out.resolve([] as never));
    asks.mockRestore();
    names.mockRestore();
  }
});

test("a failed names read's line stays drawn, with the focus on its Retry, while the names are read under the addresses a recovered read brought", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockRejectedValue(serverDown());
  const asks = spyOn(api, "listIssueAsks").mockRejectedValueOnce(serverDown());
  const asksOut = Promise.withResolvers<never>();
  const namesOut = Promise.withResolvers<never>();
  try {
    const body = renderAddressedBody(
      `/issues/${KEY}/conversation`,
      TWO_THREADS,
      StageSlot,
      undefined,
      [["asks", KEY]]
    );
    const { container } = body.view;
    await failedLines(container, 2, "asks and names");
    await waitFor(
      () =>
        expect(focusPlace(container), "the page did not open on the asks' Retry").toBe(
          onRetryOf(STATE_LINES.asks_unreadable)
        ),
      OWN_WORDS
    );
    await framesPass();
    const line = failedLineSaying(container, STATE_LINES.names_unreadable);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error("the names' line drew no Retry");
    const alert = line.querySelector('[role="alert"]');
    await act(async () => retry.focus());

    asks.mockReturnValueOnce(asksOut.promise as never);
    await act(async () => {
      void body.client.invalidateQueries({ queryKey: ["asks", KEY] });
    });
    await waitFor(
      () => expect(asks.mock.calls.length, "the asks read did not run again").toBe(2),
      OWN_WORDS
    );
    const namesBefore = names.mock.calls.length;
    names.mockReturnValue(namesOut.promise as never);
    const citing = {
      ...WAITING_QUESTION,
      question: "Which flag does dispatch://CORE-9 set?",
      waiting_on_person: "bob",
    };
    await act(async () => asksOut.resolve([citing] as never));
    await waitFor(
      () =>
        expect(
          names.mock.calls.length,
          "the names were not read again under the addresses the asks brought"
        ).toBeGreaterThan(namesBefore),
      OWN_WORDS
    );
    await framesPass();
    expect(
      line.isConnected,
      "the names' line left the page while the names were read under the new addresses"
    ).toBe(true);
    expect(
      focusPlace(container),
      "the focus left the names' Retry while the names were read under the new addresses"
    ).toBe(onRetryOf(STATE_LINES.names_unreadable));
    expect(
      line.querySelector('[role="alert"]'),
      "the names' alert was drawn again, which says a failure again that came only once"
    ).toBe(alert);
  } finally {
    await act(async () => namesOut.resolve({ targets: [] } as never));
    asks.mockRestore();
    names.mockRestore();
  }
});

test("a failed one more names read's line stays drawn, with the focus on its Retry, while it is read under the addresses a step's new words cite", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  const added = "dispatch://CORE-8";
  let words = `Hang the lanterns as ${cited} asks.`;
  let more: Promise<never> | undefined;
  const moreOut = Promise.withResolvers<never>();
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    if (!refs.includes(SPEC_BLOCK)) return (more ?? Promise.reject(serverDown())) as never;
    const text = { content: [{ text: words, type: "text" }], type: "paragraph" };
    return Promise.resolve({
      targets: [
        {
          gone: false,
          kind: "block",
          name: words,
          ref: SPEC_BLOCK,
          text_tree: { content: [text], type: "doc" },
        },
      ],
    }) as never;
  });
  try {
    const body = renderAddressedBody(`/issues/${KEY}/conversation`, [], StageSlot, issueDetails());
    const { container } = body.view;
    await failedLines(container, 1, "one more names");
    expect(
      names.mock.calls.map(([refs]) => refs),
      "the one more read did not name what the step's words cite"
    ).toContainEqual([cited]);
    await framesPass();
    const line = failedLineSaying(container, STATE_LINES.names_unreadable);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error("the names' line drew no Retry");
    const alert = line.querySelector('[role="alert"]');
    await act(async () => retry.focus());
    expect(focusPlace(container), "the names' Retry took no focus").toBe(
      onRetryOf(STATE_LINES.names_unreadable)
    );

    words = `Hang the lanterns as ${cited} and ${added} ask.`;
    more = moreOut.promise;
    await act(async () => {
      body.client.setQueryData(["comments", KEY], [readComment("head-c", 5)]);
    });
    await waitFor(
      () =>
        expect(
          names.mock.calls.map(([refs]) => refs),
          "the one more read was not read under the addresses the step's new words cite"
        ).toContainEqual([cited, added]),
      OWN_WORDS
    );
    await framesPass();
    expect(
      line.isConnected,
      "the names' line left the page while the one more read was read under the new addresses"
    ).toBe(true);
    expect(
      focusPlace(container),
      "the focus left the names' Retry while the one more read was read under the new addresses"
    ).toBe(onRetryOf(STATE_LINES.names_unreadable));
    expect(
      line.querySelector('[role="alert"]'),
      "the names' alert was drawn again, which says a failure again that came only once"
    ).toBe(alert);
    expect(
      retry.getAttribute("aria-busy"),
      "the names' Retry does not read busy while the one more read runs under the new addresses"
    ).toBe("true");
  } finally {
    await act(async () => moreOut.resolve({ targets: [] } as never));
    blocks.mockRestore();
    names.mockRestore();
  }
});

function stepNamed(words: string) {
  const text = { content: [{ text: words, type: "text" }], type: "paragraph" };
  return {
    targets: [
      {
        gone: false,
        kind: "block",
        name: words,
        ref: SPEC_BLOCK,
        text_tree: { content: [text], type: "doc" },
      },
    ],
  };
}

test("a failed one more names read's line stays drawn, with the focus on its Retry, while the batched read is out under the address a comment brought it", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  const batchedOut = Promise.withResolvers<never>();
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    if (!refs.includes(SPEC_BLOCK)) return Promise.reject(serverDown()) as never;
    if (refs.includes(cited)) return batchedOut.promise as never;
    return Promise.resolve(stepNamed(`Hang the lanterns as ${cited} asks.`)) as never;
  });
  try {
    const body = renderAddressedBody(`/issues/${KEY}/conversation`, [], StageSlot, issueDetails());
    const { container } = body.view;
    await failedLines(container, 1, "one more names");
    expect(
      names.mock.calls.map(([refs]) => refs),
      "the one more read did not name what the step's words cite"
    ).toContainEqual([cited]);
    await framesPass();
    const line = failedLineSaying(container, STATE_LINES.names_unreadable);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error("the names' line drew no Retry");
    const alert = line.querySelector('[role="alert"]');
    await act(async () => retry.focus());
    expect(focusPlace(container), "the names' Retry took no focus").toBe(
      onRetryOf(STATE_LINES.names_unreadable)
    );

    await act(async () => {
      body.client.setQueryData(
        ["comments", KEY],
        [{ ...readComment("head-c", 5), body: `Read ${cited} first.` }]
      );
    });
    await waitFor(
      () =>
        expect(
          names.mock.calls.some(([refs]) => refs.includes(SPEC_BLOCK) && refs.includes(cited)),
          "the batched read was not asked for the issue the comment cites"
        ).toBe(true),
      OWN_WORDS
    );
    await framesPass();
    expect(
      line.isConnected,
      "the names' line left the page while the batched read was out under the address the comment brought"
    ).toBe(true);
    expect(
      focusPlace(container),
      "the focus left the names' Retry while the batched read was out under the address the comment brought"
    ).toBe(onRetryOf(STATE_LINES.names_unreadable));
    expect(
      line.querySelector('[role="alert"]'),
      "the names' alert was drawn again, which says a failure again that came only once"
    ).toBe(alert);
    expect(
      retry.getAttribute("aria-busy"),
      "the names' Retry does not read busy while the batched read is out"
    ).toBe("true");
  } finally {
    await act(async () => batchedOut.resolve({ targets: [] } as never));
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("a failed one more names read's line stays drawn, with the focus on its Retry, while a comment cites its address as the failed asks read runs again", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    if (!refs.includes(SPEC_BLOCK)) return Promise.reject(serverDown()) as never;
    return Promise.resolve(stepNamed(`Hang the lanterns as ${cited} asks.`)) as never;
  });
  const asks = spyOn(api, "listIssueAsks").mockRejectedValueOnce(serverDown());
  const asksOut = Promise.withResolvers<never>();
  try {
    const body = renderAddressedBody(`/issues/${KEY}/conversation`, [], StageSlot, issueDetails(), [
      issueAsksQuery(KEY).queryKey,
    ]);
    const { container } = body.view;
    await failedLines(container, 2, "asks and one more names");
    expect(
      names.mock.calls.map(([refs]) => refs),
      "the one more read did not name what the step's words cite"
    ).toContainEqual([cited]);
    await framesPass();
    const line = failedLineSaying(container, STATE_LINES.names_unreadable);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error("the names' line drew no Retry");
    const alert = line.querySelector('[role="alert"]');
    await act(async () => retry.focus());
    expect(focusPlace(container), "the names' Retry took no focus").toBe(
      onRetryOf(STATE_LINES.names_unreadable)
    );

    asks.mockReturnValueOnce(asksOut.promise as never);
    await act(async () => {
      void body.client.invalidateQueries({ queryKey: issueAsksQuery(KEY).queryKey });
    });
    await waitFor(
      () => expect(asks.mock.calls.length, "the asks read did not run again").toBe(2),
      OWN_WORDS
    );
    const namesBefore = names.mock.calls.length;
    await act(async () => {
      body.client.setQueryData(
        ["comments", KEY],
        [{ ...readComment("head-c", 5), body: `Read ${cited} first.` }]
      );
    });
    await waitFor(
      () => expect(rowsFor(container, "head-c").length, "the comment was not drawn").toBe(1),
      OWN_WORDS
    );
    await framesPass();
    expect(
      line.isConnected,
      "the names' line left the page as a comment cited the address the one more read failed on"
    ).toBe(true);
    expect(
      focusPlace(container),
      "the focus left the names' Retry as a comment cited the address the one more read failed on"
    ).toBe(onRetryOf(STATE_LINES.names_unreadable));
    expect(
      line.querySelector('[role="alert"]'),
      "the names' alert was drawn again, which says a failure again that came only once"
    ).toBe(alert);
    expect(names.mock.calls.length, "the names were read while the asks read ran").toBe(
      namesBefore
    );
  } finally {
    await act(async () => asksOut.resolve([] as never));
    asks.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("a names line both names reads stand failed by keeps its alert and the focus on its Retry as one of them answers", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  let batchedFails = false;
  let moreAnswers = false;
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    if (!refs.includes(SPEC_BLOCK)) {
      return (
        moreAnswers ? Promise.resolve({ targets: [] }) : Promise.reject(serverDown())
      ) as never;
    }
    if (batchedFails) return Promise.reject(serverDown()) as never;
    return Promise.resolve(stepNamed(`Hang the lanterns as ${cited} asks.`)) as never;
  });
  try {
    const body = renderAddressedBody(`/issues/${KEY}/conversation`, [], StageSlot, issueDetails());
    const { container } = body.view;
    await failedLines(container, 1, "one more names");
    await framesPass();
    const line = failedLineSaying(container, STATE_LINES.names_unreadable);
    const retry = line.querySelector<HTMLElement>(FAILED_READ_RETRY);
    if (retry === null) throw new Error("the names' line drew no Retry");
    const firstAlert = line.querySelector('[role="alert"]');
    await act(async () => retry.focus());

    batchedFails = true;
    await act(async () => {
      body.client.setQueryData(["comments", KEY], [readComment("head-c", 5)]);
    });
    await waitFor(
      () =>
        expect(
          line.querySelector('[role="alert"]'),
          "the batched read's failure drew no alert of its own"
        ).not.toBe(firstAlert),
      OWN_WORDS
    );
    await framesPass();
    const alert = line.querySelector('[role="alert"]');

    moreAnswers = true;
    await act(async () => {
      void body.client.invalidateQueries({
        exact: true,
        queryKey: referenceTargetsQuery([cited]).queryKey,
      });
    });
    await waitFor(
      () =>
        expect(
          body.client.getQueryState(referenceTargetsQuery([cited]).queryKey)?.status,
          "the one more read did not answer"
        ).toBe("success"),
      OWN_WORDS
    );
    await framesPass();
    expect(
      line.isConnected,
      "the names' line left the page while the batched read stands failed"
    ).toBe(true);
    expect(
      focusPlace(container),
      "the focus left the names' Retry as the one more read answered"
    ).toBe(onRetryOf(STATE_LINES.names_unreadable));
    expect(
      line.querySelector('[role="alert"]'),
      "the names' alert was drawn again as the one more read answered, which says a failure again that came only once"
    ).toBe(alert);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

const VIEW_PRESETS: readonly Preset[] = PRESET_ORDER.filter(
  (preset) => VIEW_SLOTS[preset] !== undefined
);

const STAND_IN_VIEWS = Object.fromEntries(
  Object.entries(VIEW_SLOTS).map(([each, slot]) => [
    each,
    slot === undefined ? undefined : () => <div data-stand-in-view={each} />,
  ])
) as ViewSlots;

function renderStage(path: string, preset: Preset, filled: boolean, issue?: IssueDetails) {
  return renderAddressedBody(
    path,
    TWO_THREADS,
    (props) => (
      <StageSlot {...props} filled={{ ...SLOT_FILLED, [preset]: filled }} views={STAND_IN_VIEWS} />
    ),
    issue
  );
}

function standInViews(container: HTMLElement): (string | null)[] {
  return [...container.querySelectorAll("[data-stand-in-view]")].map((view) =>
    view.getAttribute("data-stand-in-view")
  );
}

test("under a view whose slot is not filled, an item's address beside the view's draws the body: it lands on the item's row, or says the issue holds none", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValue(noSuchComment());
  try {
    for (const preset of VIEW_PRESETS) {
      (document.activeElement as HTMLElement | null)?.blur();
      const held = renderStage(`${presetPath(KEY, preset)}?comment=reply-b`, preset, false);
      const { container } = held.view;
      await waitFor(() =>
        expect(
          focusedRow(container),
          `the item's address beside the ${preset} view drew ${container.querySelector("[data-issue-body]") === null ? "no" : "the"} body and left the focus on ${document.activeElement?.tagName}`
        ).toBe("reply-b")
      );
      expect(standInViews(container), `the ${preset} view was drawn beside the body`).toEqual([]);
      held.view.unmount();

      (document.activeElement as HTMLElement | null)?.blur();
      const gone = renderStage(`${presetPath(KEY, preset)}?comment=${GONE_COMMENT}`, preset, false);
      const heading = await waitFor(
        () => gone.view.getByRole("heading", { name: "Comment not found" }),
        {
          onTimeout: () =>
            new Error(
              `the address beside the ${preset} view of an item the issue holds none of drew no line saying so; ${gone.view.container.querySelector("[data-issue-body]") === null ? "no" : "the"} body, with the focus on ${document.activeElement?.tagName}`
            ),
        }
      );
      await waitFor(() =>
        expect(
          document.activeElement,
          `the line that names no item beside the ${preset} view does not hold the focus`
        ).toBe(heading)
      );
      gone.view.unmount();
    }
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("under a view whose slot is filled, an item's address beside the view's draws the view and no body", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    for (const preset of VIEW_PRESETS) {
      const body = renderStage(`${presetPath(KEY, preset)}?comment=reply-b`, preset, true);
      await nextFrame();
      await nextFrame();
      const { container } = body.view;
      expect(
        container.querySelector("[data-issue-body]"),
        `the stage drew the body in place of the filled ${preset} view`
      ).toBeNull();
      expect(
        focusedRow(container),
        `the outline's landing ran under the filled ${preset} view`
      ).toBeUndefined();
      expect(standInViews(container), `the stage drew no ${preset} view, or another`).toEqual([
        preset,
      ]);
      body.view.unmount();
    }
  } finally {
    names.mockRestore();
  }
});

const QUESTION_FOR_ANOTHER = {
  ...WAITING_QUESTION,
  created_at: "2026-11-05T03:00:00Z",
  id: "ask-for-bob",
  last_reply: null,
  options: [],
  waiting_on_person: "bob",
};

const SECOND_QUESTION_FOR_ANOTHER = {
  ...QUESTION_FOR_ANOTHER,
  created_at: "2026-11-05T03:30:00Z",
  id: "ask-for-carol",
  waiting_on_person: "carol",
};

const LAST_QUESTION_WAITS = {
  ...WAITING_QUESTION,
  created_at: "2026-11-05T04:00:00Z",
  last_reply: null,
  options: [],
};

const CONTROL_THAT_STAYS = "A control over every view";

const ANOTHER_CONTROL = "Another control over every view";

const CONTROL_OF_THE_VIEW = "A control of Dashboard";

const CHORD_VIEWS: ViewSlots = {
  ...STAND_IN_VIEWS,
  dashboard: () => <button type="button">{CONTROL_OF_THE_VIEW}</button>,
};

function ChordKeys(): ReactNode {
  useIssueKeymap(KEY);
  return (
    <>
      <button type="button">{CONTROL_THAT_STAYS}</button>
      <button type="button">{ANOTHER_CONTROL}</button>
    </>
  );
}

function renderChordStage(
  preset: Preset,
  {
    comments = TWO_THREADS,
    open_asks = [QUESTION_FOR_ANOTHER],
    unread = [],
  }: {
    readonly comments?: readonly Comment[];
    readonly open_asks?: IssueDetails["open_asks"];
    readonly unread?: readonly QueryKey[];
  } = {}
) {
  return renderAddressedBody(
    presetPath(KEY, preset),
    comments,
    (props) => (
      <>
        <ChordKeys />
        <StageSlot {...props} views={CHORD_VIEWS} />
      </>
    ),
    chordIssue(open_asks),
    unread
  );
}

function chordIssue(open_asks: IssueDetails["open_asks"]): IssueDetails {
  return { ...issueDetails(), artifacts: [], open_asks };
}

function controlNamed(view: RenderResult, name: string): HTMLElement {
  return view.getByRole("button", { name });
}

function focusControl(view: RenderResult, name: string): void {
  act(() => controlNamed(view, name).focus());
}

async function runEveryFrame(frames: HeldFrames): Promise<void> {
  for (let left = 60; frames.asked().length > 0; left -= 1) {
    if (left === 0) throw new Error("the page still asks for a frame after 60 frames");
    await waitInAct(0, frames.runNow);
  }
}

function chordPageWithCommentsOut({
  answer = async () => TWO_THREADS,
  open_asks = [QUESTION_FOR_ANOTHER],
  opensOn = "dashboard",
}: {
  readonly answer?: () => Promise<readonly Comment[]>;
  readonly open_asks?: IssueDetails["open_asks"];
  readonly opensOn?: Preset;
} = {}) {
  setViewport(1440);
  const user = userEvent.setup();
  const out = Promise.withResolvers<void>();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const comments = spyOn(api, "listComments").mockReturnValue(out.promise.then(answer) as never);
  const frames = framesByHand();
  const body = renderChordStage(opensOn, { open_asks, unread: [["comments", KEY]] });
  return {
    ...body,
    commentsAnswer: async () => {
      await act(async () => out.resolve());
      await waitFor(() =>
        expect(
          body.client.getQueryState(["comments", KEY])?.status,
          "the comments' read is still out"
        ).not.toBe("pending")
      );
      await runEveryFrame(frames);
    },
    press: async (keys: string) => {
      await user.keyboard(keys);
      await runEveryFrame(frames);
    },
    restore: () => {
      frames.restore();
      comments.mockRestore();
      names.mockRestore();
    },
    user,
  };
}

test.each<{
  answer?: () => Promise<readonly Comment[]>;
  ends: string;
  place: string;
  question?: "goes" | "waits";
}>([
  { ends: "on the first row once they answer", place: "head-a" },
  {
    ends: "on the first row once they answer, though the row it was on has gone",
    place: "head-a",
    question: "goes",
  },
  {
    ends: "on the question that waits once they answer",
    place: LAST_QUESTION_WAITS.id,
    question: "waits",
  },
  {
    answer: () => Promise.reject(serverDown()),
    ends: "on the Retry of the read that fails",
    place: onRetryOf(STATE_LINES.comments_unreadable),
  },
])(
  "t c pressed before the outline's reads answer puts the focus on the first row that is drawn, and $ends",
  async ({ answer, place, question }) => {
    const page = chordPageWithCommentsOut({
      answer,
      open_asks:
        question === "waits" ? [QUESTION_FOR_ANOTHER, LAST_QUESTION_WAITS] : [QUESTION_FOR_ANOTHER],
    });
    try {
      const { container } = page.view;
      focusControl(page.view, CONTROL_THAT_STAYS);
      await page.press("tc");
      expect(drawnRowIds(container), "a comment is drawn while its read is out").not.toContain(
        "head-a"
      );
      expect(focusPlace(container), "the focus is not on the first row that is drawn").toBe(
        QUESTION_FOR_ANOTHER.id
      );
      if (question === "goes") await act(async () => page.redraw(chordIssue([])));
      await page.commentsAnswer();
      expect(focusPlace(container), "t c left the focus elsewhere").toBe(place);
    } finally {
      page.restore();
    }
  }
);

function firstCommentByHand() {
  let scrolledTo = 0;
  let top = 0;
  const boxOf = HTMLElement.prototype.getBoundingClientRect;
  const box = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.dataset.nodeId === "head-a"
      ? new DOMRect(0, top - scrolledTo, 800, 40)
      : boxOf.call(this);
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  return {
    placeAboveTheScreen: () => {
      top = scrolledTo - 2000;
    },
    restore: () => {
      scrolled.mockRestore();
      box.mockRestore();
    },
    topOnScreen: () => top - scrolledTo,
  };
}

test("the first row that takes the focus from the row t c landed on comes on the screen", async () => {
  const page = chordPageWithCommentsOut();
  const first = firstCommentByHand();
  try {
    await page.press("tc");
    first.placeAboveTheScreen();
    await page.commentsAnswer();
    expect(focusPlace(page.view.container), "the first row did not take the focus").toBe("head-a");
    expect(first.topOnScreen(), "the focused row is above the screen").toBeGreaterThan(-1);
    expect(first.topOnScreen(), "the focused row is below the screen").toBeLessThan(
      window.innerHeight
    );
  } finally {
    first.restore();
    page.restore();
  }
});

test.each<{ acts: (user: UserEvent, view: RenderResult) => Promise<unknown>; does: string }>([
  {
    acts: () => act(async () => window.dispatchEvent(new Event("wheel"))),
    does: "turns the wheel",
  },
  { acts: (user, view) => user.click(view.container), does: "clicks beside the rows" },
  { acts: (user) => user.keyboard("{Shift}"), does: "presses a key" },
])(
  "a reader who $does after t c, before the outline's reads answer, keeps the focus and the place on the page",
  async ({ acts }) => {
    const page = chordPageWithCommentsOut();
    const first = firstCommentByHand();
    try {
      await page.press("tc");
      await acts(page.user, page.view);
      const kept = document.activeElement;
      first.placeAboveTheScreen();
      await page.commentsAnswer();
      expect(drawnRowIds(page.view.container)[0], "the first row is not a comment").toBe("head-a");
      expect(document.activeElement, "the answers moved the focus").toBe(kept);
      expect(first.topOnScreen(), "the answers moved the page").toBe(-2000);
    } finally {
      first.restore();
      page.restore();
    }
  }
);

test.each(
  [
    { from: "a control that stays", on: CONTROL_THAT_STAYS },
    { from: "a control that goes with its view", on: CONTROL_OF_THE_VIEW },
    { from: "the page's body", on: undefined },
  ].flatMap((pressed) => [
    { ...pressed, key: "j", place: SECOND_QUESTION_FOR_ANOTHER.id, row: "second" },
    { ...pressed, key: "k", place: QUESTION_FOR_ANOTHER.id, row: "first" },
    { ...pressed, key: "{Shift}", place: QUESTION_FOR_ANOTHER.id, row: "first" },
  ])
)(
  "$key after t c pressed on $from, before the outline's reads answer, leaves the focus on the $row row that was drawn",
  async ({ key, on, place }) => {
    const page = chordPageWithCommentsOut({
      open_asks: [QUESTION_FOR_ANOTHER, SECOND_QUESTION_FOR_ANOTHER],
    });
    try {
      const { container } = page.view;
      if (on !== undefined) focusControl(page.view, on);
      await page.press("tc");
      expect(drawnRowIds(container), "the outline does not draw the two questions alone").toEqual([
        QUESTION_FOR_ANOTHER.id,
        SECOND_QUESTION_FOR_ANOTHER.id,
      ]);
      await page.press(key);
      expect(focusPlace(container), "the key did not act from the first row").toBe(place);
      await page.commentsAnswer();
      expect(drawnRowIds(container)[0], "the first row is not a comment").toBe("head-a");
      expect(focusPlace(container), "the answers took the focus from the reader's row").toBe(place);
    } finally {
      page.restore();
    }
  }
);

test.each<{ keys: string; opensOn: Preset }>([
  { keys: "ts", opensOn: "spec" },
  { keys: "tk", opensOn: "verification" },
  { keys: "tp", opensOn: "plan" },
  { keys: "te", opensOn: "plan" },
  { keys: "td", opensOn: "decisions" },
])(
  "$keys pressed on its own view puts the focus on the first row that is drawn, then on the question that waits",
  async ({ keys, opensOn }) => {
    const page = chordPageWithCommentsOut({
      open_asks: [QUESTION_FOR_ANOTHER, LAST_QUESTION_WAITS],
      opensOn,
    });
    try {
      const { container } = page.view;
      expect(standInViews(container), "the page does not open on the chord's view").toEqual([
        opensOn,
      ]);
      await page.press(keys);
      expect(focusPlace(container), "the focus is not on the first row that is drawn").toBe(
        QUESTION_FOR_ANOTHER.id
      );
      await page.commentsAnswer();
      expect(focusPlace(container), "the chord left the focus elsewhere than on the question").toBe(
        LAST_QUESTION_WAITS.id
      );
    } finally {
      page.restore();
    }
  }
);

test("t c after t c and t w goes to the question that waits, not back to the row that was first before the reads answered", async () => {
  const page = chordPageWithCommentsOut({
    open_asks: [QUESTION_FOR_ANOTHER, LAST_QUESTION_WAITS],
  });
  try {
    const { container } = page.view;
    await page.press("tc");
    expect(focusPlace(container), "the focus is not on the first row that is drawn").toBe(
      QUESTION_FOR_ANOTHER.id
    );
    await page.press("tw");
    await page.commentsAnswer();
    await page.press("tc");
    expect(drawnRowIds(container)[0], "the first row is not a comment").toBe("head-a");
    expect(focusPlace(container), "t c went back to a row that the reader never acted on").toBe(
      LAST_QUESTION_WAITS.id
    );
  } finally {
    page.restore();
  }
});

test("t c pressed on a control that stays leaves the focus there until a row is drawn", async () => {
  const page = chordPageWithCommentsOut({ open_asks: [] });
  try {
    const { container } = page.view;
    focusControl(page.view, CONTROL_THAT_STAYS);
    await page.press("tc");
    expect(drawnRowIds(container), "a row is drawn while the comments' read is out").toEqual([]);
    expect(document.activeElement, "the control lost the focus").toBe(
      controlNamed(page.view, CONTROL_THAT_STAYS)
    );
    await page.commentsAnswer();
    expect(focusPlace(container), "the first row did not take the focus").toBe("head-a");
  } finally {
    page.restore();
  }
});

test.each<{
  from: string;
  opensOn: Preset;
  press: (view: RenderResult, user: UserEvent) => Promise<void>;
}>([
  {
    from: "the page's body",
    opensOn: "dashboard",
    press: (_, user) => user.keyboard("tc"),
  },
  {
    from: "a control that stays",
    opensOn: "dashboard",
    press: async (view, user) => {
      focusControl(view, CONTROL_THAT_STAYS);
      await user.keyboard("tc");
    },
  },
  {
    from: "a control that stays, twice before the outline is drawn,",
    opensOn: "dashboard",
    press: async (view, user) => {
      focusControl(view, CONTROL_THAT_STAYS);
      await user.keyboard("tctc");
    },
  },
  {
    from: "a control that goes with its view",
    opensOn: "dashboard",
    press: async (view, user) => {
      focusControl(view, CONTROL_OF_THE_VIEW);
      await user.keyboard("tc");
    },
  },
  {
    from: "the outline that t w puts away",
    opensOn: "conversation",
    press: async ({ container }, user) => {
      await user.keyboard("tw");
      expect(
        container.querySelector('[hidden] [role="tree"]'),
        "t w left no outline put away in the page"
      ).not.toBeNull();
      await user.keyboard("tc");
    },
  },
])(
  "t c pressed on $from puts the focus on the question that waits, not on the first row",
  async ({ opensOn, press }) => {
    setViewport(1440);
    const user = userEvent.setup();
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const frames = framesByHand();
    const stopHolding = holdFrameWaits(() => 0);
    try {
      const { client, view } = renderChordStage(opensOn);
      await act(async () => {
        client.setQueryData(
          ["asks", KEY],
          [{ ...WAITING_QUESTION, created_at: "2026-11-05T02:00:00Z" }]
        );
      });
      await runEveryFrame(frames);
      await press(view, user);
      await runEveryFrame(frames);
      expect(drawnRowIds(view.container)[0], "the first row is not a comment").toBe("head-a");
      expect(focusPlace(view.container), "t c left the focus elsewhere than on the question").toBe(
        WAITING_QUESTION.id
      );
    } finally {
      stopHolding();
      frames.restore();
      names.mockRestore();
    }
  }
);

test.each([
  { does: "presses another control", keeps: ANOTHER_CONTROL, presses: [ANOTHER_CONTROL] },
  {
    does: "presses another control, and then the first again",
    keeps: CONTROL_THAT_STAYS,
    presses: [ANOTHER_CONTROL, CONTROL_THAT_STAYS],
  },
])(
  "a reader who $does after t c, before the outline's reads answer, keeps the focus there",
  async ({ keeps, presses }) => {
    const page = chordPageWithCommentsOut();
    try {
      focusControl(page.view, CONTROL_THAT_STAYS);
      await page.press("tc");
      for (const name of presses) await page.user.click(controlNamed(page.view, name));
      await page.commentsAnswer();
      expect(drawnRowIds(page.view.container)[0], "the first row is not a comment").toBe("head-a");
      expect(document.activeElement, "the reader's control lost the focus").toBe(
        controlNamed(page.view, keeps)
      );
    } finally {
      page.restore();
    }
  }
);

test("t c pressed on a control that stays leaves the focus there while the outline has no rows", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const frames = framesByHand();
  try {
    const { view } = renderChordStage("dashboard", { comments: [], open_asks: [] });
    focusControl(view, CONTROL_THAT_STAYS);
    await user.keyboard("tc");
    await runEveryFrame(frames);
    expect(view.container.textContent, "the outline does not say that it is empty").toContain(
      EMPTY_STATE_LINES.conversation
    );
    expect(document.activeElement, "the control lost the focus").toBe(
      controlNamed(view, CONTROL_THAT_STAYS)
    );
  } finally {
    frames.restore();
    names.mockRestore();
  }
});

test("Conversation opened without t c leaves the focus on a control that stays, though t c was pressed there before", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const frames = framesByHand();
  try {
    const { follow, view } = renderChordStage("dashboard");
    focusControl(view, CONTROL_THAT_STAYS);
    await user.keyboard("tc{Shift}");
    await runEveryFrame(frames);
    for (const preset of ["dashboard", "conversation"] as const) {
      await follow(presetPath(KEY, preset));
      await runEveryFrame(frames);
    }
    expect(drawnRowIds(view.container)[0], "the outline draws no rows").toBe("head-a");
    expect(document.activeElement, "the outline took the focus from the control").toBe(
      controlNamed(view, CONTROL_THAT_STAYS)
    );
  } finally {
    frames.restore();
    names.mockRestore();
  }
});

test.each<{ from: string; takes: (view: RenderResult) => HTMLElement }>([
  {
    from: "a control that stays",
    takes: (view) => controlNamed(view, CONTROL_THAT_STAYS),
  },
  { from: "what holds the outline", takes: (view) => view.container },
])(
  "t c pressed on $from goes back to the reader's row of an outline that stands",
  async ({ takes }) => {
    setViewport(1440);
    const user = userEvent.setup();
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const frames = framesByHand();
    try {
      const { view } = renderChordStage("conversation");
      const { container } = view;
      container.tabIndex = -1;
      await runEveryFrame(frames);
      expect(focusedRow(container), "the outline did not open on its first row").toBe("head-a");
      await act(async () => rowsFor(container, "head-b")[0]?.focus());
      await act(async () => takes(view).focus());
      await user.keyboard("tc");
      await runEveryFrame(frames);
      expect(focusedRow(container), "t c left the reader's row").toBe("head-b");
    } finally {
      frames.restore();
      names.mockRestore();
    }
  }
);

test("a block or the children an address names that the tree holds none of draw a line saying so, with the focus on it", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    for (const [path, heading, line] of [
      [
        `/issues/${KEY}#b-no-such-block`,
        "No row for this block",
        `That link names no row of ${KEY}'s outline.`,
      ],
      [
        buildIssuePath({ key: KEY, kind: "children" }),
        "No child issues",
        `That link names the child issues of ${KEY}, which has none.`,
      ],
    ] as const) {
      (document.activeElement as HTMLElement | null)?.blur();
      const body = renderAddressedBody(path, TWO_THREADS);
      const title = await waitFor(() => body.view.getByRole("heading", { name: heading }), {
        onTimeout: () =>
          new Error(
            `${path} drew no "${heading}" line; ${body.view.queryByRole("tree") === null ? "no" : "an"} outline, with the focus on ${document.activeElement?.tagName}`
          ),
      });
      await waitFor(() =>
        expect(document.activeElement, `${path}'s line does not hold the focus`).toBe(title)
      );
      expect(title.parentElement?.textContent).toContain(line);
      expect(body.view.queryByRole("tree"), `${path} drew the outline beside its line`).toBeNull();
      body.view.unmount();
    }
  } finally {
    names.mockRestore();
  }
});

test("the line that the issue has no children stays drawn, with the focus on it, while a document added to the issue has its blocks read", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const blocksOut = Promise.withResolvers<never[]>();
  const blocks = spyOn(api, "getArtifactBlocks").mockReturnValue(blocksOut.promise as never);
  try {
    const body = renderAddressedBody(buildIssuePath({ key: KEY, kind: "children" }), TWO_THREADS);
    const heading = await waitFor(() =>
      body.view.getByRole("heading", { name: "No child issues" })
    );
    await waitFor(() =>
      expect(document.activeElement, "the children's line does not hold the focus").toBe(heading)
    );

    body.redraw(issueDetails());
    await waitFor(() =>
      expect(blocks, "the added documents' blocks were never read").toHaveBeenCalled()
    );
    await nextFrame();
    expect(
      heading.isConnected,
      "the children's line left the page while the added documents' blocks were read"
    ).toBe(true);
    expect(
      document.activeElement,
      "the focus left the children's line while the added documents' blocks were read"
    ).toBe(heading);

    await act(async () => blocksOut.resolve([]));
    await nextFrame();
    expect(
      heading.isConnected,
      "the children's line was drawn anew once the added documents' blocks answered"
    ).toBe(true);
    expect(document.activeElement, "the focus left the children's line").toBe(heading);
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

const GONE_ASK = "3c0d5a2e-7f41-4b8e-9d26-1e6a4f0b8c55";
const GONE_MESSAGE = "9a4e6c1b-2d73-4f58-b0e9-6c3a1d7f2e84";

test("a comment the address landed on that leaves the tree leaves the outline drawn, and no line says it is not found", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValue(noSuchComment());
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: "reply-b", key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const { container } = body.view;
    await waitFor(() => expect(focusedRow(container)).toBe("reply-b"));

    await act(async () => {
      body.client.setQueryData(
        ["comments", KEY],
        TWO_THREADS.filter((comment) => comment.id !== "reply-b")
      );
    });
    await waitFor(() => expect(rowsFor(container, "reply-b")).toEqual([]));
    await waitInAct(50);
    expect(
      body.view.queryByRole("heading", { name: "Comment not found" }),
      "the comment that left the tree replaced the outline with the line that names no comment"
    ).toBeNull();
    expect(rowsFor(container, "head-b"), "the outline left the page").not.toEqual([]);
    expect(
      read,
      "the comment the tree held was read as an item it may not hold"
    ).not.toHaveBeenCalled();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

const THREE_COMMENTS: readonly Comment[] = [
  readComment("first", 1),
  readComment("second", 2),
  readComment("third", 3),
];
async function dropFocusedComment(
  focus: string,
  dropped: string,
  then?: (user: UserEvent, client: QueryClient) => Promise<void>
): Promise<{ readonly container: HTMLElement; readonly unmount: () => void }> {
  const user = userEvent.setup();
  const body = renderAddressedBody(`/issues/${KEY}`, THREE_COMMENTS);
  const { container } = body.view;
  await waitFor(() => expect(focusedRow(container)).toBe("first"));
  await user.keyboard(focus);
  await waitFor(() => expect(focusedRow(container)).toBe(dropped));
  await then?.(user, body.client);

  await act(async () => {
    body.client.setQueryData(
      ["comments", KEY],
      THREE_COMMENTS.filter((comment) => comment.id !== dropped)
    );
  });
  await waitFor(() => expect(rowsFor(container, dropped)).toEqual([]));
  return { container, unmount: body.view.unmount };
}

async function expectReadersPlace(container: HTMLElement, id: string): Promise<void> {
  const row = rowsFor(container, id)[0];
  expect(row?.tabIndex, `the tree's tab stop is not on ${id}'s row, which holds the focus`).toBe(0);
  await waitFor(() =>
    expect(
      row?.querySelector("[data-node-body]"),
      `${id}'s row holds the focus and draws no body`
    ).not.toBeNull()
  );
}

async function expectDropLeavesBody(
  when: string,
  readerAct?: (user: UserEvent, client: QueryClient) => Promise<void>
): Promise<void> {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const scrolls = [
    spyOn(window, "scrollBy").mockImplementation(() => {}),
    spyOn(window, "scrollTo").mockImplementation(() => {}),
    spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {}),
  ];
  try {
    let scrolledTo = Number.NaN;
    const { unmount } = await dropFocusedComment("j", "second", async (user, client) => {
      await readerAct?.(user, client);
      for (const spy of scrolls) spy.mockClear();
      scrolledTo = window.scrollY;
    });
    await nextFrame();
    expect(
      document.body,
      `a read that dropped the focused row ${when} took the focus off the page's body`
    ).toHaveFocus();
    expect(window.scrollY, `a read that dropped the focused row ${when} scrolled the page`).toBe(
      scrolledTo
    );
    expect(
      scrolls.map((spy) => spy.mock.calls.length),
      `a read that dropped the focused row ${when} scrolled the page or a box`
    ).toEqual([0, 0, 0]);
    unmount();
  } finally {
    names.mockRestore();
    for (const spy of scrolls) spy.mockRestore();
  }
}

test.each([
  ["with no act of the reader's since", undefined],
  [
    "after a key of the reader's that draws nothing (Shift)",
    (user: UserEvent) => user.keyboard("{Shift}"),
  ],
  [
    "after a touch of the reader's that draws nothing (a pointerdown alone)",
    async (user: UserEvent) => {
      const row = rowsFor(document.body, "second")[0];
      if (row === undefined) throw new Error("the focused comment's row is not drawn");
      await user.pointer({ keys: "[TouchA>]", target: row });
    },
  ],
] as const)(
  "a read that drops the focused row %s leaves the focus on the page's body and scrolls nothing",
  async (when, readerAct) => {
    await expectDropLeavesBody(when, readerAct);
  }
);

test("a read that drops the focused row after a pin of another issue landed leaves the focus on the page's body and scrolls nothing", async () => {
  const states = spyOn(api, "getMyState").mockResolvedValue({});
  const pinned = spyOn(api, "putIssueState").mockResolvedValue({
    dismissed: [],
    last_read_seq: 0,
    pinned: false,
    seq: 1,
  });
  try {
    await expectDropLeavesBody("after a pin of another issue landed", async (_user, client) => {
      const landed = Promise.withResolvers<void>();
      const heard = writesOf(client).onOutcome((outcome) => {
        if (outcome.kind === "landed") landed.resolve();
      });
      try {
        await act(async () => {
          writePin(client, "OTHER-9", { id: "ask:other-1", op: "pin" });
          await landed.promise;
        });
      } finally {
        heard();
      }
      expect(pinned, "the pin of the other issue was not written").toHaveBeenCalled();
    });
  } finally {
    states.mockRestore();
    pinned.mockRestore();
  }
});

test("a press on the fold control over the focused row, the tree's last, drops the focused row and hands the focus to the row before it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderAddressedBody(`/issues/${KEY}`, TWO_THREADS);
    const { container } = body.view;
    await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
    await user.keyboard("{End}");
    await waitFor(() => expect(focusedRow(container)).toBe("head-b"));
    await user.keyboard("{ArrowRight}");
    await waitFor(() => expect(rowsFor(container, "reply-b")).toHaveLength(1));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(container)).toBe("reply-b"));
    const fold =
      rowsFor(container, "head-b")[0]?.querySelector<HTMLElement>("button[data-node-bullet]") ??
      null;
    if (fold === null) throw new Error("the last thread draws no fold control");

    await user.click(fold);
    await waitFor(() => expect(rowsFor(container, "reply-b")).toEqual([]));
    expect(
      focusedRow(container),
      "a press that folded away the focused row, the tree's last, left the focus on no row of the tree, or not on the row before it"
    ).toBe("head-b");
    await expectReadersPlace(container, "head-b");
    body.view.unmount();
  } finally {
    names.mockRestore();
  }
});

test("the cycle key that drops the focused row from the view hands the focus to the nearest row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderTree(twoBranchesTree());
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("zz");
  await waitFor(() => expect(rowsFor(view.container, "reply-2")).toHaveLength(1));
  await user.keyboard("{End}");
  await waitFor(() => expect(focusedRow(view.container)).toBe("reply-2"));

  await user.keyboard("z");
  await waitFor(() => expect(rowsFor(view.container, "reply-2")).toEqual([]));
  expect(
    focusedRow(view.container),
    "the cycle key that folded away the focused row left the focus on no row of the tree, or not on the last row"
  ).toBe("comment-2");
  view.unmount();
});

test("an address followed that drops the focused row, the words filter turned off, hands the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderAddressedBody(`/issues/${KEY}?q=reply-b`, TWO_THREADS);
    const { container } = body.view;
    await waitFor(() => expect(focusedRow(container)).toBe("head-b"));
    await user.keyboard("j");
    await waitFor(() => expect(focusedRow(container)).toBe("reply-b"));

    await body.follow(`/issues/${KEY}`);
    await waitFor(() => expect(rowsFor(container, "reply-b")).toEqual([]));
    expect(
      focusedRow(container),
      "an address followed that dropped the focused row left the focus on no row of the tree, or not on the row now in its place"
    ).toBe("head-b");
    await expectReadersPlace(container, "head-b");
    body.view.unmount();
  } finally {
    names.mockRestore();
  }
});

test("a read that drops the focused row a write of the reader's landed on hands the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const comment = (id: string, text: string) =>
    node({ author: { id: "alice", kind: "user" }, id, text, type: "comment" });
  const first = comment("comment-1", "The first words.");
  const edited = comment("comment-2", "The words the reader edits.");
  const last = comment("comment-3", "The last words.");
  const issue = (children: TreeNode[]) => node({ children, id: KEY, type: "issue" });
  const tree = renderPageTree(issue([first, edited, last]));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  await user.keyboard("{Shift}");

  await tree.land("comment-2", "self");
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
  await act(async () => tree.redraw(issue([first, edited, last])));
  await act(async () => tree.redraw(issue([first, last])));
  expect(rowsFor(container, "comment-2"), "the read did not drop the edited comment").toEqual([]);
  expect(
    focusedRow(container),
    "a read that dropped the row a write of the reader's landed on left the focus on no row of the tree, or not on the next row"
  ).toBe("comment-3");
});

test.each([
  [
    "with no read between",
    false,
    "Keep that dropped the decision's row left the focus on no row of the tree, or not on the row now in its place",
  ],
  [
    "after another session's read",
    true,
    "Keep's own read, after another session's, left the focus on no row of the tree, or not on the row now in its place",
  ],
] as const)(
  "Keep on a decision only the frontier unfolded drops its row %s and hands the focus to the row now in its place",
  async (_when, readBetween, lost) => {
    setViewport(1440);
    const user = userEvent.setup();
    const kept = spyOn(api, "keepDecision").mockResolvedValue({
      ...decision,
      waiting_review: false,
    } as never);
    const reply = node({
      author: { id: "bob", kind: "user" },
      id: "comment-9",
      text: "A reply of bob's under the decision.",
      type: "comment",
    });
    const issue = (waiting: boolean, replies: TreeNode[] = []) =>
      node({
        children: [
          node({
            children: [
              node({
                children: replies,
                held: replies.length,
                id: "spec#b-d1",
                reference: decision.ref,
                type: "decision",
                waiting,
              }),
            ],
            held: 1 + replies.length,
            id: "ask-1",
            text: "Which flag?",
            type: "ask",
          }),
        ],
        id: KEY,
        type: "issue",
      });
    const view = renderTree(issue(true), {
      artifacts: [specDocument],
      decisions: decisionsRead([decision]),
    });
    try {
      await waitFor(() => expect(focusedRow(view.container)).toBe("ask-1"));
      await user.keyboard("j");
      await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-d1"));
      await view.findByRole("button", { name: "Keep" });

      await user.keyboard("{Shift>}K{/Shift}");
      await waitFor(() => expect(view.queryByRole("button", { name: "Keep" })).toBeNull());
      if (readBetween) {
        await act(async () => view.reread(issue(true, [reply])));
        expect(
          focusedRow(view.container),
          "another session's read that drew the decision as it was took the focus off its row"
        ).toBe("spec#b-d1");
      }
      await act(async () => view.reread(issue(false, readBetween ? [reply] : [])));
      expect(
        rowsFor(view.container, "spec#b-d1"),
        "the question's branch did not fold over the kept decision"
      ).toEqual([]);
      expect(focusedRow(view.container), lost).toBe("ask-1");
      await expectReadersPlace(view.container, "ask-1");
      view.unmount();
    } finally {
      kept.mockRestore();
    }
  }
);

test("a read that drops the focused row being edited ends the editing and leaves the focus on the page's body, and a Tab out of the tree lets go of the row the reader comes back to", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const last = node({ id: "comment-2", text: "The last words.", type: "comment" });
  const { view } = await caretInStatement(user, [last]);
  const { control } = controlOutside();
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  await act(async () => view.reread(node({ children: [first, last], id: KEY, type: "issue" })));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await waitFor(() =>
    expect(view.edited.at(-1), "the editing of the row the read dropped went on").toBeUndefined()
  );
  expect(
    document.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`),
    "the editor's box is still drawn"
  ).toBeNull();
  await nextFrame();
  expect(
    document.activeElement === document.body,
    "a read that dropped the row being edited, with no act of the reader's since, took the focus off the page's body"
  ).toBe(true);
  expect(
    view.focusedNode(),
    "the panel still holds the facts of the row the read dropped"
  ).toBeUndefined();

  await user.tab();
  expect(focusedRow(view.container), "Tab did not come back to the tree's first row").toBe(
    "comment-1"
  );
  await user.tab();
  expect(document.activeElement, "Tab did not leave the outline").toBe(control);
  const row = rowsFor(view.container, "comment-1")[0];
  if (row === undefined) throw new Error("the first comment's row is not drawn");
  await waitFor(() =>
    expect(rowLetGo(row), "the row Tab left kept its body or its focused look").toBe(true)
  );
  expect(view.focusedNode(), "the panel still holds the facts of the row Tab left").toBeUndefined();
});

test("a read that drops the row being edited ends the editing with the focus in Details, and leaves the focus there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const card = cardInDetails();

  await user.click(card);
  await waitInAct(0);
  expect(view.edited.at(-1), "a press in Details ended the editing").toBe("artifact-spec");
  await dropStatement(view);
  await waitFor(() =>
    expect(
      view.edited.at(-1),
      "the editing of the row the read dropped went on with the focus in Details"
    ).toBeUndefined()
  );
  await nextFrame();
  expect(document.activeElement === card, "the focus left Details").toBe(true);
});

async function dropStatement(view: {
  readonly container: HTMLElement;
  readonly reread: (next: TreeNode) => void;
}): Promise<void> {
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const statement = node({
    id: "spec#b-r1",
    text: "A statement of the spec.",
    type: "requirement",
  });
  const arrived = node({ id: "comment-3", text: "A comment that arrived.", type: "comment" });
  await act(async () =>
    view.reread(node({ children: [first, statement, arrived], id: KEY, type: "issue" }))
  );
  await act(async () => view.reread(node({ children: [first, arrived], id: KEY, type: "issue" })));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
}

async function caretInLiveStatement(
  user: UserEvent,
  blocks: readonly LiveBlock[] = liveBlocks(),
  room: LiveRoom = liveRoom()
) {
  const { editable, view } = await enterStatement(user, (handlers) => (
    <LiveEditor blocks={blocks} handlers={handlers} room={room} />
  ));
  await waitFor(
    () =>
      expect(
        document.activeElement === editable && caretBlock() === "r1",
        "Enter did not put the caret in the statement"
      ).toBe(true),
    { timeout: 10_000 }
  );
  const { view: editor } = await madeEditor(room, "the row's editor was never made");
  return { editable, editor, room, view };
}

function statementRead(words?: string, tree?: DisplayTree): TreeNode {
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const arrived = node({ id: "comment-3", text: "A comment that arrived.", type: "comment" });
  const statement =
    words === undefined
      ? []
      : [
          node({
            id: "spec#b-r1",
            text: words,
            ...(tree === undefined ? {} : { tree }),
            type: "requirement",
          }),
        ];
  return node({ children: [first, ...statement, arrived], id: KEY, type: "issue" });
}

function collaboratorEdits(
  room: LiveRoom,
  from: number,
  length: number,
  words: string,
  path: readonly number[] = [1]
): void {
  act(() => {
    room.server.transact(() => {
      let edited: Y.XmlFragment | Y.XmlText | undefined = room.server.getXmlFragment("prosemirror");
      for (const index of path) {
        edited = edited instanceof Y.XmlFragment ? edited.get(index) : undefined;
      }
      const text = edited instanceof Y.XmlElement ? edited.get(0) : undefined;
      if (!(text instanceof Y.XmlText)) {
        throw new Error(`the room's block at ${path.join(".")} holds no words`);
      }
      text.delete(from, length);
      text.insert(from, words);
    });
  });
}

async function expectEditingEndedOnBody(
  view: { readonly edited: readonly (string | undefined)[] },
  when: string
): Promise<void> {
  await waitFor(() =>
    expect(view.edited.at(-1), "the editing of the row the read dropped went on").toBeUndefined()
  );
  await nextFrame();
  expect(
    document.body,
    `a read that dropped the row being edited ${when} took the focus off the page's body`
  ).toHaveFocus();
}

test.each([
  ["a paragraph", paragraph("r1", "A statement of the spec.")],
  ["a heading", heading("r1", 2, "A statement of the spec.")],
] as const)(
  "the reader's edit that takes the focused row, %s, out of their filter by words hands the focus to the row now in its place once a read drops the row",
  async (_kind, statement) => {
    setViewport(1440);
    const user = userEvent.setup();
    const { editable, editor, view } = await caretInLiveStatement(user, liveBlocks(statement));
    const before = blocksOf(editor);
    const words = wordsOf(editable, "r1");
    await select(words, 2, words, 11);
    typeInEditor(editor, "rule");
    expect(blocksOf(editor), "the reader's edit did not go in").toEqual(
      withWords(before, "r1", "A rule of the spec.")
    );

    await dropStatement(view);
    await waitFor(() =>
      expect(view.edited.at(-1), "the editing of the row the read dropped went on").toBeUndefined()
    );
    expect(
      focusedRow(view.container),
      "a read that dropped the row the reader's edit took out of their filter left the focus on no row of the tree, or not on the row now in its place"
    ).toBe("comment-3");
    await expectReadersPlace(view.container, "comment-3");
  }
);

test("the reader's two edits, a read of the first between them, then the read that drops the row hand the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  act(() => {
    const { doc, selection } = editor.state;
    editor.dispatch(
      editor.state.tr.setSelection(TextSelection.create(doc, selection.from, selection.from + 9))
    );
  });
  typeInEditor(editor, "rule");
  expect(blocksOf(editor), "the reader's edits did not go in").toEqual(
    withWords(before, "r1", "A new rule of the spec.")
  );

  await act(async () => view.reread(statementRead("A new statement of the spec.")));
  expect(
    rowsFor(view.container, "spec#b-r1"),
    "the read of the first edit dropped the row"
  ).toHaveLength(1);
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await waitFor(() =>
    expect(view.edited.at(-1), "the editing of the row the read dropped went on").toBeUndefined()
  );
  expect(
    focusedRow(view.container),
    "the read that dropped the row after a read of the reader's first edit left the focus on no row of the tree, or not on the row now in its place"
  ).toBe("comment-3");
  await expectReadersPlace(view.container, "comment-3");
});

test("a collaborator's edit of the focused row being edited, then a read that drops the row, leaves the focus on the page's body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  collaboratorEdits(room, 2, 9, "rule");
  expect(blocksOf(editor), "the collaborator's edit did not apply").toEqual(
    withWords(before, "r1", "A rule of the spec.")
  );

  await dropStatement(view);
  await expectEditingEndedOnBody(view, "after a collaborator's edit");
});

test("the heading id the editor writes after a collaborator's edit notes nothing, and a read that then drops the row being edited leaves the focus on the page's body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editor, room, view } = await caretInLiveStatement(user, [
    heading("r0", 2, "The words above the statement."),
    ...liveBlocks().slice(1),
  ]);
  const headingId = () => editor.state.doc.firstChild?.attrs.id;
  const idBefore = headingId();
  expect(typeof idBefore, "the editor wrote no id for the heading").toBe("string");
  collaboratorEdits(room, 0, 0, "New: ", [0]);
  expect(headingId(), "the editor wrote no new id for the edited heading").not.toBe(idBefore);

  await dropStatement(view);
  await expectEditingEndedOnBody(view, "after the editor wrote a heading's id");
});

test("a collaborator's edit after the read that drew the reader's own key, then a read that drops the row being edited, leaves the focus on the page's body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), "A statement of the spec".length);
  typeInEditor(editor, "s");
  expect(blocksOf(editor), "the reader's key did not go in").toEqual(
    withWords(before, "r1", "A statement of the specs.")
  );
  await act(async () => view.reread(statementRead("A statement of the specs.")));
  expect(
    rowsFor(view.container, "spec#b-r1"),
    "the read of the reader's key dropped the row"
  ).toHaveLength(1);

  collaboratorEdits(room, 2, 9, "rule");
  expect(blocksOf(editor), "the collaborator's edit did not apply").toEqual(
    withWords(before, "r1", "A rule of the specs.")
  );
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await expectEditingEndedOnBody(
    view,
    "after a collaborator's edit that followed the read of the reader's key"
  );
});

async function escapeToStatement(
  user: UserEvent,
  view: { readonly container: HTMLElement; readonly edited: readonly (string | undefined)[] }
): Promise<void> {
  await user.keyboard("{Escape}");
  await waitFor(() => expect(view.edited.at(-1), "Escape did not end the editing").toBeUndefined());
  await nextFrame();
  expect(focusedRow(view.container), "Escape did not give the statement's row the focus").toBe(
    "spec#b-r1"
  );
}

async function escapeThreeReadsThenDrop(
  user: UserEvent,
  view: {
    readonly container: HTMLElement;
    readonly edited: readonly (string | undefined)[];
    readonly reread: (next: TreeNode) => void;
  },
  words: string,
  when: string
): Promise<void> {
  await escapeToStatement(user, view);
  for (let read = 0; read < 3; read += 1) {
    await act(async () => view.reread(statementRead(words)));
  }
  expect(
    rowsFor(view.container, "spec#b-r1")[0],
    "a read that drew the statement as it is took the focus off its row"
  ).toHaveFocus();
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await expectEditingEndedOnBody(view, `after ${when}, Escape and three other reads`);
}

test("the reader's edit, the read that draws it, Escape and three other reads leave a read that then drops the focused row another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, view } = await caretInLiveStatement(user);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  await act(async () => view.reread(statementRead("A new statement of the spec.")));
  await escapeThreeReadsThenDrop(
    user,
    view,
    "A new statement of the spec.",
    "the reader's edit, its read"
  );
});

test("the reader's edit, a collaborator's drawn with it, Escape and three other reads leave a read that then drops the focused row another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  collaboratorEdits(room, "A new statement of the spec".length, 0, "s");
  expect(blocksOf(editor), "the collaborator's edit did not apply").toEqual(
    withWords(before, "r1", "A new statement of the specs.")
  );
  await act(async () => view.reread(statementRead("A new statement of the specs.")));
  await escapeThreeReadsThenDrop(
    user,
    view,
    "A new statement of the specs.",
    "the reader's edit, a collaborator's drawn with it"
  );
});

test("the one read after Escape ends the edit's note though it draws a collaborator's edit merged with the reader's, so a read that then drops the focused row is another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  collaboratorEdits(room, "A new statement of the spec".length, 0, "s");
  expect(blocksOf(editor), "the collaborator's edit did not apply").toEqual(
    withWords(before, "r1", "A new statement of the specs.")
  );
  await escapeToStatement(user, view);

  await act(async () => view.reread(statementRead("A new statement of the specs.")));
  expect(
    rowsFor(view.container, "spec#b-r1")[0],
    "the one read after Escape, which drew the merged words, took the focus off the statement's row"
  ).toHaveFocus();
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await expectEditingEndedOnBody(
    view,
    "after the reader's edit, a collaborator's, Escape and the one read that drew both"
  );
});

test("the reader's edit, Escape and the very next read, a collaborator's that drops the focused row, hand the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  await escapeToStatement(user, view);

  collaboratorEdits(room, 6, 9, "rule");
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  expect(
    rowsFor(view.container, "comment-3")[0],
    "the read after Escape that dropped the row the reader edited left the focus on no row of the tree, or not on the row now in its place"
  ).toHaveFocus();
  await expectReadersPlace(view.container, "comment-3");
});

test("the reader's key taken back, Escape and later reads leave a read that then drops the focused row another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "X");
  act(() => {
    const { from } = editor.state.selection;
    editor.dispatch(editor.state.tr.delete(from - 1, from));
  });
  expect(blocksOf(editor), "the reader's key was not taken back").toEqual(before);
  await escapeToStatement(user, view);

  for (let read = 0; read < 2; read += 1) {
    await act(async () => view.reread(statementRead("A statement of the spec.")));
  }
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await expectEditingEndedOnBody(
    view,
    "after the reader's key taken back, Escape and two other reads"
  );
});

test("the read that draws the reader's edit of a statement holding a link and a reference spends the edit's note", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const room = liveRoom();
    const stored = `A statement of the spec, see the guide and dispatch://${KEY}.`;
    const held = room.server.getXmlFragment("prosemirror");
    held.insert(0, liveBlocks(paragraph("r1", stored)).map(roomBlock));
    const statement = held.get(1);
    const words = statement instanceof Y.XmlElement ? statement.get(0) : undefined;
    if (!(words instanceof Y.XmlText)) throw new Error("the room holds no statement's words");
    words.format(stored.indexOf("the guide"), "the guide".length, {
      link: { href: "https://example.com/guide" },
    });
    const { editable, editor, view } = await caretInLiveStatement(user, undefined, room);
    expect(
      editable.querySelector('[data-block-id="r1"] a')?.textContent,
      "the editor drew no link in the statement"
    ).toBe("the guide");

    await select(wordsOf(editable, "r1"), 2);
    typeInEditor(editor, "new ");
    await act(async () =>
      view.reread(
        statementRead(
          "A new statement of the spec, see and",
          readingOf(
            `A new statement of the spec, see [the guide](https://example.com/guide) and dispatch://${KEY}.`
          )
        )
      )
    );
    expect(
      rowsFor(view.container, "spec#b-r1"),
      "the read of the reader's edit dropped the row"
    ).toHaveLength(1);

    collaboratorEdits(room, 6, 9, "rule");
    await act(async () => view.reread(statementRead()));
    expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
    await expectEditingEndedOnBody(
      view,
      "after a collaborator's edit that followed the read of the reader's edit of words beside a link and a reference"
    );
  } finally {
    names.mockRestore();
  }
});

function storedDecision(title: string): string {
  return `::::decision{#d1}\n### ${title}\n\nKeep the model pure.\n\n:::reading{#g1}\nThe agent reads it as pure.\n:::\n::::\n`;
}

function decisionsReadText(title: string): string {
  return `:::decision{#d1}\n### ${title}\n\nKeep the model pure.\n:::\n`;
}

function builtDecision(reads: Omit<IssueTreeReads, "issue">): TreeNode {
  const built = buildIssueTree({ ...reads, issue: issueDetails() }).children.find(
    (child) => child.id === "spec#b-d1"
  );
  if (built?.type !== "decision") throw new Error("the page's builder drew no decision d1");
  return built;
}

async function editDecisionHeading(decided: (title: string) => TreeNode): Promise<void> {
  setViewport(1440);
  const user = userEvent.setup();
  const room = liveRoom();
  const blocks = liveBlocks({
    attrs: { blockId: "d1" },
    content: [
      { attrs: { level: 3 }, content: [{ text: "Keep it", type: "text" }], type: "heading" },
      { content: [{ text: "Keep the model pure.", type: "text" }], type: "paragraph" },
      {
        attrs: { blockId: "g1" },
        content: [
          { content: [{ text: "The agent reads it as pure.", type: "text" }], type: "paragraph" },
        ],
        type: "reading",
      },
    ],
    type: "decision",
  });
  const first = node({ id: "comment-1", text: "The first words.", type: "comment" });
  const arrived = node({ id: "comment-3", text: "A comment that arrived.", type: "comment" });
  const read = (title?: string) =>
    node({
      children: [first, ...(title === undefined ? [] : [decided(title)]), arrived],
      id: KEY,
      type: "issue",
    });
  const view = renderTree(read("Keep it"), {
    artifacts: [specDocument],
    editor: (handlers) => <LiveEditor blocks={blocks} handlers={handlers} room={room} />,
  });
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-d1"));
  await user.keyboard("{Enter}");
  const editable = await waitFor(
    () => {
      const found = rowsFor(view.container, "spec#b-d1")[0]?.querySelector<HTMLElement>(
        '[contenteditable="true"]'
      );
      if (found === null || found === undefined)
        throw new Error("the decision's row took no editor");
      expect(found, "Enter did not put the caret in the decision's heading").toHaveFocus();
      const anchor = window.getSelection()?.anchorNode;
      const at = anchor instanceof Element ? anchor : anchor?.parentElement;
      expect(
        at?.closest("h3")?.closest('[data-block-id="d1"]') != null,
        "Enter did not put the caret in the decision's heading"
      ).toBe(true);
      return found;
    },
    { timeout: 10_000 }
  );
  const { view: editor } = await madeEditor(room, "the decision's row took no editor");
  expect(
    editor.state.doc.child(1).lastChild?.type.name,
    "the editor's decision closes with no reading"
  ).toBe("reading");
  const headingWords = editable.querySelector('[data-block-id="d1"] h3')?.firstChild;
  if (!(headingWords instanceof Text))
    throw new Error("the editor draws no heading in the decision");

  await select(headingWords, "Keep it".length);
  typeInEditor(editor, " all");
  expect(editor.state.doc.child(1).firstChild?.textContent, "the reader's edit did not go in").toBe(
    "Keep it all"
  );
  await act(async () => view.reread(read("Keep it all")));
  expect(
    rowsFor(view.container, "spec#b-d1"),
    "the read of the reader's edit dropped the row"
  ).toHaveLength(1);

  collaboratorEdits(room, 0, 4, "Hold", [1, 0]);
  await act(async () => view.reread(read()));
  expect(rowsFor(view.container, "spec#b-d1"), "the read did not drop the decision").toEqual([]);
  await expectEditingEndedOnBody(
    view,
    "after a collaborator's edit that followed the read of the reader's edit"
  );
}

test("the read that draws the reader's edit of a decision's heading spends the edit's note", async () => {
  await editDecisionHeading((title) => {
    const text = decisionsReadText(title);
    return builtDecision({
      decisions: decisionsRead([{ ...decision, text, text_tree: readingOf(text) }]),
    });
  });
});

test("the read that draws the reader's edit of a decision's heading spends the edit's note where the decisions read has failed", async () => {
  await editDecisionHeading((title) => {
    const text = storedDecision(title);
    return builtDecision({
      documents: [
        {
          artifactId: specDocument.id,
          blocks: [
            {
              attributes: [],
              from: 0,
              id: "d1",
              references: { asks: 0, comments: 0 },
              to: text.length,
              token: "d1",
              type: "decision",
            },
          ],
        },
      ],
      targets: [
        {
          gone: false,
          kind: "block",
          name: text,
          ref: `dispatch://${KEY}/artifact/spec#b-d1`,
          text_tree: readingOf(text),
        },
      ],
    });
  });
});

test("a read that takes the row being edited out during a press ends the editing at once, and the press lands where the pointer is", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const words = rowsFor(view.container, "comment-1")[0]?.querySelector<HTMLElement>(
    "[data-node-words]"
  );
  if (words === null || words === undefined) throw new Error("the comment's row is not drawn");
  let clicks = 0;
  words.addEventListener("click", () => {
    clicks += 1;
  });

  await user.pointer({ keys: "[MouseLeft>]", target: words });
  expect(focusedRow(view.container), "the press did not focus the row it went down on").toBe(
    "comment-1"
  );
  await dropStatement(view);
  expect(
    view.edited.at(-1),
    "the read that took the row being edited out left its editing on while the press was held"
  ).toBeUndefined();
  expect(
    document.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`),
    "the editor's box is still drawn"
  ).toBeNull();
  expect(focusedRow(view.container), "the read took the focus off the row pressed").toBe(
    "comment-1"
  );

  await user.pointer({ keys: "[/MouseLeft]" });
  expect(clicks, "the press's click did not land on the row it went down on").toBe(1);
  await waitInAct(0);
  await nextFrame();
  expect(focusedRow(view.container), "the focus left the row the press put it on").toBe(
    "comment-1"
  );
});

test("each following decides its own fallback: what the one before it found or drew is none of its own", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValue(noSuchComment());
  const otherGone = "5d2f8a17-4c6e-4b39-a0d1-7e9b3c5f2a68";
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: "reply-b", key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    await waitFor(() => expect(focusedRow(body.view.container)).toBe("reply-b"));

    await body.follow(buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }), {
      onTimeout: () =>
        new Error(
          "an address of a comment the tree holds none of, followed from a comment the reader landed on, drew no line saying so"
        ),
    });

    const other = Promise.withResolvers<never>();
    read.mockReturnValueOnce(other.promise);
    await body.follow(buildIssuePath({ id: otherGone, key: KEY, kind: "comment" }));
    await waitFor(() => expect(read).toHaveBeenCalledWith(otherGone));
    await nextFrame();
    expect(
      body.view.queryByRole("heading", { name: "Comment not found" }),
      "the line the following before drew was drawn for the next one while its read is out"
    ).toBeNull();
    await act(async () => other.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("an item found missing keeps its line while window focus reads it again", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValue(noSuchComment());
  const body = renderAddressedBody(
    buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
    TWO_THREADS
  );
  try {
    const heading = await waitFor(() =>
      body.view.getByRole("heading", { name: "Comment not found" })
    );
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise);
    await act(async () => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    await nextFrame();
    expect(
      body.view.queryByRole("heading", { name: "Couldn't load this comment" }),
      "the read run again on window focus drew the line that could not load the comment"
    ).toBeNull();
    expect(
      body.view.queryByRole("heading", { name: "Comment not found" }),
      "the read run again on window focus took away the line that names no comment"
    ).toBe(heading);

    await act(async () => again.reject(noSuchComment()));
    await waitInAct(20);
    expect(body.view.queryByRole("heading", { name: "Comment not found" })).toBe(heading);
    expect(body.view.queryByRole("heading", { name: "Couldn't load this comment" })).toBeNull();
  } finally {
    body.view.unmount();
    focusManager.setFocused(undefined);
    names.mockRestore();
    read.mockRestore();
  }
});

test("an item followed again after its read failed draws no failure while its read runs again, nor once it answers", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValueOnce(serverDown());
  const address = buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" });
  try {
    const body = renderAddressedBody(address, TWO_THREADS);
    await waitFor(() => body.view.getByRole("heading", { name: "Couldn't load this comment" }));
    await body.follow(buildIssuePath({ key: KEY, kind: "issue" }));
    await waitFor(() => expect(rowsFor(body.view.container, "head-a")).not.toEqual([]));

    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise);
    await body.follow(address);
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    await nextFrame();
    expect(
      body.view.queryByRole("heading", { name: "Couldn't load this comment" }),
      "the following drew the failure of the read before it while its own read runs"
    ).toBeNull();

    await act(async () => again.reject(noSuchComment()));
    await waitFor(() => body.view.getByRole("heading", { name: "Comment not found" }));
    expect(body.view.queryByRole("heading", { name: "Couldn't load this comment" })).toBeNull();
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("an item's failed line drawn for the same address followed again stays drawn, busy, while its Retry reads again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValueOnce(serverDown());
  const address = buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" });
  try {
    const body = renderAddressedBody(address, TWO_THREADS);
    await waitFor(() => body.view.getByRole("heading", { name: "Couldn't load this comment" }));
    await body.follow(address);
    const retry = await waitFor(() =>
      body.view.getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise);
    await user.click(retry);
    await waitFor(() =>
      expect(
        retry.getAttribute("aria-busy"),
        `the Retry of the address followed again is not busy while its read runs again; ${retry.isConnected ? "it is drawn" : "its line left the page"}`
      ).toBe("true")
    );
    expect(document.activeElement, "the Retry pressed lost the focus").toBe(retry);
    await act(async () => again.reject(serverDown()));
    await waitFor(() => expect(retry.getAttribute("aria-busy")).toBeNull());
    expect(retry.isConnected, "the failed line left the page once its read failed again").toBe(
      true
    );
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a Retry whose read answers that the item is gone leaves the focus on the line that says so", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValueOnce(serverDown());
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: GONE_COMMENT, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const retry = await waitFor(() =>
      body.view.getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise);
    await user.click(retry);
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await act(async () => again.reject(noSuchComment()));
    const heading = await waitFor(() =>
      body.view.getByRole("heading", { name: "Comment not found" })
    );
    await waitFor(() =>
      expect(
        document.activeElement,
        "the line that names no comment, drawn in place of the Retry the reader pressed, left the focus on the page's body"
      ).toBe(heading)
    );
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a Retry whose read answers that the id names several items leaves the focus on their list", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getReferences").mockRejectedValueOnce(serverDown());
  const short = GONE_COMMENT.slice(0, 8);
  const match = (id: string, first_line: string): IDCandidate => ({
    first_line,
    id,
    issue_key: KEY,
    kind: "comment",
    ref: buildDispatchReference({ id, key: KEY, kind: "comment" }),
  });
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: short, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const retry = await waitFor(() =>
      body.view.getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise as never);
    await user.click(retry);
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await act(async () =>
      again.reject(
        new ApiError(409, {
          candidates: [
            match(GONE_COMMENT, "The first note"),
            match(`${short}-0000-4000-8000-000000000002`, "The other note"),
          ],
          code: ID_AMBIGUOUS,
          error: `the id prefix "${short}" names 2 items; write more of the id`,
        })
      )
    );
    const list = await waitFor(() => {
      const drawn = body.view
        .getByRole("heading", { name: "Several items match that link" })
        .closest<HTMLElement>('[tabindex="-1"]');
      if (drawn === null) throw new Error("the list of matches is drawn in no focusable box");
      return drawn;
    });
    await waitFor(() =>
      expect(
        document.activeElement,
        "the list of matches, drawn in place of the Retry the reader pressed, left the focus on the page's body"
      ).toBe(list)
    );
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a match deleted after the list of an id's matches was drawn is drawn deleted while the list's read runs again", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const short = GONE_COMMENT.slice(0, 8);
  const other = `${short}-0000-4000-8000-000000000002`;
  const third = `${short}-0000-4000-8000-000000000003`;
  const match = (id: string, first_line: string): IDCandidate => ({
    first_line,
    id,
    issue_key: KEY,
    kind: "comment",
    ref: buildDispatchReference({ id, key: KEY, kind: "comment" }),
  });
  const read = spyOn(api, "getReferences").mockRejectedValueOnce(
    new ApiError(409, {
      candidates: [
        match(GONE_COMMENT, "The first note"),
        match(other, "The other note"),
        match(third, "The third note"),
      ],
      code: ID_AMBIGUOUS,
      error: `the id prefix "${short}" names 3 items; write more of the id`,
    })
  );
  try {
    const body = renderAddressedBody(
      buildIssuePath({ id: short, key: KEY, kind: "comment" }),
      TWO_THREADS
    );
    const { container } = body.view;
    const drawn = () => ({
      deleted: container.querySelectorAll("[data-post-deleted]").length,
      list: container.textContent?.includes("Several items match that link"),
      words: ["The first note", "The other note", "The third note"].filter((words) =>
        container.textContent?.includes(words)
      ),
    });
    await waitFor(() => expect(container.textContent).toContain("The first note"));

    act(() => markCorrectedPost(body.client, correction("comment", GONE_COMMENT, false)));
    await waitFor(() => expect(container.textContent).not.toContain("The first note"));
    const again = Promise.withResolvers<never>();
    read.mockReturnValueOnce(again.promise as never);
    act(() => {
      void body.client.refetchQueries({ queryKey: ["references", "to"] });
    });
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    const whileOut = drawn();

    const asked = Promise.withResolvers<never>();
    read.mockReturnValueOnce(asked.promise as never);
    act(() => markCorrectedPost(body.client, correction("comment", other, false)));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(container.textContent).not.toContain("The other note"));
    expect({ whileOut, deletedWhileOut: drawn() }).toEqual({
      whileOut: { deleted: 1, list: true, words: ["The other note", "The third note"] },
      deletedWhileOut: { deleted: 2, list: true, words: ["The third note"] },
    });
  } finally {
    names.mockRestore();
    read.mockRestore();
  }
});

test("a comment's row drawn after the reader acted since following its address moves neither the focus nor the page", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const comments = spyOn(api, "listComments");
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches('[data-node-row][data-node-id="reply-b"]')
      ? new DOMRect(0, window.innerHeight + 2000, 800, 40)
      : new DOMRect();
  });
  const scrolls = [
    spyOn(window, "scroll").mockImplementation(() => {}),
    spyOn(window, "scrollBy").mockImplementation(() => {}),
    spyOn(window, "scrollTo").mockImplementation(() => {}),
    spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {}),
  ];
  const outside = controlOutside();
  const acts = [
    ["a press on a control", () => user.click(outside.control), outside.control],
    [
      "a key pressed on a control",
      async () => {
        await act(async () => outside.control.focus());
        await user.keyboard("{Shift}");
      },
      outside.control,
    ],
    [
      "a turn of the wheel",
      () => act(async () => window.dispatchEvent(new Event("wheel"))),
      document.body,
    ],
  ] as const;
  try {
    for (const [what, run, stays] of acts) {
      const answer = Promise.withResolvers<Comment[]>();
      comments.mockReturnValue(answer.promise as never);
      const body = renderAddressedBody(
        buildIssuePath({ id: "reply-b", key: KEY, kind: "comment" }),
        undefined
      );
      await waitFor(() => expect(comments).toHaveBeenCalled());
      await run();
      expect(document.activeElement, `${what} left the focus elsewhere`).toBe(stays);
      for (const scroll of scrolls) scroll.mockClear();

      await act(async () => answer.resolve([...TWO_THREADS]));
      await waitFor(() => expect(rowsFor(body.view.container, "reply-b")).not.toEqual([]));
      await nextFrame();
      await nextFrame();
      expect(
        document.activeElement,
        `the comment's row, drawn after ${what}, took the focus from where it was`
      ).toBe(stays);
      expect(
        scrolls.flatMap<unknown>((scroll) => scroll.mock.calls),
        `the comment's row, drawn after ${what}, scrolled the page`
      ).toEqual([]);
      body.view.unmount();
      comments.mockClear();
      await act(async () => outside.control.blur());
    }
  } finally {
    names.mockRestore();
    comments.mockRestore();
    boxes.mockRestore();
    for (const scroll of scrolls) scroll.mockRestore();
  }
});

test("a block an address names beside the document it opens draws no line in the outline's place", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderAddressedBody(
      `${buildIssuePath({ key: KEY, kind: "artifact", slug: "notes" })}#b-no-such-block`,
      TWO_THREADS
    );
    await nextFrame();
    await nextFrame();
    expect(
      body.view.queryByRole("heading", { name: "No row for this block" }),
      "the block an address names beside the document it opens drew the line that the outline holds no row of it"
    ).toBeNull();
    expect(rowsFor(body.view.container, "head-a"), "the outline drew no row").not.toEqual([]);
  } finally {
    names.mockRestore();
  }
});

test("a failed read of an id written short, of an ask and of a message draws a Retry that is busy while it reads again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const reads = [
    {
      name: "a comment's id written short",
      path: buildIssuePath({ id: GONE_COMMENT.slice(0, 8), key: KEY, kind: "comment" }),
      read: spyOn(api, "getReferences"),
    },
    {
      name: "an ask",
      path: buildIssuePath({ id: GONE_ASK, key: KEY, kind: "ask" }),
      read: spyOn(api, "getAsk"),
    },
    {
      name: "a message, read as the comment with its id",
      path: buildIssuePath({ id: GONE_MESSAGE, key: KEY, kind: "message" }),
      read: spyOn(api, "getComment"),
    },
  ];
  try {
    for (const { name, path, read } of reads) {
      read.mockRejectedValueOnce(serverDown());
      const body = renderAddressedBody(path, TWO_THREADS);
      const retry = await waitFor(
        () => body.view.getByRole("button", { name: CONTROL_LABELS.retry }),
        { onTimeout: () => new Error(`${name}'s failed read drew no Retry`) }
      );
      const again = Promise.withResolvers<never>();
      read.mockReturnValueOnce(again.promise as never);
      await user.click(retry);
      await waitFor(() =>
        expect(
          retry.getAttribute("aria-busy"),
          `${name}'s Retry is not busy while its read runs again`
        ).toBe("true")
      );
      await act(async () => again.reject(serverDown()));
      await waitFor(() =>
        expect(
          retry.getAttribute("aria-busy"),
          `${name}'s Retry is still busy once its read failed again`
        ).toBeNull()
      );
      body.view.unmount();
    }
  } finally {
    names.mockRestore();
    for (const { read } of reads) read.mockRestore();
  }
});

test("under a view whose slot is not filled, the view's own address and an address of it that opens a document draw the view, not the body", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const issue = issueDetails();
  const specSlug = primarySpec(issue)?.slug;
  const opening: string[] = [];
  try {
    for (const preset of VIEW_PRESETS) {
      const own = presetPath(KEY, preset);
      const documents = [`${own}#b-r1`, `${own}?mark=reply-b`, `${own}?comment=reply-b&v=1`].filter(
        (path) => {
          const { hash, pathname, search } = new URL(path, "http://dispatch.test");
          const route = parseIssuePath(pathname, search);
          if (route === undefined) return false;
          const address = issueAddress(route, search, hash, specSlug);
          return address.preset === preset && address.document !== undefined;
        }
      );
      opening.push(...documents);
      for (const path of [own, ...documents]) {
        const body = renderStage(path, preset, false, issue);
        await nextFrame();
        const { container } = body.view;
        expect(
          container.querySelector("[data-issue-body]"),
          `${path} drew the body in place of the ${preset} view`
        ).toBeNull();
        expect(standInViews(container), `${path} drew no ${preset} view, or another`).toEqual([
          preset,
        ]);
        body.view.unmount();
      }
    }
    expect(opening, "no view's address read here opens a document").not.toEqual([]);
  } finally {
    names.mockRestore();
  }
});

test("a block of the spec on the Spec view's address draws the Spec view and no body while its slot is not filled", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderStage(`/issues/${KEY}/spec#b-r1`, "spec", false, issueDetails());
    await nextFrame();
    const { container } = body.view;
    expect(
      container.querySelector("[data-issue-body]"),
      "the spec's block drew the body in place of the Spec view"
    ).toBeNull();
    expect(standInViews(container), "the spec's block drew no Spec view, or another").toEqual([
      "spec",
    ]);
    body.view.unmount();
  } finally {
    names.mockRestore();
  }
});
