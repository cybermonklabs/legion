import {
  afterEach,
  beforeAll,
  expect,
  jest,
  type Mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import { ID_AMBIGUOUS } from "@legion/contracts";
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
import { act, cleanup, render, renderHook, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type CSSProperties, type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { codeHighlightsSettled } from "../../__tests__/code-highlights";
import { correction } from "../../__tests__/correction-feed";
import { displayTree } from "../../__tests__/display-trees";
import { jump, realClock, settle } from "../../__tests__/fake-clock";
import { COMPOSING, KEY_CODE_229 } from "../../__tests__/input-method-keys";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { type PageTasks, stepPageTasks } from "../../__tests__/page-tasks";
import { answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import { primarySpec } from "../../api/issue-cache";
import {
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  referenceTargetsQuery,
} from "../../api/queries";
import type {
  Artifact,
  Comment,
  Decision,
  DisplayTree,
  IDCandidate,
  IssueDecisions,
  IssueDetails,
  MessageRead,
} from "../../api/types";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { pageFocusedRow } from "../../theme/classes";
import { createEditor, type EditorHandle } from "../doc/editor";
import { thePageLeftItThere } from "../doc/readers-place";
import { theReaderIsScrolling } from "../doc/readers-scroll";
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
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { writesOf } from "../writes/write-store";
import { decisionsRead, issueDetails } from "./decisions-filter/decisions-fixtures";
import {
  DocumentAdmissionProvider,
  type ReportAdmission,
  useReportAdmission,
} from "./document-admission";
import { DocumentStage, DocumentStages } from "./document-stage";
import { type FocusedNode, FocusedNodeProvider, useFocusedNode } from "./focused-node";
import { IssueTree, ZOOMED_TREE_QUERY } from "./IssueTree";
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
  cleanUpInOrder,
  framesByHand,
  type HeldFrames,
  htmlBoxes,
  readComment,
  TWO_THREADS,
  waitForRows,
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
import { FollowingReaderActsProvider } from "./reader-acts";
import { ROW_PAINT_PENDING_ATTRIBUTE } from "./row-paint";
import { EditorBox, ROW_EDITOR_UNDO } from "./StagedDocument";
import type { SlotProps } from "./slot-props";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { SLOT_FILLED, StageSlot, VIEW_SLOTS, type ViewSlots } from "./slots/stage";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "./tree-focus";
import type { OnEditing, RowEditorHandlers } from "./useNodeEditing";
import { overflowing } from "./words-scroll-fixtures";

/**
 * What a reader does to the tree with the keyboard alone.
 *
 * The tree is rendered here rather than through `IssuePage`, because what these rows are about
 * is where the focus goes and which control a key presses, and that needs a tree whose shape -
 * one node under two parents, two open questions in different branches - the page's own reads
 * would have to be fabricated backwards to produce.
 */

const KEY = "CORE-1";

/** The issue's spec, whose `decision` blocks are the agent's decisions: the document a Keep is
 *  written against and a Change is anchored in. */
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

/** The agent's one decision: a `decision` block of the spec's `## Decisions` part, whose entry the
 *  decisions read answers (`decisionsRead`), drawn as the spec's block node `spec#b-d1`. */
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

/** happy-dom answers every media query against its own 1024 px window, where the tree draws
 *  three levels (`ZOOMED_TREE_QUERY` is below 1024 px). A test sets the width it reads: a
 *  `max-width` in px, a `min-width` in rem, and `not all and` either. */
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
afterEach(() => {
  window.matchMedia = originalMatchMedia;
});

// The rows, their chips and the crumbs draw through the shared engine, which loads lazily, and
// the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** A reading of `markdown`, as the server sends one: what a chip names its target by. */
function readingOf(markdown: string): DisplayTree {
  const tree = displayTree(markdown);
  if (tree === undefined) throw new Error(`the engine read no tree of "${markdown}"`);
  return tree;
}

/** The page's own `issue` scope, which every one of the tree's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** Where the page's address stands, which the tree's own navigation moves (`t h`). */
function AddressProbe({ seen }: { seen: { path?: string } }): ReactNode {
  seen.path = useLocation().pathname;
  return null;
}

/** What the page's panel would draw the facts of: the node the tree last set as focused. */
function FocusedNodeProbe({ seen }: { seen: { node?: FocusedNode } }): ReactNode {
  seen.node = useFocusedNode();
  return null;
}

/** What the panel names the focused node by: its one line, as every place that names a node by
 *  one draws it (`node-line.tsx`'s `useNodeLine`), and its kind's word where its words hold none
 *  (`lineOrKindWord`); `""` where nothing has the focus. */
function panelWords(focused: FocusedNode | undefined): string {
  return focused === undefined ? "" : lineOrKindWord(nodeLineOf(focused), focused.type);
}

/** How the page's row editor reports what a document's room admitted the page to
 *  (`document-admission.tsx`), handed out for a test to answer as the room. */
function AdmissionProbe({ held }: { held: { report?: ReportAdmission } }): ReactNode {
  held.report = useReportAdmission();
  return null;
}

/** What stands in for the editor of the document a row is editing in: a plain element, or what
 *  takes how to hand the row its editor (`onEditing`) and draws one - the document's own
 *  (`LiveEditor`), or one that hands the row nothing. */
type StandInEditor = ReactNode | ((handlers: RowEditorHandlers) => ReactNode);

/** What a page whose tree hands it nothing to take the editor with hands the editor to. */
const takesNoEditor: RowEditorHandlers = { constructed: () => {}, handle: () => {} };

/** A ProseMirror view of an empty document, which a plain element standing in for the document's
 *  editor hands the row as its editor: a plain element is no ProseMirror editor, and the row puts
 *  a caret in the stand-in only once its hold is on the editor it was handed
 *  (`holdEditsToBlock`), which goes on this view. */
function standInView(): EditorView {
  return new EditorView(null, {
    state: EditorState.create({
      schema: new Schema({ nodes: { doc: { content: "text*" }, text: {} } }),
    }),
  });
}

/** A plain element standing in for the document's editor, handed to the row (`standInView`) as
 *  the page hands its editor over: as it is made, and `undefined` as it goes. */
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

/** The page's one editor of the document a row of the tree is editing in, as `IssuePresetPanels`
 *  draws it for the row to take onto its stage, in the box it scrolls in there, with `editor`
 *  standing in for the document's own editor. `held.set` is how the tree's `onEditing` reaches
 *  it. */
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

/** The tree alone, under the page's keymap and the focused node it sets. `reveal` is the chain
 *  down to the node an address names, which the tree is then to put the focus on
 *  (`slots/body.tsx`), and `addressKey` the following it comes from, none unless given; `follow`
 *  follows another address, or another history entry, by its chain and its following, as the
 *  page does at a link, Back or Forward; `editor` stands in for the editor of the document a row
 *  is editing in, which the page draws on that row's stage; `emptyLine` is what the tree says
 *  where the issue holds nothing, none where it is not given; `isClosed` is whether the issue is
 *  closed; `readsHeld` is whether the reads the tree is built from hold their answers, until
 *  `holdReads` draws the same tree with them held; `redraw` draws the same tree again, as a read
 *  answering does, and `reread` draws it over another tree, as a read answering with other nodes
 *  does; `admit` answers for a document's room, as the page's row editor reports what that room
 *  admitted the page to (`document-admission.tsx`). `published` is what the page publishes of
 *  its batched names read, to the store and to the tree (`Publisher`): where it is not given,
 *  what the page publishes for the chips of the tree it draws (`publishedTree`), each time it
 *  draws one. `publish` publishes another value, as a later answer of that read does. */
function renderTree(
  root: TreeNode,
  {
    addressKey,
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
    addressKey?: string;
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
  const address = { key: addressKey, reveal };
  const editedDocument: { set?: OnEditing } = {};
  const seen: { path?: string } = {};
  const focused: { node?: FocusedNode } = {};
  const admission: { report?: ReportAdmission } = {};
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
                  <AdmissionProbe held={admission} />
                  <Publisher published={names.published} />
                  <IssueTree
                    addressKey={address.key}
                    artifacts={new Map(artifacts.map((artifact) => [artifact.slug, artifact]))}
                    context={new Set()}
                    emptyLine={emptyLine}
                    filtering={false}
                    focusReveal={address.reveal !== undefined || address.key !== undefined}
                    holdsEscape={false}
                    isClosed={isClosed}
                    onEditing={(artifactId, handlers) => {
                      edited.push(artifactId);
                      editedDocument.set?.(artifactId, handlers);
                    }}
                    published={names.published}
                    readsHeld={reads.held}
                    readsSettled={reads.settled}
                    reveal={address.reveal}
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
  // Under the names store, as the shell draws every page (`app.tsx`).
  const view = render(draw(), { wrapper: ReferenceNamesProvider });
  return {
    address: () => seen.path,
    admit: (artifactId: string, readOnly: boolean) =>
      act(async () => admission.report?.(artifactId, readOnly)),
    edited,
    focusedNode: () => focused.node,
    holdReads: () => {
      reads.held = true;
      view.rerender(draw());
    },
    follow: (next: readonly TreeNode[] | undefined, key: string) => {
      address.key = key;
      address.reveal = next;
      view.rerender(draw());
    },
    redraw: () => view.rerender(draw()),
    /** Publishes `next` in place of what the page published, as its batched read answering
     *  again does. */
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
    /** Draws `next` with every read answered, as the last read to answer draws it. */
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

/** What the page-body harness hands back from inside the providers: the Contents list's ask and
 *  its Focus branch's setter, the row writer, and the switch that takes the tree off the page and
 *  draws it again. */
interface PageHold {
  ask?: (id: string | undefined, focusBranch: boolean) => void;
  focusBranch?: (next: boolean) => void;
  show?: (shown: boolean) => void;
  writer?: OutlineWriter;
}

/** The tree as `slots/body.tsx` draws it: from the last request of the page's
 *  `OutlineRequestProvider`, under the page's row writer, while it is shown, with what the page
 *  publishes for its chips published to the store and handed to it (`publishedTree`). */
function PageBody({ drawn, held }: { drawn: TreeNode; held: PageHold }): ReactNode {
  held.ask = useAskOutline();
  held.focusBranch = useFocusBranch()[1];
  held.writer = useOutlineWriter();
  const request = useOutlineRequest();
  const [shown, setShown] = useState(true);
  held.show = setShown;
  const published = useMemo(() => publishedTree(drawn), [drawn]);
  usePublishReferenceNames(published);
  return shown ? (
    <IssueTree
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
  ) : null;
}

/**
 * The tree under the providers the page's `slots/providers.tsx` draws around its body - the row
 * writer and the Contents list's requests - with `reader` signed in, and the writer's reads of the
 * issue's comments and messages answering `comments` and `messages`, none unless given. It hands
 * back the list's ask and its Focus branch toggle, the writer's landing, a switch that takes the
 * tree off the page and draws it again (a view drawn in its place and turned off), and a redraw
 * over another tree (a read answering).
 */
function renderPageTree(
  root: TreeNode,
  reader = "alice",
  {
    comments = [],
    messages = [],
  }: { readonly comments?: readonly Comment[]; readonly messages?: readonly MessageRead[] } = {}
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: reader });
  // The writer's own reads, answered, so it asks the network for nothing.
  client.setQueryData(["asks", KEY], []);
  client.setQueryData(["comments", KEY], [...comments]);
  client.setQueryData(["issue-messages", KEY], [...messages]);
  const held: PageHold = {};
  const draw = (drawn: TreeNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <OutlineWriterProvider issueKey={KEY} openAsks={[]}>
              <OutlineRequestProvider>
                <IssueScope />
                <PageBody drawn={drawn} held={held} />
              </OutlineRequestProvider>
            </OutlineWriterProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  // Under the names store, as the shell draws every page (`app.tsx`).
  const view = render(draw(root), { wrapper: ReferenceNamesProvider });
  return {
    ask: (id: string | undefined, focusBranch: boolean) =>
      act(async () => held.ask?.(id, focusBranch)),
    focusBranch: (next: boolean) => act(async () => held.focusBranch?.(next)),
    land: (under: string, to: Landing["to"] = "newest", mayFocus?: () => boolean) =>
      act(async () => held.writer?.land({ mayFocus, to, under: { id: under, kind: "comment" } })),
    redraw: (drawn: TreeNode) => view.rerender(draw(drawn)),
    show: (shown: boolean) => act(async () => held.show?.(shown)),
    view,
    writer: () => held.writer,
  };
}

/** What a key reported at the row it was pressed on, or undefined where no row draws one. */
function rowReport(container: HTMLElement): string | undefined {
  return container.querySelector("[data-row-report]")?.textContent ?? undefined;
}

/** The words of every report a row draws in `container` from the call on (`[data-row-report]`),
 *  however briefly it stands - one drawn for a commit and gone at the next among them - from the
 *  tree's own changes rather than from what a task happens to leave; the call it answers with
 *  ends the watch and gives them. */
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

/** Every row drawn for `nodeId`, in the order the tree drew them: one per placement. */
function rowsFor(container: HTMLElement, nodeId: string): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(`[data-node-row][data-node-id="${nodeId}"]`)];
}

function focusedRow(container: HTMLElement): string | undefined {
  const active = document.activeElement;
  return [...container.querySelectorAll<HTMLElement>("[data-node-row]")]
    .find((row) => row.contains(active))
    ?.getAttribute("data-node-id") as string | undefined;
}

/** A comment with its own address, so its row, focused, draws its acts (Copy reference). */
function addressedComment(id: string, text: string): TreeNode {
  return node({
    id,
    reference: buildDispatchReference({ id, key: KEY, kind: "comment" }),
    text,
    type: "comment",
  });
}

/** The issue's own node, holding `children`. */
function issueOf(children: TreeNode[]): TreeNode {
  return node({ children, id: KEY, type: "issue" });
}

/** Presses `key` where the focus is, inside `act`. */
function pressOnFocus(key: string): Promise<void> {
  return act(async () => {
    document.activeElement?.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key }));
  });
}

/** A control of the page outside the outline - a view control, a control of Details, one under
 *  the outline - drawn after the tree, and how many times a press fired it. */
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
  return {
    control: within(drawn.container).getByRole("button", { name }),
    presses: () => presses,
  };
}

/** Details beside the outline, drawn after the tree, with a card of the margin's in it: the
 *  card's button. */
function cardInDetails(): HTMLElement {
  const thread = "A thread on the statement";
  return render(
    <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <button type="button">{thread}</button>
    </aside>
  ).getByRole("button", { name: thread });
}

/** The box at the page's foot (`IssueComposer.tsx`), drawn after the tree, as at 1440 px where
 *  it stands between the outline and Details in the order Tab goes: its field and its Send. */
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

/** Lets the next frame come, and React draw what it changed. */
async function nextFrame(): Promise<void> {
  const frame = Promise.withResolvers<void>();
  requestAnimationFrame(() => frame.resolve());
  await act(async () => frame.promise);
}

/** Stands in for the browser's size observers, since happy-dom lays nothing out and observes no
 *  size: `resized` calls the observers of `target`, or every one where it names none. `laidOut`
 *  delivers only initial reports queued by new observations, even when no height changed.
 *  `restore` puts the real one back. */
function sizesByHand(): {
  readonly laidOut: () => Promise<void>;
  readonly resized: (target?: Element) => Promise<void>;
  readonly restore: () => void;
} {
  const observing = new Map<
    object,
    {
      readonly callback: ResizeObserverCallback;
      readonly initial: Set<Element>;
      readonly targets: Set<Element>;
    }
  >();
  const RealResizeObserver = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    readonly #callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.#callback = callback;
    }
    observe(target: Element) {
      const held = observing.get(this) ?? {
        callback: this.#callback,
        initial: new Set(),
        targets: new Set(),
      };
      if (!held.targets.has(target)) held.initial.add(target);
      held.targets.add(target);
      observing.set(this, held);
    }
    unobserve(target: Element) {
      observing.get(this)?.targets.delete(target);
      observing.get(this)?.initial.delete(target);
    }
    disconnect() {
      observing.delete(this);
    }
  } as unknown as typeof ResizeObserver;
  return {
    laidOut: () =>
      act(async () => {
        for (const [observer, { callback, initial }] of observing) {
          if (initial.size === 0) continue;
          initial.clear();
          callback([], observer as ResizeObserver);
        }
      }),
    resized: (target) =>
      act(async () => {
        for (const [observer, { callback, initial, targets }] of observing) {
          if (target === undefined || targets.has(target)) {
            initial.clear();
            callback([], observer as ResizeObserver);
          }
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
            reading: { tree: readingOf("The spec block") },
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
  try {
    const view = renderTree(root, {
      artifacts: [specDocument],
      decisions: decisionsRead([decision]),
    });
    await waitForRows(view.container);
    const [row] = rowsFor(view.container, "spec#b-d1");
    if (row === undefined) throw new Error("the decision has no row");

    // The tree offers one tab stop and nothing inside a row offers another, standing on the
    // row included, so Tab enters the tree once and leaves it again.
    await act(async () => row.focus());
    await waitFor(() => expect(view.getByRole("button", { name: "Keep" })).toBeTruthy());
    const stops = [...view.container.querySelectorAll('[tabindex="0"]')];
    expect(stops.length).toBe(1);
    expect(stops[0]?.getAttribute("data-node-row")).toBe("");

    // So each control of the row takes a key instead, and the keys reach what no Tab does
    // (WCAG 2.1.1): `f` steps to the chip's link, Escape gives the row back, Shift+K presses
    // Keep and Shift+C presses Change and leaves the caret in the form it opens.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => kept.mockRestore());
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
  try {
    const view = renderTree(root, {
      artifacts: [specDocument],
      decisions: decisionsRead([decision]),
    });
    await waitForRows(view.container);
    const [row] = rowsFor(view.container, "spec#b-d1");
    await act(async () => row?.focus());
    await user.click(await view.findByRole("button", { name: "Change" }));
    await user.click(view.getByRole("textbox", { name: "Your change" }));
    await user.keyboard("Say more about the flag.");

    // Enter on the form's own control sends it: the row's Enter fires from the row itself and
    // takes nothing from a control the reader reached inside it.
    await act(async () => view.getByRole("button", { name: "Send change" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sent).toHaveBeenCalled());
    expect(sent.mock.calls[0]?.[0]).toBe(KEY);
    // Nothing went into an editor: the row's Enter never fired.
    expect(view.edited.filter((artifactId) => artifactId !== undefined)).toEqual([]);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sent.mockRestore(),
      () => read.mockRestore()
    );
  }
});

/** The one decision's tree the two rows below press its controls in. */
function decisionTree(): TreeNode {
  return node({
    children: [node({ id: "spec#b-d1", reference: decision.ref, type: "decision", waiting: true })],
    id: KEY,
    type: "issue",
  });
}

/** Answers the text of the spec, which holds the decision's block in its `## Decisions` part and
 *  which a Change reads as it is sent to count its quote's places over (`DecisionActions.tsx`). */
function readSpecText() {
  return spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: `## Decisions\n\n${decision.text}`,
    token: "sha256:spec-text",
    version: null,
    unsettled: true,
  });
}

// A control that goes while it holds the focus drops the focus to the document body: a keyboard
// reader loses their place, and the tree closes the body the focus held, taking Change with it
// (measured in Chromium: a `focusout` from Keep with no related target 45 ms after its write
// went out, then the kept decision's body removed). Keep is held while its write is out
// (`heldPress`, `aria-disabled`) and goes once it lands, so Keep moves the focus onto its
// decision's own row first, and the row's body stays open throughout.
test("Keep keeps the focus on its decision's row while its write is out, and after", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const kept = spyOn(api, "keepDecision").mockReturnValue(answer.promise);
  try {
    const view = renderTree(decisionTree(), {
      artifacts: [specDocument],
      decisions: decisionsRead([decision]),
    });
    await waitForRows(view.container);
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => kept.mockRestore());
  }
});

// The same for Change's own Send, which is held while the comment is out and goes with the form
// once it lands.
test("Send change keeps the focus on its decision's row while the comment is out, and after", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const sent = answerIssueComments().mockReturnValue(answer.promise);
  const read = readSpecText();
  try {
    const view = renderTree(decisionTree(), {
      artifacts: [specDocument],
      decisions: decisionsRead([decision]),
    });
    await waitForRows(view.container);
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sent.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The outline holds `ChangeDraftsProvider` (`DecisionActions.tsx`) above its rows: a decision's
// body is drawn while its row has the focus, so a reader who opened Change, typed and moved on
// closes the body, and Keep and Change go with it. The open form and its words come back with
// the body when the reader comes back to the row, rather than being dropped with no word said.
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
  await waitForRows(view.container);
  const [row] = rowsFor(view.container, "spec#b-d1");
  if (row === undefined) throw new Error("the decision has no row");
  await act(async () => row.focus());
  await view.findByRole("button", { name: "Change" });
  await user.keyboard("{Shift>}C{/Shift}");
  const field = await view.findByRole("textbox", { name: "Your change" });
  await waitFor(() => expect(document.activeElement).toBe(field));
  await user.keyboard("Say more about the flag.");
  // Out of the field by the keyboard alone: Tab to the form's Send change, Escape to the row.
  await user.keyboard("{Tab}{Escape}");
  expect(document.activeElement).toBe(row);

  // The next row takes the focus and the decision's body closes; the row above opens it again.
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  expect(view.queryByRole("textbox", { name: "Your change" })).toBeNull();
  await user.keyboard("k");
  await waitFor(() => expect(focusedRow(view.container)).toBe("spec#b-d1"));
  const back = await view.findByRole("textbox", { name: "Your change" });
  expect((back as HTMLTextAreaElement).value).toBe("Say more about the flag.");
  await waitForRows(document.body);
});

// A press focuses what it lands on as it goes down, and the row taking the
// focus opens its body and draws its acts. Drawn while the press is held, that grows the row
// under the pointer and lets Chromium's scroll anchoring move the page with it, and the press
// ends on something else: a picture in a comment, pressed near the foot of the page, rose 46 px
// before the mouseup and never opened (c-row-layout, `issue-page-g.e2e.ts`). happy-dom lays
// nothing out and anchors nothing, so the browser row reads the picture; this reads the rule
// that keeps the page still: the tree draws nothing new until the press is over, the body the
// focus left included, and then the pressed row opens.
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
  // No question waits, so the page opens on the first row, its body open.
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
  await waitForRows(document.body);
});

// The architect's ruling on a press, as amended: a press on a control outside the outline - a
// view control, a control of Details, one under the outline - focuses that control as it goes
// down, and the focused row's body closing then shortened the page under the pointer: the press
// ended on something else, and the control never fired. The body and the row's acts stay drawn
// while the press is held and through its click, and the row is let go one task after the press
// ends. happy-dom lays nothing out, so the browser row reads the presses firing (c-focus-opens,
// `a body opens on focus and nothing opens on hover`); this reads the rule that keeps the page
// still, and that lets the row go once nothing is under the pointer any more.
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
  // Whether the row's body was drawn as each click of the control landed.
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
  // The panel goes back to the issue's own facts, as for any focus that leaves the outline for
  // anything but Details.
  expect(view.focusedNode()).toBeUndefined();

  // The press over, the row is let go: its body, its acts and its focused look.
  await waitFor(() =>
    expect(
      first.querySelector("[data-node-body]"),
      "the body stayed drawn after the press on a control outside the outline ended"
    ).toBeNull()
  );
  expect(first.querySelector("[data-row-acts]")).toBeNull();
  expect(first.querySelector("[data-node-card]")?.className).not.toContain(pageFocusedRow);
  await waitForRows(document.body);
});

// Tab is no press, so the focus leaving the outline by it lets go of the row at once - its body,
// its focused look and what a key reported at it, which lasts until the next key, and Tab is one
// (the reviewer's finding on e3136741, where both stayed drawn).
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
  await waitForRows(document.body);
});

// Decision 570: where Details stands beside the outline, the first Tab stop after a row is the
// box at the page's foot, and Details comes after the box. The outline let go of the row's facts
// as the focus went into the box, so Details drew the issue's by the time Tab reached it, and its
// controls for the row - "What references this row" among them - could not be reached by Tab.
// The facts stay while the focus is in the box, through each of its stops and on into Details.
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
  await waitForRows(document.body);
});

// The focus going on from the box at the page's foot to anywhere but Details or the outline is
// the reader leaving the row, as the focus going there from the row is.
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
  await waitForRows(document.body);
});

// Escape anywhere on the page closes at once the body a press outside the outline keeps, with
// the press still held; and the outline's own Escape leaves the outline from its row with
// nothing open after the focus has been out to a control and back.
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

  // Back by Shift+Tab, to the row the reader left, whose body opens again; on it, the outline's
  // own Escape leaves the outline and closes the body.
  await user.tab({ shift: true });
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(document.body);
  await waitFor(() => expect(first.querySelector("[data-node-body]")).toBeNull());
  await waitForRows(document.body);
});

// Safari focuses no button a press lands on, so a press on a control outside the outline takes
// the focus from the row to no control at all, and the blur names no element. A blur naming no
// element that a press caused keeps the body through the press's click, as any press's does, and
// lets the row go one task after the press ends; a blur with no press - a script's, as the
// browser rows' `focusThePage` makes - lets it go at once.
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
  // Something outside the outline that takes no focus, as a button does not in Safari.
  const words = "Words outside the outline";
  const plain = render(<p>{words}</p>).getByText(words);
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  const [first] = rowsFor(view.container, "comment-1");
  if (first === undefined) throw new Error("the first row is not drawn");
  await waitFor(() => expect(first.querySelector("[data-node-body]")).not.toBeNull());
  const blurredTo: (EventTarget | null)[] = [];
  first.addEventListener("focusout", (event) => blurredTo.push(event.relatedTarget));
  // Whether the row's body was drawn as each click on the words landed.
  const drawnAtClick: boolean[] = [];
  plain.addEventListener("click", () =>
    drawnAtClick.push(first.querySelector("[data-node-body]") !== null)
  );

  // A blur with no press closes the body.
  await act(async () => first.blur());
  expect(blurredTo).toEqual([null]);
  await waitFor(() => expect(first.querySelector("[data-node-body]")).toBeNull());

  // A press outside the tree, on what takes no focus, blurs the row to no element and keeps it
  // while it is held and through its click.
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
  await waitForRows(document.body);
});

// WCAG 2.1.1: every control of a row is out of the tab order, so `f` steps through the focused
// row's chips, then the links its words hold, then each control of the row that no key of the
// keymap presses - Change answer, Copy reference, a command's Copy - in the row's order, and the
// last stop comes back round to the first. Enter on the one it stopped on follows it or presses
// it. The link to CORE-7 reads as that issue's status mark and key, named by its key, its
// status's words and its title, which its own read gives, since the tree is drawn here with no
// batched read beside it (issue page decision 350: a reference reads as its name, the short form
// gone); an issue's name is its mark and key, its title in its accessible name.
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
  // A question the reader answered, so its row draws Change answer before its Reply, which `r`
  // presses, and Copy reference; its words link an issue, and it names a block of the spec.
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
            reading: { tree: readingOf("The spec block") },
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
  /** Presses `f` and reads what it left the focus on. */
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => Object.defineProperty(navigator, "clipboard", { configurable: true, value: original }),
      () => summary.mockRestore()
    );
  }
});

// WCAG 2.1.1: an open question's options are drawn on its own row, out of the tab order as
// every control inside a row is, and no key of the keymap presses one, so `f` steps to each
// while the writer answers the question, and Enter on the one it stopped on picks it in the
// writer's answer (`OutlineWriter.answer`).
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
  // The page opens on the question that waits on the reader, who answers it.
  await waitFor(() => expect(focusedRow(container)).toBe("ask-1"));
  await user.keyboard("a");
  await waitFor(() => expect(tree.writer()?.answer?.nodeId).toBe("ask-1"));
  // Every stop of `f` is a link or a control of the row, and the last comes back to the first,
  // so as many presses as the row draws of them reach every stop it has.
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
  await waitForRows(document.body);
});

// Home on the first row moves the focus to no other row, and from a chip `f` stopped on, the row
// already holds the focus through the chip: the row's own placing, which runs as a row takes the
// focus, does not run. A reader who scrolled the row off the screen from there is brought back
// to it by the key all the same (`moveToRow`), as by a key that moves the focus to another row.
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
            reading: { tree: readingOf("The spec block") },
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
  // happy-dom lays nothing out, so the first row's box is given once the reader has scrolled it
  // off: 400 px above the window's top. Every other box, and that one before, is empty.
  let scrolledOff = false;
  const off = { bottom: -360, top: -400 };
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
    // Scrolled by that much, the row stands whole inside the window.
    const by = scrolled.mock.calls[0]?.[1] ?? 0;
    expect(off.top - by).toBeGreaterThanOrEqual(0);
    expect(off.bottom - by).toBeLessThanOrEqual(window.innerHeight);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// A code block or table of the focused row's words whose content runs past its box keeps a tab
// stop of its own, so a reader on the keyboard can scroll it sideways; one whose content fits
// keeps none. On it, or on a link inside it, every key the browser scrolls by - the block, or the
// page where the block does not scroll the key's way - is the browser's: the page's keymap
// prevents none of them, and the tree moves no focus, folds nothing and says nothing. Escape from
// it gives the row back, and `j`, which scrolls nothing, still moves to the next row. happy-dom
// scrolls nothing, so a key left to the browser is what a unit case reads; the browser suite
// reads the scroll itself.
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
  // The comment holds a reply, drawn folded, so Right would unfold it and Left move to no row;
  // the second comment is the row after it.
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
  // The rules that make a block of a row's words scroll, which `useOutOfTabOrder` reads through
  // the computed style: happy-dom applies no rule of styles.css.
  const scrollers = "[data-node-words] pre, [data-node-words] table";
  const sheet = document.createElement("style");
  sheet.textContent = `${scrollers} { overflow-x: auto; }`;
  document.head.append(sheet);
  // A block keeps its tab stop only while its content runs past its box, and happy-dom lays
  // nothing out, so the code block's long line and the table are laid out past theirs from the
  // first pass on.
  const restoreOverflow = overflowing(scrollers);
  try {
    const { container } = renderTree(root);
    await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
    const [row] = rowsFor(container, "comment-1");
    if (row === undefined) throw new Error("the comment has no row");
    expect(row.getAttribute("aria-expanded"), "the comment's reply is drawn").toBe("false");
    /** The block of the focused row that keeps its tab stop under `name`, marked as kept. */
    const kept = (name: string): HTMLElement => {
      const block = row.querySelector<HTMLElement>(
        `[data-kept-scroller][tabindex="0"][aria-label="${name}"]`
      );
      if (block === null) throw new Error(`the focused row keeps no tab stop named "${name}"`);
      return block;
    };
    // The block the keys go to is the one the page keeps once the highlighter has answered.
    await waitFor(() => kept(SCROLLER_LABELS.code));
    await codeHighlightsSettled(row);
    const code = await waitFor(() => kept(SCROLLER_LABELS.code));
    const link = kept(SCROLLER_LABELS.table).querySelector<HTMLElement>("a[href]");
    if (link === null) throw new Error("the table draws no link");
    /** The rows as drawn, each with whether it is open: what a move or a fold changes. */
    const drawn = (): string[] =>
      [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
        (one) => `${one.dataset.rowKey} ${one.getAttribute("aria-expanded")}`
      );
    /** Presses `key` where the focus is, as the browser sends it, and answers the event once
     *  the page has heard it. */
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
      // `f` steps from the block to the row's one link, the table's.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => sheet.remove(), restoreOverflow);
  }
});

// A row whose node Enter puts the caret in - a block of one of the issue's documents, a statement
// and a check among them - carries `data-editable` (`useNodeEditing.ts`'s `nodeEditable`), which
// draws the cue that it takes typing (`styles.css`). A comment, a result and a child issue are no
// block of a document and take no caret, and a closed issue's documents are read-only, so none of
// its rows carries the mark.
test("a statement's and a check's rows carry data-editable, a comment's, a result's and a child's do not, and no row of a closed issue does", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const artifacts: Artifact[] = [
    specDocument,
    {
      ...specDocument,
      id: "artifact-verification",
      name: "Verification",
      slug: "verification",
    },
  ];
  const root = node({
    children: [
      node({
        children: [
          node({
            children: [node({ id: "result-1", text: "What the run saw.", type: "result" })],
            id: "verification#b-c1",
            state: "no-result",
            text: "The check of the statement.",
            type: "check",
          }),
        ],
        id: "spec#b-r1",
        statement: true,
        text: "A statement of the spec.",
        type: "requirement",
      }),
      node({ id: "comment-1", text: "The first words.", type: "comment" }),
      node({ id: "CORE-2", text: "The first child", type: "child_issue" }),
    ],
    id: KEY,
    type: "issue",
  });
  const marked = async (isClosed: boolean): Promise<(string | undefined)[]> => {
    try {
      const view = renderTree(root, { artifacts, isClosed });
      await waitForRows(view.container);
      // The check's own branch arrives folded; the reader opens it to draw its result.
      const [check] = rowsFor(view.container, "verification#b-c1");
      if (check === undefined) throw new Error("the tree drew no row of the check");
      await act(async () => check.focus());
      await user.keyboard("{ArrowRight}");
      await waitFor(() => expect(rowsFor(view.container, "result-1")).toHaveLength(1));
      const rows = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
      expect(
        rows.map((row) => row.dataset.nodeId),
        "the tree did not draw every row"
      ).toEqual(["spec#b-r1", "verification#b-c1", "result-1", "comment-1", "CORE-2"]);
      return rows
        .filter((row) => row.hasAttribute("data-editable"))
        .map((row) => row.dataset.nodeId);
    } finally {
      cleanup();
    }
  };

  expect(await marked(false), "the rows marked as taking typing on an open issue").toEqual([
    "spec#b-r1",
    "verification#b-c1",
  ]);
  expect(await marked(true), "a row of the closed issue is marked as taking typing").toEqual([]);
});

// A document's room can admit the page read-only, as the server does a page whose schema it
// cannot trust with writes, and then no block of that document takes typing: the page's row
// editor reports what the room admitted (`document-admission.tsx`), and every row of that
// document drops `data-editable`, not only the row being edited in, while another document's rows
// keep it. Before any room of a document has answered, Enter's rule alone marks its rows, and a
// later admission to write puts the mark back.
test("the rows of a document its room admitted read-only carry no data-editable, another document's still do, and an admission to write puts it back", async () => {
  setViewport(1440);
  const artifacts: Artifact[] = [
    specDocument,
    {
      ...specDocument,
      id: "artifact-verification",
      name: "Verification",
      slug: "verification",
    },
  ];
  const root = node({
    children: [
      node({ id: "spec#b-r1", statement: true, text: "A statement.", type: "requirement" }),
      node({ id: "spec#b-r2", statement: true, text: "Another statement.", type: "requirement" }),
      node({ id: "verification#b-c1", state: "no-result", text: "A check.", type: "check" }),
    ],
    id: KEY,
    type: "issue",
  });
  const every = ["spec#b-r1", "spec#b-r2", "verification#b-c1"];
  try {
    const view = renderTree(root, { artifacts });
    const marked = () =>
      [...view.container.querySelectorAll<HTMLElement>("[data-node-row][data-editable]")].map(
        (row) => row.dataset.nodeId
      );
    await waitForRows(view.container);
    expect(marked(), "before any room has answered, a block's row is not marked").toEqual(every);

    await view.admit(specDocument.id, true);
    await waitForRows(view.container);
    expect(
      marked(),
      "a row of the document its room admitted read-only is marked as taking typing, or another document's row is not"
    ).toEqual(["verification#b-c1"]);

    await view.admit(specDocument.id, false);
    await waitForRows(view.container);
    expect(
      marked(),
      "a row of the document its room admitted to write again is not marked as taking typing"
    ).toEqual(every);
  } finally {
    cleanup();
  }
});

test("Escape leaves the caret for the placement it was taken from, not the node's first row", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  // A check of the Verification document draws a state, and a requirement of the spec is a
  // statement (`isCheck`, `isStatement`): with neither, the outline folds the branch away.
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
  await waitForRows(view.container);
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
  await waitForRows(document.body);
});

/** An Escape that ends an input-method composition, as the browser sends it to `target`. */
function composingEscape(target: Element): void {
  target.dispatchEvent(
    new KeyboardEvent("keydown", { ...COMPOSING, bubbles: true, cancelable: true, key: "Escape" })
  );
}

// The tester's finding at #4205's 2ff6850a, on the ruling that a key that ends an input-method
// composition acts on nothing: a reader typing in Japanese, Chinese or Korean in a row's editor
// presses Escape to drop the candidate the input method shows, and that Escape is the input
// method's. At 2ff6850a the editor's own Escape (`useNodeEditing.ts`'s `leave`) reads the key
// alone, so it ends the editing and takes the caret out mid-word. A plain Escape after it ends the
// editing, with the focus back on the row.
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
  await waitForRows(view.container);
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
  await waitForRows(document.body);
});

// Safari sends the Escape that ends a composition after the composition's end, unmarked -
// `isComposing` false - with keyCode 229 (WebKit bug 165004), as the title's editor reads it
// (`IssueTitleRow.tsx`): that Escape is the input method's as well, and leaves the editing and
// the focus as they were. A plain Escape after it ends the editing, with the focus on the row.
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
  await waitForRows(document.body);
});

// A press on another row while a row is edited ends the editing once the press is over, as Tab
// out of the editor's box does, and the focus stays where the press put it. Left on, the edited
// row kept its editor's box open, and an Escape pressed on the row the press focused was taken
// for the edited row: it gave that row the focus back, where Escape on a row leaves the outline.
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
  // The press is over a task after its click.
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
  await waitForRows(document.body);
});

// A press outside the outline leaves the row edited. Enter on the row being edited set the editing
// it already had: nothing ran again to put the caret in, and the row said nothing. It puts the
// caret in the node's block again, as the first Enter did.
test("a press outside the outline, then Enter on the row being edited, puts the caret in its block again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  // Something outside the outline that takes no focus.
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
  // An editor drawn anew for the row draws the document once it has read it.
  if (drawn.querySelector('[data-block-id="r1"]') === null) await drawStatementBlocks(drawn);
  await waitFor(() =>
    expect(
      document.activeElement === drawn && caretBlock() === "r1",
      "Enter on the row after a press outside the outline put no caret in its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing is not on").toBe("artifact-spec");
  await waitForRows(document.body);
});

// A press the editing goes on through is the editor's own: one on a control the editor draws in
// the box it scrolls in, where it draws the action bar for its selection too. It leaves the
// editing on once it is over, with the focus where it put it; a press on the outline outside that
// box - here, on the tree's own blank space - ends it.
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
  // The document the row is edited in, and whether the row still holds an editor.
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
  await waitForRows(document.body);
});

// A press in Details while a row is edited ended the editing once it was over, as any press
// outside the editor's box did: the margin draws the document's threads, and the composer the
// reader opened on their selection, only while the page draws the document's editor, so the
// composer and the thread pressed went off the page under the pointer. A press outside the
// outline ends nothing, and the focus stays where it put it; a press on another row of the tree
// still ends the editing once it is over.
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
  // The document the row is edited in, and whether the row still holds an editor.
  const editing = () => [
    view.edited.at(-1),
    statement.querySelector('[contenteditable="true"]') !== null,
  ];

  await user.click(card);
  // The press is over a task after its click.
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
  await waitForRows(document.body);
});

// Details takes the focus from the row's editor as it opens, and a press on Details' own words
// moves the page's selection into them and the focus to the page's body. The focus Details gave
// back to the editor as it closed then put the caret at the node's block's start, and the words
// typed next went in there rather than where the reader had left off. The caret comes back at the
// place the editor kept, as the editor's own.
test("the focus given back to a row's editor after a press in Details brings the caret back where the reader left it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await editLive(user);
  await user.keyboard("{Shift}");
  await select(wordsOf(editable, "r1"), 5);
  // Details beside the outline, with its heading and its Close.
  const details = render(
    <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <h2>Details</h2>
      <button type="button">Close</button>
    </aside>
  );
  const heading = details.getByRole("heading", { name: "Details" });
  // Opening Details puts the focus on its Close (`margin/Margin.tsx`).
  await act(async () => details.getByRole("button", { name: "Close" }).focus());
  await user.click(heading);
  // The press is over a task after its click.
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
  await waitForRows(document.body);
});

/** Gives `editable` the focus as a script does - Details' Close gives it back to where Details
 *  took it from (`margin/Margin.tsx`) - and moves the page's selection as a browser does then: a
 *  selection that stands outside the editable once the editable holds the focus goes to its start,
 *  a reset ProseMirror reads as one (`prosemirror-view`'s `DOMObserver.flush`), and the move is
 *  reported. happy-dom moves no selection on a focus, so that move is made here. Waits out
 *  ProseMirror's own look at the selection, 20 ms after its editable takes the focus. */
async function focusByScript(editable: HTMLElement): Promise<void> {
  await act(async () => editable.focus({ preventScroll: true }));
  if (!editable.contains(window.getSelection()?.anchorNode ?? null)) await select(editable, 0);
  await waitInAct(30);
}

// A press in Details between Enter and the caret's placement keeps the editing and puts off the
// caret: none goes in while the reader is out there (decision 348 (2), and the tester's case
// beside the editor's hold, below). The reader coming back to the row - Details' Close gives the
// focus back to it, or they press in the row's editor box - asks for the caret again, as Enter on
// the edited row does: it goes in the node's block where Enter puts it, the block's start, and
// the reader's acts are counted from then, so a caret the editor moves out of the block before
// they act goes back to the block's start, as it does after Enter.
const COMING_BACK: readonly (readonly [
  name: string,
  comeBack: (user: UserEvent, row: HTMLElement, editable: HTMLElement) => Promise<void>,
])[] = [
  [
    "the focus Details' Close gives back to the row",
    // The script's focus on the row stands for Details' Close giving the focus back, which that
    // Close does by script (`margin/Margin.tsx`): no Close is drawn or pressed here.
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
      // The press is over a task after its click.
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
      await waitForRows(document.body);
    } finally {
      cleanUpInOrder(cleanup, () => load.mockRestore());
    }
  });
}

// The fold control, Let it close and the row's other controls prevent their `mousedown`'s
// default, so a press on one leaves the focus where it was. A press on one while a row is edited
// left the focus in the row's editor, and ending the editing at that press's end took the editor's
// box off the page with the focus in it, which the browser dropped to the page's body. A press
// that leaves the focus in the editor keeps the editing.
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
  // The press is over a task after its click.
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
  await waitForRows(document.body);
});

// The focus can come back to the row being edited with the editing still on - a script's focus
// on it, which is no act of the reader's - and Enter there set the editing it already had, so
// no caret went in. It puts the caret in the node's block again, as the first Enter did.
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
  await waitForRows(document.body);
});

// The row being edited listens for Escape before its editor does, so the editor cannot cancel
// it. Read for every Escape in the tree, it took one pressed on another row while the row was
// edited - a press on that row held down, which ends the editing only once it is over - for the
// edited row's, and gave that row the focus back. An Escape on another row is the keymap's, which
// leaves the outline from it.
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
  await waitForRows(document.body);
});

// A focus that reaches another row of the tree with no press - an address's landing on a node of
// this issue, which focuses its row by script a frame after a link in the row's editor is
// followed, or any other script's focus - ends the editing, as a press there does. Left on, the
// tree held every row the focus came to as the one being edited: a Tab out of the tree kept that
// row's body and its facts in Details, and the page held the document's editor for a row the
// reader had left.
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
  await waitForRows(document.body);
});

// The focus entering another row while a press is held is the press's to end with: the editing
// ends once the press is over, as a press on that row ends it, and not before, so the editor's
// box leaves no row while the pointer is still down. The press here goes down in the row's own
// editor, which ends nothing of itself, and a script moves the focus to another row while it is
// held.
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
  // The press is over a task after its click.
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
  await waitForRows(document.body);
});

// The keymap's Escape for a row's editor named the row Enter took the caret from until its own
// run let go of it, which never ran: the row's own listener takes the key first. It was offered
// from then on in any editable of the page, and an Escape in an editor outside the outline took
// the focus to that row. It is offered in an editable inside the outline alone, while a row is
// edited, and the editing's end gives the row its focus back.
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
  await waitForRows(document.body);
});

// The tester's red row on c-keys (`the caret Enter puts in a statement deep in its document
// stays on screen while the reader writes`): the row the reader is editing in grows as they
// write, and put back at its top at each change of its size (`NodeRow.tsx`'s
// `useRowOnScreen`) it took the caret off the screen. The editor keeps its caret on screen, and
// the row places nothing of its own. happy-dom lays nothing out and observes no size, so the
// row's box is given, and each size observer still observing is called by hand once it grows.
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
  // The statement's row 100 px down and 40 px tall, whole on the screen, until it grows to three
  // windows' height, its foot far below the window's.
  let grown = false;
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sizes.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// The tester's red row on c-keys (`a row that edits a statement is no taller than the window,
// and the page around it stays put`): the editor a row takes holds the whole
// document, and drawn whole in the row it made the row as tall as the document. Its box reaches
// from where it stands down to the box at the foot of the window, and is scrolled - the box, not
// the page - to the node's block, with the caret there; a row so low that less than half the
// room is left under it gets half the room, and the page is scrolled just far enough to show it.
// The editor is made editable before it has read its document, and holds no block for the caret
// or the box until then, so nothing is placed until it has drawn the document's blocks.
// happy-dom lays nothing out, so the row, its box, and the block 1,500 px down the document it
// scrolls, are given (`pageAroundEditingRow`), here a row that draws nothing over or under its box.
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
    // The row's editor, and then the document's text in it, once the editor has read it.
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

    // Low on the screen, with less than half the room under it.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});

// The tester's red row `a row that edits a statement is no taller than the window, and the page
// around it stays put`, its second half: the row's body - its facts, Keep open, Copy reference -
// stands under its editor's box, and a box held to the room under its top alone left that body
// under the window: a long statement the reader moved to and edited made a row of 971 px in a
// window 900 px tall. The box is held so the whole row fits the room between the band and the
// foot: a row whose top is at the band gets the room less what the row draws over and under its
// box, and the page moves not at all.
test("a row whose body stands under its editor's box is no taller than the room", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  // The row's top at the band, 60 px down: 2 px of it over the box, and a body of 120 px under it.
  const layout: RowLayout = { above: 2, below: 120, drawn: 3000, stands: 62 };
  const page = pageAroundEditingRow(layout);
  try {
    const { box } = await heldEditorBox(user, page);
    expect(box.style.maxHeight, "the box leaves the row taller than the room").toBe(
      `${page.room - layout.above - layout.below}px`
    );
    expect(page.scrolled, "the page around the row moved").not.toHaveBeenCalled();
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});

// Low on the screen, with less than half the room the row leaves its box under the box's top
// once the body under it is counted: the box takes that half, and the page is scrolled just as
// far as brings the whole row, its body too, over the foot's box.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});

// A body taller than the room leaves the box no room at all: the box still takes three of the
// editor's lines (`node-caret.ts`'s `LEAST_BOX_LINES`), and the page, which shows that box
// already, stays where it was.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});

// A line height of `normal`, which a computed style keeps as the word rather than a length, is
// read as 1.2 times the editor's font size (`node-caret.ts`'s `NORMAL_LINE_HEIGHT`): the box under
// a body taller than the room takes three lines of 1.2 x 20 px.
test("a box held to three of the editor's lines reads a line of normal height as 1.2 times the editor's font size", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const layout: RowLayout = { above: 2, below: 0, drawn: 3000, stands: 62 };
  const page = pageAroundEditingRow(layout);
  layout.below = page.room + 100;
  try {
    const { box } = await heldEditorBox(user, page, { fontSize: "20px", lineHeight: "normal" });
    expect(
      box.style.maxHeight,
      "the box of an editor whose lines are of normal height is not three lines of 1.2 times its font size"
    ).toBe("72px");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});

// The body can grow after the editor opened, as the page's reads answer - a requirement's counts
// come with the coverage read - and the second look after the editor's drawing settles holds the
// box again, so the row still fits the room.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});

/** Where the statement's row and its editor stand on the window, laid out by hand: the editor's
 *  box `stands` px down the window, the row `above` px over the box's top and `below` px - its
 *  body - under the box's foot, and the editor's drawing of the document `drawn` px tall, which
 *  the box is as tall as until it is held to a height. A case moves them as it goes. */
interface RowLayout {
  above: number;
  below: number;
  drawn: number;
  stands: number;
}

/** How tall a line of the editor `heldEditorBox` draws is. */
const EDITOR_LINE = 24;

/** The page around the statement's row while it holds its editor (`pageAroundEditingRow`). */
interface EditingPage {
  /** How far down the window the box at the foot starts. */
  readonly floor: number;
  /** Calls by hand the size observers watching `target`, or every one (`sizesByHand`). */
  readonly resized: (target?: Element) => Promise<void>;
  /** Puts back what the page was laid out by. */
  readonly restore: () => void;
  /** The room between the band at the top and the box at the foot. */
  readonly room: number;
  /** The page's scroll, which moves nothing. */
  readonly scrolled: Mock<typeof window.scrollBy>;
}

/**
 * The page around the statement's row while it holds its editor, by hand, since happy-dom lays
 * nothing out and observes no size: the row, its editor's box, the editor's drawing and the
 * statement's block 1,500 px down the document stand where `layout` says, and nothing else
 * draws; the page's scroll is watched and moves nothing; its size observers are called by hand
 * (`sizesByHand`), as the second look after the drawing above the block settles watches the
 * editor's size; and a band of 60 px stands at the top, over a box of 100 px at the foot.
 * Answers the line the foot's box starts at, the room between the two, the page's scroll, its
 * size observers, and what puts it all back.
 */
function pageAroundEditingRow(layout: RowLayout): EditingPage {
  const boxRect = (box: HTMLElement) => {
    const cap = Number.parseFloat(box.style.maxHeight);
    return new DOMRect(0, layout.stands, 800, Number.isNaN(cap) ? layout.drawn : cap);
  };
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
    restore: () =>
      cleanUpInOrder(
        () => sizes.restore(),
        () => boxes.mockRestore(),
        () => scrolled.mockRestore(),
        () => published.removeProperty(IDENTITY_HEIGHT_PROPERTY),
        () => published.removeProperty(FOOT_HEIGHT_PROPERTY)
      ),
    room: floor - 60,
    scrolled,
  };
}

/** The statement's row on `page` with Enter pressed on it, once its editor - an editable drawn in
 *  `style`, by default in lines of `EDITOR_LINE` px - has drawn the statement's document and the
 *  row has held the editor's box to a height. The page's scroll is watched from the drawing on:
 *  the move to the row before it placed the row as every move does. Answers the box and the
 *  editable. */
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

/** Blocks of the statement's document as its editor draws them, each by its `data-block-id` and
 *  its words: by default the words above the statement (`r0`), then the statement (`r1`). */
type StatementBlocks = readonly (readonly [id: string, words: string])[];

const STATEMENT_BLOCKS: StatementBlocks = [
  ["r0", "The words above the statement."],
  ["r1", "A statement of the spec."],
];

/** A comment and then a statement of the spec, with Enter pressed on the statement's row, once
 *  the row's editor - `editor`, a plain editable unless given - has drawn `blocks`, and Enter's
 *  caret is in the statement's block (`r1`). Answers the editor's editable. */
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

/** `editStatement` with a plain editable as the row's editor and `after` under the statement,
 *  answering the tree as well as the editable. */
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

/** A comment and then a statement of the spec, and `after` under them where given, with Enter
 *  pressed on the statement's row, once the row holds its editor, `editor`. Answers the tree and
 *  the editor's editable. The document's own editor (`LiveEditor`) loads its library on its first
 *  use, which can take more than a second. */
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

/** Draws `blocks` of the statement's document in the row's `editable`, as its editor does once it
 *  has read it. */
function drawStatementBlocks(
  editable: HTMLElement,
  blocks: StatementBlocks = STATEMENT_BLOCKS
): Promise<void> {
  return act(async () => appendBlocks(editable, blocks));
}

/** Draws `blocks` in `editable` at once, with no task on after: a case that follows the drawing
 *  within its task - an editor handed over, or taken out, in the task it drew in - goes on from
 *  here. */
function appendBlocks(editable: HTMLElement, blocks: StatementBlocks = STATEMENT_BLOCKS): void {
  for (const [id, words] of blocks) {
    const block = document.createElement("p");
    block.dataset.blockId = id;
    block.textContent = words;
    editable.append(block);
  }
}

/** The block of the editor the caret is in, by its `data-block-id`: the block of the text it is
 *  in, or the block it is in itself where that block holds no text. */
function caretBlock(): string | null | undefined {
  const anchor = window.getSelection()?.anchorNode;
  const element = anchor instanceof Element ? anchor : anchor?.parentElement;
  return element?.closest("[data-block-id]")?.getAttribute("data-block-id");
}

/**
 * An editor made again in the row's place (`doc/ProofDocument.tsx`'s teardown, and the next
 * connection's editor after it). The editable leaves the page, and Chromium sends it a focusout
 * that names nothing, drops the focus to the page's body, and moves the caret out to where the
 * editable stood, as the DOM moves every range in a node taken out of it; happy-dom drops the
 * focus alone, so the focusout and the caret's move are made here. The stand-in editor keeps its
 * one editable, so it comes back in the same place.
 */
function remakeInPlace(editable: HTMLElement): Promise<void> {
  return act(async () => {
    const wrapper = document.createElement("div");
    editable.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
    editable.parentElement?.replaceChild(wrapper, editable);
    window.getSelection()?.collapse(wrapper, 0);
    wrapper.append(editable);
  });
}

/** An editor that reads its own selection as ProseMirror does: from the document's
 *  `selectionchange`, while it holds the focus, and from nothing else. `own.block` is the block
 *  of that selection, which is what a key the editor handles itself acts on, and `own.offset`
 *  its anchor's offset. */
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

/** Drops the `selectionchange` happy-dom reports inside the call that moves the selection: a
 *  browser reports a move a task after it, so no listener hears it in the task that made it. A
 *  report dispatched apart from such a call is heard. Answers what restores happy-dom's own. */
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
  return () =>
    cleanUpInOrder(
      () => document.removeEventListener("selectionchange", drop, { capture: true }),
      ...spies.map((spy) => () => spy.mockRestore())
    );
}

// The editor reads a caret put in it only once the browser reports the move - ProseMirror's
// observer listens for the document's `selectionchange` - which a browser does a task later, and
// until then a key the editor handles itself acts on the editor's own selection: measured in
// Chromium on a busy page, the editor held the focus with its selection at the top of the
// document for 0.27 to 0.84 s after Enter, and ten Deletes pressed then removed the spec's first
// heading. The editor takes Enter's caret as its own in the task that puts it there. happy-dom
// reports a move inside the call that makes it, so that report is dropped here, as no listener
// hears a browser's in that task.
test("the editor takes Enter's caret in a statement as its own in the task that puts it there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const restore = dropSelectionReports();
  const own: { block?: string | null } = {};
  try {
    await editStatement(user, <ReportReadingEditor own={own} />);
    expect(own.block, "the editor's own selection is not in the statement's block").toBe("r1");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

// A statement whose block holds no text - an empty paragraph - has no text to put Enter's caret
// in, and an editor given the focus with no caret put in it takes the next key wherever the
// browser puts its own caret, outside the node's block. The caret goes in the block itself, which
// the editor reads as a place in that block, in the task that puts it there.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

/** A comment, a statement of the spec and a second comment, with Enter pressed on the
 *  statement's row and the frame after it run, while the row's editor - `editor`, a plain
 *  editable handed to the row unless given - has drawn none of the document yet. Answers the tree
 *  and that editable. */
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

// A key the reader presses after Enter and before the row's editor has drawn the document, which
// takes the focus out of the row - `j` to the next row - is them moving on. The caret Enter put
// in the statement once the editor had drawn it took the focus back from the row `j` moved to,
// and the letters they typed next went into the statement, which is saved to the shared
// document. The first look for the caret after that ends the editing instead, and the focus stays
// on the row `j` moved it to.
test("a key that takes the focus out of the row before its editor has drawn the document ends the editing, and the focus stays where the key put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));
  // The editor draws the document a frame later.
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
  await waitForRows(document.body);
});

// A key that leaves the focus on the row - Delete pressed the moment Enter is, as the browser row
// on a slowed page presses it - is one for the statement: the caret goes into the node's block
// once the editor has drawn the document, all the same.
test("a key that leaves the focus on the row before its editor has drawn the document still has the caret put in the node's block", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  await user.keyboard("{Delete}");
  expect(focusedRow(view.container), "Delete moved the focus off the row").toBe("spec#b-r1");
  // The editor draws the document a frame later.
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "a Delete pressed before the editor drew the document kept the caret out of the statement"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
  await waitForRows(document.body);
});

// The editor draws the document's blocks once it has read it, and may draw others before the
// node's. A caret put in it before it has drawn the node's block goes to the document's first
// text, and the keys the reader presses next edit the top of the document, which is saved to the
// shared document. No caret goes into the editor, and no focus, until it has drawn the node's
// block: the focus stays on the row, where no key edits the document, and the caret goes into
// the node's block once it is drawn.
test("Enter puts no caret in the row's editor until it has drawn the node's own block, and then puts it there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  // The editor draws the words above the statement first.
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
  // And the statement a frame later.
  await drawStatementBlocks(editable, [["r1", "A statement of the spec."]]);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "the caret did not go into the statement once the editor drew its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
  await waitForRows(document.body);
});

// A press that takes the focus out of the outline before the row's editor has drawn the
// document ended the editing, and the editor's box and the threads Details draws beside the
// document's editor went off the page. Under decision 348 (2) such a press keeps the editing, as
// it does once the caret is placed, and puts off the caret: none goes in once the editor draws,
// and the focus stays on the control pressed. The tree keeps the row being edited as it is - its
// focused look, its open body and its facts in the panel. The editor's hold is held back until
// the editor has drawn the statement and goes on before the wait, as in the tester's case beside
// the hold (below), so a caret would go in by then were it not put off.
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
    // The editor draws the document a frame later, and its hold goes on then.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// The same where the editor never draws the document at all after the press: the row is looked
// at a task after the press has ended with nothing drawn, which ended the editing; it keeps it.
test("a press out of the outline keeps the editing of a row whose editor never draws the node's block, with the focus where the press put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await enterBeforeDrawn(user);
  const { control } = controlOutside();
  const statement = rowsFor(view.container, "spec#b-r1")[0];
  if (statement === undefined) throw new Error("the statement's row is not drawn");
  await user.click(control);
  expect(document.activeElement === control, "the press did not focus the control").toBe(true);
  // The press is over a task after its click, and the row is looked at then.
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
  await waitForRows(document.body);
});

// The class search of #4205's 2fffbc34: a key the reader pressed while a press out of the
// outline was still held, before the row's caret was placed, was read as the act that took the
// focus off the row, and the editing ended once the press was over, where the press alone puts
// off the caret. A key pressed while a press is held is part of that press: the editing stays,
// and no caret goes in once the editor has drawn the statement and its hold is on.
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
    // The press is over a task after it ends, and the row is looked at then.
    await waitInAct(20);
    expect(
      view.edited.at(-1),
      "a key pressed while the press out of the outline was held ended the editing"
    ).toBe("artifact-spec");
    // The editor draws the statement, and its hold goes on.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// A press on another row of the tree before the row's editor has drawn the node's block ends the
// editing once the press is over, a task after its click, as the tree lets go of a row a press
// left (`useReleaseFocus`). Until the caret is placed the editor's box stands in the row as tall
// as what the editor has drawn, and the editing ending a task after the press went down took that
// box out of the row with the pointer still down: the row below rose under the pointer, and the
// click landed on something else. happy-dom lays nothing out, so what is under the pointer as the
// press ends is given: the row below's words while the edited row holds the editor's box, and the
// words below the outline once the box has left the row.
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
  // The editor draws the words above the statement, and not the statement.
  await drawStatementBlocks(editable, [["r0", "The words above the statement."]]);
  await nextFrame();
  const underPointer = () =>
    statement.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`) === null ? below : next;

  await user.pointer({ keys: "[MouseLeft>]", target: next });
  expect(focusedRow(view.container), "the press did not focus the row below").toBe("comment-2");
  // The press is held over a few frames, as a reader's is.
  await nextFrame();
  await nextFrame();
  await user.pointer({ keys: "[/MouseLeft]", target: underPointer() });
  expect(
    clicks,
    "the editing ended while the press was held, and its click landed below the row"
  ).toBe(1);

  await waitFor(() => expect(view.edited.at(-1), "the editing did not end").toBeUndefined());
  expect(focusedRow(view.container), "the focus left the row pressed").toBe("comment-2");
  await waitForRows(document.body);
});

// The row is looked at after each focus move off it, and not only after the reader's first act,
// until the caret is placed: a first act may leave the focus on the row - Shift, Delete - and a
// later one take it out of the outline before the editor has drawn the node's block. Looked at
// after the first act alone, the row of an editor that never draws that block kept the editing
// on, and the tree kept the row - its body, its focused look and its facts in the panel - with
// the focus on the control Tab moved it to. Tab from the row stops in its editor first, where
// the focus is still the row's, and the Tab after that leaves the outline.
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
  await waitForRows(document.body);
});

// A control inside the row is somewhere the reader moved to as well: `Shift+C` focuses a
// change's own box, and `f` steps to the row's links and controls. The caret placed once the
// editor drew took the focus from it, and the words written there went into the shared
// document. The case stands the row's own Keep open for such a control: a key of the reader's,
// then the focus on it.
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
  await waitForRows(document.body);
});

// The box the row's editor is drawn in is the row's own, unlike a control inside the row: a
// press of the reader's in it before the editor has drawn the node's block is no move off the
// row, and the caret goes into that block once it is drawn, with the editing on - a key may edit
// the node's own block alone.
test("a press inside the row's editor before it has drawn the node's block keeps the editing on, and the caret goes into that block once it is drawn", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  await user.click(editable);
  expect(view.edited.at(-1), "the press inside the editor ended the editing").toBe("artifact-spec");
  expect(document.activeElement, "the press did not focus the editor").toBe(editable);
  // The editor draws the document a frame later.
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "the caret did not go into the statement once the editor drew its block"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
  await waitForRows(document.body);
});

// Only an act of the reader's ends the page's own placing of the caret. A focus a script gives a
// control out of the row before the row's editor has drawn the document is no reader moving on:
// the editing goes on, and the caret goes into the node's block once the editor has drawn it.
test("a focus a script moves out of the row before its editor has drawn the document leaves the editing on, and the caret goes into the node's block", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, view } = await enterBeforeDrawn(user);
  const { control } = controlOutside();
  await act(async () => control.focus());
  expect(document.activeElement, "the script did not focus the control").toBe(control);
  // The editor draws the document a frame later.
  await nextFrame();
  await drawStatementBlocks(editable);
  await waitFor(() =>
    expect(
      document.activeElement === editable && caretBlock() === "r1",
      "a focus a script moved before the editor drew the document kept the caret out of the statement"
    ).toBe(true)
  );
  expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
  await waitForRows(document.body);
});

// Two things the editor does to the caret Enter put in a node before the reader has done
// anything. An editor is made again in the row's place (`doc/ProofDocument.tsx`'s teardown, and
// the next connection's editor after it): the old editable leaves the page, and the focus falls
// to the page's body. And ProseMirror writes its own selection over a caret it has not read yet -
// its focus handler, 20 ms after the focus, and its redraws - which moves the caret out of the
// node's block. The editor takes Enter's caret as its own in the task that puts it there (above),
// and a caret moved out of the block all the same goes back: until the reader acts the row puts
// the caret back at the start of the node's block; from their first act the caret is where the
// editor leaves it inside that block, and a move out of it stops at the block's nearer end
// (below).
test("a caret the editor drops or moves goes back to the node's block until the reader acts", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const editable = await editStatement(user);
  const caretInStatement = () => document.activeElement === editable && caretBlock() === "r1";
  // The editor's own selection, from before the caret went into the statement, written back,
  // and the browser reporting it.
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

  // The reader presses a key: the caret is where the editor leaves it inside the node's block
  // from then on, five characters into the statement, and not put back at the block's start.
  await user.keyboard("{Shift}");
  const statement = wordsOf(editable, "r1");
  await select(statement, 5);
  expect(
    window.getSelection()?.anchorOffset,
    "the caret was moved back after the reader acted"
  ).toBe(5);
  await waitForRows(document.body);
});

/** The statement's document with words above the statement and words below it. */
const BLOCKS_AROUND: StatementBlocks = [
  ["r0", "The words above the statement."],
  ["r1", "A statement of the spec."],
  ["r2", "The words below the statement."],
];

/** The words of block `id` the row's `editable` draws. */
function wordsOf(editable: HTMLElement, id: string): Text {
  const words = editable.querySelector(`[data-block-id="${id}"]`)?.firstChild;
  if (!(words instanceof Text)) throw new Error(`the editor draws no ${id}`);
  return words;
}

/** A move of the selection from `anchor` to `focus`, the browser reporting it. */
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

/** Where the selection's anchor and its focus stand, each as its block's id and its offset:
 *  `r1:5` is five characters into r1's words, and an end on an element rather than in words reads
 *  `r1(element):0`. A comparison that fails prints what it compared, and a happy-dom node printed
 *  is the whole page it is in, which ran the test process out of memory: so no node is compared,
 *  only where it stands. */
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

/** Presses `key` in the row's `editable`, and answers whether it is left to the editor and the
 *  browser: false where the row refused it, or made the move it names itself. */
function pressIn(editable: HTMLElement, key: string, modifiers: KeyboardEventInit = {}): boolean {
  return editable.dispatchEvent(
    new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...modifiers })
  );
}

/** A block of a document as the room holds it, in ProseMirror's JSON: its type, its attributes -
 *  its `blockId` among them, and a typed block's `block[]` pointers as the array they are - and
 *  what it holds. */
interface LiveBlock {
  readonly attrs?: Readonly<Record<string, string | number | readonly string[]>>;
  readonly content?: readonly (LiveBlock | LiveText)[];
  readonly type: string;
}

/** A run of a block's words. */
interface LiveText {
  readonly text: string;
  readonly type: "text";
}

/** `block` as the room holds it: a Yjs element of its type and attributes, holding its words and
 *  its blocks, as y-prosemirror writes a document there. Yjs holds an attribute of any value, a
 *  heading's level as the number it is, where its own types name strings alone. */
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

/** A paragraph `blockId` of `words`. */
function paragraph(blockId: string, words: string): LiveBlock {
  return { attrs: { blockId }, content: [{ text: words, type: "text" }], type: "paragraph" };
}

/** A heading `blockId` of `words`, at `level`. */
function heading(blockId: string, level: number, words: string): LiveBlock {
  return { attrs: { blockId, level }, content: [{ text: words, type: "text" }], type: "heading" };
}

/** The statement's document, as the room holds it, with words above the statement and words
 *  below it: `statement` is the statement's own block, `r1`. */
function liveBlocks(
  statement: LiveBlock = paragraph("r1", "A statement of the spec.")
): LiveBlock[] {
  return [
    paragraph("r0", "The words above the statement."),
    statement,
    paragraph("r2", "The words below the statement."),
  ];
}

/** The room's copy of a document and the browser's, each update to either relayed to the other
 *  as the room relays a browser's (`doc/editor.test.ts`), and the row's editor of it, once made. */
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

/** The document's own editor (`doc/editor.ts`), made as `ProofDocument` makes it for the row: the
 *  room holds the document - `blocks` - before the editor is made, as it does once it has synced,
 *  and the editor is handed to the row as it is constructed, before its build draws a block
 *  (`constructed`, through `beforeBuild`), and again once built (`handle`), bound to the room's
 *  marks (`bindRemoteMarks`). */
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

/** The row's editor once the document has made it (`LiveEditor`'s `handle`), else `missing`
 *  thrown: the row takes the editor as it is constructed, so its caret can go in before the
 *  build ends and the editor is made. */
function madeEditor(room: LiveRoom, missing: string): Promise<EditorHandle> {
  return waitFor(() => {
    if (room.editor === undefined) throw new Error(missing);
    return room.editor;
  });
}

/** Enter on the statement's row, as `editStatement` does, with the document's own editor drawing
 *  `blocks` for it. Answers the editor's editable, its view and the room. */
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

/** Each block of `view`'s document, in order: its depth, its id (`-` for none), its type - a
 *  heading's with its level - and a text block's words, a hard break read as a new line. Strings,
 *  never nodes, are what a case compares. */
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

// The row's editor is the document's whole editor, and Ctrl+Home and Ctrl+End moved its caret to
// the top and the foot of the whole document: measured on a preview, Ctrl+Home put it before the
// spec's `## Summary`, and a `Y` typed then made it `## YSummary`, out of the box above the row.
// They move the caret to the start and the end of the node's own block, and so do Meta's and a
// Mac's Meta+Up and Meta+Down, as the editor's own in the same task; with Shift held they extend
// the selection there. happy-dom reports a move inside the call that makes it, and that report is
// dropped, as no listener hears a browser's in that task.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

// Ctrl+A selected the whole document, and a letter typed then replaced it. It selects the node's
// block's text alone, and so does Meta+A, a Mac's. A Mac's Ctrl+A is the editor's own move to the
// start of the line's paragraph (`prosemirror-commands`' `macBaseKeymap`), which stays inside the
// block, and it is left to the editor there.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => Reflect.deleteProperty(navigator, "platform"));
  }
});

/** The statement's words laid out on two lines, as a browser draws a caret's box at each place
 *  in them: the first ten characters on the line from 100 to 120 px down, the rest on the line
 *  from 120 to 140 px. happy-dom lays nothing out. Answers what restores happy-dom's own. */
function statementOnTwoLines(statement: Text): () => void {
  const boxes = spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
    const top = this.startContainer === statement && this.startOffset > 10 ? 120 : 100;
    return [new DOMRect(0, top, 0, 20)] as unknown as DOMRectList;
  });
  return () => boxes.mockRestore();
}

// Up from the first line of the node's block and Down from its last, Left at its start and Right
// at its end took the row's caret into the blocks beside it - measured on a preview, Up after Left
// put it before a heading above the statement - and PageUp and PageDown a page away. Each is
// refused there, and the caret stays where it was; inside the block each is the editor's. With
// Shift held, Up on the first line and Down on the last extend the selection to the block's end
// they stop at.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, lines);
  }
});

/** Types `text` at the editor's own selection as the editor takes typed text: each letter offered
 *  to its input rules (`handleTextInput`, which the editor calls as it reads the letter the browser
 *  put in the page), and put in where no rule takes it. */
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

/** `before`, the blocks `blocksOf` reads, with block `id`'s line, `0 id paragraph: …`, now
 *  holding `words`. */
function withWords(before: readonly string[], id: string, words: string): string[] {
  return before.map((line) =>
    line.startsWith(`0 ${id} `) ? line.replace(/: .*$/s, `: ${words}`) : line
  );
}

// Backspace at the node's block's start and Delete at its end, Ctrl's too, joined it to the block
// beside it. The editor holds every edit of its own to the block (`holdEditsToBlock`), so each
// leaves the document as it was there; inside the block they are the browser's, and a letter
// typed goes in.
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
  await waitForRows(document.body);
});

// Enter splits the block the caret is in, and in a block that is its own paragraph - a
// decision's heading - the second half is a new block after the node's, with the caret in it.
// The editor refuses it there (`holdEditsToBlock`); Shift+Enter in a paragraph is a line break
// inside the block, and goes in.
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
  await waitForRows(document.body);
});

// A typed block holds its paragraphs, and no split crosses its sides: Enter in it makes a
// paragraph inside it, and so does a paste of two paragraphs, which the editor lets in.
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
  await waitForRows(document.body);
});

// Milkdown lowers a heading a level for Delete or Backspace at its start (DowngradeHeading), makes
// it a paragraph for Ctrl+Alt+0, and a heading of another level for `# ` typed at its start; and
// Shift+Enter puts a line break in it, which stores as a heading of two lines. The editor refuses
// each in the node's heading (`holdEditsToBlock`), and leaves every block as it was; a letter
// typed goes in.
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
  // Milkdown names the heading from its words after each change of them (`syncHeadingIdPlugin`),
  // in a transaction of its own that changes the heading's `id`: no edit of the reader's, and the
  // editor lets it in.
  expect(view.state.doc.child(1).attrs.id, "the heading's name did not follow its words").toBe(
    "#a-heading"
  );
  await waitForRows(document.body);
});

// A decision is a `decision` block whose heading and words are blocks of their own inside it, and
// the editor holds every block inside the node's block to the type and the attributes it had, as
// it holds the node's block itself (`holdEditsToBlock`): measured on the outline's row of a
// decision, three Backspaces at its heading's start made the heading a paragraph. Delete and
// Backspace at the heading's start lower it a level (DowngradeHeading) and Ctrl+Alt+0 makes it a
// paragraph; Backspace at the start of the words joins them to the heading, and Ctrl+Alt+1 and
// `# ` typed at their start make them a heading. The editor refuses each, and leaves every block
// as it was; a letter typed in either goes in. The editor mints an id for the heading as it draws
// it, so Enter's caret at the decision's start is in a block of another id than `r1`, inside `r1`'s
// section: the row is entered here rather than through `editLive`, which waits for the caret in a
// block of `r1`'s own id.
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
  /** The words of the decision's block `tag` draws: its heading, `h3`, or its words, `p`. */
  const wordsIn = (tag: "h3" | "p"): Text => {
    const drawn = editable.querySelector(`[data-block-id="r1"] ${tag}`)?.firstChild;
    if (!(drawn instanceof Text)) throw new Error(`the editor draws no ${tag} in the decision`);
    return drawn;
  };
  /** The blocks `blocksOf` reads, with the id of each block inside the decision left out: the
   *  editor mints one for a block of it an edit goes into. */
  const shapes = (lines: readonly string[]) => lines.map((line) => line.replace(/^1 \S+ /, "1 "));
  const before = blocksOf(view);
  /** `lines`, read without ids (`shapes`), with the line of the decision's block of `type`,
   *  `heading 3` or `paragraph`, now holding `text`. */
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
  await waitForRows(document.body);
});

// The editor answers Backspace, Delete and Enter itself, on its own selection. Milkdown lowers a
// heading a level for Backspace and for Delete at its start (DowngradeHeading), which the editor
// refuses (`holdEditsToBlock`): either key answered on the editor's own caret, still at the
// heading's start right after ArrowRight, would leave the letter beside the caret as it was. The
// editor reads the caret from the page as it handles each key (`prosemirror-view`'s keydown flush,
// `patches/prosemirror-view@1.42.3.patch`), so each key there is the browser's delete of its
// letter, and the heading keeps its level. happy-dom moves no caret for an arrow and deletes
// nothing for either key, so each case makes each move and each delete the browser would, and
// drops happy-dom's report of a move made inside the call that makes it. It moves the caret and
// presses the key in one task: a timer the editor set as the caret went in, which a reader's first
// keys come long after, could otherwise run between them, and read the move, or write the editor's
// own selection back over it (its focus handler's, 20 ms on).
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
      await waitForRows(document.body);
    } finally {
      cleanUpInOrder(cleanup, restore);
    }
  });
}

// Milkdown bolds the selection for Ctrl+B (Meta+B on a Mac, `Mod-b`), the editor's own: right
// after Shift+ArrowRight selected two letters, before the browser reported the last move, the bold
// went on the editor's own selection, still short of them - an empty one's bold is a mark for the
// next letter typed - and the letters selected stayed as they were. The editor reads the selection
// from the page as it handles the key (its keydown flush, as in the Backspace case above), so the
// bold goes on the letters selected. happy-dom moves no selection for an arrow, so the case makes
// each move the browser would, in one task with the keys, and drops happy-dom's report of it, as
// the Backspace case above does.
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
    // `Mod-b` is the key of the platform the editor's keymap read as it loaded
    // (`prosemirror-keymap`).
    const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
    pressIn(editable, "b", { [mod]: true });
    expect(editor.getMarkdown(), "Ctrl+B did not bold the two letters selected").toBe(
      before.replace("Bold the", "**Bo**ld the")
    );
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

// While the reader composes with an input method, the input method holds the caret, and
// ProseMirror reads the page itself as the composition starts and as it ends. Its keydown handler
// (`prosemirror-view`'s `editHandlers.keydown`, with the flush of
// `patches/prosemirror-view@1.42.3.patch`) reads no caret for an input method's key: it returns
// before any read while a composition is in progress (`view.composing`, `inOrNearComposition`),
// and it skips the flush for keyCode 229, which Chromium and Firefox send for each key in a
// composition, marked `isComposing`, and Safari unmarked for the key that ends one (WebKit bug
// 165004). It reads the caret as it handles a plain key pressed after, as for Backspace. The case
// sends no `compositionstart`, so each of its input method's keys is skipped for its keyCode 229,
// and it makes the move and the delete the browser would, as the Backspace case above does.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

// The editor's action bar reads each `selectionchange` of the document on a touch selection as the
// reader's new selection, which it hides and shows again 400 ms later (`@legion/proof-editor`'s
// `dispatch-action-bar.ts`). The editor reads the caret itself as it handles a key
// (`prosemirror-view`'s keydown flush, `patches/prosemirror-view@1.42.3.patch`) and sends no
// `selectionchange`, so nothing the bar hears happens on Ctrl+C, and the bar stays showing. The
// bar reads a selection as a touch one from the reader's last touch on the editable, which the
// case makes as the browser reports it, before the selection.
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
  // The bar is drawn beside the editable, and drawn again as the editor's plugins change.
  const bar = () =>
    editable.parentElement?.querySelector<HTMLElement>(":scope > .dispatch-action-bar")?.style
      .display;
  await waitFor(
    () => expect(bar(), "the action bar did not show the touch selection").toBe("flex"),
    {
      timeout: 2_000,
    }
  );
  // `Mod-c` is the platform's own (`prosemirror-keymap`).
  const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
  pressIn(editable, "c", { [mod]: true });
  expect(bar(), "Ctrl+C on the selection the editor holds hid the action bar").toBe("flex");
  await waitForRows(document.body);
});

// Milkdown's block shortcuts make the block the caret is in another: Ctrl+Alt+1 a heading,
// Ctrl+Shift+B a quote around it, Ctrl+Alt+7 and Ctrl+Alt+8 a list around it, Ctrl+Alt+C a code
// block, and `# ` typed at its start a heading. The editor refuses each in the node's paragraph
// (`holdEditsToBlock`), and leaves every block as it was.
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
  await waitForRows(document.body);
});

/** A list item `blockId` holding `block`. */
function listItem(blockId: string, block: LiveBlock): LiveBlock {
  return { attrs: { blockId }, content: [block], type: "list_item" };
}

// Tab and Milkdown's Ctrl+] try to indent the item. Ctrl+[ tries to lift it out of the list.
// The row's hold refuses each move because the node's paragraph is the only block being edited.
// On a top-level item, `listTabPlugin` (`@legion/proof-editor`'s `list-tab.ts`) leaves
// Shift+Tab to the row's focus handler, which ends the edit.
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
  }
  await waitForRows(document.body);
});

// `listTabPlugin` (`@legion/proof-editor`'s `list-tab.ts`) reads the caret from the page before
// moving anything. A Tab right after ArrowDown indents the item the caret moved to, even before
// the browser reports the move.
// The row also checks that the caret stays in the node's block (`confineKey`). Here that block
// is the list itself. Indenting one of its items stays in that list, so the editor allows it
// (`holdEditsToBlock`). The items and paragraphs have no ids, so their carets belong to the
// node's block (`caretBlock`). The editor mints ids for the blocks it makes or moves, so the
// case reads each paragraph by its depth and words alone. happy-dom moves no caret for an arrow,
// so this case moves the caret and presses Tab in the same task. It drops the selection report,
// as the Backspace case above does.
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
    // Each paragraph's depth and words: 2 for an item of the node's list, 4 for an item of a
    // list in one of its items.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

// A numbered list sinks an item into a list of its own, which numbers from 1, and Shift+Tab lifts
// the item back into the node's list, which numbers from 4: the list the lift empties hands its
// item to a list of another start. The editor holds both moves to the node's block, which is the
// list itself (`holdEditsToBlock`), and the lift is no change of a block's type or attributes, as
// a heading made a paragraph would be (`innerBlocksKept`).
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
  // Each paragraph's depth and words: 2 for an item of the node's list, 4 for an item of a list in
  // one of its items.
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
  await waitForRows(document.body);
});

/** A plan task `blockId` of `words`, which serves the words above the statement: the editor draws
 *  its header `contenteditable="false"`, with a link to the block it serves
 *  (`typed-block-drawing.ts`'s `renderTypedBlock`), where the browser stops for Tab. */
function taskServing(blockId: string, words: string): LiveBlock {
  return {
    attrs: { blockId, serves: [`dispatch://${KEY}/spec#b-r0`] },
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "plan_task",
  };
}

/** The link the plan task `blockId` of the row's `editable` draws in its header. */
function linkOf(editable: HTMLElement, blockId: string): HTMLElement {
  const link = editable.querySelector<HTMLElement>(`[data-block-id="${blockId}"] header a[href]`);
  if (link === null) throw new Error(`the editor draws no link in ${blockId}`);
  return link;
}

/** Whether `row`, which held the editor, has let go of it - the editing ended - and draws neither
 *  its body nor its focused look, as a row the focus left the outline from. */
function rowLetGo(row: HTMLElement): boolean {
  return (
    row.querySelector('[contenteditable="true"]') === null &&
    row.querySelector("[data-node-body]") === null &&
    row.querySelector("[data-node-card]")?.className.includes(pageFocusedRow) !== true
  );
}

// On a plain paragraph, `listTabPlugin` (`@legion/proof-editor`'s `list-tab.ts`) leaves Tab unhandled.
// The browser would stop at the next control the editor draws, even in another block, and
// scroll the box away from the node's block. Tab from the row's editor goes past
// every control the editor draws outside the node's block, to the first tab stop after its box,
// here a control of the page below the outline, and the editing ends as a Tab out of the outline
// does: the row lets go of the editor, its body and its focused look. The document stays as it
// was.
test("Tab from the row's editor goes past a control another block draws to the first tab stop after its box, and ends the editing", async () => {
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
  await waitForRows(document.body);
});

// Shift+Tab from the row's editor goes past every control the editor draws outside the node's
// block to the row, the outline's one tab stop, and the editing ends there as Escape's does, the
// focus staying on the row. The document stays as it was. Shift+Tab steps back from the editable
// to what stands before it in the page's order, never into the blocks it holds, so the control
// it passes over here is drawn before the editable, inside the box: the references button of the
// block above the node's (`doc/ProofDocument.tsx`'s "Block references"), in an aside the case
// draws there, as the references-button case below draws one after the editable.
test("Shift+Tab from the row's editor goes to the row past a control another block draws, and ends the editing", async () => {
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
  await waitForRows(document.body);
});

// A Tab pressed in an input method's composition is the input method's - marked `isComposing`,
// or unmarked with keyCode 229 as Safari sends the key that ends one - and ends no editing: the
// focus stays in the row's editor, and the row keeps its editing. A plain Tab after it leaves the
// editor's box for the first tab stop after it, and ends the editing.
test.each([
  ["isComposing", COMPOSING],
  ["keyCode 229", KEY_CODE_229],
] as const)(
  "a Tab pressed in an input-method composition in the row's editor, marked by %s, leaves the editing and the focus as they were, and a plain Tab ends the editing",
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
      "a plain Tab did not leave the row's editor for the first tab stop after its box"
    ).toBe(true);
    await waitFor(() =>
      expect(view.edited.at(-1), "a plain Tab did not end the editing").toBeUndefined()
    );
    await waitForRows(document.body);
  }
);

// What the node's own block draws is the node's: from the caret in a plan task's words, Tab stops
// at the link the task's header draws, as the browser would, and the editing stays. Tab from that
// link goes on past the controls the editor draws outside the block, to the first tab stop after
// its box, and ends the editing.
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
  await user.tab();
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
  await waitForRows(document.body);
});

// The editor draws its action bar beside the editable, outside every block, but the bar's
// Comment, Suggest and Ask act on the selection, which the row holds inside the node's block: while
// the bar shows, Tab from the row's editor stops at each of its controls in turn, as it did before
// the editor's other controls were passed over, and the editing stays. Tab from the bar's last
// control goes on by the same rule, past the box, and ends the editing. The selection is a touch
// one, as the Ctrl+C case above makes it.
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
  await waitForRows(document.body);
});

// A document draws a button for each block with comments or asks on it, which shows them and puts
// the reader in that block, in an aside of its own beside the editor, outside every block
// (`doc/ProofDocument.tsx`'s "Block references", each marked with its block's id). The node's own
// block's button is the node's: Tab from the row's editor stops at it, and the editing stays;
// Shift+Tab from it goes back to the editable, and the next Tab from there to it again, and on to
// the first tab stop after the box, which ends the editing. Another block's button, before the
// node's in the aside and after it, is never a stop either way. The editor here is the document's
// own (`LiveEditor`), which draws no aside, so the case draws one beside it as the page does.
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
  /** The block whose references button holds the focus, the editable, or `elsewhere`. */
  const focused = () => {
    const active = document.activeElement;
    if (active === editable) return "the editable";
    return active?.getAttribute("data-block-references") ?? "elsewhere";
  };

  await user.tab();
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
  await user.tab();
  expect(focused(), "Tab did not stop at the node's block's references button again").toBe("r1");
  await user.tab();
  expect(
    document.activeElement === outside.control,
    `Tab from the node's references button went to ${focused()}, not the first tab stop after the editor's box`
  ).toBe(true);
  await waitFor(() =>
    expect(rowLetGo(row), "the row kept its editing, its body or its focused look").toBe(true)
  );
  await waitForRows(document.body);
});

// A comment's quote is anchored to the innermost block that holds it: driving the page, a comment
// on a statement's words named the paragraph inside the statement's typed block, by the id the
// editor gave that paragraph, and the references button named the same. So a button that names a
// block inside the node's block is the node's too, and Tab from the row's editor stops at it; one
// that names a block beside the node's, or a block the editor does not draw, is not.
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

// The editor draws a mermaid block's "Mermaid source" toggle as a `summary` of its own
// `contenteditable="false"`, right inside the block's editable `details` (`@legion/proof-editor`'s
// `mermaid-code-block-view.ts`), and the browser stops at it for Tab, as it does at no link of the
// editable's text. A callout may hold a mermaid block, so the toggle of one in the node's block is
// a tab stop of the row's editor, while the link in the block's words is not, and neither is the
// toggle of a mermaid block beside it, another block's.
test("a mermaid block's source toggle inside the node's block is a tab stop of the row's editor, and one beside it is not", () => {
  const row = document.createElement("div");
  const mermaid = `<div class="proof-code-block proof-mermaid-block"><div class="proof-mermaid-preview" contenteditable="false" hidden></div><div class="proof-mermaid-status" contenteditable="false" hidden></div><details class="proof-mermaid-source" open><summary class="proof-mermaid-source-summary" contenteditable="false">Mermaid source</summary><pre class="proof-code-block-pre" data-language="mermaid"><code>graph TD</code></pre></details></div>`;
  row.innerHTML = `<div ${EDITOR_BOX_ATTRIBUTE}><div contenteditable="true"><p data-block-id="r0">Above.</p><section data-block-id="r1"><p>The statement, after <a href="#b-r0">the words above</a>.</p>${mermaid}</section><section data-block-id="t2">${mermaid}</section></div></div>`;
  document.body.append(row);
  try {
    const editable = row.querySelector('[contenteditable="true"]');
    if (editable === null) throw new Error("the stand-in draws no editable");
    const stops = nodeCaret.tabStopsFrom(row, "r1", editable, false) ?? [];
    /** Each stop inside the row, by its element and the block it stands in. */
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

// Backspace and Delete at the start of a list's first item lift it out of its list
// (LiftFirstListItem), which the editor refuses (`holdEditsToBlock`) for a block in that item.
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
  await waitForRows(document.body);
});

// A collaborator's edit applies wherever it lands, words above the node's block and a block put
// before it among them, and the block's place moves with it: the editor holds its own edits alone
// to the block (`holdEditsToBlock`), and holds them to the block where it now stands.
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
  await waitForRows(document.body);
});

/** The words above the statement, in ProseMirror's JSON, as the room holds them once `mark` is
 *  set over `words above`: the mark is a span of the text there, as a collaborator's editor
 *  writes one. */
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

/** The marks the row's `editable` draws in block `id`, each as its kind, its id and the words it
 *  is drawn over. */
function marksDrawn(editable: HTMLElement, id: string): string[] {
  return [
    ...editable.querySelectorAll<HTMLElement>(`[data-block-id="${id}"] [data-proof][data-id]`),
  ].map((span) => `${span.dataset.proof} ${span.dataset.id}: ${span.textContent}`);
}

// A mark set in the room - a collaborator's comment on the words above the statement - reaches the
// row's editor as its span, which y-prosemirror draws from the room, and as its record in the
// room's `marks` map, which the editor projects (`bindRemoteMarks`). Both are the collaboration's
// (`holdEditsToBlock`), so the mark is drawn outside the node's block while the row is edited.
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
  await waitForRows(document.body);
});

// The one change of the text the editor's projection of the room's marks makes is to take out the
// span of a suggestion the room has accepted or rejected (`proof-sdk-upstream`'s
// `applyRemoteMarks`): a transaction of the editor's own making, marked as y-prosemirror marks
// the collaboration's, so it applies outside the node's block too.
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
  await waitForRows(document.body);
});

// A selection moved out of the node's block once the reader has acted - a press on another block
// of the editor, a drag across blocks, a platform's own key for a move - comes back to the
// block's nearer end, as the editor's own in the same task: an end above the block to its start,
// an end below it to its end, and an end inside it stays.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, restore);
  }
});

// Until the node's block is the selection - before the caret is placed in it, with the focus
// Tabbed into the editable before the editor has drawn that block - the editor's own selection is
// wherever it was, and a key the editor answers lands there. No key that could edit reaches the
// editor then: every key is refused but those that move the focus, and the browser's own - a key
// held with Ctrl or Meta that the editor does not bind, a function key.
test("no key edits the document while the node's block of the row's editor is not the selection", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable } = await enterBeforeDrawn(user);
  // The editor draws the words above the statement, and not the statement.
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
    ["Tab", {}, false],
  ] as const) {
    const name = `${Object.keys(modifiers).join("+")} ${key}`;
    expect(!pressIn(editable, key, modifiers), `${name} refused: ${!refused}`).toBe(refused);
  }
  await waitForRows(document.body);
});

// The editor's hold on its edits (`holdEditsToBlock`) is the caret's precondition. What the hold
// is built of loads apart from the editor: held back here, the editor is made, handed to the row
// and has drawn the statement, and no caret goes in - the focus stays on the row, where no key
// edits, and a key pressed in the editor is refused. The caret goes in once the hold is on, and
// the editor then holds its edits to the block.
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
    // The editor has drawn the statement, and the frames after that have run.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// A change of the editor's plugins makes ProseMirror make every plugin's view again, and
// y-prosemirror's then draws the whole document again from the room. The tree lets go of its hold
// as it goes, on an editor the page is about to destroy, so a hold let go leaves its plugin on the
// editor (`holdEditsToBlock`), and the plugin refuses no edit from then, as no plugin did.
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
  // An `X` put at the start of block `id`, with the caret after it, as an edit of the editor's
  // own: answers the blocks after it.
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

// Two rows of one document share its one editor, and the hold goes with the row being edited.
// The page makes that editor with its own history (`StagedDocument.tsx`'s `ROW_EDITOR_UNDO`), so
// Mod+Z is a transaction of the editor's own, which the hold checks (`holdEditsToBlock`): in row B
// it takes back row B's edit, and not the reader's earlier edit in row A's block.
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
  // The block of the row being edited: row A's, then row B's.
  let rowBlock = "r0";
  // The row's caret put at the start of its block, and an `X` typed there.
  const typeInRow = () => {
    let at = -1;
    view.state.doc.descendants((node, position) => {
      if (node.attrs.blockId === rowBlock) at = position + 1;
      return at < 0;
    });
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    typeInEditor(view, "X");
  };
  // `Mod-z` is the key of the platform the editor's keymap read as it loaded
  // (`prosemirror-keymap`).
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
    try {
      await handle.destroy();
    } finally {
      root.remove();
    }
  }
});

// What this row guards against is an Undo or Redo key that goes on to a keymap once the row's
// editor has none of its own history left. The collaboration's keymap (`@milkdown/plugin-collab`)
// undoes through y-prosemirror, whose Undo comes back from the room as the collaboration's change,
// which the hold lets through, so a manager there that recorded the editor's own Undo in row A as
// a step would put the edit the reader undid back into row A's block while row B holds the editor.
// And `prosemirror-keymap` reads a Mod+Shift+Z whose key is "z", as a browser reports it with Caps
// Lock on, again as Mod+Z once Redo declines it, so its Undo would take row B's redone edit back.
// Two guards close it (`ROW_EDITOR_UNDO`): the editor answers each Undo and Redo key with its own
// history before any keymap sees it, even with nothing left to undo or redo
// (`@legion/proof-editor`'s `withLocalUndoKeys`), and y-prosemirror's manager records nothing
// (`connectWithLocalUndo`). So neither Mod+Z, nor any Redo key once row B's own edit is redone,
// changes the document or the room's.
// The row takes the editor as the page constructs it (`beforeBuild`), so its hold is on before
// the collaboration's plugins are made, and nothing changes the editor's plugins after them:
// y-prosemirror's manager stops recording once its plugin's view is made again. The reader undoes
// row A's edit later, past the 500 ms within which each history joins one edit to the next.
test("Mod+Z, Mod+Shift+Z and Mod+Y in a row's editor whose own history is spent change nothing", async () => {
  const room = liveRoom();
  // The document as the room holds it.
  const roomDocument = room.server.getXmlFragment("prosemirror");
  roomDocument.insert(0, liveBlocks().map(roomBlock));
  const root = document.createElement("div");
  document.body.append(root);
  // The block of the row being edited: row A's, then row B's.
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
  // The row's caret put at the start of its block, and an `X` typed there.
  const typeInRow = () => {
    let at = -1;
    view.state.doc.descendants((node, position) => {
      if (node.attrs.blockId === rowBlock) at = position + 1;
      return at < 0;
    });
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    typeInEditor(view, "X");
  };
  // `Mod-z` is the key of the platform the editor's keymap read as it loaded
  // (`prosemirror-keymap`).
  const mod = MAC_PLATFORM.test(navigator.platform) ? "metaKey" : "ctrlKey";
  // Each Redo key as a browser reports it: Shift+Z as key "Z" with key code 90, through which
  // `prosemirror-keymap` finds `Mod-Shift-z`, and, with Caps Lock on, as key "z", which it finds by
  // that name.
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
    try {
      await handle.destroy();
    } finally {
      root.remove();
    }
  }
});

// Before the hold is on, Tab from the row can focus the editable without placing the caret in
// the row's block. This case puts the caret in the second item of a sublist above that block.
// `listTabPlugin` (`@legion/proof-editor`'s `list-tab.ts`) could sink it under the preceding
// item on Tab or lift it to the outer list on Shift+Tab. The row stops both keys before the
// plugin (`confineKey`) and leaves the browser free to move focus.
for (const [name, modifiers] of [
  ["Tab", {}],
  ["Shift+Tab", { shiftKey: true }],
] as const) {
  test(`${name} in the row's editor before its hold is on moves no list item, and is left to the browser`, async () => {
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
      const leftToBrowser = pressIn(editable, "Tab", modifiers);
      expect(blocksOf(view), `${name} moved the list item`).toEqual(before);
      expect(leftToBrowser, `${name} was not left to the browser`).toBe(true);
      await waitForRows(document.body);
    } finally {
      cleanUpInOrder(cleanup, () => load.mockRestore());
    }
  });
}

/** Fails the load of what the hold is built of, held back so far, with `reject`, and waits a
 *  task on: a rejection nothing handled is reported then, and fails the case it happens in. */
function failLoad(reject: (reason: Error) => void): Promise<void> {
  return waitInAct(20, () => reject(new Error("the hold's parts did not load")));
}

// What the hold is built of can fail to load - a chunk the network did not bring. No hold goes on
// then, so no caret goes in: the editing ends, the row says its editor could not open, and the
// focus is on the row. The failure is answered by the hold the editor was handed to and by the
// row that asked for the load, and the next Enter loads again.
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

    // The next Enter asks for the load again, which now answers.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// The load can fail before the page has handed the row an editor, or for a page that hands it
// none: the row alone has asked for it then, and answers for it all the same.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// Enter on the row already being edited before its editor's hold is on starts nothing new: the
// first Enter's look for the caret goes on, and the second Enter is an act of the reader's in it.
// A new look started at the second Enter counted the reader as not having acted yet, so a focus
// moved off the row after it - a script's - left the editing on, and the caret was to go in once
// the hold was on, taking the focus back. A move off the row once the reader has acted ends the
// editing, and so it does after the second Enter.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// The tester's finding at #4205's 46dab3c7, ruled by the architect under decision 348 (2): a
// press in Details leaves the editing as it is, and that holds between Enter and the caret's
// placement too. At 46dab3c7 the row's look for the caret ends the editing on any act of the
// reader's that takes the focus off the row while the editor's hold is loading, a press in
// Details included, so the document's editor and the threads Details draws beside it go off the
// page under the pointer. The press keeps the editing and cancels the caret's placement: once the
// hold is on, no caret goes in and the focus stays in Details.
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
    // The press is over a task after its click.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// The class search of #4205's 2fffbc34: what the editor's hold is built of failing to load
// while a press in Details had put off the row's caret left the editing on, with an editor no
// caret could ever go in, until the reader came back to the row. The editing ends as soon as the
// failure is seen, as it does with no caret put off, and the focus stays in Details, where the
// reader is. The row says nothing then: the tree lets go of it, and of what was reported at it,
// as the editing ends with the focus out of the tree (`useReleaseFocus`).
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
    // The press is over a task after its click.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// A page that draws the row's editor and hands the row nothing to hold would leave that editor
// unguarded. The row waits while the editor draws no block of the node's, and a task after the
// block is drawn with no editor handed over - a page hands its editor over in the task the
// editor is made in - the editing ends with no caret placed, and the row says so.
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
  await waitForRows(document.body);
});

// The same for a page that hands the row no editor, which is seen a task after the editor has
// drawn the node's block: drawn after a press in Details put off the caret, that block went
// unseen, and the editing stayed on with an editor no hold could go on. It ends as soon as that
// is seen, with the focus left in Details and the row saying nothing, as above.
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
  // The press is over a task after its click.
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
  await waitForRows(document.body);
});

// The class search of #4205's 7a922b76: a press in Details put off the row's caret, and a press
// then went down on another row of the tree, which ends the editing once it is over (the press
// rule); what the editor's hold is built of failed to load while that press was held. Once the
// press was over, the look for the caret ended the editing as a hold that cannot go on, and the
// row the press had focused said that its editor could not open, of an editor it never asked
// for. That press ends the editing as the reader moving on, as it does with no failure, and the
// row it focused says nothing.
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
    // The press is over a task after its click.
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
    // The press is over a task after its click.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// The class search of #4205's 7a922b76: a press outside the tree on something that takes no
// focus - words, blank space - leaves the focus on the page's body and puts off the row's caret,
// and what the editor's hold is built of then failed to load. The editing ended as Escape's does,
// whose next frame gives the row the focus where it has fallen to nothing (`leaving`): the row
// took the focus from the page's body, where the reader had left it, scrolling the page to it,
// and said nothing there, since the tree had let go of what was reported at it. The end of an
// editing whose caret is put off takes no focus, and with the focus out of the tree the row says
// nothing as it ends: at 6586a4be the report it said then stood at the tree's tab stop for one
// commit, until the tree let go of the row, so each report drawn is watched for.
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
    // The press is over a task after its click.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => load.mockRestore());
  }
});

// The class search of #4205's a0ba8427: the row said its editor could not open wherever the focus
// was as an editing with no caret put off ended, so a hold that failed to load after a script had
// moved the focus out of the tree before the reader acted - a blur, a focus on a control out of
// the outline, which leaves the editing on - drew that report at the tree's tab stop for one
// commit, until the tree let go of the row, and of what was reported at it (`useReleaseFocus`).
// The row says it only where the focus is the row's or inside the tree: the editing ends, and no
// report is drawn at all.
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
      // The row is looked at a task after the focus left it.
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
      await waitForRows(document.body);
    } finally {
      cleanUpInOrder(cleanup, () => load.mockRestore());
    }
  });
}

// An editor can draw the node's block some microtasks before the page hands it to the row, and a
// look at the row falls between the two: the row's own watch on its editor's drawing. That look
// read the editor as one the page would never hand over, and ended the editing. The row reads that
// a task later, so the editor handed over in the task it drew the block in takes the caret.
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
      // The row's watch on the drawing looks at the row here, before the editor is handed over.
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
    // The task after, in which the row reads whether it was handed an editor.
    await waitInAct(20);
    expect(view.edited.at(-1), "the editing ended").toBe("artifact-spec");
    expect(rowReport(view.container), "the row said its editor could not open").toBeUndefined();
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      () => handOver?.handle(undefined),
      () => handed.destroy()
    );
  }
});

/** What takes a `RemadeStandIn` out of the page: `again` makes it again at once, and `gone`
 *  leaves the row with none until `again`. */
interface Remake {
  again?: () => void;
  gone?: () => void;
}

/** A plain editable standing in for the document's editor, which `remake` takes out of the page
 *  and makes again, as the document makes its editor again for a room that refused its
 *  connection and then admitted it. */
function RemadeStandIn({ remake }: { remake: Remake }): ReactNode {
  const [made, setMade] = useState({ count: 0, drawn: true });
  remake.again = () => setMade(({ count }) => ({ count: count + 1, drawn: true }));
  remake.gone = () => setMade(({ count }) => ({ count, drawn: false }));
  return made.drawn ? (
    <div contentEditable key={made.count} suppressContentEditableWarning />
  ) : null;
}

// Until the reader has acted, the row puts the caret back in the node's block as the editor
// redraws it. The document can make its editor again while the row is edited, and hands the row
// the new one: no caret goes back in until that editor's own hold is on.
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

    // The document tears its editor down and makes it again, which draws the statement before
    // the row is handed it.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      () => handOver?.handle(undefined),
      () => first.destroy(),
      () => second.destroy()
    );
  }
});

// The document makes an editor for each connection to the room, and the room can refuse a
// connection whose editor is already being made: that editor draws the statement as it is made
// and is destroyed in the same task, handed to nothing (`doc/ProofDocument.tsx`), and the next
// connection's editor comes only after that connection has synced. The row read the first as an
// editor the page would never hand over, and ended the editing. Where the block is no longer
// drawn a task later the wait starts again, so the next editor, handed over as it draws the
// block, takes the caret.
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
  // More than a task on: the row has read by then whether it was handed an editor.
  const aTaskOn = () => waitInAct(20);
  try {
    // The refused connection's editor draws the statement, the row's watch on the drawing looks
    // at the row, and the editor goes, all in one task.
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

    // The next connection's editor is made, draws the statement and is handed over.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      () => handOver?.handle(undefined),
      () => handed.destroy()
    );
  }
});

/** Makes `change` to the page inside the row's editor, as the browser makes an edit there, and
 *  waits for the editor to read the change back (its `MutationObserver`). */
async function changePage(change: () => void): Promise<void> {
  await waitInAct(50, change);
}

// While the editor's document holds no block of the node's - before the room has sent it - no
// edit of the editor's own goes in anywhere: a change the browser makes to the page is put back
// (`holdEditsToBlock`). A collaborator's edit still applies; once it brings the node's block, the
// caret goes in, and an edit inside the block goes in too.
test("no edit of the editor's own goes in while its document holds no block of the node's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const room = liveRoom();
  // Drawn as one list, so the editor is made once whatever draws the row again.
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
  await waitForRows(document.body);
});

// The editor leaves typed text, and a key its keymap does not answer, to the browser, which edits
// the page and has the editor read the change back. A change outside the node's block - a
// platform's own delete at the block's edge - is refused (`holdEditsToBlock`), and the editor
// draws the page again from its document; a change inside the block goes in.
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
  await waitForRows(document.body);
});

/** Pastes `text`, and `html` where given, into the row's `editable` as a browser sends a paste. */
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

// The editor reads a pasted text as markdown (`@milkdown/plugin-clipboard`), and pasted HTML as
// blocks of its own: two paragraphs pasted into a paragraph make a block after it, and so does a
// heading pasted as HTML. The editor refuses each there (`holdEditsToBlock`). Words pasted inside
// the block go in, and so do two lines, which the paragraph holds as one.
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
  await waitForRows(document.body);
});

// Two lines pasted into a heading put a line break in it, which stores as a heading of two lines:
// measured in Chromium, two lines pasted at a decision's `## ` heading's start stored it as `Two\`,
// `lines...` and `---` under them. The editor refuses it there (`holdEditsToBlock`); one line
// pasted goes in.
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
  await waitForRows(document.body);
});

// A drop edits the document where it lands, in whichever block that is, and words dragged out of
// the node's block within the editor are moved, not copied. The editor refuses a drop outside the
// node's block, and words dragged out of it to another (`holdEditsToBlock`). happy-dom lays
// nothing out, so the place each event points at is the editor's reading of it (`posAtCoords`).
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
    // The editor's drop indicator hides itself 30 ms after a drop, which it is let do while the
    // editor stands.
    await waitInAct(50);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => points.mockRestore());
  }
});

// On a Mac the editor takes Ctrl+H for Backspace, and Ctrl+D and Alt+D for Delete
// (`prosemirror-commands`' `macBaseKeymap`), so each joined the node's block to the block beside
// it at the block's start and its end. The editor reads its keymap once, as it loads, so the
// keymap's own commands stand in for the keys here: each is refused at those edges
// (`holdEditsToBlock`), and inside the block leaves the key to the browser, as Backspace does.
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
  await waitForRows(document.body);
});

// Escape gives the row the focus at once, and again in the next frame, once the editor has left
// the row and dropped the focus to the page: the frame gives it back to the row. A key the reader
// presses before that frame - one that moves the focus, or a second Escape, which leaves the
// outline - a press on blank space, or a focus a script gives a control, is where the focus
// stays: the frame took the focus back to the row all the same. The frames are held, so each
// comes before the frame.
test("the frame after Escape gives the row back a focus the editor dropped, and leaves it where the reader or a script put it", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { control } = controlOutside();
  // Something outside the outline that takes no focus.
  const outside = "Words outside the outline";
  const plain = render(<p>{outside}</p>).getByText(outside);
  const editable = await editStatement(user);
  const statement = editable.closest<HTMLElement>("[data-node-row]");
  const tree = statement?.closest<HTMLElement>('[role="tree"]');
  if (statement === null || tree === null || tree === undefined) {
    throw new Error("the editor is in no row of a tree");
  }
  // Enter on the statement's row, then Escape from its editor.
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
    // A key: `k` moves the focus to the row above.
    await user.keyboard("{Escape}");
    expect(document.activeElement, "Escape left the focus off the row").toBe(statement);
    await user.keyboard("k");
    expect(focusedRow(tree)).toBe("comment-1");
    await frames.run();
    expect(
      focusedRow(tree),
      "the frame after Escape took the focus back from the row k moved it to"
    ).toBe("comment-1");

    // A script's focus on a control, with no key pressed.
    await user.keyboard("j");
    await editThenEscape();
    await act(async () => control.focus());
    await frames.run();
    expect(
      document.activeElement,
      "the frame after Escape took the focus back from the control a script focused"
    ).toBe(control);

    // A second Escape, which leaves the outline from the row: the focus is on the page.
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

    // A press on blank space, which takes the focus to the page.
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

    // The editor leaving the row drops the focus to the page, which is no act of the reader's.
    await act(async () => statement.focus());
    await editThenEscape();
    await act(async () => statement.blur());
    await frames.run();
    expect(
      document.activeElement,
      "the frame after Escape left the focus the editor dropped on the page"
    ).toBe(statement);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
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
  await waitForRows(document.body);
});

/** An issue of two comments, the first with a reply under it and the second with none. */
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

// At 390 by 664 on a real issue, a zoom into a row taller than the window left the crumb line it
// draws under the band that stays at the top: the line was placed, then the row was placed by
// the page's one rule, which puts a row taller than the room at its top just under the band, and
// again by the row's own as it grew. The line is placed, and the row, its first line on screen
// under it, is placed by nothing - not as it grows either - until the reader's next act, a key
// that moves no focus among them. The same holds for the row `,` takes the focus to from a row
// under the zoom's root: that root, which the zoom out a level draws under its line. happy-dom
// lays nothing out, so the boxes are given, moved by each scroll, under a band of 60 px; each
// size observer still observing is called by hand once the row grows.
test("a zoom into a row taller than the window places its crumb line, and the row keeps its top under it until the reader acts", async () => {
  setViewport(390);
  const user = userEvent.setup();
  const band = 60;
  let scrolledTo = 0;
  let tall = 2 * window.innerHeight;
  // The row given the tall box: the row `.` zooms into, then the row `,` takes the focus to.
  let tallRow = "comment-1";
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
  // Where the line and the row stand now: the line's top below the band, and the row's top on
  // screen, which is under the line, the row being drawn under it.
  const placed = () => ({
    line: 10 - scrolledTo >= band,
    row: 40 - scrolledTo >= band && 40 - scrolledTo < window.innerHeight,
  });
  // Two comments, the first with a reply, and a reply under that reply.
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

    // The reader presses a key that moves no focus: grown again, the row is placed by the page's
    // one rule, its top just under the band.
    await user.keyboard("{Shift}");
    tall = 4 * window.innerHeight;
    await sizes.resized();
    expect(
      40 - scrolledTo,
      "the zoomed row was not placed as it grew once the reader had acted"
    ).toBe(band + CLEARANCE);

    // `,` from the reply under the zoom's root zooms out to the first comment and takes the focus
    // to that root, the first reply.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sizes.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore(),
      () => published.removeProperty(IDENTITY_HEIGHT_PROPERTY)
    );
  }
});

// `.` zooms into a row of the outline's top level and `,` draws the whole outline again with the
// focus still on that row: it took no new focus, so nothing of its own placed it, and a zoom back
// out to the issue placed nothing either - at 1440 by 900 on a long issue the row stood 2,000 to
// 40,000 px below the window until the next key. Once the outline is drawn the row is brought on
// screen by the page's one rule and held there while the rows above it grow, as the cycle key's
// row is. A row `,` moves the focus to - the zoom's own, from a row under it - places itself as it
// takes the focus, and the zoom places it no second time. happy-dom lays nothing out, so the boxes
// are given, moved by each scroll, and the size observers watching the page are called by hand.
test(", from the row . zoomed into brings that row on screen and holds it there as the page grows", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let scrolledTo = 0;
  // The one row given a box: how tall it is, and where it stands down the page. Every other row
  // is given none, which reads as whole on screen.
  let given = { height: 40, id: "comment-2", top: 300 };
  const boxes = htmlBoxes(function (this: HTMLElement) {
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

    // The whole outline drawn again puts the 40 px row 2,000 px below the window's foot.
    given = { ...given, top: scrolledTo + window.innerHeight + 2000 };
    await user.keyboard(",");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
    expect(focusedRow(view.container), "the key back out moved the focus off the row").toBe(
      "comment-2"
    );
    // Its foot is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
    expect(
      scrolled,
      "the key back out of the row . zoomed into left that row off screen"
    ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);

    // The rows above it grow by 500 px more, which puts it below the window's foot again.
    given = { ...given, top: given.top + 500 };
    await sizes.resized(document.body);
    expect(
      scrolled,
      "the row was not held on screen as the rows above it grew"
    ).toHaveBeenLastCalledWith(0, 500);

    // `,` from the reply under the first comment's zoom moves the focus to the first comment,
    // a row taller than the window, which places itself once: at its top just under the band.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sizes.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// `,` from a row under the zoom's root takes the focus to the root's row, another element, which
// places itself as it takes the focus. The zoom out places the row that kept the focus through
// it (`zoomKept`) only while that row still holds the focus once the whole outline is drawn:
// the row the key's move took the focus from is placed by nothing, since bringing it on screen
// would take the page away from the row the reader is on. happy-dom lays nothing out, so both
// rows are given boxes below the window, moved by each scroll.
test(", from a row under the zoom's root places the root's row alone, not the row the focus left", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  let scrolledTo = 0;
  // Where each row given a box stands down the page, 40 px tall; a row given none reads as whole
  // on screen.
  let tops: Readonly<Record<string, number>> = {};
  const boxes = htmlBoxes(function (this: HTMLElement) {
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

    // The whole outline drawn again puts the first comment's row 2,000 px below the window's
    // foot, and its reply's 100 px below that.
    const below = scrolledTo + window.innerHeight + 2000;
    tops = { "comment-1": below, "comment-1a": below + 100 };
    await user.keyboard(",");
    await waitFor(() => expect(view.container.querySelector("[data-crumb]")).toBeNull());
    expect(focusedRow(view.container)).toBe("comment-1");
    await nextFrame();
    // The root's row alone, its foot brought 8 px clear of the screen's
    // (`identity-block.ts`'s `bringOnScreen`).
    expect(scrolled, "the zoom out placed two rows").toHaveBeenCalledTimes(1);
    expect(
      scrolled,
      "the zoom out brought on screen the row the focus left, not the row it is on"
    ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// A press on a crumb took the focus to the crumb, a button the zoom it makes takes off the page -
// the line drawn for that zoom holds no crumb of the node pressed, and a zoom out to the issue
// draws no line - and the browser dropped the focus to the page's body, at 1440 by 900 and at
// 390 by 664 px alike. A press on a crumb leaves the focus where it was, as one on a row's fold
// control does: on the row the reader is on, which the press keeps drawn by unfolding the path
// down to it, and which the zoom places as it places the row `,` leaves the focus on. happy-dom
// lays nothing out, so the reply's row is given a box below the window once each press has
// started, moved by each scroll.
test("a press on a crumb zooms out with the focus left on the row the reader is on, and brings that row on screen", async () => {
  const user = userEvent.setup();
  let scrolledTo = 0;
  // Where the reply's row stands down the page, 40 px tall, its bullet 8 px into it: undefined
  // until a press has started. Every other element is given no box, which reads as whole on
  // screen.
  let top: number | undefined;
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
      // Zoomed two levels deep: into the first comment, then into its reply.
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
      // A press on the crumb of `id`, from whose start the reply's row stands 2,000 px below the
      // window's foot, where the zoom its click makes draws it; the zoom takes the crumb away.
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

      // The thread's crumb zooms out to the thread, the issue's crumb still drawn above it.
      await press("comment-1");
      expect(container.querySelector(`[data-crumb="${KEY}"]`), `at ${width} px`).not.toBeNull();
      expect(
        focusedRow(container),
        `at ${width} px the press on the thread's crumb took the focus off the reply's row`
      ).toBe("comment-1a");
      // Its foot is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
      expect(
        scrolled,
        `at ${width} px the zoom out to the thread left the reply's row off screen`
      ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);

      // The issue's crumb zooms out to the whole outline, which draws no crumb line.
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
    cleanUpInOrder(
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// The zoom out a crumb's press makes draws open only what something opened: the node the zoom
// was rooted at is drawn open as the zoom's own row, and folded once the tree is rooted above it
// unless the reader, the frontier, an address or a filter opened it, and a comment is on no
// frontier. `.` on a comment opens only the path above it, so a press on the issue's crumb from
// that comment's reply drew the comment folded, the reply's row nowhere, and the focus went to
// the row drawn at the reply's place, the second comment's; a press on the thread's crumb from a
// reply under the reply `.` zoomed into did the same a level down. The press unfolds the path
// down to the row the reader is on, at both widths, so that row is drawn, keeps the focus, and is
// placed by the zoom. happy-dom lays nothing out, so that row is given a box below the window
// once each press has started, moved by each scroll.
test("a press on a crumb keeps the row the reader is on drawn and focused where the zoom out folds the branch above it", async () => {
  const user = userEvent.setup();
  let scrolledTo = 0;
  // The row given a box and where it stands down the page, 40 px tall, its bullet 8 px into it:
  // undefined until a press has started. Every other element is given no box, which reads as
  // whole on screen.
  let placed: { readonly id: string; readonly top: number } | undefined;
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
      // Two comments, the first with a reply under it, and that reply with a reply of its own.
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
      // A press on the crumb of `id`, from whose start the row of `on` stands 2,000 px below the
      // window's foot, where the zoom its click makes draws it; the zoom takes the crumb away.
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

      // `.` on the first comment, which opens the path above it alone, then `j` to its reply.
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
      // Its foot is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
      expect(
        scrolled,
        `at ${width} px the zoom out to the issue left the reply's row off screen`
      ).toHaveBeenCalledWith(0, 2000 + 40 + CLEARANCE);

      // `.` on the reply, which opens the first comment above it, then `j` to the reply under it:
      // the thread's crumb zooms out to the first comment, the reply drawn there as its child.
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
    cleanUpInOrder(
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// The cycle key holds the focused row on screen while the bodies it draws above the row grow
// (`holdOnScreen`), and a focus `f` left on a chip of the row is the row's own: the hold ended as
// soon as the page grew with the focus on the chip rather than on the row itself, and the row was
// left where the growth pushed it. happy-dom lays nothing out, so the row's box is given, and the
// size observers watching the page are called by hand once the page grows.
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
            reading: { tree: readingOf("The spec block") },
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
  // The second row 300 px down and whole on screen, until the bodies drawn above it push it below
  // the window's foot.
  let top = 300;
  const boxes = htmlBoxes(function (this: HTMLElement) {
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

    // What the bodies drew above it put its 40 px row 400 px below the screen's foot.
    top = window.innerHeight + 400;
    await sizes.resized(document.body);
    // Its foot is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
    expect(
      scrolled,
      "the row the focus is in was not brought back on screen as the page grew"
    ).toHaveBeenCalledWith(0, 448);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sizes.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// At 390 by 664 Right on the row the tree is zoomed to - the view's own root, drawn open over
// what it holds - zoomed into the row it was on, which moved nothing and said nothing. It steps
// into the row as into any open row, and where nothing is under it says so at the row.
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
  await waitForRows(document.body);
});

// At 390 by 664 Left on a child of the row the tree is zoomed to asked to zoom to that row,
// which is the zoom already: the focus stayed and nothing was said. It says so at the row - the
// issue itself where the tree is zoomed to it, the zoom's own row above where it is zoomed to a
// row - and on the zoom's own row Left zooms back out one level.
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
  await waitForRows(document.body);
});

/** An issue whose outline holds a comment and then the group of its two children. */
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

// `t h` opens the children's own address and puts the focus on the group's first row
// each time it is pressed. The address alone moves the focus once per address, so a second
// `t h` after the reader had moved on moved nothing.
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
  await waitForRows(document.body);
});

// A zoomed tree is rooted at the node the reader zoomed into, which holds no child, so the
// children are no rows of it: `t h` leaves the zoom for the whole outline, as every key that
// takes the reader to a node does.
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
  await waitForRows(document.body);
});

// `t h` is offered only where the outline holds a child: on an issue with none it opens no
// address, moves no focus and draws no line.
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
  await waitForRows(document.body);
});

// `.` zooms into the focused node, and the key then takes the reader to that node so its
// row keeps the focus (`useTreeKeymap.ts`'s `tree-zoom-in`). Where the tree is read one node
// at a time, taking a reader to a node zooms to that node's parent, which undid the zoom the
// key had just made: `.` drew the rows it started from, and on the zoomed node's own row it
// walked back out one level instead.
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
  await waitForRows(view.container);
  const [row] = rowsFor(view.container, "spec");
  if (row === undefined) throw new Error("the document has no row");

  await act(async () => row.focus());
  await user.keyboard(".");
  // The tree is on the document now: its own row and what it holds, with the issue left
  // behind in the breadcrumb above the rows.
  await waitFor(() => expect(rowsFor(view.container, "spec#b-r1").length).toBe(1));
  expect(rowsFor(view.container, KEY).length).toBe(0);
  expect(view.getByRole("button", { name: KEY })).toBeTruthy();

  // On the zoomed node's own row - which is where the key left the focus - `.` holds the zoom
  // where it is rather than taking the reader back out of it.
  await user.keyboard(".");
  expect(rowsFor(view.container, "spec#b-r1").length).toBe(1);
  expect(rowsFor(view.container, KEY).length).toBe(0);
  await waitForRows(document.body);
});

// Below 1024 px the outline draws one level under the node it is read from, and a deeper
// branch is one line saying how many nodes it holds, which opens them in place. Unfolding a
// branch on a phone draws that line under it, beside the rows above, and pressing the line
// draws the nodes it holds there - it does not carry the reader off to another root.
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
  await waitForRows(view.container);
  const head = rowsFor(view.container, "head")[0]?.querySelector<HTMLButtonElement>(
    'button[aria-label="Unfold"]'
  );
  if (head === null || head === undefined) throw new Error("the head has no Unfold");

  await user.click(head);
  // The head is open, and what it holds is one line counting its three nodes, under it.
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
  await user.click(open);
  // Pressing the line draws what it holds in its place, under the head the reader was on: the
  // outline is still read from the issue, with no crumb above it.
  await waitFor(() => expect(rowsFor(view.container, "first")).toHaveLength(1));
  expect(rowsFor(view.container, "head")).toHaveLength(1);
  expect(view.container.querySelector("[data-crumb]")).toBeNull();
  await waitForRows(document.body);
});

// A row's key is the path from the issue down to it, and it holds the pin, the open body
// and the tree's one tab stop. The whole tree drawn from a zoomed node keyed its rows from
// that node, so a zoom re-keyed every row below it: a pin made before the zoom closed as the
// reader zoomed in, and one made while zoomed was lost on the way out.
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
  await waitForRows(view.container);
  const [check] = rowsFor(view.container, "verification#b-c1");
  const [requirement] = rowsFor(view.container, "spec#b-r1");
  if (check === undefined || requirement === undefined) throw new Error("the tree drew no rows");
  const keyOfCheck = check.getAttribute("data-row-key");

  await act(async () => check.focus());
  await user.keyboard("o");
  await waitFor(() => expect(check.querySelector("[data-pinned]")).toBeTruthy());

  // Zoomed into the requirement, the check is the same row under the same key, so the body
  // the reader pinned open is still open.
  await act(async () => requirement.focus());
  await user.keyboard(".");
  await waitFor(() => expect(view.container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull());
  const [zoomedCheck] = rowsFor(view.container, "verification#b-c1");
  expect(zoomedCheck?.getAttribute("data-row-key")).toBe(keyOfCheck);
  expect(zoomedCheck?.querySelector("[data-pinned]")).toBeTruthy();

  // A pin made while zoomed is on the same row once the reader is back out of the zoom.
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
  await waitForRows(document.body);
});

// The header is the issue, so the outline draws no row that repeats its key and title, and its
// first row is the first node under the issue; the page opens with the focus on that row where
// no open question waits on the reader.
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
  await waitForRows(view.container);
  expect(rowsFor(view.container, KEY)).toHaveLength(0);
  const rows = [...view.container.querySelectorAll("[data-node-row]")];
  expect(rows.map((row) => row.getAttribute("data-node-id"))).toEqual(["comment-1", "ask-1"]);
  expect(rows.map((row) => row.getAttribute("aria-level"))).toEqual(["1", "1"]);
  // The open question waits on somebody else, so the first row is where the page opens.
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-1"));
  await waitForRows(document.body);
});

// The focused node is named in the panel by its own first line, as every place that names a node
// by one names it, and a node with no words - a plan task whose block holds none - by the page's
// word for its kind, never by its id, which is no name a reader reads (the rule a parent line
// already follows). The tree hands the panel the node's words, which it projects (`panelWords`).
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
  await waitForRows(document.body);
});

// The page opens with the focus on the first open question that waits on the reader, in the
// outline's own order, its path unfolded.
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
  try {
    await waitFor(() => expect(focusedRow(view.container)).toBe("ask-mine"));
  } finally {
    view.unmount();
  }
});

// The question the page opens on takes the focus while the outline's other reads are still out,
// and each that answers after draws rows above it, which push its row below the screen without
// changing the row's own size, so the row's own placing never sees it move: the page holds it on
// screen as the page grows, until the reader acts. happy-dom lays nothing out, so the row's box
// is given, and the size observers watching the page are called by hand.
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
    // What landed above it put its 28 px row 400 px below the screen's foot.
    spyOn(question, "getBoundingClientRect").mockReturnValue(
      new DOMRect(0, window.innerHeight + 400, 600, 28)
    );
    scrolled.mockClear();
    await sizes.resized(document.body);
    // Its foot is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
    expect(scrolled).toHaveBeenCalledWith(0, 436);

    // A wheel is the reader taking over: the page grows on and moves them no more.
    await act(async () => window.dispatchEvent(new Event("wheel")));
    scrolled.mockClear();
    await sizes.resized(document.body);
    expect(scrolled).not.toHaveBeenCalled();
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sizes.restore(),
      () => scrolled.mockRestore()
    );
  }
});

/** Lets `count` animation frames pass, in which the opening gives any focus it has asked for. */
async function framesPass(count = 3): Promise<void> {
  for (let frame = 0; frame < count; frame += 1) {
    await act(() => new Promise<void>((done) => requestAnimationFrame(() => done())));
  }
}

// The reads answer one after another, and the outline's first rows were whatever had arrived:
// the issue's children come with the issue, before the spec's blocks. The opening focused the
// first row drawn, and a second later the row a later read drew above it, with no act of the
// reader's: a second announcement to a screen reader, and `j` or Enter pressed in that second
// acted on the wrong row. The first focus waits until every read has answered and lands once,
// on the first row they order, and a question that arrives after it moves nothing.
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
    // A question that waits on the reader arrives after the landing.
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

// A read after the page opened on its first row can draw that row's node under a parent that
// has arrived since, folded over it, which takes the row out of the page with the focus, and the
// browser drops it to the body. The page then held the focus on no row (the browser row `an open
// question is unfolded and on the first screen`, at 1440 by 900 and at 390 by 664). The opening,
// whose node the page draws nowhere now, ends, and the focus goes to the row at its place.
test("a read that draws the first row's node nowhere gives the focus to the row now at its place", async () => {
  setViewport(1440);
  const reply = node({ id: "comment-2", text: "A reply.", type: "comment" });
  const later = node({ id: "comment-9", text: "Later words.", type: "comment" });
  const tree = renderPageTree(node({ children: [reply, later], id: KEY, type: "issue" }));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));

  // The comments read places the reply under the comment it answers.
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
  await waitForRows(container);
  expect(rowsFor(container, "comment-1")).toHaveLength(1);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  await waitForRows(document.body);
});

// The same where the read draws the row the opening focused again, under its new parent, and a
// row above it: the parent holds an open question that waits on somebody else, so its branch is
// drawn. The row's old element leaves the page with the focus, and the opening gives it back to
// the same node's new row: the first row drawn above it now takes none, since the page's first
// focus lands once and moves to no other row.
test("a focus a redraw drops while the page opens goes back to the same node's new row", async () => {
  setViewport(1440);
  const theirs = node({ id: "ask-theirs", question: true, text: "Not yours?", type: "ask" });
  const later = node({ id: "comment-9", text: "Later words.", type: "comment" });
  const tree = renderPageTree(node({ children: [theirs, later], id: KEY, type: "issue" }));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("ask-theirs"));
  const theirsKey = rowsFor(container, "ask-theirs")[0]?.dataset.rowKey;

  // A later read places the question under a node that has arrived since.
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
  await waitForRows(container);
  const drawnAgain = rowsFor(container, "ask-theirs").map((row) => row.dataset.rowKey);
  expect(drawnAgain).toHaveLength(1);
  expect(drawnAgain).not.toContain(theirsKey);
  await waitFor(() =>
    expect(focusedRow(container), "the row drawn again lost the focus").toBe("ask-theirs")
  );
  await waitForRows(document.body);
});

// The opening takes the focus back only from a row that has left the page. A row still on it
// that lost the focus lost it to something else - here a script's blur, as the browser rows'
// `focusThePage` makes before they press Tab - and the focus stays where that left it, through
// the reads that answer after.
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
  await waitForRows(container);
  expect(rowsFor(container, "comment-0")).toHaveLength(1);
  expect(document.activeElement).toBe(document.body);
});

// The same for the question the page opened on, which is where the page stays until the reader
// acts: a later read places the question under a node that has arrived since, which gives its
// row another key, and the browser drops the focus of the element that leaves the page. The
// opening gives the focus back to the question's new row. An answer arriving for the question
// then moves nothing: the question is open no more, so the thread the frontier opened for it
// alone folds, and its row leaves the page with the focus, which went to the page's body. The
// opening unfolds the thread again where the outline stands, and the focus stays on the
// question, not on the outline's first row or on the next question that waits on the reader.
// At 390 px, where the outline is read one node at a time, it went to the question as a key
// goes to a node, which zooms to the node's parent there: the answer drew the question's thread
// alone, under a crumb line.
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
  // A later read places the question under a node that has arrived since, whose thread the
  // frontier opens because the question in it is open.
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
    await waitForRows(container);
    const drawnAgain = rowsFor(container, "ask-mine").map((row) => row.dataset.rowKey);
    expect(drawnAgain).toHaveLength(1);
    expect(drawnAgain).not.toContain(questionKey);
    await waitFor(() =>
      expect(
        focusedRow(container),
        `at ${width} px the question's row drawn again lost the focus`
      ).toBe("ask-mine")
    );

    // The answer arrives: the question is open no more, and waits on the reader no more.
    tree.redraw(placedUnder(false));
    await waitForRows(container);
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

// From the answer on, the question's row the opening unfolded the path to again is the row the
// opening focused (`unfoldTo`), as the row its landing focused was before. It is held on screen
// as the page grows, as that row was until the answer took it out of the page, which ended its
// hold. A later read that takes it out of the page - here one that places the question's thread
// under a node that has arrived since, which nothing opens - has the opening unfold the path to
// the question again. Read as nobody's row, the focus the answer's unfolding gave the question
// ended the opening in the same render, and the later read left the focus on the page. happy-dom
// lays nothing out, so the row's box is given, and the size observers watching the page are
// called by hand.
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

    // The answer folds the thread the frontier alone opened, and the opening unfolds it again.
    tree.redraw(node({ children: [thread(false)], id: KEY, type: "issue" }));
    await waitForRows(container);
    await nextFrame();
    expect(focusedRow(container), "the answer moved the focus off the question").toBe("ask-mine");
    const unfolded = rowsFor(container, "ask-mine")[0];
    if (unfolded === undefined) throw new Error("the answer's unfolding drew no row for ask-mine");
    // What landed above it put its 28 px row 400 px below the screen's foot.
    spyOn(unfolded, "getBoundingClientRect").mockReturnValue(
      new DOMRect(0, window.innerHeight + 400, 600, 28)
    );
    scrolled.mockClear();
    await sizes.resized(document.body);
    // Its foot is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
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
    await waitForRows(container);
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => sizes.restore(),
      () => scrolled.mockRestore()
    );
  }
});

// The opening unfolds the path to the question it opened on once for the row it focused there
// (`unfoldTo`). A question that leaves the tree - a read that answers holds it no more - leaves
// no row to go back to, and unfolding the path to it at each render drew the tree again from
// its own effect, without end: React reports such a loop as an error and goes on with it, so
// the report is thrown here, which ends it and fails the case.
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

    // The question leaves the tree, and the reads that answer after it draw the tree again.
    for (let read = 0; read < 3; read += 1) {
      tree.redraw(node({ children: [first], id: KEY, type: "issue" }));
      await nextFrame();
    }
    expect(rowsFor(container, "ask-1")).toHaveLength(0);
    expect(rowsFor(container, "comment-1")).toHaveLength(1);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => loop.mockRestore());
  }
});

// An address that names a node puts the focus on it, and takes it back from the page itself
// - where a document mounting beside the tree drops it - until the reader's first act. After
// that the focus is the reader's: a second Escape or a press on blank space leaves it on the
// page, and no tree drawn after takes it back (the efficiency reviewer's finding on `/children`
// and `#b-` addresses, where it did on every render).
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

  // Before the reader acts: the focus dropped to the page is taken back.
  await act(async () => (document.activeElement as HTMLElement | null)?.blur());
  view.redraw();
  await waitFor(() => expect(focusedRow(view.container)).toBe("comment-2"));

  // A key the reader presses - Shift alone, which moves nothing - and then the focus on the page.
  await user.keyboard("{Shift}");
  expect(focusedRow(view.container)).toBe("comment-2");
  await act(async () => (document.activeElement as HTMLElement | null)?.blur());
  view.redraw();
  expect(document.activeElement, "a tree drawn after the reader acted took the focus back").toBe(
    document.body
  );
  await waitForRows(document.body);
});

// The tester's red row on c-outline (`an issue opened by a link opens with the focus on its
// question, or on its first row where none waits`): the app focuses its main element at each
// page change but the first (`app.tsx`), and that element holds the tree, whose reads have drawn
// no row yet. Read as somebody's focus, that ended the opening, and the page opened with the
// focus on no row. It is nobody's, as the page itself is nobody's, and the opening places the
// focus once the rows are drawn. The case's container stands for the app's main element.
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

// The same focus meets an address that names a node, opened by a link: the row the address took
// the focus to is given it back from what holds the tree, as from the page itself, until the
// reader acts.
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
  await waitForRows(document.body);
});

// A read that answers before the frame an address's landing waits for draws the tree again, and
// the landing waits on for that same frame: asked again at each render, it was put off by a frame
// each time, for as long as reads kept drawing the tree.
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
    await waitForRows(view.container);
    // The frames the render that drew the address's row asked for, the landing's among them.
    const first = frames.asked();
    view.redraw();
    view.redraw();
    await frames.run(first);
    expect(
      focusedRow(view.container),
      "the address's row took no focus in the frame its landing first asked for"
    ).toBe("comment-2");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// The same for the frames the page's opening asks: the first row's where no question waits on
// the reader, and the landing on the question where one does.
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
    await waitForRows(view.container);
    // The frames the first render asked for, the first row's among them.
    const first = frames.asked();
    view.redraw();
    view.redraw();
    await frames.run(first);
    expect(
      focusedRow(view.container),
      "the first row took no focus in the frame the opening first asked for"
    ).toBe("comment-1");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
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
    await waitForRows(view.container);
    // The frames the first render asked for, the question's landing among them.
    const first = frames.asked();
    view.redraw();
    view.redraw();
    await frames.run(first);
    expect(
      focusedRow(view.container),
      "the question took no focus in the frame its landing first asked for"
    ).toBe("ask-1");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// The asks' read can answer after the first row was drawn and before the frame that is to give
// it the focus: the question takes the focus in the first row's place, and the first row's frame
// asks nothing of the opening, which goes on - here through a later read that draws the
// question's row again under another key.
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
    await waitForRows(container);
    tree.redraw(node({ children: [first, question], id: KEY, type: "issue" }));
    await waitForRows(container);
    await frames.run();
    expect(focusedRow(container), "the question whose read answered took no focus").toBe("ask-1");

    // A later read places the question under a node that has arrived since.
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
    await waitForRows(container);
    await frames.run();
    expect(
      focusedRow(container),
      "the question's row drawn again lost the focus: the first row's frame ended the opening"
    ).toBe("ask-1");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// A script's focus on a control before the question's landing frame is no act of the reader's,
// and the landing leaves the focus there (`landOnRow`). A read that draws the question's row
// again under another key before that frame ends the opening too, rather than land on the new
// row from the control.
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
    await waitForRows(container);
    const asked = rowsFor(container, "ask-1")[0];
    await act(async () => control.focus());
    // A later read places the question under a node that has arrived since.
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
    await waitForRows(container);
    expect(rowsFor(container, "ask-1"), "the read drew the question's row nowhere").toHaveLength(1);
    expect(rowsFor(container, "ask-1")[0], "the read kept the question's row").not.toBe(asked);
    await frames.run();
    expect(
      document.activeElement,
      "the question's row drawn again took the focus from the control a script focused"
    ).toBe(control);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// While the question's landing waits for its frame, reads that draw the tree again meanwhile end
// nothing, and the opening goes on - here through a later read that draws the question's row
// again under another key, which gives the focus back to the question's new row.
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
    await waitForRows(container);
    // Other reads draw the tree again before the landing's frame.
    tree.redraw(asking);
    tree.redraw(asking);
    await frames.run();
    expect(focusedRow(container), "the question that waits took no focus").toBe("ask-1");

    // A later read places the question under a node that has arrived since.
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
    await waitForRows(container);
    await frames.run();
    expect(
      focusedRow(container),
      "the question's row drawn again lost the focus: a redraw while its landing waited ended the opening"
    ).toBe("ask-1");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// The same where the focus is on the question's own row before its landing's frame - a script's
// focus, which is no act of the reader's, put where the landing is to put it: the focus is the
// opening's still, and reads that draw the tree meanwhile end nothing. Read as somebody else's
// focus - neither nobody's nor where the landing found it - it ended the opening: a later read
// that drew the question's row again under another key left the focus on the page, and the
// frame asked for the row that had left it landed nowhere.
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
    await waitForRows(container);
    const asked = rowsFor(container, "ask-1")[0];
    await act(async () => asked?.focus());
    expect(focusedRow(container), "the script's focus is not on the question's row").toBe("ask-1");

    // Another read draws the tree again, and a later one places the question under a node that
    // has arrived since, all before the landing's frame.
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
    await waitForRows(container);
    expect(rowsFor(container, "ask-1"), "the read drew the question's row nowhere").toHaveLength(1);
    expect(rowsFor(container, "ask-1")[0], "the read kept the question's row").not.toBe(asked);
    await frames.run();
    expect(
      focusedRow(container),
      "the question's row drawn again lost the focus: the focus on it while its landing waited ended the opening"
    ).toBe("ask-1");
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// A row the page takes the reader to of its own accord - the node an address names, the open
// question the page opens on, or the outline's first row where no question waits - takes the
// focus in the frame after the commit that draws it, not in that commit: a focus given there
// made the browser lay the whole new page out inside the reader's press, 831 ms of a 3.9 s press
// that changed the view on a large issue. It is focused once, without a scroll; the page's one
// rule places the node and the question after, and the first row stays where it stands. A read
// that draws a row above the first before the frame comes gives the focus to that row, and the
// row the frame was first asked for takes none. Before the frame, a key the reader presses keeps
// the focus where it is, even a key that moves none, and so does a script's focus on a control,
// which is no act of the reader's.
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
    // The same issue with no address: no question waits on the reader, so the page opens on its
    // first row.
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
  const frames = framesByHand();
  try {
    for (const [what, root, reveal, landsOn] of landings) {
      focuses.length = 0;
      const view = renderTree(root, reveal === undefined ? {} : { reveal });
      await waitForRows(view.container);
      const row = rowsFor(view.container, landsOn)[0];
      expect(row, `${what} draws no row`).toBeDefined();
      expect(focusesOf(row), `${what} took the focus in the commit that drew it`).toEqual([]);
      expect(document.activeElement).toBe(document.body);

      await frames.run();
      expect(focusedRow(view.container), `${what} has no focus after the next frame`).toBe(landsOn);
      expect(focusesOf(row), `${what} was focused with a scroll, or more than once`).toEqual([
        { preventScroll: true },
      ]);
      view.unmount();
    }

    // A read draws a row above the first before the frame: the frame focuses the row that is
    // first when it comes, and the row it was first asked for, still on the page, takes no focus.
    focuses.length = 0;
    const tree = renderPageTree(node({ children: [first], id: KEY, type: "issue" }));
    const { container } = tree.view;
    await waitForRows(container);
    const asked = rowsFor(container, "comment-1")[0];
    tree.redraw(
      node({
        children: [node({ id: "comment-0", text: "Older words.", type: "comment" }), first],
        id: KEY,
        type: "issue",
      })
    );
    await waitForRows(container);
    expect(asked?.isConnected, "the read took the first row it was asked for off the page").toBe(
      true
    );
    await frames.run();
    expect(focusedRow(container), "the row first when the frame came has no focus").toBe(
      "comment-0"
    );
    expect(focusesOf(asked), "the row the frame was first asked for took the focus").toEqual([]);
    expect(focusesOf(rowsFor(container, "comment-0")[0])).toEqual([{ preventScroll: true }]);
    tree.view.unmount();

    // Before the frame, a key the reader presses with the focus on the page - Shift alone, which
    // moves no focus - or a script's focus on a control with no key pressed: each landing leaves
    // the focus where that left it.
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
        await waitForRows(view.container);
        expect(document.activeElement).toBe(document.body);
        await act(async () => run());
        await frames.run();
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
    cleanUpInOrder(
      cleanup,
      () => focus.mockRestore(),
      () => frames.restore()
    );
  }
});

// Where no question waits on the reader the page opens on the outline's first row, whose body
// opens with the focus, and scrolls nothing - not even for a first row taller than the window,
// which the page's one rule (`identity-block.ts`'s `bringOnScreen`) would put at the top under
// the band, the page opening scrolled past its header (89 px at 1440 by 900 on a real issue of
// some 160 rows). The reader's first move places the row it moves to as every move does.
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
  // happy-dom lays nothing out, so the rows' boxes are given: the first row 100 px down and
  // twice the window's height tall, the second under it, below the window's foot. Every other
  // box is empty.
  const tall = 2 * window.innerHeight;
  const second = { bottom: 100 + tall + 40, top: 100 + tall };
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
    // Scrolled by that much, the second row stands whole inside the window.
    const by = scrolled.mock.calls[0]?.[1] ?? 0;
    expect(second.top - by).toBeGreaterThanOrEqual(0);
    expect(second.bottom - by).toBeLessThanOrEqual(window.innerHeight);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// The tester's finding: what a key reports when it has nowhere to go is drawn at the row it was
// pressed on, and the reader's next move lets it go.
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
  await waitForRows(document.body);
});

/**
 * Presses `key` on the row of `on`, where the key has nowhere to go, at each of `widths` (1440 and
 * 390 px unless a key goes somewhere at one of them), and reads that it says `report` at that row
 * and nowhere else, moves the focus nowhere, and that the next key, `next`, which moves, lets the
 * report go. The tree is `twoCommentsTree`'s, which opens on its first row; `to` are the keys that
 * take the reader from there to `on`, none where the key is pressed there, and `zoomed` says that
 * they zoom, so the crumb line is waited for.
 */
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

// Each key below moved nothing and said nothing: at 1440 and at 390 px, Home, `k` and Up on the
// first row, End, `j` and Down on the last, Right on a row with nothing under it, and `.` on the
// row the tree is zoomed to already; at 1440 px, Left on a top-level row of the whole tree with
// nothing to fold, which at 390 px said so already. Each says so at the row it was pressed on, in
// the words of `KEY_REPORTS`, until the next key or move.
test("Home on the first row says it is the first row", async () => {
  await expectNowhereToGo({
    key: "{Home}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.first_row,
  });
  await waitForRows(document.body);
});

test("k on the first row says it is the first row", async () => {
  await expectNowhereToGo({ key: "k", next: "j", on: "comment-1", report: KEY_REPORTS.first_row });
  await waitForRows(document.body);
});

test("Up on the first row says it is the first row", async () => {
  await expectNowhereToGo({
    key: "{ArrowUp}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.first_row,
  });
  await waitForRows(document.body);
});

test("End on the last row says it is the last row", async () => {
  await expectNowhereToGo({
    key: "{End}",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.last_row,
    to: "{End}",
  });
  await waitForRows(document.body);
});

test("j on the last row says it is the last row", async () => {
  await expectNowhereToGo({
    key: "j",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.last_row,
    to: "j",
  });
  await waitForRows(document.body);
});

test("Down on the last row says it is the last row", async () => {
  await expectNowhereToGo({
    key: "{ArrowDown}",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.last_row,
    to: "j",
  });
  await waitForRows(document.body);
});

test("Right on a row with nothing under it says so, the whole tree drawn or read one node at a time", async () => {
  await expectNowhereToGo({
    key: "{ArrowRight}",
    next: "k",
    on: "comment-2",
    report: KEY_REPORTS.nothing_under,
    to: "j",
  });
  await waitForRows(document.body);
});

test("Left on a top-level row of the whole tree with nothing to fold says the whole issue is drawn", async () => {
  await expectNowhereToGo({
    key: "{ArrowLeft}",
    next: "j",
    on: "comment-1",
    report: KEY_REPORTS.whole_tree,
  });
  await waitForRows(document.body);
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
  await waitForRows(document.body);
});

// Where the whole tree is drawn, Left on the row the tree is zoomed to folded nothing, since the
// zoom's own row stays open, and moved nowhere, since its parent is above the zoom: it said
// nothing. At 390 px the same key zooms back out, so the case is read at 1440 px alone.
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
  await waitForRows(document.body);
});

// A zoom the drawn tree no longer holds - the reader zoomed into a row, then a filter left that
// row out, or a read dropped it - is kept for when the row comes back, while the rows are drawn
// from the issue. Left and `,` read that zoom rather than the tree drawn, so on a top-level row
// they moved nothing and said nothing. They say the whole issue is drawn, as on a tree that was
// never zoomed. The case drops the row with a read, which reaches both widths; the read is no act
// of the reader's, so the focus stays on the page's body (R13), and the reader comes back to the
// tree with Tab.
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

/** An issue of two comments, each with a reply under it, so each holds a branch to fold. */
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

/** Puts `view`'s tree in the cycle's last state, which draws every branch, with the reader's own
 *  unfold of `comment-1` made first, and reads that both replies are drawn there. */
async function inEverythingState(container: HTMLElement, user: UserEvent): Promise<void> {
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  await user.keyboard("{ArrowRight}");
  await waitFor(() => expect(rowsFor(container, "reply-1").length).toBe(1));
  await user.keyboard("zz");
  await waitFor(() => expect(rowsFor(container, "reply-2").length).toBe(1));
  expect(focusedRow(container)).toBe("comment-1");
}

/** Reads that `comment-1` is drawn folded in the cycle's last state with `comment-2`'s branch
 *  still drawn, and that the next press of the cycle key, which goes to its first state, keeps
 *  the fold: the reader's own unfold of that branch made before is replaced by it. */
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

// In the cycle's last state every branch is drawn and the reader's earlier folds are held apart,
// so Left on an open row recorded a fold nobody saw: nothing changed on the page, and from an
// open row Left could never reach the parent. The branch is drawn folded at once, every other
// row still drawn, and the fold is one of the reader's own from then.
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

// The row's fold control in the same state did nothing visible either, for the same reason.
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

// Right on a row folded in the cycle's last state opens it there again at once. Each press of the
// cycle key starts that state with nothing of its own folded: coming back to it, the branch folded
// there before is drawn open again, as every branch is, the fold kept among the reader's own for
// the other states.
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

// A key that goes to a node under a branch folded in the cycle's last state found no row there,
// since that state draws its own folds and no other: `q` moved nothing and said nothing. The
// branch opens for the node, and the node takes the focus.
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

// The row the tree is zoomed to is drawn open by definition, so its Fold control drew nothing at
// any width, and wrote a fold that showed only after the zoom out. That row draws no fold control,
// while its treeitem still says it is expanded; zoomed out, the row has its fold control again.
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

/** The tree of `twoBranchesTree` with the address naming `reply-1`, which is drawn by the path
 *  the address holds open, `comment-1` folded in the first state. `reply-1` holds a row of its
 *  own, so the path's last branch is one a reader can fold too. */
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

// An address's own path is held open to land the reader on its row. A branch of it the reader
// folded after the landing was held open still: Left at 1440 px, or the row's Fold control,
// recorded a fold that drew nothing, and Left said nothing, until the address named another
// node. The fold lets that branch, and the path below it, go of the hold, so it folds at once.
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

// At 390 px the tree is read one node at a time, zoomed to the parent of the node the address
// names, so the path's own branch on screen is the node itself: its Fold control folds it.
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

// In the cycle's last state, which draws its own folds and no other, the path is held over
// those folds as it is over the reader's others, and a fold of it after the landing is let go
// of the hold the same way.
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

// `q` and `w` each work out where they go from the tree as it stands, so pressed before the
// reads the tree is built from have answered, the absence they say may be false - the question
// may be in the asks' read still out. Until those reads hold an answer (`slots/body.tsx`) the key
// says nothing, and once they do it says there is none.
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
    // `user.keyboard` answers once the render its keys made has been drawn.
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

// The reviewer's finding on the Contents pane's asks: an ask is acted on once, whatever draws
// the tree again in between - a view drawn in its place and turned off mounts a new tree with
// the page's last ask still in hand (`outline-request.tsx`), and that ask must not move the
// reader a second time.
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
  await waitForRows(document.body);
});

// The Contents list asks the outline through the page's provider, and each call is a request of
// its own - to a node in the whole outline, or, with Focus branch on, to that node's branch
// alone.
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

  // Its branch alone: the outline is rooted at the node, its own row first, and the rest of
  // the issue is the breadcrumb above it.
  await tree.ask("comment-1", true);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  expect(rowsFor(container, "comment-2")).toHaveLength(0);
  expect(container.querySelector(`[data-crumb="${KEY}"]`)).not.toBeNull();

  // And back to the whole outline.
  await tree.ask("comment-2", false);
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
  expect(container.querySelector("[data-crumb]")).toBeNull();
  await waitForRows(document.body);
});

// Focus branch, the Contents pane's toggle, is the page's, held above the outline by
// `outline-request.tsx`'s provider, and it outlives a view drawn in the outline's place, where
// the outline's zoom did not: the outline drawn again as the view is turned off is a new one,
// and the request that zoomed the one before was acted on already, so it drew every branch while
// the toggle read on. Drawn again while Focus branch is on, the outline draws the last request's
// branch alone, as the outline before it did, and takes the reader nowhere: it is no new
// request, and the focus stays where the view left it. Focus branch turned off, as the Contents
// list turns it, draws the whole outline again.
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

  // The Contents list's toggle: Focus branch on, and the outline sent to the entry's branch.
  await tree.focusBranch(true);
  await tree.ask("comment-1", true);
  await waitFor(() => expect(rowsFor(container, "comment-2")).toHaveLength(0));
  const branch = [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
    (row) => row.dataset.nodeId
  );

  // A view drawn in the outline's place, and turned off from a control outside the outline.
  const control = document.createElement("button");
  document.body.append(control);
  try {
    await tree.show(false);
    await act(async () => control.focus());
    await tree.show(true);
    await waitForRows(container);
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
    await waitForRows(document.body);
  } finally {
    control.remove();
  }
});

// The same outline drawn again where nothing holds the focus: the opening places it, but this is
// no page opening on what waits on the reader, so it does not go to a question outside the
// branch, which would leave the zoom and draw every branch while the toggle read on. It puts the
// focus on the branch's first row, the node Focus branch is on, where it stands.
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
  // The page opens on the question that waits on the reader.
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
  await waitForRows(document.body);
});

// The fold's half of a finding of the tester's: a reply the reader wrote under a folded branch
// is not left behind the fold. The writer's landing names what the write was made under; once
// the read that holds the new node draws it, the branch unfolds and the reader's new row takes
// the focus.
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
  try {
    const { container } = tree.view;
    await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
    // The thread is folded: nothing under it is open and unanswered.
    expect(rowsFor(container, "comment-2")).toHaveLength(0);

    await tree.land("comment-1");
    tree.redraw(thread([theirs, mine]));
    await waitFor(() => expect(focusedRow(container)).toBe("comment-3"));
    // The landing's row is prioritized; its neighbor may still be queued after focus lands.
    await waitForRows(container);
    expect(rowsFor(container, "comment-2")).toHaveLength(1);
    expect(tree.writer()?.landing).toBeUndefined();
    await waitForRows(document.body);
  } finally {
    tree.view.unmount();
  }
});

// Keeps the send's watch through the read drawing its row; the module doc of
// `components/focus-place.ts` states the rule.
test("a write's landing leaves the focus where the reader moved before its new row was drawn", async () => {
  setViewport(1440);
  const comment = (id: string) =>
    node({ author: { id: "alice", kind: "user" }, id, text: id, type: "comment" });
  const root = node({
    children: [comment("comment-1"), comment("comment-2")],
    id: KEY,
    type: "issue",
  });
  try {
    const tree = renderPageTree(root);
    const { container } = tree.view;
    await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
    const { result } = renderHook(() => useLeavingWatch());
    const from = rowsFor(container, "comment-1")[0];
    if (from === undefined) throw new Error("the first row was not drawn");
    result.current.start(true, (node) => from.contains(node));
    await tree.land(KEY, "newest", () => result.current.held() !== undefined);
    await userEvent.keyboard("j");
    expect(focusedRow(container)).toBe("comment-2");
    tree.redraw({ ...root, children: [...root.children, comment("comment-3")] });
    await waitFor(() => expect(tree.writer()?.landing).toBeUndefined());
    expect(focusedRow(container)).toBe("comment-2");
    await waitForRows(container);
  } finally {
    cleanup();
  }
});

test.each([true, false])(
  "a write's landing keeps its focus permission through queued drawing (%s)",
  async (allowedAtDraw) => {
    setViewport(1440);
    const first = node({
      author: { id: "alice", kind: "user" },
      id: "comment-1",
      text: "comment-1",
      type: "comment",
    });
    const second = node({
      author: { id: "alice", kind: "user" },
      id: "comment-2",
      text: "comment-2",
      type: "comment",
    });
    const root = node({ children: [first], id: KEY, type: "issue" });
    const boxes = htmlBoxes(() => new DOMRect(0, 1000, 800, 100));
    const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
    let frames: HeldFrames | undefined;
    try {
      const tree = renderPageTree(root);
      const { container } = tree.view;
      await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
      await waitForRows(container);
      frames = framesByHand();
      const inserted = rowsAsInserted(tree.view.getByRole("tree"));
      scrolled.mockClear();
      let allowed = true;
      await tree.land(KEY, "newest", () => allowed);
      tree.redraw({ ...root, children: [first, second] });
      expect(tree.writer()?.landing).toBeUndefined();
      expect(rowsFor(container, "comment-2"), "the landing's row was not queued").toHaveLength(0);
      allowed = allowedAtDraw;
      await frames.run();
      await waitForRows(container);
      expect(rowsFor(container, "comment-2")).toHaveLength(1);
      expect(focusedRow(container), "the queued row ignored the send's focus permission").toBe(
        allowedAtDraw ? "comment-2" : "comment-1"
      );
      expect(
        inserted.filter((row) => row.id === "comment-2"),
        "the queued row applied arrival props before checking the send's live permission"
      ).toEqual([{ body: allowedAtDraw, focused: allowedAtDraw, id: "comment-2" }]);
      if (allowedAtDraw) {
        expect(scrolled, "the off-screen permitted arrival was never placed").toHaveBeenCalled();
      } else {
        expect(
          scrolled,
          "the refused arrival scrolled before its focus was cancelled"
        ).not.toHaveBeenCalled();
      }
    } finally {
      cleanUpInOrder(
        cleanup,
        () => frames?.restore(),
        () => boxes.mockRestore(),
        () => scrolled.mockRestore()
      );
    }
  }
);

test("a script moving focus between outside controls revokes a wanted row before its first draw", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const last = {
    ...addressedComment("last", "The reader's new entry."),
    author: { id: "alice", kind: "user" } as const,
  };
  const boxes = htmlBoxes(() => new DOMRect(0, 1000, 800, 100));
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  let frames: HeldFrames | undefined;
  try {
    const tree = renderPageTree(issueOf([first]));
    const from = controlOutside().control;
    const to = controlOutside().control;
    expect(from, "the outside controls must be distinct").not.toBe(to);
    await waitFor(() => expect(focusedRow(tree.view.container)).toBe("first"));
    await waitForRows(tree.view.container);
    await act(async () => from.focus());
    frames = framesByHand();
    const inserted = rowsAsInserted(tree.view.getByRole("tree"));
    await tree.land(KEY);
    tree.redraw(issueOf([first, last]));
    expect(tree.writer()?.landing, "the write did not queue its row's focus").toBeUndefined();
    expect(
      rowsFor(tree.view.container, "last"),
      "the row mounted before the focus departure"
    ).toEqual([]);
    scrolled.mockClear();
    await act(async () => to.focus());
    await waitForRows(tree.view.container);
    expect(
      inserted.filter((row) => row.id === "last"),
      "the wanted row mounted with a body or focused look after a script moved on"
    ).toEqual([{ body: false, focused: false, id: "last" }]);
    expect(
      scrolled,
      "the wanted row placed itself before cancelling its focus"
    ).not.toHaveBeenCalled();
    await frames.run();
    expect(document.activeElement, "the wanted row took focus from the second control").toBe(to);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => frames?.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

test("a script moving focus outside the tree revokes an addressed row drawn again under a new key", async () => {
  setViewport(1440);
  const target = addressedComment("target", "The entry the address names.");
  const branch = node({
    children: [target],
    held: 1,
    id: "branch",
    text: "The entry's original thread.",
    type: "comment",
  });
  const root = issueOf([branch]);
  const boxes = htmlBoxes(() => new DOMRect(0, 1000, 800, 100));
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  let frames: HeldFrames | undefined;
  try {
    const view = renderTree(root, { reveal: [root, branch, target] });
    const from = controlOutside().control;
    const to = controlOutside().control;
    await waitFor(() => expect(focusedRow(view.container)).toBe("target"));
    await waitForRows(view.container);
    const original = rowsFor(view.container, "target")[0];
    if (original === undefined) throw new Error("the address drew no target row");
    frames = framesByHand();
    const inserted = rowsAsInserted(view.getByRole("tree"));
    // A read brings a row still to be drawn, so a draw is under way as the next read takes the
    // addressed row out and brings it back under a new key, and that row waits for the draw's
    // slice too: a read made while no row waits draws the rows it brings in its own commit
    // (`IssueTree.tsx`'s `drawInCommit`).
    const later = addressedComment("later", "An entry a read brought.");
    view.reread(issueOf([branch, later]));
    view.reread(issueOf([target, later]));
    expect(original.isConnected, "the read kept the addressed row's old key").toBe(false);
    expect(rowsFor(view.container, "target"), "the new row mounted before its slice").toEqual([]);
    expect(document.activeElement, "removing the old row did not leave focus loose").toBe(
      document.body
    );
    scrolled.mockClear();
    await act(async () => {
      from.focus();
      to.focus();
    });
    await waitForRows(view.container);
    expect(
      inserted.filter((row) => row.id === "target"),
      "the addressed row mounted with arrival props after a script moved focus outside"
    ).toEqual([{ body: false, focused: false, id: "target" }]);
    expect(rowsFor(view.container, "target")[0]?.dataset.rowKey).not.toBe(original.dataset.rowKey);
    expect(
      scrolled,
      "the addressed row placed itself before its re-landing could refuse focus"
    ).not.toHaveBeenCalled();
    await frames.run();
    expect(document.activeElement, "the re-landing took focus from the outside control").toBe(to);
    expect(
      scrolled,
      "the refused re-landing scrolled the page in its frame"
    ).not.toHaveBeenCalled();
  } finally {
    cleanUpInOrder(
      cleanup,
      () => frames?.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

// The reviewer's finding on the landing: one the writer already holds as the tree mounts was
// asked for while no outline was drawn - under a view drawn in the tree's place, or before a
// reload - and the reader has been elsewhere since. Drawing the outline ends it and takes them
// nowhere: not to the row an answer or an edit was made on, which a landing reaches at once,
// and not to their newest node once the late fallback's wait is out.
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

  // An answer or an edit, which lands on the row it was made on.
  await tree.show(false);
  await tree.land("comment-2", "self");
  await tree.show(true);
  expect(focusedRow(container)).not.toBe("comment-2");
  expect(tree.writer()?.landing).toBeUndefined();
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));

  // A reply, which lands on the reader's newest node under what it answered: here the late
  // fallback's, since no read draws a new one.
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
    cleanUpInOrder(() => tree.view.unmount(), realClock);
  }
});

// The late fallback takes the reader to their newest node where no read draws the new one, and
// only while the focus is still the page's to place: a key, a press, a wheel or a touch after
// the landing is the reader going somewhere of their own, and the fallback leaves them there.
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
    // A reply under the first comment, whose node no read draws.
    await tree.land("comment-1");
    await user.keyboard("j");
    expect(focusedRow(container)).toBe("comment-2");
    await jump(LANDING_WAIT_MS);
    expect(focusedRow(container)).toBe("comment-2");
    expect(tree.writer()?.landing).toBeUndefined();
  } finally {
    cleanUpInOrder(() => tree.view.unmount(), realClock);
  }
});

// A write from the line at the foot that answered a turn of a thread the panel's history holds -
// here the Legion daemon's message, whose thread the history draws whole (`agents-only.ts`) - is
// the history's to land (`HeldLanding.in`). The outline draws no row of that turn, and it leaves
// the landing alone: it ends nothing and moves no focus, through a read that draws the tree again
// too. A write under a row of the outline is still the outline's, which takes the reader to their
// new row once a read draws it.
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
  await waitForRows(document.body);
});

// Decision 573: a person's reply to an agents' comment tied to no text takes that thread out of
// the history (`agents-only.ts`), so its landing is the outline's. The outline draws no row of the
// comment until the read that brings the reply answers, which draws the comment and the reply
// together. The tree looked for the comment once, as the landing was asked, and gave the landing
// up where it drew no row of it. The writer marks the landing as one that takes the comment out of
// the history (`HeldLanding.leavesHistory`), and the tree waits for that row as it waits for the
// reply's, through a read that draws neither, and takes the reader to the reply under the comment
// once a read draws both.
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
  // Another read draws the tree again, still with no row of the agent's comment.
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
  await waitForRows(document.body);
});

// A landing under a node the outline draws no row of ends at once with the focus where it was,
// unless the writer marks it as a reply that takes that node out of the history (decision 573,
// above), whose row comes with the read that brings the reply. A reply to a comment of a person's
// is no such reply: the outline draws no row of the comment only while a filter's view holds
// none. The tree waited for that row with none of the reader's nodes under it noted, so the row
// drawn again as the filter was cleared took the reader to an earlier reply of theirs under it.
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

  // The reader replies to Bob's comment under a filter's view that draws no row of it.
  await tree.land(theirs.id);
  expect(
    tree.writer()?.landing,
    "the outline did not end a landing under a node it draws no row of"
  ).toBeUndefined();
  expect(focusedRow(container), "the landing moved the focus").toBe("comment-1");

  // The filter is cleared: Bob's comment is drawn again, the reader's earlier reply under it.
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
  await waitForRows(document.body);
});

// `r` sets the line at the foot to reply to the focused row, and `a` the writer's answer to the
// focused open question (`useTreeKeymap.ts`'s `tree-reply` and `tree-answer`). A comment takes
// no answer, so `a` on one leaves the line as it was and says nothing at the row.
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
  // The page opens on the question that waits on the reader.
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
  await waitForRows(document.body);
});

// The architect's ruling on a node's one line: a crumb draws one line for a node, so it is the
// node's first line (`firstLineOf`), cut at a word, never cut again mid-word by its box; the
// issue's crumb is its key.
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
  await waitForRows(document.body);
});

// No node is named by its id. A crumb of a node with no words of its own, a plan task drawn
// with no text, names it by its kind's word.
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
  await waitForRows(document.body);
});

// R8 and issue page decision 350: a reference reads as its target's name, the short form gone. A
// crumb draws one line for a node as every place that names a node by one does (`useNodeLine`):
// a reference in it reads as the words its author wrote while the page's batched read has not
// answered for it, and as its target's current name once it has, and it reads none itself. The
// panel is handed the node's own words to name it by under the same rule (`FocusedNode.text`),
// never a line cut from them, which could read no name.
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
    // The crumb is drawn holding its line, in the commit that draws it: the engine is loaded, so
    // its projection answers before the screen paints, and no crumb is drawn blank to fill in
    // later and move the outline under the reader.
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

// R8 and issue page decision 350 over the outline's rows: the page hands the rows what it
// publishes of its batched names read in the render that draws them (`IssueTree`'s
// `published`), so a reference the page asks the read for waits on the page's answer from a
// row's first render, drawn as its author wrote it meanwhile, and is never read by the row. The
// page publishes to the names store only after the rows have rendered, as the body does beside
// the tree (`Publisher`), so a row that read the store alone mounted a read of its own first. A
// row drawn once the page's read has named its target reads the name in the render that draws it.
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
    await waitFor(() => expect(rowWords("comment-1")).toContain(words));
    expect(getReferences, "a row read the reference the page asks for").not.toHaveBeenCalled();
    view.publish(publishedNames(new Map([[address, name]])));
    await waitFor(() => expect(rowWords("comment-1")).toContain(`See ${name} first.`));
    view.reread(tree(comment("comment-1"), comment("comment-2")));
    await waitForRows(view.container);
    expect(rowWords("comment-2"), "a row drawn after the name came drew it later").toContain(
      `See ${name} first.`
    );
    expect(getReferences, "a row read the reference the page named").not.toHaveBeenCalled();
  } finally {
    cleanUpInOrder(
      () => view.unmount(),
      () => getReferences.mockRestore()
    );
  }
});

// The architect's ruling on a block chip's line: a tie's chip names a block by the line the names
// store projects beside the block's name from what the page published (`KnownReferences.lines`),
// as a block drawn as a chip in a node's words is named, and projects none of its own. The page
// hands its rows what it publishes in the render that draws them, the store's lines with it
// (`PublishedReferenceNames`), so a row drawn once the store holds a block's line draws its chip
// by that line in the very render that draws it: a block that opens on a heading by the heading.
test("a chip drawn once the store holds its block's line draws it in the render that draws it", async () => {
  setViewport(1440);
  const chip: NodeChip = {
    answered: true,
    gone: false,
    reading: { tree: readingOf("## Keep it\n\nKeep the model pure.") },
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
    await waitForRows(view.container);
    expect(chipOf("comment-2"), "a chip drawn after its line came drew it later").toBe("Keep it");
  } finally {
    view.unmount();
  }
});

// R2 and R3 of dispatch://INFRA-1523: a crumb draws a node's one line where its own row is not
// drawn, so it holds a corrected post's marks, as a filter's parent line does (`ParentLink`): a
// deleted comment is drawn as its deleted line, from the delete, never as the model's text holds
// it with the time as stored; an edited one says ` · edited` after its line.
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
  await waitForRows(document.body);
});

/** Seeds `client` with the reader and every read the body's tree is built from (`slots/body.tsx`),
 *  each answered empty, but the comments', which answer `comments` and are left unread where
 *  none are given. */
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
  client.setQueryData(["issue-messages", KEY], []);
}

// The reviewer's finding on the outline's empty line: a tree with no node is also one whose reads
// are still out - the asks, the comments, the messages, the decisions, the coverage, the results
// and the documents' blocks each draw nodes once they answer, and only the children come with the
// issue - so the line that the issue holds nothing was drawn on every cold load of an issue with
// no children, and rows then drawn in its place. The body draws it only once those reads have
// answered, and nothing in its place before. Here every read has answered but the comments'.
test("the outline says the issue holds nothing only once the reads its nodes come from have answered", async () => {
  setViewport(1440);
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: KEY, kind: "issue" } as const;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seedBodyReads(client);
  // The comments' read, held out until the case answers it.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => comments.mockRestore(),
      () => names.mockRestore()
    );
  }
});

/** The address of the spec's one block that `spyOnSpecBlock` answers, which the names read names
 *  it by; its node is `spec#b-t1`. */
const SPEC_BLOCK = buildDispatchReference({
  block: { id: "t1" },
  key: KEY,
  kind: "artifact",
  slug: "spec",
});

/** Spies the blocks read: the spec holds one block, `t1` (`SPEC_BLOCK`), of `type`, and every
 *  other document none. */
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

// Under a words filter a plan task's or a callout's words come from the names read alone, so
// until that read answers such a node matches nothing: on a cold load of an address with `?q=`
// whose words only such nodes hold, the outline said that nothing holds the words, and then drew
// the matching rows in the line's place. Under one the body draws that line only once the names
// are held, and nothing in its place before.
test("under a words filter the outline does not say nothing holds the words while the names read is out, and draws the rows that match them once it has answered", async () => {
  setViewport(1440);
  const blocks = spyOnSpecBlock("plan_task");
  // The names read, held out until the case answers it with the step's words.
  const held = Promise.withResolvers<never>();
  const names = spyOn(api, "getReferenceTargets").mockReturnValue(held.promise);
  try {
    const { view } = renderAddressedBody(
      `${buildIssuePath({ key: KEY, kind: "issue" })}?q=lanterns`,
      [],
      BodySlot,
      issueDetails()
    );
    // The names are read once every other read of the tree has answered.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// And once the names are held the line is drawn where no node holds the words: the step's words,
// which the names read gives, do not hold the filter's word, so nothing does.
test("under a words filter the outline says nothing holds the words once the names read has answered with words that do not hold them", async () => {
  setViewport(1440);
  const blocks = spyOnSpecBlock("plan_task");
  // The names read, held out until the case answers it with the step's words.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// With no filter on the outline's line reads no words, so it does not wait on the names. The
// spec holds its summary alone, which is no row of the outline, so the issue holds nothing to
// draw, and the outline says so while the names read is still out. That read names the issue's
// own key, which the root's words write, and the summary's address.
test("with no filter the outline says the issue holds nothing while the names read is out", async () => {
  setViewport(1440);
  const blocks = spyOnSpecBlock("callout");
  // The names read, held out for the whole case.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// The line that says the issue holds nothing is the page's to give (`slots/body.tsx`), and it
// is drawn after the tree, where the issue holds nothing and the reads are held. A tree given no
// line draws none there: no empty paragraph under the rows.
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

// The page's stage mounts the outline's slot again on every press of a view, and under the app's
// `staleTime` a read is stale 30 s after it answered (`main.tsx`). The reads the outline waits on
// before it says the issue holds nothing are kept fresh by events, as the tree's own reads are
// (`useIssueTree.ts`): the slot mounted again more than 30 s on reads none of them again.
test("the outline mounted again past 30 s reads none of the reads it waits on again", async () => {
  setViewport(1440);
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: KEY, kind: "issue" } as const;
  // The app's client's `staleTime` (`main.tsx`), which a read that sets none of its own takes.
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  seedBodyReads(client, { comments: [] });
  const reads = [
    spyOn(api, "getIssueCoverage").mockResolvedValue({ requirements: [] } as never),
    spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    spyOn(api, "listIssueAsks").mockResolvedValue([] as never),
    spyOn(api, "listComments").mockResolvedValue([] as never),
    spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
  ];
  const sent = () => reads.reduce((all, read) => all + read.mock.calls.length, 0);
  // The reader, whom the rows read with the tree's freshness, and the names, answered so that
  // neither reaches the network.
  const others = [
    spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
  ];
  const draw = (shown: boolean) => (
    <MemoryRouter>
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
    const view = render(draw(true));
    await waitFor(() =>
      expect(view.container.textContent).toContain(EMPTY_STATE_LINES.conversation)
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const loaded = sent();
    view.rerender(draw(false));

    // A press of another view, more than 30 s after the load, mounts the slot again.
    setSystemTime(Date.now() + 31_000);
    view.rerender(draw(true));
    // Long enough for a read the mount started to have been sent.
    await waitInAct(50);
    expect(sent(), "the outline mounted again read again what it waits on").toBe(loaded);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => setSystemTime(),
      ...[...reads, ...others].map((spy) => () => spy.mockRestore())
    );
  }
});

// The page's opening answers the address the reader followed, and the following's watch
// (`FollowingReaderActsProvider`) starts above the issue's read, where the outline's own starts
// as the outline mounts. A key the reader pressed while the issue was still loading, with the
// focus on the page itself, is an act of that following: the outline drawn after it opens on no
// row, where one drawn before any act opens on its first. See the module doc of
// `components/focus-place.ts`.
test("an outline drawn after the reader acted since following its address opens on no row", async () => {
  setViewport(1440);
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: KEY, kind: "issue" } as const;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  seedBodyReads(client, { comments: TWO_THREADS });
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  // The page while the issue's read is out (`shown` false) and once it has answered.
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
    // Shift alone, which moves nothing, with the focus on the page itself.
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
    await waitForRows(view.container);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => client.clear(),
      () => names.mockRestore()
    );
  }
});

/** The page's body at the address the router holds, as the page's root draws it
 *  (`IssueOutlinePage.tsx`): the route read from the address at every render. `held.navigate`
 *  is what a link followed calls. `Slot` is what draws the address: the body, or the stage that
 *  chooses between the body and a view. */
function AddressedBody({
  held,
  issue,
  Slot,
}: {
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
      </ProvidersSlot>
    </FollowingReaderActsProvider>
  );
}

/** The page's body opened at `path`, every read the tree is built from answered: the issue
 *  holds `comments` and nothing else, and its comments' read is left unread where `comments` is
 *  undefined, as is each read `unread` names by its query key. `follow` follows a link to an
 *  address, as a row's link or the router's does; `redraw` draws the same location again, as a
 *  read answering does, of `next` where it is given, as the issue's own read answering with a
 *  document added does; `reopen` takes the page off and draws it anew over the same reads, as a
 *  later visit to it does; `client` holds the reads. `Slot` draws the address, the body where none
 *  is given, of `issue`, which holds no document where none is given. */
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
    /** Goes back one entry, as the browser's Back does: the entry keeps its own location key. */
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

// A fold of a branch on an address's own path lets it go of the hold for that following. The fold
// was kept under the following's location key, and Back gives an earlier entry's own key back:
// coming back to the address drew its node nowhere, folded under the branch. Following anything
// else forgets the fold, so Back holds the path again and draws the node.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
});

// The architect's rule for an address of a node of the issue: following a link to it opens the
// branches above the node and puts the focus on its row. A zoom the reader held on another branch
// drew no row for the node, and the landing gave up with nothing said: the focus stayed where it
// was and the zoom stood. The following leaves a zoom the node is outside of.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
});

// The landing was keyed on the node alone, so a link to the node the reader had moved away from,
// followed again - the same address, a new following - landed nowhere. It is keyed on the
// following too (the location's own key), and a tree drawn again at the same following - a read
// answering - lands no more once the reader has moved.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
});

/** An id that names no comment of the issue, which the item's own read answers 404 for. */
const GONE_COMMENT = "0b6e3f51-9c55-4d9e-8a3e-5b8cfa2c7d10";

/** The item's own read's answer for an id that names no comment of the issue. */
function noSuchComment(): ApiError {
  return new ApiError(404, { code: "NOT_FOUND", error: "no such comment" });
}

/** A read's answer that the server is down, which the reader can retry. */
function serverDown(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "the server is down" });
}

// A node the tree does not hold falls back to the address's own page, never to the page's body,
// once every read the tree is built from has answered: for an id no item of the issue holds, the
// old page's landing reads the item and finds none (`missing`), and the page says so where the
// outline would be, with the focus on that line.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The class search of #4205's 7a922b76, on the class of the tester's names-line finding: the
// item's failed line left the page as a document added to the issue had its blocks read, which
// holds the tree's reads out again (`readsHeld`), and came back once that read answered, saying
// its failure again and taking the focus again. The following keeps the landing it settled on
// while the reads are out again: the line stays drawn, with the focus on it and the same alert.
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

    // The issue's read answers with its spec, whose blocks are then read, and are out; no
    // decisions document stands beside it, a decision being a block of the spec.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// A turn of a thread the history holds is no node of the outline, on purpose (`agents-only.ts`):
// its address is no missing item. It lands on the turn's nearest drawn ancestor - the issue here,
// which is no row, so the outline's tab stop - and says at that row that the thread is in the
// history. The item is not read as the old page reads one: it is named as a kind of its own.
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
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The class search of #4205's 6586a4be, on the class of the landing's line held while a document
// is read: the landing on the nearest drawn ancestor of a turn of a thread the history holds
// (`agents-only.ts`) was dropped while a document added to the issue had its blocks read, which
// holds the tree's reads out again (`readsHeld`), since its following settles on no landing of
// the old page's. The tree was drawn with no address to land on, and once the reads answered the
// landing's key came back as a new landing's would: a zoom the reader had made after the landing
// was left, as a following leaves a zoom its node is outside of. The landing stays while the
// reads are out, so the reader's zoom stands, with the focus where they put it.
//
// The ancestor is the issue, the outline's tab stop, as it is for every agents-only turn the
// server stores (`agents-only.ts`'s `historyIds`). A comment thread is agents-only only where
// no turn of it is under a question (`underQuestion`), none is a person's and its head is tied to
// no text, and the tree draws
// an ask only where it is a question (`tree-drafts.ts`'s `addAsks`): no agents-only comment hangs
// under a drawn ask, and the walk up from one (`address-target.ts`'s `agentsOnlyAncestor`) meets
// turns of its own thread, then an approval request, which is no node, or nothing, and ends at
// the issue. A message thread is agents-only only where the Legion daemon wrote its root, and
// then every message of it is, and the server lists each root - `in_reply_to` null - with every
// message transitively replying to it (`api/messages.go`'s `listIssueRootMessagesQuery` and
// `hydrateMessageThreads`): a message answering a drawn message is a turn of that message's
// thread, which the daemon did not begin.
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

    // The issue's read answers with its spec, whose blocks are then read, and are out; no
    // decisions document stands beside it, a decision being a block of the spec.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// The fallback's line took the focus the moment it drew, whatever the reader had done since they
// followed the address: a reader who put the focus on a control and pressed a key there while the
// item's read was still out lost it to the line. The line takes the focus only while the reader
// has not acted since the address was followed - as the landing on a row takes none after such an
// act - or in place of whatever held the focus in the body's box, a row of the outline or a line,
// and the same address followed again, with no act since, gives it the focus again.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// After the reader acted, the fallback's line took the focus wherever nothing held it, so a
// reader who left the focus on the page's body - their own nowhere - lost it to the line drawn
// after, where the address's row drawn after the same act takes none: a press on blank space,
// and Tab from a row of the outline, the page's last tab stop, which a browser run measured on
// a missing comment's address (the line took the focus in all 7 of 7 tries where Tab left it on
// the body). The line takes the focus after an act only where the focus was on the body's box as
// what it replaces left the page, and the focus leaving that box - from the row the page opened
// on, by Tab or a press elsewhere - clears that mark.
test("an item's failure drawn after the reader left the focus on the page's body leaves it there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment");
  const outside = controlOutside();
  // Something outside the outline that takes no focus.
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
      // Drawn after the control and the words, so the outline is the page's last tab stop.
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

/** Moves the focus by a key from the row the page opens on, `head-a`, to the next row of the
 *  outline drawn in `container`: an act of the reader's, which leaves the focus on the outline. */
async function moveOnFromFirstRow(user: UserEvent, container: HTMLElement): Promise<void> {
  await waitFor(() => expect(focusedRow(container)).toBe("head-a"));
  await user.keyboard("j");
  await waitFor(() => expect(focusedRow(container)).not.toBe("head-a"));
  expect(focusedRow(container), "j left the focus on no row").toBeDefined();
}

// A reader who moved to a row of the outline by a key while the item's read was out loses the
// focus with the outline as the line replaces it. That loss is no act of the reader's - the item's
// read answering took the outline away - so the focus stays on the page's body, as on every page
// of Dispatch; after an act a line takes it only for a loss the reader's own Retry caused.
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
    await waitForRows(document.body);
    expect(body.view.queryByRole("tree"), "the outline stayed beside the line").toBeNull();
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no comment, drawn in place of the outline the reader had moved in, took the focus off the page's body"
    ).toBe(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The reader moves to a row of the outline while the item's read is out, and a read takes that
// row away while the outline stays - another session deleted the comments - so the focus falls to
// the page's body, a loss no act of the reader's caused. A line that took any focus on the body
// after the reader acted, wherever the focus had been on the body's box, would take it off the
// body once the item's read answered and the line that names no comment was drawn. The read here
// drops every comment, not the reader's alone, so no row is left for the focus to move to: a
// focused row a render drops gives the focus to the nearest row still drawn where the reader's
// own act dropped it (`IssueTree`).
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
    await waitForRows(document.body);
    await nextFrame();
    expect(
      document.activeElement,
      "the line that names no comment, drawn after a read took away the row the reader had moved to, took the focus off the page's body"
    ).toBe(document.body);
    body.view.unmount();
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// A line took the focus after the reader acted wherever the focus had been on the body's box, a
// mark a focusout leaving the box clears: the page took out the row the reader had moved to while
// the outline stayed drawn, so the focus fell to the page's body with the mark still set, and no
// focusout left the box when the reader then pressed a control outside it. The line drawn later
// took the focus from that control. After an act the line takes the focus only while nothing else
// holds it as it is drawn. The read here drops every comment, not the reader's alone, so no row is
// left for the focus to move to: a focused row a render drops gives the focus to the nearest row
// still drawn (`IssueTree`), and only where none is left does the focus fall to the page's body,
// with the mark still set.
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
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The line saying the outline holds no row of the block a `#b-` address names is drawn once the
// last of the tree's reads answers, which can be after a read that answered first drew the rows
// and the reader moved to one of them by keys: the page places no focus of its own until every
// read has answered, so they entered the outline with Tab. No act of the reader's takes the
// outline away as the line is drawn in its place, so the focus stays on the page's body. Here the
// messages' read is the last to answer.
test("the line that names no row of a block, drawn in place of the outline after the reader moved to a row, leaves the focus on the body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const answer = Promise.withResolvers<never[]>();
  const messages = spyOn(api, "listIssueMessages").mockReturnValue(answer.promise as never);
  try {
    const { view } = renderAddressedBody(
      `/issues/${KEY}#b-no-such-block`,
      TWO_THREADS,
      BodySlot,
      undefined,
      [["issue-messages", KEY]]
    );
    await waitFor(() => expect(messages).toHaveBeenCalled());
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
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => messages.mockRestore()
    );
  }
});

// The mark was read by React's `onFocus` and `onBlur` on the body's box, which hear only what React
// draws inside the box: the document a row is being edited in is drawn there by a React portal
// whose React parent is beside the box (`document-stage.tsx`), so the focus leaving it for a
// control outside the box left the mark set, and the line drawn later took the focus from that
// control. The box's own listeners hear every focus inside its DOM, whatever draws it. A stage the
// case moves into the box stands for the row's, with a control a portal draws in it.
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

// happy-dom fires nothing at a focused element it takes out of the page, where Chromium fires blur
// and focusout, their relatedTarget null, while the element is still connected (measured in
// Chromium 156). The case fires them as Chromium does, at the focused Retry as React takes the
// failure out to draw, in its place, the line its read answered with. The line takes the focus:
// the reader's own Retry took it off the page, and a focusout says nothing of where the reader
// moved, which only a focus coming into something outside the body's box, or a press there, does.
test("a line drawn in place of the failure whose Retry the reader pressed takes the focus though taking out the focused Retry fires focusout, as Chromium does", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const read = spyOn(api, "getComment").mockRejectedValueOnce(serverDown());
  const removeChild = Node.prototype.removeChild;
  // The focusouts fired at a focused element as it was taken out of the page.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The fallback's Retry was today's page's, which reads nothing of the read it asks again: it drew
// no busy state while the read ran, and a second failure left the first alert standing, so a
// screen reader said nothing. It is the new page's failed read's line (`FailedReadLine`): busy
// while the read runs again and never disabled, and each failure draws its alert afresh.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

/** An open question of the issue whose turn is the reader's, alice's, as the asks' read answers
 *  it: the tree draws it under the issue, and the page opens on it. */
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

/** The ids of the rows the outline in `container` draws, in its order. */
function drawnRowIds(container: HTMLElement): (string | undefined)[] {
  return [...container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
    (row) => row.dataset.nodeId
  );
}

/** What a wait below says once it gives up: its own assertion's words, the counts and ids they
 *  name, and not the whole page, which `waitFor` adds by default. */
const OWN_WORDS = { onTimeout: (error: Error) => error };

/** The failed reads' lines the page in `container` draws, once there are `count` of them, where
 *  the first stands to the tree - before it, and outside it - and the first's Retry. */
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

/** Waits until the page in `container` draws no failed read's line, once the `read` read that
 *  failed has answered. */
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

/** Waits until the focus in `container` is on the tree's tab-stop row (`TAB_STOP_ROW`), where the
 *  focus the `read` read's Retry held goes as its line leaves. */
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

// A names read that failed was silent: what the tree said of it (`IssueTreeView.namesFailure`)
// was read by nothing, so every chip kept its raw address, or names from before, with no word.
// Its line is drawn over the tree, the rows still drawn under it and the page opened on its first
// row as ever (the names place no row); its Retry asks the names read again, and its answer takes
// the line away.
test("a failed names read draws its line over the tree with every row drawn, and its Retry reads the names again", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  names.mockRejectedValueOnce(serverDown());
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([] as never);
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
    // The rows arrive across tasks (`row-paint.ts`): a row not drawn yet was taken by nothing.
    await waitForRows(container);
    const drawn = drawnRowIds(container);
    expect(drawn, "the failed names read took rows off the outline").toEqual(
      expect.arrayContaining(["head-a", "head-b"])
    );

    await user.click(retry);
    await failedLinesGone(container, "names");
    expect(names.mock.calls.length, "the Retry did not ask the names again").toBe(2);
    expect(messages.mock.calls.length, "the names' Retry asked another read again").toBe(0);
    expect(drawnRowIds(container), "the rows changed once the names answered").toEqual(drawn);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => messages.mockRestore()
    );
  }
});

// A names line that stands again for a failure it already counted has said it, and is drawn
// without speaking. The names read of the tree's set is refused; a comment goes, the names read of
// the smaller set answers, and the line leaves. The comment comes back: the names read is back on
// the first set, which holds no answer and the refusal the line counted, and runs again, so the
// line stands again, its words and its Retry drawn with no live role.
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
    try {
      try {
        cleanup();
      } finally {
        await act(async () => out.resolve({ targets: [] } as never));
      }
    } finally {
      names.mockRestore();
    }
  }
});

// A failed read of the outline's own was silent too: with the asks' read failed the reads settled,
// no question's node was built, and the page opened on the first row as if nothing waited on the
// reader, with nothing said. The read's line is drawn over the tree, the rows the other reads hold
// still drawn, and the page opens on its Retry, which asks that read alone again: once it
// answers, the line goes, the question's row is drawn, and the focus the Retry held goes to the
// tree's tab-stop row, as the stage gives it back for a view's line (`FailedLineLeaves`).
test("a failed asks read draws its line over the tree and opens the page on its Retry, which draws the question", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  asks.mockRejectedValueOnce(serverDown());
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([] as never);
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
    // The rows arrive across tasks (`row-paint.ts`): a row not drawn yet was taken by nothing.
    await waitForRows(container);
    expect(drawnRowIds(container), "the failed asks read took the comments' rows away").toEqual(
      expect.arrayContaining(["head-a", "head-b"])
    );
    const onRetry = () =>
      expect(
        document.activeElement === retry,
        `the page's first focus is on ${focusedRow(container) ?? "no row"} and not on the asks' Retry`
      ).toBe(true);
    await waitFor(onRetry, OWN_WORDS);
    // The opening places its focus once: no frame after moves it to a row.
    await framesPass();
    onRetry();

    await user.click(retry);
    await failedLinesGone(container, "asks");
    expect(asks.mock.calls.length, "the Retry did not ask the asks again").toBe(2);
    expect(messages.mock.calls.length, "the asks' Retry asked another read again").toBe(0);
    expect(rowsFor(container, WAITING_QUESTION.id).length, "the question drew no row").toBe(1);
    await focusOnTabStopRow(container, "asks");
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => messages.mockRestore(),
      () => names.mockRestore()
    );
  }
});

/** Draws the stage under the view `preset`, whose body is `[data-<preset>-body]`, with the names
 *  read refused once, and reads the outline's names line there: in the outline's words, over the
 *  view's tree, and gone once its Retry has read the names again. `view` names the view in a
 *  failure. */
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
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
}

// The Verification view drew its rows from the page's names and said nothing when their read
// failed: every reference in a row and a parent line stayed its raw address, and every "Also
// under" line went, with no word of why and no Retry. It draws the outline's names line over the
// view, after its own reads' lines, and its Retry reads the names again.
test("under the Verification view, a failed names read draws the outline's names line over the view, and its Retry reads the names again", async () => {
  await namesLineOverView("verification", "Verification view");
  await waitForRows(document.body);
});

// The Plan view, the same: its bars, chips and steps wait on the page's names, and said nothing
// when their read failed.
test("under the Plan view, a failed names read draws the outline's names line over the view, and its Retry reads the names again", async () => {
  await namesLineOverView("plan", "Plan view");
  await waitForRows(document.body);
});

/** Where the focus is in `container`: the id of the row that holds it, a failed read's Retry
 *  named by what its line says (`onRetryOf`), or no row. */
function focusPlace(container: HTMLElement): string {
  const line = document.activeElement?.closest("[data-failed-read]");
  if (line != null) return onRetryOf(line.querySelector('[role="alert"]')?.textContent ?? "");
  return focusedRow(container) ?? "no row";
}

/** What `focusPlace` says where the focus is on the Retry of the line that says `message`. */
function onRetryOf(message: string): string {
  return `the Retry of the line "${message}"`;
}

// A failed read's line went the moment its Retry was pressed: TanStack sets a read that holds no
// answer back to pending as it reads again, and the line was drawn only while its read was in
// error. The focus the Retry held went to the tree's tab-stop row while the read was still out,
// and the line a second failure drew took none. The line stays while its read is out, busy, its
// Retry holding the focus; a second failure leaves it where it was and says itself again; and once
// the read answers, the line goes and the focus goes to the tree's tab-stop row.
test("a failed read's line stays drawn, busy, with the focus on its Retry while its read is out again, and goes once the read answers", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  asks.mockRejectedValueOnce(serverDown());
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([] as never);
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
    // The opening places its focus once.
    await framesPass();
    // The line, its Retry and the focus, as they stand while the `run` Retry's read, the asks'
    // read `reads` times in all, is out.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => messages.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// A read whose refresh failed while it holds its answer reads `error`, and the outline drew that
// read's line over rows that were all drawn; a page opened over the same reads after that counted
// them settled at once, the line drawn, and opened on its Retry rather than on the question that
// waits on the reader. A read that holds its answer is not failed, whatever its refresh did: it
// draws no line, and the page opens on the question.
test("a read whose refresh failed while it holds its answer draws no line, and a page opened after that opens on the question", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([WAITING_QUESTION] as never);
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([] as never);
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
    // The opening places its focus once.
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      WAITING_QUESTION.id
    );
    expect(
      container.querySelectorAll("[data-failed-read]").length,
      "the page opened after the asks' refresh failed drew a line, though the read holds its answer"
    ).toBe(0);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => messages.mockRestore(),
      () => names.mockRestore()
    );
  }
});

/** The failed read's line in `container` that says `message`. */
function failedLineSaying(container: HTMLElement, message: string): HTMLElement {
  const line = [...container.querySelectorAll<HTMLElement>("[data-failed-read]")].find(
    (each) => each.querySelector('[role="alert"]')?.textContent === message
  );
  if (line === undefined) throw new Error(`the page drew no line that says "${message}"`);
  return line;
}

// A failed read took the page's opening whatever waited on the reader: with the results' read
// failed and the asks' read answered, the page opened on the results' Retry, and the question that
// waits on the reader, drawn and known, was left for the reader to find. The question keeps the
// opening whatever reads failed, and the results' line is drawn over the tree all the same.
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
    // The opening places its focus once: no frame after moves it to the results' Retry.
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      WAITING_QUESTION.id
    );
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => names.mockRestore(),
      () => results.mockRestore()
    );
  }
});

// With the asks' read failed and no question drawn that waits on the reader - the issue's own read
// holds no open ask here - the asks' Retry takes the opening, since a question the issue's read
// does not hold comes from the asks alone, even where a read whose line is drawn above the asks'
// failed too: the page opened on the first failed line's Retry, the results', whose answer brings
// no question.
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
    // The opening places its focus once.
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      onRetryOf(STATE_LINES.asks_unreadable)
    );
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => names.mockRestore(),
      () => results.mockRestore()
    );
  }
});

// The questions come from the issue's own read as well as from the asks': its open asks
// (`open_asks`). The opening's comments said none could be known while the asks' read stood
// failed, but a question that waits on the reader which the issue's read holds is drawn all the
// same: the page opens on it, and not on the asks' Retry, whose line is drawn over the tree.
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
    // The opening places its focus once: no frame after moves it to the asks' Retry.
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      WAITING_QUESTION.id
    );
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// The asks' and the results' reads failed as the reads settled, with no question drawn, so the
// page was to open on the asks' Retry; the asks' read answers before that Retry's frame, with a
// question that waits on the reader, and takes its line away. The opening was handed on to the
// Retry of the line still drawn, the results', over the question now drawn: it is handed on by
// the rule the reads settled by, and opens on the question.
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

    // An event's refresh of the asks, which answers with the question before that frame.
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
    // The frames asked for by then, and any those ask for in turn.
    await frames.run();
    await frames.run();
    expect(
      focusPlace(container),
      "the asks' line that left before its frame handed the opening on elsewhere than to the question that waits"
    ).toBe(WAITING_QUESTION.id);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => frames.restore(),
      () => asks.mockRestore(),
      () => names.mockRestore(),
      () => results.mockRestore()
    );
  }
});

// Where no question waits on the reader, a failed read the rows come from still takes the
// opening: the question that waits may be what it failed to bring. The comments' read failed here,
// and the one question drawn waits on somebody else, so the page opens on the comments' Retry and
// not on that question's row, the outline's first.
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
    // The opening places its focus once.
    await framesPass();
    expect(focusPlace(container), "a frame after the opening moved its focus").toBe(
      onRetryOf(STATE_LINES.comments_unreadable)
    );
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => asks.mockRestore(),
      () => comments.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// A failed names read's line left the page while another failed read ran again - its Retry,
// window focus or an event's refresh - since TanStack puts a read that holds no answer back in
// `pending` as it runs, and the names read, held back until every read has answered, was moved
// to a set of none, which stands failed no more. The focus its Retry held went with the line, and
// its alert was said again once the line came back. The names read keeps its set while the other
// read runs: its line stays drawn, as it was, with the focus on its Retry.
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

    // An event's refresh of the asks, which runs their read again and leaves it out.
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
    try {
      try {
        cleanup();
      } finally {
        await act(async () => out.resolve([] as never));
      }
    } finally {
      cleanUpInOrder(
        () => asks.mockRestore(),
        () => names.mockRestore()
      );
    }
  }
});

// The tester's finding at #4205's 46dab3c7, on the class of review 5989897443's names-line
// finding: the names line stays while the failed asks read runs again, but once that read
// answers, its answer cites an address the tree did not hold, so the names are read under a new
// set of addresses, and while that read is out the names stand failed no more: the line left the
// page with the focus its Retry held, which went to a row, and came back saying its failure again
// once the new read failed. Measured on a preview of the redesign issue at 1440 by 900: the line
// gone from 1.7 s to 2.8 s after the asks' Retry, the focus on a row. The names have not answered
// at any point, so the line stays drawn, with the focus on its Retry and the same alert.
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

    // The asks read runs again and answers with a question whose words cite an address the tree
    // did not hold; the names read under the new set of addresses is then out.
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
    try {
      try {
        cleanup();
      } finally {
        await act(async () => namesOut.resolve({ targets: [] } as never));
      }
    } finally {
      cleanUpInOrder(
        () => asks.mockRestore(),
        () => names.mockRestore()
      );
    }
  }
});

// The same for the one more names read, which names what a typed block's words cite that the
// batched read was not given (`useIssueTree`): its set changes when the batched read answers the
// block's new words, here after a comment arrives. While its read of the set before stood failed,
// the read under the new set stands failed too, with the failures counted so far, and busy: the
// names have not answered at any point, so the line stays drawn, with the focus on its Retry and
// the same alert.
test("a failed one more names read's line stays drawn, with the focus on its Retry, while it is read under the addresses a step's new words cite", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  const added = "dispatch://CORE-8";
  let words = `Hang the lanterns as ${cited} asks.`;
  // The one more read fails until this is set, and then stays out until the case ends.
  let more: Promise<never> | undefined;
  const moreOut = Promise.withResolvers<never>();
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    // The batched read names the step, with its words; the one more read names only what those
    // words cite.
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

    // The step's words come to cite one issue more, which the batched read of a tree that grew
    // by a comment answers; the one more read, of both issues, is then out.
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
    try {
      try {
        cleanup();
      } finally {
        await act(async () => moreOut.resolve({ targets: [] } as never));
      }
    } finally {
      cleanUpInOrder(
        () => blocks.mockRestore(),
        () => names.mockRestore()
      );
    }
  }
});

/** What the batched names read answers for the spec's step (`SPEC_BLOCK`): the step, with
 *  `words` as its words. */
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

// The class search of #4205's 2fffbc34, on the class of the tester's names-line finding: the one
// more read stood failed, and a comment then cited the address it failed on, which brought that
// address into the batched read's set. Nothing was left for the one more read to name, so it
// stood failed no more, and the batched read under its new set had failed no time of its own:
// the line left the page with the focus its Retry held, though no read had named that address.
// The names have not answered at any point, so the line stays drawn while the batched read is
// out, with the focus on its Retry and the same alert.
test("a failed one more names read's line stays drawn, with the focus on its Retry, while the batched read is out under the address a comment brought it", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  const batchedOut = Promise.withResolvers<never>();
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    // The one more read names what the step's words cite, and fails; the batched read of a set
    // that holds the cited issue stays out until the case ends.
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

    // A comment cites the issue the one more read failed on: the batched read is asked for it
    // and is out, and nothing is left for the one more read to name.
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
    try {
      try {
        cleanup();
      } finally {
        await act(async () => batchedOut.resolve({ targets: [] } as never));
      }
    } finally {
      cleanUpInOrder(
        () => blocks.mockRestore(),
        () => names.mockRestore()
      );
    }
  }
});

// The class search of #4205's 7a922b76, on the same class: the one more read stood failed, and
// a comment citing the address it failed on arrived while another read that holds no answer ran
// again, which shuts the gate the batched read waits on (`useIssueTree`). The one more read was
// measured against the tree's own set of addresses, which held that address from the comment
// on, so nothing was left for it to name, while the batched read kept the set it was given until
// the gate opened: every names read held an answer, and the line left the page with the focus
// its Retry held, though no read had named that address. The one more read names it until the
// batched read is asked for it, so the line stays drawn, with the focus on its Retry and the
// same alert.
test("a failed one more names read's line stays drawn, with the focus on its Retry, while a comment cites its address as the failed asks read runs again", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  const blocks = spyOnSpecBlock("plan_task");
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
    // The batched read names the step, whose words cite an issue; the one more read names that
    // issue, and fails.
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

    // An event's refresh of the asks runs their read again and leaves it out, which shuts the
    // gate; a comment citing the issue the one more read failed on arrives meanwhile.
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
    try {
      try {
        cleanup();
      } finally {
        await act(async () => asksOut.resolve([] as never));
      }
    } finally {
      cleanUpInOrder(
        () => asks.mockRestore(),
        () => blocks.mockRestore(),
        () => names.mockRestore()
      );
    }
  }
});

// The class search of #4205's 2fffbc34: with both names reads failed - the one more read, and
// the batched read under the set a comment brought - the line's alert was keyed by the sum of
// their own failures, so one of them answering took its failures out of the sum and drew the
// alert again, which says a failure again that came only once. The line stays drawn while the
// other has not answered, with the focus on its Retry and the same alert.
test("a names line both names reads stand failed by keeps its alert and the focus on its Retry as one of them answers", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-7";
  // The batched read fails once this is set, and the one more read fails until that is set.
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

    // A comment arrives, and the batched read of the set it brings fails: both reads stand
    // failed, and the line says the new failure.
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

    // The one more read is read again, as an event on the cited issue reads the names read whose
    // key holds it, and answers; the batched read stands failed.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

/** Every preset that draws a view in the outline's place, read from the stage's own slots
 *  (`VIEW_SLOTS`), so a view added there is a view these cases cover. */
const VIEW_PRESETS: readonly Preset[] = PRESET_ORDER.filter(
  (preset) => VIEW_SLOTS[preset] !== undefined
);

/** The stage at `path` (`renderAddressedBody`), every view a stand-in that draws its preset's
 *  name (`data-stand-in-view`), `preset`'s slot `filled` or not and every other slot as
 *  `SLOT_FILLED` has it: the stage's rule, read apart from what each view's part draws and from
 *  which of them have filled their slots. */
function renderStage(path: string, preset: Preset, filled: boolean, issue?: IssueDetails) {
  const views = Object.fromEntries(
    Object.entries(VIEW_SLOTS).map(([each, slot]) => [
      each,
      slot === undefined ? undefined : () => <div data-stand-in-view={each} />,
    ])
  ) as ViewSlots;
  return renderAddressedBody(
    path,
    TWO_THREADS,
    (props) => <StageSlot {...props} filled={{ ...SLOT_FILLED, [preset]: filled }} views={views} />,
    issue
  );
}

/** The presets of the stand-in views drawn in `container`, in the page's order. */
function standInViews(container: HTMLElement): (string | null)[] {
  return [...container.querySelectorAll("[data-stand-in-view]")].map((view) =>
    view.getAttribute("data-stand-in-view")
  );
}

// `documentItemPath` writes the address of an item of the spec as the Spec view's address with
// the item beside it (`/spec?comment=<id>`), which keeps the view's preset (`issueAddress`). A
// view whose part has not filled its slot draws nothing, so the address drew no outline and landed
// nowhere, with the focus on the page's body. Under every view, while its slot is not filled, an
// address naming a node of the outline beside the view's own draws the body, which lands on the
// node, or says in the outline's place that the issue holds no such item. Each view is a
// stand-in, so the case reads the stage's rule whichever views their parts have filled.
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

// Once a view's part fills its slot, an address naming a node beside the view's own is that
// view's to draw, which lands on the node in its own tree: the stage draws the view and no body in
// its place, though the outline holds the node. The body is found by its own mark
// (`data-issue-body`), not by a tree, since in place of the outline it can draw a line.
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

// The architect's rule for an address of a node: it never leaves the reader on the page's body.
// A `#b-` fragment on the issue's own address naming no block the tree holds, and `/children` on
// an issue with none, landed nowhere and said nothing. Once the reads are held, each draws a
// line in the outline's place that says what the link names is not on this issue's page, with
// the focus on it, as an item the issue holds none of does.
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
      const title = await waitFor(
        () => body.view.getByRole("heading", { name: heading }),
        // The message names what the page drew instead.
        {
          onTimeout: () =>
            new Error(
              `${path} drew no "${heading}" line; ${body.view.queryByRole("tree") === null ? "no" : "an"} outline, with the focus on ${document.activeElement?.tagName}`
            ),
        }
      );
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

// The class search of #4205's 6586a4be: the line `/children` draws on an issue with none left the
// page while a document added to the issue had its blocks read, which holds the tree's reads out
// again (`readsHeld`), though the children come with the issue's own read alone
// (`tree-drafts.ts`'s `addChildren`); it was drawn anew once that read answered, and took the
// focus again. The line stays drawn while the reads are out, with the focus on it.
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

    // The issue's read answers with its spec, whose blocks are then read, and are out; no
    // decisions document stands beside it, a decision being a block of the spec.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => blocks.mockRestore(),
      () => names.mockRestore()
    );
  }
});

// The ids of an ask and a message no item of the issue holds, which their own reads answer for.
const GONE_ASK = "3c0d5a2e-7f41-4b8e-9d26-1e6a4f0b8c55";
const GONE_MESSAGE = "9a4e6c1b-2d73-4f58-b0e9-6c3a1d7f2e84";

// A following decides its fallback once. A comment the address landed on, deleted while the
// reader is on its row - the comments' read answering without it - left the tree, and the whole
// outline was replaced by the line that names no comment, the focus falling to the page's body.
// A following whose tree has held the address's node draws no fallback for the rest of it: the
// outline stays, and nothing reads the comment as the old page's landing would.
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
    // Long enough for a read of the comment to have answered.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// A read of the comments that answers without the comment whose row holds the focus takes that
// row out of the tree, and the browser drops the focus to the page's body with it. Who caused the
// loss decides where the focus goes, since a place the page chose near the lost row would be the
// page's choice and not the reader's. A read the reader did nothing toward - another session's
// change - leaves the focus on the page's body and scrolls nothing, whatever key or press of
// theirs that draws nothing came before it. A loss the reader caused - a fold or a key of theirs
// that draws the tree otherwise, an address they followed, or a write of theirs that landed -
// hands the focus to the nearest row still drawn, as a key's move gives it - the tab stop and the
// row's body go with it: the row that now stands where the dropped one stood, or the last row
// where the tree now ends before that place. The issue holds three comments, each a thread of
// its own, so each is a row of the tree's top level; `focus` is the key that takes the reader
// from the first row to `dropped`'s, and `then` what the reader does after it, before the read,
// with the page's reads (`client`) at hand.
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

/** Whether the row of `id` is the reader's place in the tree: the tree's one tab stop, its body
 *  drawn as a focused row's is. */
async function expectReadersPlace(container: HTMLElement, id: string): Promise<void> {
  await waitFor(() => {
    const row = rowsFor(container, id)[0];
    expect(row?.tabIndex, `the tree's tab stop is not on ${id}'s row, which holds the focus`).toBe(
      0
    );
    expect(
      row?.querySelector("[data-node-body]"),
      `${id}'s row holds the focus and draws no body`
    ).not.toBeNull();
  });
}

/** A read by another session that drops the focused comment's row, `when` the reader did what
 *  `readerAct` does, if anything, leaves the focus on the page's body and scrolls nothing. */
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
    // A frame a move of the focus asked for comes.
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
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      ...scrolls.map((spy) => () => spy.mockRestore())
    );
  }
}

// A key or a press of the reader's that draws nothing - Shift, or a touch that only goes down, as
// a scroll's does on a phone - takes no row out, so the read after it is still another session's.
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
    await waitForRows(document.body);
  }
);

// The app holds one store of writes (`write-store.ts`), and a write of the reader's that draws
// nothing of this tree lands in it too: here a pin of another issue, which writes the reader's
// state of that issue alone. A read by another session that then drops the focused row is still
// none of the reader's doing, so the focus stays on the page's body and nothing scrolls.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => states.mockRestore(),
      () => pinned.mockRestore()
    );
  }
});

// The press is the reader's own act on the tree: the fold control keeps the focus where it was
// (`button[data-node-bullet]` prevents its `mousedown`'s default), on the reply, and the fold
// takes the reply's row out with it. Each thread is drawn folded, nothing under it open or
// unanswered, so the reader opens the last thread with Right first.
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

// The cycle key pressed in its last state, which draws every branch, goes back to its first,
// which draws the reader's own folds: the reply that holds the focus, the tree's last row, is
// folded away under its comment by a key of the reader's, and the last row now drawn takes the
// focus. The browser row of the same half is `issue-page-l.e2e.ts`'s last.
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

// An address the reader follows is theirs too: here the words filter turned off, its `?q=` left
// out as `t c` and Back leave it out, and the reply it matched, which it drew under its thread
// with every branch open, is folded away under that thread as the frontier draws the tree again.
// The tree the rows come from is another one, as after a read, but at a new address, so the row
// now in the reply's place takes the focus.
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

// A write of the reader's from the line at the foot lands on its row - here the line's landing
// on a comment they edited (`to: "self"`) - and the read the write starts answers later, past
// other reads that draw the tree again: a filter by words that the comment's new words no longer
// match drops its row then. The drop is the reader's, though no key or press of theirs came
// since the tree was last drawn, so the row now in its place takes the focus.
test("a read that drops the focused row a write of the reader's landed on hands the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const comment = (id: string, text: string) =>
    node({ author: { id: "alice", kind: "user" }, id, text, type: "comment" });
  const first = comment("comment-1", "The first words.");
  const edited = comment("comment-2", "The words the reader edits.");
  const last = comment("comment-3", "The last words.");
  const tree = renderPageTree(issueOf([first, edited, last]));
  const { container } = tree.view;
  await waitFor(() => expect(focusedRow(container)).toBe("comment-1"));
  // The reader's last act before the write's landing: the Save of their edit.
  await user.keyboard("{Shift}");

  await tree.land("comment-2", "self");
  await waitFor(() => expect(focusedRow(container)).toBe("comment-2"));
  // Another read draws the tree again before the write's own answers.
  await act(async () => tree.redraw(issueOf([first, edited, last])));
  await act(async () => tree.redraw(issueOf([first, last])));
  expect(rowsFor(container, "comment-2"), "the read did not drop the edited comment").toEqual([]);
  expect(
    focusedRow(container),
    "a read that dropped the row a write of the reader's landed on left the focus on no row of the tree, or not on the next row"
  ).toBe("comment-3");
  await waitForRows(document.body);
});

// A write of the reader's that lands is theirs whatever read draws it: Keep on a decision that
// waits for their review, under an answered question that the frontier alone unfolded for it,
// settles the decision, and the question's branch folds shut over the decision's row as the
// decisions' read draws it kept. The tree the rows come from is another one, as after any read,
// but Keep noted the decision's node as its write landed (`own-act.ts`), so the question's row,
// now in the decision's place, takes the focus. The note holds until a read draws that node
// otherwise. The first row has no read between the Keep and the decisions' read. In the second,
// a read by another session lands between them - a reply someone else wrote under the decision -
// and draws the decision as it was, what it holds aside: the focus stays on the decision's row,
// the note is kept, and the decisions' read that then folds the question's branch over the
// decision is still the Keep's.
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
        // Another session's read draws the tree again first, the decision as it was.
        await act(async () => view.reread(issue(true, [reply])));
        expect(
          focusedRow(view.container),
          "another session's read that drew the decision as it was took the focus off its row"
        ).toBe("spec#b-d1");
      }
      // The decisions' read draws the decision kept.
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

// A read that drops the row being edited, with no act of the reader's since the tree was last
// drawn - a version a collaborator wrote - takes the editor's focus out with it, which the
// browser drops to the page's body, and the focus stays there, as for any row. The editing ends
// with it, as Escape ends it: the page draws the document's editor nowhere, and the panel holds
// the facts of no row. Left on, the editing waited for a row no read draws, and the tree held
// every row the focus came to as the edited one: a Tab out of the tree kept that row's body and
// its facts in Details.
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
  // The frame the editing's end asks for comes.
  await nextFrame();
  expect(
    document.activeElement === document.body,
    "a read that dropped the row being edited, with no act of the reader's since, took the focus off the page's body"
  ).toBe(true);
  expect(
    view.focusedNode(),
    "the panel still holds the facts of the row the read dropped"
  ).toBeUndefined();

  // The reader comes back to the tree with Tab, at its tab stop, and leaves it with Tab again.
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
  await waitForRows(document.body);
});

// The editing ends wherever the focus is once a read no longer draws the row being edited: in
// Details too, where a press leaves the editing on, and the tree, drawn again with the focus
// there, notes no row as holding it. The frame the editing's end asks for, to give the row the
// focus back, finds no row, and the focus stays in Details. Left on, the page held the document's
// editor for a row no read draws.
test("a read that drops the row being edited ends the editing with the focus in Details, and leaves the focus there", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { view } = await caretInStatement(user);
  const card = cardInDetails();

  await user.click(card);
  // The press is over a task after its click.
  await waitInAct(0);
  expect(view.edited.at(-1), "a press in Details ended the editing").toBe("artifact-spec");
  await dropStatement(view);
  await waitFor(() =>
    expect(
      view.edited.at(-1),
      "the editing of the row the read dropped went on with the focus in Details"
    ).toBeUndefined()
  );
  // The frame the editing's end asks for comes.
  await nextFrame();
  expect(document.activeElement === card, "the focus left Details").toBe(true);
  await waitForRows(document.body);
});

/** Draws the tree `caretInStatement` drew again as two reads do: one with a comment arrived after
 *  the statement, then one without the statement, the row being edited. Checks the statement's
 *  row is gone. */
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

/** Enter on the statement's row with the document's own editor drawing `blocks` (`LiveEditor`),
 *  once the caret is in the statement: answers the tree, the editor's editable and view, and the
 *  room. A `room` that already holds the document is drawn as it holds it, and `blocks` go
 *  unread. */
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

/** The tree `enterStatement` drew, as a read answers it once a comment has arrived after the
 *  statement: the statement drawn with `words`, and with `tree`, the server's reading of them,
 *  where it is given; or no statement at all where `words` is undefined, as a read that drops
 *  its row draws it. */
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

/** The words of `room`'s block at `path`, the statement's by default, edited by a collaborator:
 *  `length` of them from `from` typed over with `words`, which y-prosemirror draws in the row's
 *  editor. `path` is the index of each block on the way down to the one edited: `[1]` is the
 *  document's second block, and `[0, 0]` the first block inside its first. */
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

/** Checks that the read that dropped the row being edited, which held the focus, ended the
 *  editing and left the focus on the page's body. `when` names what came before the read. */
async function expectEditingEndedOnBody(
  view: { readonly edited: readonly (string | undefined)[] },
  when: string
): Promise<void> {
  await waitFor(() =>
    expect(view.edited.at(-1), "the editing of the row the read dropped went on").toBeUndefined()
  );
  // The frame the editing's end asks for comes.
  await nextFrame();
  expect(
    document.body,
    `a read that dropped the row being edited ${when} took the focus off the page's body`
  ).toHaveFocus();
}

// The reader's own edit of a row in its editor is collaborative: it never passes through the
// page's store of writes, and comes back as the document's blocks read again. Under a filter by
// words, an edit that takes those words out of the row drops it from the filter's view once that
// read draws the tree. Here the filter's view is the tree the read draws without the statement,
// after another read that drew the statement as it was. The drop is the reader's own doing, so
// the row now in the statement's place takes the focus. A heading's edit is the reader's too:
// Milkdown writes the heading's `id` from its new words in a transaction kept out of the undo
// history before the editor's hold hears of the edit (`holdEditsToBlock`), and a decision's row
// is such a heading.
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
    // The filter's word, `statement`, typed over.
    await select(words, 2, words, 11);
    typeInEditor(editor, "rule");
    expect(blocksOf(editor), "the reader's edit did not go in").toEqual(
      withWords(before, "r1", "A rule of the spec.")
    );

    await dropStatement(view);
    await waitFor(() =>
      expect(view.edited.at(-1), "the editing of the row the read dropped went on").toBeUndefined()
    );
    await waitFor(() =>
      expect(
        focusedRow(view.container),
        "a read that dropped the row the reader's edit took out of their filter left the focus on no row of the tree, or not on the row now in its place"
      ).toBe("comment-3")
    );
    await expectReadersPlace(view.container, "comment-3");
    await waitForRows(view.container);
    expect(focusedRow(view.container)).toBe("comment-3");
    await expectReadersPlace(view.container, "comment-3");
    await waitForRows(document.body);
  }
);

// A save of the reader's lands between two of their keys: the read that draws their first edit,
// the row still in their filter by words, comes before the read that drops the row after their
// second. The first read draws other words than the second edit left, so it keeps the note of
// that edit, and the second read's drop hands the focus to the row now in the statement's place.
test("the reader's two edits, a read of the first between them, then the read that drops the row hand the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  // The first edit keeps the filter's word, `statement`, and the second types over it.
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  // The caret stands before `statement` now, in words the editor drew anew, so the word is
  // selected in the editor's own document.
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
  await waitFor(() =>
    expect(
      focusedRow(view.container),
      "the read that dropped the row after a read of the reader's first edit left the focus on no row of the tree, or not on the row now in its place"
    ).toBe("comment-3")
  );
  await expectReadersPlace(view.container, "comment-3");
  await waitForRows(view.container);
  expect(focusedRow(view.container)).toBe("comment-3");
  await expectReadersPlace(view.container, "comment-3");
  await waitForRows(document.body);
});

// A collaborator's edit of the row being edited reaches its editor from the room, and is no edit
// of the reader's (`holdEditsToBlock`): the read that then drops the row is another session's,
// and the focus stays on the page's body.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

// Milkdown writes a heading's `id` from its words in a transaction of its own, kept out of the
// undo history (`addToHistory: false`), after a change of a heading's words that moves its `id`:
// here a collaborator's edit of the heading above the statement. That transaction is the editor's
// and not the reader's, so it notes nothing (`holdEditsToBlock`), and the read that then drops the
// row being edited is another session's: the focus stays on the page's body.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

// The read that draws the reader's edit spends the edit's note: the edit's own read has come and
// kept the row. Under a filter by words, the reader types one key in the statement, and the read
// that draws that key keeps the row in the filter. A collaborator's edit then takes the filter's
// word out of the statement, and the read that drops the row is another session's, so the focus
// stays on the page's body.
test("a collaborator's edit after the read that drew the reader's own key, then a read that drops the row being edited, leaves the focus on the page's body", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  // One key, at the end of the word before the full stop: the editor holds it as a run of its
  // own, under the reader's authorship mark, which the words the read draws do not hold.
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

  // The filter's word, `statement`, typed over.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

/** Escape in the statement's editor: the editing ends, and the statement's row holds the focus
 *  once the frame after Escape has come. */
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

/** Escape in the statement's editor, then three reads that draw the statement with `words`, which
 *  leave the focus on its row, and another session's read that drops the row: checks the editing
 *  ends with the focus on the page's body. `when` names what came before Escape. */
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

// An edit's note lasts no longer than the read that draws the words the edit left, and Escape
// brings nothing back. Here that read comes while the reader still edits the statement, then
// they press Escape, and three reads that draw the statement as it is come - a comment's, a read
// mark's - before another session's read drops the row the focus is back on: the focus stays on
// the page's body, as with no edit at all.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

// An edit's note ends at the first tree drawn after the reader leaves the row, though no tree has
// drawn the words the edit left. Here a collaborator's letter, saved before the read of the
// reader's edit, is drawn merged with it, so no read draws the reader's words alone. The reader
// presses Escape, three reads that draw the statement as it is come, and then another session's
// read drops the row the focus is back on: the focus stays on the page's body.
test("the reader's edit, a collaborator's drawn with it, Escape and three other reads leave a read that then drops the focused row another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  // A letter at the end of the word before the full stop.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

// An edit's note ends at the first tree drawn after the reader leaves the row, though that tree
// draws other words than the edit left (decision 409): it still reads the note for a drop, and
// the tree after it does not. Here a collaborator's letter, saved before the read of the reader's
// edit, is drawn merged with it, so no read draws the reader's words alone. The reader presses
// Escape, and exactly one read comes, which draws the merged words and drops nothing. Another
// session's read then drops the row the focus is back on, and the focus stays on the page's body.
// A note that ended one tree later would count that drop as the reader's, and hand the focus to
// the row now in the statement's place.
test("the one read after Escape ends the edit's note though it draws a collaborator's edit merged with the reader's, so a read that then drops the focused row is another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  // A letter at the end of the word before the full stop.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

// The one tree drawn after the reader leaves the row still reads the edit's note, as the read of
// their last edit may come just after they leave, so a drop there is theirs. A collaborator's
// change that drops the row in that one tree is counted so too, which decision 409 accepts: the
// focus moves on to the row now in the statement's place, which loses the reader nothing. Here the
// reader types, presses Escape, and the very next read, of a collaborator's edit that takes the
// filter's word out, drops the row.
test("the reader's edit, Escape and the very next read, a collaborator's that drops the focused row, hand the focus to the row now in its place", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, room, view } = await caretInLiveStatement(user);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "new ");
  await escapeToStatement(user, view);

  // The filter's word, `statement`, typed over.
  collaboratorEdits(room, 6, 9, "rule");
  await act(async () => view.reread(statementRead()));
  expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
  await waitFor(() =>
    expect(
      rowsFor(view.container, "comment-3")[0],
      "the read after Escape that dropped the row the reader edited left the focus on no row of the tree, or not on the row now in its place"
    ).toHaveFocus()
  );
  await expectReadersPlace(view.container, "comment-3");
  await waitForRows(view.container);
  expect(focusedRow(view.container)).toBe("comment-3");
  await expectReadersPlace(view.container, "comment-3");
  await waitForRows(document.body);
});

// An edit the reader takes back leaves the words as they were, so no tree ever draws the node
// changed, and the reads after it draw the words the last edit left: the first of them spends
// the edit's note. The reader types X, deletes it and presses Escape, two reads come, and then
// another session's read drops the row: the focus stays on the page's body.
test("the reader's key taken back, Escape and later reads leave a read that then drops the focused row another session's", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const { editable, editor, view } = await caretInLiveStatement(user);
  const before = blocksOf(editor);
  await select(wordsOf(editable, "r1"), 2);
  typeInEditor(editor, "X");
  // The letter deleted, as the editor reads back the browser's Backspace.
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
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  await waitForRows(document.body);
});

// The words the reader's edit left and the words a read draws the statement with are read by one
// rule (`own-act.ts`'s `editWords`), so they compare equal for a statement that holds a link and
// a `dispatch://` reference: the editor holds both as the document stores them, and the read
// carries the server's reading of the statement, both kept, beside its words with both left out.
// The read that draws the reader's edit spends its note, and the read that drops the row after a
// collaborator's edit is another session's.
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

    // The edit keeps the filter's word, `statement`.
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

    // The filter's word typed over, after the reader's `new `.
    collaboratorEdits(room, 6, 9, "rule");
    await act(async () => view.reread(statementRead()));
    expect(rowsFor(view.container, "spec#b-r1"), "the read did not drop the statement").toEqual([]);
    await expectEditingEndedOnBody(
      view,
      "after a collaborator's edit that followed the read of the reader's edit of words beside a link and a reference"
    );
    await waitForRows(view.container);
    await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
  } finally {
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
});

/** Decision `d1`'s text as the spec stores it, its heading reading `title`: a `decision` block
 *  whose heading and words close with an agent's reading of it. */
function storedDecision(title: string): string {
  return `::::decision{#d1}\n### ${title}\n\nKeep the model pure.\n\n:::reading{#g1}\nThe agent reads it as pure.\n:::\n::::\n`;
}

/** Decision `d1`'s text as the decisions read answers it, its heading reading `title`: the
 *  `decision` block rendered alone, with the reading it closes with left out
 *  (`pmdoc.TypedContent`), where the spec stores it with that reading (`storedDecision`). */
function decisionsReadText(title: string): string {
  return `:::decision{#d1}\n### ${title}\n\nKeep the model pure.\n:::\n`;
}

/** The node `spec#b-d1` the page's own builder draws from `reads` of the issue
 *  (`buildIssueTree`), taken out of the tree it built. */
function builtDecision(reads: Omit<IssueTreeReads, "issue">): TreeNode {
  const built = buildIssueTree({ ...reads, issue: issueDetails() }).children.find(
    (child) => child.id === "spec#b-d1"
  );
  if (built?.type !== "decision") throw new Error("the page's builder drew no decision d1");
  return built;
}

/**
 * The reader's edit of decision `d1`'s heading in its row's editor, the document's own, whose
 * block closes with a reading, and then a collaborator's edit that takes the filter's word out.
 * `decided` is the node a read draws the decision as, its heading reading `title`, between two
 * comments. The read that draws the reader's words must spend the edit's note, so the read that
 * then drops the row is another session's and the focus stays on the page's body.
 */
async function editDecisionHeading(decided: (title: string) => TreeNode): Promise<void> {
  setViewport(1440);
  const user = userEvent.setup();
  const room = liveRoom();
  // One list for every drawing of the editor, which the editor is made again for each new one of.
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
  // The issue as a read draws it, the decision's heading reading `title`, or with no decision.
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
  // The editor mints an id for the heading as it draws it, so the caret is in a block of another
  // id than `d1`, inside `d1`.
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

  // The edit keeps the filter's word, `Keep`.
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

  // The filter's word typed over, in the decision's heading.
  collaboratorEdits(room, 0, 4, "Hold", [1, 0]);
  await act(async () => view.reread(read()));
  expect(rowsFor(view.container, "spec#b-d1"), "the read did not drop the decision").toEqual([]);
  await expectEditingEndedOnBody(
    view,
    "after a collaborator's edit that followed the read of the reader's edit"
  );
  await waitForRows(view.container);
  await expectEditingEndedOnBody(view, "after the remaining rows were drawn");
}

// A decision is a `decision` block whose heading, words and the readings it closes with are
// blocks of their own inside it, and its row's editor holds that whole block
// (`holdEditsToBlock`). An edit of the heading is noted with the words of the decision's own
// content, its heading and the words under it, the reading left out (`own-act.ts`'s `editNote`).
// The decisions read sends the decision's reading as that one block, with the reading it closes
// with left out, and the page's builder marks the node it draws so (`tree-drafts.ts`'s
// `addDecisions`, `TreeNode.decisionBlock`). A read draws the decision by the same rule
// (`drawnWords`), and the read that draws the heading's new words spends the edit's note.
// A collaborator's edit of the heading then takes the filter's word out, and the read that drops
// the row is another session's. Noted with the reading's words, the edit was drawn by no read;
// read by its first block that holds words, as a section of the release before is, the decision
// was drawn with its heading's words alone. Either way no read spent the note, and the read that
// dropped the row counted as the reader's.
test("the read that draws the reader's edit of a decision's heading spends the edit's note", async () => {
  await editDecisionHeading((title) => {
    const text = decisionsReadText(title);
    return builtDecision({
      decisions: decisionsRead([{ ...decision, text, text_tree: readingOf(text) }]),
    });
  });
  await waitForRows(document.body);
});

// The same edit where the decisions read has failed: the outline keeps the decision as the block
// index draws it (`tree-drafts.ts`'s `addDocumentBlocks`), with the reference read's reading of
// the block's whole stored text, its reading included. The builder marks that node too, so a read
// draws it by its own content, and the read that draws the heading's new words spends the edit's
// note. Unmarked, it was read by its first block that holds words, its heading, so no read spent
// the note.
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
  await waitForRows(document.body);
});

// A read that takes the row being edited out while a press on another row is held ends the
// editing at once, as such a read does wherever the focus is (above), and not once the press is
// over, as the press would: the editor's box has left the page with its row, so the editing's end
// moves nothing under the pointer. The press lands where the pointer is all the same - its click
// on the row it went down on - and the focus stays where the press put it. Left on until the
// press was over, the page held the document's editor for a row no read draws.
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
  // The press is over a task after its click.
  await waitInAct(0);
  await nextFrame();
  expect(focusedRow(view.container), "the focus left the row the press put it on").toBe(
    "comment-1"
  );
  await waitForRows(document.body);
});

// What a following decided is its own: a following that landed on a comment's row leaves the
// next one, to an item the tree holds none of, to say so, and the line that following drew is
// not drawn for a later one while that one's read is out - each follows its own address.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// Window focus reads a read in error again (`refetchFailedOnFocus`), and a 404 is one: while it
// ran, the landing was pending again and the cache still counted the 404 as a failure, so the
// line that names no comment was swapped for the one that could not load it, and back. While a
// read runs again the following keeps drawing the landing it last settled on.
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
    // The client stops listening for window focus first, so the focus given back reads nothing.
    body.view.unmount();
    focusManager.setFocused(undefined);
    names.mockRestore();
    read.mockRestore();
  }
});

// The failures are counted from the following's start. An item whose read failed, followed again
// after the reader had gone elsewhere, reads again, and while it ran the cache still counted the
// old failure: the line that could not load it was drawn, busy, for a read that then answered.
// A following with no landing settled yet draws nothing in the outline's place while its read is
// out, whatever reads before it failed.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// A link to the same item followed again draws its failed line anew from the failure the read
// had before the following, which reads nothing again. A Retry pressed there runs the read again,
// and its line stays drawn, busy, with the focus on the Retry, though this following has counted
// no failure of its own yet: the following keeps the landing it settled on while its read runs.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The reader's press of Retry is an act, and the line drawn once its read answers replaced the
// line that held the focus, which fell to the page's body: the line that names no comment took
// no focus. A line drawn in place of a line of the fallback that held the focus takes it.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// A Retry pressed on the failed read of an id written short, whose read then answers with the
// several items the id names: the list is drawn in place of the line that held the focus, which
// fell to the page's body with that line, and the list takes it, as the line that names no item
// does. No case held it: a list that took none still passed.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// Census row 8.54 of dispatch://INFRA-1523, and the architect's ruling of 2026-11-21 03:47Z: the
// list of an id's matches stays drawn while its read runs again (`Following.settled`), and what it
// draws then is the refusal the cache holds, which every correction is written into
// (`markCorrectedPost`), never a list kept from before one. A match deleted while the list is
// drawn is drawn deleted, with none of its first line, while a later read is out; and so is one
// deleted while that read is out, which TanStack holds no refusal for: the delete gives the read
// up, writes its mark into the refusal that puts back, and holds it beside the read it asks again.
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
    // The read runs again, as window focus reads a read in error again, and stays out.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => names.mockRestore(),
      () => read.mockRestore()
    );
  }
});

// The landing on an address's row watched for the reader's acts only from the moment the row
// drew, so a row whose read answered late took the focus from a control the reader had moved to
// since they followed the address. Given no focus, it was still brought on screen, which took the
// page away from where the reader had it. A landing whose following saw an act before its row
// drew - a press, a key, a turn of the wheel - does nothing to the page: the row is drawn where it
// stands, the focus and the page where the reader left them. happy-dom lays nothing out, so the
// row is given a box 2,000 px below the window, which the page's one rule (`identity-block.ts`'s
// `bringOnScreen`) scrolls to.
test("a comment's row drawn after the reader acted since following its address moves neither the focus nor the page", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const comments = spyOn(api, "listComments");
  const boxes = htmlBoxes(function (this: HTMLElement) {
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
    cleanUpInOrder(
      () => names.mockRestore(),
      () => comments.mockRestore(),
      () => boxes.mockRestore(),
      ...scrolls.map((scroll) => () => scroll.mockRestore())
    );
  }
});

// An address that opens a document - the document's own address with a `#b-` fragment - names a
// block of that document, which the document is to land on: the outline in the body says nothing
// there of a block it draws no row for, and draws as it stands.
test("a block an address names beside the document it opens draws no line in the outline's place", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const body = renderAddressedBody(
      `${buildIssuePath({ key: KEY, kind: "artifact", slug: "notes" })}#b-no-such-block`,
      TWO_THREADS
    );
    // The comments read answers, and the outline's rows arrive in slices after it.
    await waitFor(() =>
      expect(rowsFor(body.view.container, "head-a"), "the outline drew no row").not.toEqual([])
    );
    await waitForRows(body.view.container);
    await nextFrame();
    await nextFrame();
    expect(
      body.view.queryByRole("heading", { name: "No row for this block" }),
      "the block an address names beside the document it opens drew the line that the outline holds no row of it"
    ).toBeNull();
    expect(rowsFor(body.view.container, "head-a"), "the outline drew no row").not.toEqual([]);
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
});

// The line of an item whose read failed is busy while the read the old page's landing answers
// from runs again, read under that read's own key (`landingReadKey`): the graph read that
// resolves an id written short, and an ask's or a message's own read, as a comment's is above.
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
      name: "a message",
      path: buildIssuePath({ id: GONE_MESSAGE, key: KEY, kind: "message" }),
      read: spyOn(api, "getMessage"),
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

// Under a view whose slot is not filled the stage draws the body only for an address that names
// a node and opens no document (`StageSlot`): the view's own address names no node, and an address
// that keeps the view's preset and opens a document - a block of the spec on the Spec view's own
// address, which the page opens the spec at - is that document's, so each draws the view and no
// body in its place. Which addresses open a document is read as the page reads them
// (`issueAddress`), among a block, `?mark=` and a pinned version beside each view's own address.
test("under a view whose slot is not filled, the view's own address and an address of it that opens a document draw the view, not the body", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const issue = issueDetails();
  const specSlug = primarySpec(issue)?.slug;
  // The addresses read here that open a document, across every view.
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
    await waitForRows(document.body);
  } finally {
    cleanUpInOrder(cleanup, () => names.mockRestore());
  }
});

// The architect's ruling: a block of the spec on the Spec view's own address opens the Spec view
// at that block, never the outline, while the view's slot is not filled. The view is a stand-in,
// so the case reads the stage's rule apart from what the Spec view draws.
// It names the spec on purpose: the one view whose address can open a document (`routeDocument`).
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

test("the outline reads its unread threads before drawing their rows, and each drawn mark uses that answer", async () => {
  setViewport(1440);
  const frames = framesByHand();
  const signedIn = Promise.withResolvers<Awaited<ReturnType<typeof api.whoAmI>>>();
  const unread = Promise.withResolvers<Awaited<ReturnType<typeof api.listMyReplies>>>();
  const who = spyOn(api, "whoAmI").mockReturnValue(signedIn.promise);
  const replies = spyOn(api, "listMyReplies").mockReturnValue(unread.promise);
  try {
    jest.useFakeTimers();
    // A folded thread draws no row of its newest reply (`tree-fold.ts`), so it draws no mark. A
    // question the reader answered is drawn, and its own answer is its newest write, so its row
    // carries the thread's mark (`threadMarks`); a comment with no reply marks nothing.
    const view = renderTree(
      node({
        children: [
          node({
            answer: {
              at: "2026-11-05T01:04:00Z",
              by: { id: "alice", kind: "user" },
              selected: [],
              text: "Behind a flag.",
            },
            author: { id: "bob", kind: "user" },
            id: "ask-1",
            question: true,
            reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
            state: "answered",
            text: "Do we ship it behind a flag?",
            type: "ask",
          }),
          addressedComment("head", "The thread's complete opening words."),
        ],
        id: KEY,
        type: "issue",
      })
    );
    // The sign-in read's answer reaches the tree through the query's promise chain, which runs
    // here without moving the held clock, so no row is drawn yet.
    await act(async () => {
      signedIn.resolve({ kind: "user", login: "alice" } as never);
      await settle();
    });
    expect(view.getByRole("status").textContent).toBe("Drawing rows…");
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    expect(
      replies.mock.calls,
      "the outline left its unread-set request to a row's later drawing task"
    ).toEqual([[{ issue: KEY, limit: 200 }]]);
    await act(async () => {
      unread.resolve({
        as_of: "2026-11-05T02:00:00Z",
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
      await settle();
    });
    await frames.run();
    await waitForRows(view.container);
    expect(
      rowsFor(view.container, "ask-1")[0]?.querySelector("[data-thread-read]")
    ).toHaveAttribute("data-thread-read", "ask-1");
    expect(rowsFor(view.container, "head")[0]?.querySelector("[data-thread-read]")).toBeNull();
    expect(replies.mock.calls.length, "drawing the mark sent another unread-set request").toBe(1);
  } finally {
    cleanUpInOrder(
      cleanup,
      realClock,
      () => frames.restore(),
      () => who.mockRestore(),
      () => replies.mockRestore()
    );
  }
});

test("the outline acknowledges its draw before mounting rows and replaces cancelled work with complete ordered rows", async () => {
  setViewport(1440);
  const frames = framesByHand();
  const obsolete = addressedComment("obsolete", "These words were replaced before the draw.");
  const first = addressedComment("first", "The complete first entry. ".repeat(30).trim());
  const last = addressedComment("last", "The complete final entry. ".repeat(30).trim());
  try {
    const view = renderTree(node({ children: [obsolete], id: KEY, type: "issue" }));
    const acknowledgment = view.getByRole("status");
    expect(acknowledgment.textContent).toBe("Drawing rows…");
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    view.reread(node({ children: [first, last], id: KEY, type: "issue" }));
    await waitForRows(view.container);
    const rows = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
    expect(rows.map((row) => row.dataset.nodeId)).toEqual(["first", "last"]);
    expect(rows[0]?.querySelector("[data-node-words]")?.textContent).toBe(first.text);
    expect(rows[1]?.querySelector("[data-node-words]")?.textContent).toBe(last.text);
    expect(rowsFor(view.container, "obsolete")).toHaveLength(0);
    await frames.run();
    const kept = rowsFor(view.container, "first")[0];
    expect(kept).toHaveFocus();
    view.reread(node({ children: [last, first], id: KEY, type: "issue" }));
    await waitForRows(view.container);
    expect(drawnRowIds(view.container)).toEqual(["last", "first"]);
    expect(rowsFor(view.container, "first")[0]).toBe(kept);
    expect(kept).toHaveFocus();
    expect(view.container.querySelectorAll('[data-node-row][tabindex="0"]')).toHaveLength(1);
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

/** Records a row's body and focused look synchronously at React's DOM insertion, before layout
 *  or passive effects can change them. The wrappers belong to this tree alone and leave the page
 *  with it, as `MultiSelect.test.tsx`'s `dropFocusOnMove` does. */
function rowsAsInserted(tree: HTMLElement) {
  const inserted: { body: boolean; focused: boolean; id: string }[] = [];
  const read = (row: Node) => {
    if (!(row instanceof HTMLElement) || row.dataset.nodeRow === undefined) return;
    inserted.push({
      body: row.querySelector("[data-node-body]") !== null,
      focused: row.querySelector("[data-node-card]")?.className.includes(pageFocusedRow) === true,
      id: row.dataset.nodeId ?? "",
    });
  };
  const { appendChild, insertBefore } = tree;
  tree.appendChild = <T extends Node>(row: T): T => {
    const added = appendChild.call(tree, row) as T;
    read(row);
    return added;
  };
  tree.insertBefore = <T extends Node>(row: T, before: Node | null): T => {
    const added = insertBefore.call(tree, row, before) as T;
    read(row);
    return added;
  };
  return inserted;
}

// An address landing draws its rows outward from the row the address names: that row first,
// then the rows nearest it, one below before one above at the same distance. A load with no
// named row draws them from the top, in their order. The clock is held, and with it the time a
// task draws rows for (`row-paint.ts`), so one task draws every row: no batch comes between
// them to ask for a row of its own, as the tree's tab stop asks for its first row once another
// row holds the stop.
test("an address landing draws the row it names first and the rows nearest it next, and a load with no named row draws from the top", async () => {
  setViewport(1440);
  const entries = ["one", "two", "three", "four", "five"].map((id) =>
    addressedComment(id, `The ${id} entry.`)
  );
  const root = node({ children: entries, id: KEY, type: "issue" });
  const named = entries[3];
  if (named === undefined) throw new Error("the case holds no fourth entry");
  for (const [what, reveal, order] of [
    ["a load with no named row", undefined, ["one", "two", "three", "four", "five"]],
    [
      "an address that names the fourth entry",
      [root, named],
      ["four", "five", "three", "two", "one"],
    ],
  ] as const) {
    const frames = framesByHand();
    try {
      jest.useFakeTimers();
      const view = renderTree(root, reveal === undefined ? {} : { reveal });
      const drawn = rowsAsInserted(view.getByRole("tree"));
      await frames.run();
      await waitForRows(view.container);
      expect(
        drawn.map((row) => row.id),
        `${what} drew its rows in another order`
      ).toEqual([...order]);
    } finally {
      cleanUpInOrder(cleanup, realClock, () => frames.restore());
    }
  }
});

// A read that answers after an address has landed draws rows above the landed row in later
// slices. Each commit reads the landed row's top before its frame and scrolls the page by its
// distance from where the landing left it, so it stays there. happy-dom lays nothing out, so the
// landed row's box is given: 1,000 px down a page of rows 100 px tall, less the page's scroll.
test("rows drawn above the row an address landed on leave that row where it landed", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const landed = addressedComment("landed", "The entry the address names.");
  const root = node({ children: [first, landed], id: KEY, type: "issue" });
  let scrolledTo = 0;
  const boxes = htmlBoxes(function (this: HTMLElement) {
    if (!this.matches('[data-node-row][data-node-id="landed"]')) return new DOMRect();
    const above = [...(this.parentElement?.querySelectorAll("[data-node-row]") ?? [])].indexOf(
      this
    );
    return new DOMRect(0, 1000 + 100 * above - scrolledTo, 800, 100);
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  const frames = framesByHand();
  try {
    const view = renderTree(root, { reveal: [root, landed] });
    const top = () => rowsFor(view.container, "landed")[0]?.getBoundingClientRect().top;
    await waitForRows(view.container);
    await frames.run();
    expect(focusedRow(view.container), "the address did not land on its row").toBe("landed");
    const place = top();
    expect(place, "the landing left its row off the screen").toBeLessThan(window.innerHeight);
    view.reread(
      node({
        children: [
          addressedComment("zero", "An entry that arrived."),
          addressedComment("extra", "Another entry that arrived."),
          first,
          landed,
        ],
        id: KEY,
        type: "issue",
      })
    );
    await waitForRows(view.container);
    expect(rowsFor(view.container, "zero"), "the read drew no row above").toHaveLength(1);
    expect(top(), "the rows drawn above the landed row moved it").toBe(place);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => frames.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore()
    );
  }
});

/** The page `rowsStackedOnThePage` lays the outline's rows out on. */
interface StackedPage {
  readonly restore: () => void;
  readonly scrolled: Mock<typeof window.scrollBy>;
  readonly scrolledTo: () => number;
}

/** The outline's rows laid out on a page, as happy-dom lays nothing out: each row as tall as
 *  `heightOf` says, 100 px where it is not given, stacked in the outline's order from 300 px down
 *  the window, less the page's scroll, which `window.scrollBy` moves as the page's own scroll does
 *  (`readers-place.ts`'s `moveTheScroll`). The pending line follows the rows, 28 px tall, and
 *  `left` sets their shared left edge, 0 unless given. The page's placing port is the window
 *  (`document.documentElement.clientHeight`, which happy-dom lays out as 0). `read`, where given,
 *  is called at each read of a row's box or the port's height. `restore` gives back the boxes,
 *  the scroll and the port. `keepTheReadersRow` reads the `role="tree"` element's box, which spans
 *  the rows' height from 300 px down the window, less the page's scroll. */
function rowsStackedOnThePage({
  heightOf = () => 100,
  left = 0,
  read,
}: {
  readonly heightOf?: (row: HTMLElement) => number;
  readonly left?: number;
  readonly read?: () => void;
} = {}): StackedPage {
  let scrolledTo = 0;
  const boxes = htmlBoxes(function (this: HTMLElement) {
    if (this.getAttribute("role") === "tree") {
      const rows = [...this.querySelectorAll<HTMLElement>("[data-node-row]")];
      const height = rows.reduce((sum, row) => sum + heightOf(row), 0);
      return new DOMRect(left, 300 - scrolledTo, 800, height);
    }
    if (this.firstElementChild?.hasAttribute(ROW_PAINT_PENDING_ATTRIBUTE) === true) {
      const rows = [
        ...(this.parentElement?.querySelectorAll<HTMLElement>("[data-node-row]") ?? []),
      ];
      const top = rows.reduce((sum, row) => sum + heightOf(row), 300);
      return new DOMRect(left, top - scrolledTo, 800, 28);
    }
    if (!this.matches("[data-node-row]")) return new DOMRect();
    read?.();
    const rows = [...(this.parentElement?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])];
    const above = rows.slice(0, rows.indexOf(this));
    const top = above.reduce((sum, row) => sum + heightOf(row), 300);
    return new DOMRect(left, top - scrolledTo, 800, heightOf(this));
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    scrolledTo += y;
  }) as typeof window.scrollBy);
  const root = document.documentElement;
  const port = Object.getOwnPropertyDescriptor(root, "clientHeight");
  Object.defineProperty(root, "clientHeight", {
    configurable: true,
    get: () => {
      read?.();
      return window.innerHeight;
    },
  });
  return {
    restore: () =>
      cleanUpInOrder(
        () => boxes.mockRestore(),
        () => scrolled.mockRestore(),
        () => {
          if (port === undefined) Reflect.deleteProperty(root, "clientHeight");
          else Object.defineProperty(root, "clientHeight", port);
        }
      ),
    scrolled,
    scrolledTo: () => scrolledTo,
  };
}

// Rows a later slice draws above the row the reader is at would move that row down the screen,
// and the page does not leave holding it to the browser's own scroll anchoring: the tree reads
// the row's top before each slice draws and, where no landing holds a row of its own, scrolls the
// page after the slice by the row's distance from that top. The same hold writes nothing where a
// slice draws rows below the reader's row alone: the row stands at the top it was read at, a
// distance of 0. Here the page opens on its first row, with no address, and a read then brings
// two rows above it, or two below it. Nothing else holds that row: no landing ran, the row the
// page opens on places itself nowhere, and the page's keeper keeps no reader still above the
// outline's first row (`readers-place.ts`'s `keepTheReadersPlace`).
for (const [title, where, drawn, written] of [
  [
    "rows a later slice draws above the row the reader is at move the page by their height, so that row stays where the reader saw it",
    "above",
    ["one", "two", "placed"],
    (page: StackedPage) =>
      expect(page.scrolledTo(), "the page moved by other than the two rows' 200 px").toBe(200),
  ],
  [
    "a slice that draws rows only below the row the reader is at writes no scroll",
    "below",
    ["placed", "one", "two"],
    (page: StackedPage) =>
      expect(
        page.scrolled,
        "a slice that drew rows below the reader's row alone scrolled the page"
      ).not.toHaveBeenCalled(),
  ],
] as const) {
  test(title, async () => {
    setViewport(1440);
    const placed = addressedComment("placed", "The entry the page opened on.");
    const brought = ["one", "two"].map((id) =>
      addressedComment(id, `The ${id} entry a read brought.`)
    );
    const page = rowsStackedOnThePage();
    try {
      const view = renderTree(issueOf([placed]));
      const top = () => rowsFor(view.container, "placed")[0]?.getBoundingClientRect().top;
      await waitFor(() => expect(focusedRow(view.container)).toBe("placed"));
      await waitForRows(view.container);
      expect(top(), "the row the page opened on stood elsewhere than its draw put it").toBe(300);
      view.reread(issueOf(where === "above" ? [...brought, placed] : [placed, ...brought]));
      await waitForRows(view.container);
      expect(drawnRowIds(view.container), `the read drew no rows ${where}`).toEqual([...drawn]);
      expect(focusedRow(view.container), "the read moved the focus").toBe("placed");
      expect(top(), `the rows drawn ${where} the reader's row moved it`).toBe(300);
      written(page);
    } finally {
      cleanUpInOrder(cleanup, () => page.restore());
    }
  });
}

// The hold writes nothing while the reader's own scroll may still be moving the page, which a
// script's scroll ends in WebKit (`readers-scroll.ts`'s `theReaderIsScrolling`): the rows a
// slice draws above the reader's row then move it down the screen, and the slice after that
// scroll reads its place again. A turn of the wheel is that scroll, which lasts until frames
// pass with no scroll. The frames are held, so it lasts past the slice, which the queue starts
// once its wait for a frame runs out (`after-components.ts`'s `FRAME_WAIT_MS`).
test("rows a slice draws above the row the reader is at while the reader is scrolling write no scroll", async () => {
  setViewport(1440);
  const placed = addressedComment("placed", "The entry the page opened on.");
  const brought = ["one", "two"].map((id) =>
    addressedComment(id, `The ${id} entry a read brought.`)
  );
  const page = rowsStackedOnThePage();
  let frames: HeldFrames | undefined;
  try {
    const view = renderTree(issueOf([placed]));
    const top = () => rowsFor(view.container, "placed")[0]?.getBoundingClientRect().top;
    await waitFor(() => expect(focusedRow(view.container)).toBe("placed"));
    await waitForRows(view.container);
    expect(top(), "the row the page opened on stood elsewhere than its draw put it").toBe(300);
    frames = framesByHand();
    view.reread(issueOf([...brought, placed]));
    await act(async () => window.dispatchEvent(new Event("wheel")));
    expect(theReaderIsScrolling(), "the wheel began no scroll of the reader's").toBe(true);
    await waitForRows(view.container);
    expect(drawnRowIds(view.container), "the read drew no rows above").toEqual([
      "one",
      "two",
      "placed",
    ]);
    expect(focusedRow(view.container), "the read moved the focus").toBe("placed");
    expect(
      page.scrolled,
      "a slice drawn while the reader was scrolling scrolled the page"
    ).not.toHaveBeenCalled();
    expect(top(), "the reader's row stood elsewhere than the rows drawn above put it").toBe(500);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => frames?.restore(),
      () => page.restore()
    );
  }
});

// The row the reader is at stays where it stands once every slice has drawn, too. A row above
// the reader's that grows once drawn - a picture or the typeface arriving in it - moves theirs
// down the screen where the browser anchors no scroll: the tree scrolls the page by that growth
// in its size observer's callback, which the browser runs before it paints (`readers-row.ts`'s
// `keepTheReadersRow`). It does so for the row a key moved the focus to, whose scroll the
// browser's focus makes and which the reader's keys count as their scroll for frames after it,
// while rows above it grow, and a click on the focused row before the key, which changes no
// size, takes nothing from the key's hold; and it writes
// nothing while the reader's own scroll may still be moving the page, as a turn of the wheel does
// until frames pass with no scroll (the frames are held). happy-dom lays nothing out and observes
// no size: the rows are stacked on the page (`rowsStackedOnThePage`), the first row grows by
// 200 px as a picture arriving in it would, and each size observer still observing is called by
// hand (`sizesByHand`), once in the frame after the paint and once as the row grows. The page
// opens on its first row, and a read then brings two rows above it, which the slices' hold leaves
// where the reader saw it (above).
for (const [title, input, at, scrolledTo, stands] of [
  [
    "a row above the focused row that grows once every slice has drawn moves the page by its growth, so the focused row stays where it was",
    "none",
    "placed",
    400,
    300,
  ],
  [
    "a row above the row a key moved the focus to that grows in the frames after the key moves the page by its growth",
    "key",
    "two",
    400,
    200,
  ],
  [
    "a row above the row a key moved the focus to after a click on the focused row that grows in the frames after the key moves the page by its growth",
    "click",
    "two",
    400,
    200,
  ],
  [
    "a row above the focused row that grows while the reader's wheel is still scrolling writes no scroll",
    "wheel",
    "placed",
    200,
    500,
  ],
] as const) {
  test(title, async () => {
    setViewport(1440);
    const placed = addressedComment("placed", "The entry the page opened on.");
    const brought = ["one", "two"].map((id) =>
      addressedComment(id, `The ${id} entry a read brought.`)
    );
    // The first row's height: 100 px as every other row's, until it grows.
    let first = 100;
    const page = rowsStackedOnThePage({
      heightOf: (row) => (row.dataset.nodeId === "one" ? first : 100),
    });
    const sizes = sizesByHand();
    let frames: HeldFrames | undefined;
    try {
      const view = renderTree(issueOf([placed]));
      const top = (id: string) => rowsFor(view.container, id)[0]?.getBoundingClientRect().top;
      await waitFor(() => expect(focusedRow(view.container)).toBe("placed"));
      await waitForRows(view.container);
      view.reread(issueOf([...brought, placed]));
      // Until the paint has ended, every row drawn.
      await waitForRows(view.container);
      expect(drawnRowIds(view.container), "the read drew no rows above").toEqual([
        "one",
        "two",
        "placed",
      ]);
      expect(top("placed"), "the slices' hold left the reader's row elsewhere").toBe(300);
      // The frame after the paint, whose layout the tree's size observer is told of.
      await sizes.resized();
      if (input !== "none") {
        frames = framesByHand();
        if (input === "key" || input === "click") {
          // A click on the focused row, which changes the size of nothing.
          if (input === "click") {
            await act(async () => rowsFor(view.container, "placed")[0]?.click());
          }
          await pressOnFocus("k");
          expect(focusedRow(view.container), "k did not move the focus up a row").toBe("two");
          // The scroll the key's focus made, which the browser tells in its next frame.
          await act(async () => document.dispatchEvent(new Event("scroll")));
          // The new observation reports the focus's laid-out place before later rows grow.
          await sizes.laidOut();
        } else {
          await act(async () => window.dispatchEvent(new Event("wheel")));
        }
        expect(theReaderIsScrolling(), `the ${input} began no scroll of the reader's`).toBe(true);
      }
      first = 300;
      await sizes.resized();
      expect(
        page.scrolledTo(),
        `the first row's growth moved the page by other than ${scrolledTo - 200} px`
      ).toBe(scrolledTo);
      expect(
        top(at),
        `the ${at} row stood elsewhere than ${stands} px once the first row grew`
      ).toBe(stands);
    } finally {
      cleanUpInOrder(
        cleanup,
        () => frames?.restore(),
        () => sizes.restore(),
        () => page.restore()
      );
    }
  });
}

// The browser's focus scroll can arrive before React moves the focused row's acts. The row
// above then loses 52 px and the new row gains 52 px: its top moves from 350 to 298, but the
// tree's height stays the same and causes no resize. The keeper's initial size report takes the
// laid-out place, so a later growth below it does not restore the old top.
// happy-dom lays nothing out: the boxes stand in for those heights, and a capturing focusin
// listener sends the scroll before the tree's React focus handler commits its new focused row.
test("a focus commit that moves the rows' acts without changing the tree's height resets the kept place before rows below grow", async () => {
  setViewport(1440);
  let offset = 12_272;
  let below = 0;
  const boxes = htmlBoxes(function (this: HTMLElement) {
    if (this.getAttribute("role") === "tree") {
      return new DOMRect(0, 142 - offset, 800, 15_412 + below);
    }
    if (!this.hasAttribute("data-node-row")) return new DOMRect();
    const acts = this.querySelector("[data-row-acts]") === null ? 0 : 52;
    if (this.dataset.nodeId === "above") {
      return new DOMRect(0, 12_370 - offset, 800, 200 + acts);
    }
    if (this.dataset.nodeId === "target") {
      const aboveActs = this.previousElementSibling?.querySelector("[data-row-acts]") ?? null;
      return new DOMRect(0, 12_570 + (aboveActs === null ? 0 : 52) - offset, 800, 436 + acts);
    }
    return new DOMRect(0, 13_058 - offset, 800, 200 + below);
  });
  const sizes = sizesByHand();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
    offset += y;
  }) as typeof window.scrollBy);
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  const clientHeight = Object.getOwnPropertyDescriptor(document.documentElement, "clientHeight");
  const beforeCommit: number[] = [];
  const scrolledBeforeCommit = (event: FocusEvent) => {
    const row = event.target;
    if (!(row instanceof HTMLElement) || row.dataset.nodeId !== "target") return;
    beforeCommit.push(row.getBoundingClientRect().top);
    document.dispatchEvent(new Event("scroll"));
  };
  let frames: HeldFrames | undefined;
  try {
    Object.defineProperty(window, "scrollY", { configurable: true, get: () => offset });
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 900 });
    Object.defineProperty(document.documentElement, "clientHeight", {
      configurable: true,
      value: 900,
    });
    const view = renderTree(
      issueOf([
        addressedComment("above", "The entry the page opened on."),
        addressedComment("target", "The entry the key moves to."),
        addressedComment("below", "The rows below the viewport."),
      ])
    );
    await waitFor(() => expect(focusedRow(view.container)).toBe("above"));
    await waitForRows(view.container);
    const tree = view.getByRole("tree");
    const aboveRow = rowsFor(view.container, "above")[0];
    const targetRow = rowsFor(view.container, "target")[0];
    if (aboveRow === undefined || targetRow === undefined) {
      throw new Error("the rows were not drawn");
    }
    expect(aboveRow.getBoundingClientRect().height).toBe(252);
    expect(targetRow.getBoundingClientRect().height).toBe(436);
    expect(tree.getBoundingClientRect().height).toBe(15_412);
    await sizes.resized(tree);
    frames = framesByHand();
    document.addEventListener("focusin", scrolledBeforeCommit, true);

    await pressOnFocus("j");
    expect(beforeCommit, "the focus scroll did not read the target before the commit").toEqual([
      350,
    ]);
    expect(focusedRow(view.container)).toBe("target");
    expect(aboveRow.getBoundingClientRect().height).toBe(200);
    expect(targetRow.getBoundingClientRect().height).toBe(488);
    expect(targetRow.getBoundingClientRect().top).toBe(298);
    expect(tree.getBoundingClientRect().height, "the focus commit changed the tree's height").toBe(
      15_412
    );

    await sizes.laidOut();
    // Only the rows below grow: the target stays at document Y 12,570 and the tree's top is fixed.
    below = 2000;
    await sizes.resized(tree);
    expect(
      scrolled,
      "a resize below restored the target's stale pre-commit top"
    ).not.toHaveBeenCalled();
    expect(offset).toBe(12_272);
    expect(targetRow.getBoundingClientRect().top).toBe(298);
    expect(tree.getBoundingClientRect().top).toBe(-12_130);
  } finally {
    cleanUpInOrder(
      () => document.removeEventListener("focusin", scrolledBeforeCommit, true),
      cleanup,
      () => frames?.restore(),
      () => sizes.restore(),
      () => boxes.mockRestore(),
      () => scrolled.mockRestore(),
      () => {
        if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
        else Object.defineProperty(window, "scrollY", scrollY);
      },
      () => {
        if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
        else Object.defineProperty(window, "innerHeight", innerHeight);
      },
      () => {
        if (clientHeight === undefined) {
          Reflect.deleteProperty(document.documentElement, "clientHeight");
        } else {
          Object.defineProperty(document.documentElement, "clientHeight", clientHeight);
        }
      }
    );
  }
});

// A focus commit and its native scroll can both read the rows before the layout that moves the
// focused row's acts: the row above still reads as tall as it stood with its acts. The browser's
// next layout resolves it, with no net change in the tree's height. Its initial size report must
// take that real place before a later resize above or below is answered. A delayed scroll at the
// captured offset is still the focus placement; a new reader input or an unrecorded move to a
// different offset is not.
for (const [title, input, kept] of [
  [
    "a delayed native focus scroll keeps the laid-out row in place when rows above grow",
    "none",
    true,
  ],
  [
    "a same-offset scroll notification after the laid-out place keeps the row in place when rows above grow",
    "late",
    true,
  ],
  [
    "a modifier after a native focus scroll keeps the laid-out row in place when rows above grow",
    "shift",
    true,
  ],
  [
    "a wheel after a native focus scroll stands the keeper down before the wheel's first scroll",
    "wheel",
    false,
  ],
  [
    "a wheel before the first native focus-scroll notification keeps priority through layout and growth",
    "early-wheel",
    false,
  ],
  [
    "PageDown after a native focus scroll stands the keeper down before its first scroll",
    "page",
    false,
  ],
  [
    "an unrecorded scroll after a native focus scroll is never pulled back by row growth",
    "scroll",
    false,
  ],
] as const) {
  test(title, async () => {
    setViewport(1440);
    let settled = false;
    let aboveGrowth = 0;
    let belowGrowth = 0;
    const page = rowsStackedOnThePage({
      heightOf: (row) => {
        const acts = row.querySelector("[data-row-acts]") === null ? 0 : 52;
        if (row.dataset.nodeId === "above") {
          return 200 + (settled ? acts : 52) + aboveGrowth;
        }
        return row.dataset.nodeId === "target" ? 436 + acts : 200 + belowGrowth;
      },
    });
    const sizes = sizesByHand();
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
    const beforeCommit: number[] = [];
    const nativeFocusScroll = (event: FocusEvent) => {
      const row = event.target;
      if (!(row instanceof HTMLElement) || row.dataset.nodeId !== "target") return;
      // A native focus scroll changes the offset without the page recording its own move.
      window.scrollBy(0, 202);
      beforeCommit.push(row.getBoundingClientRect().top);
    };
    let frames: HeldFrames | undefined;
    try {
      Object.defineProperty(window, "scrollY", { configurable: true, get: page.scrolledTo });
      Object.defineProperty(window, "innerHeight", { configurable: true, value: 900 });
      const view = renderTree(
        issueOf([
          addressedComment("above", "The first entry, whose acts are 52 px tall."),
          addressedComment("target", "The entry the key moves to."),
          addressedComment("below", "The rows below the reader."),
        ])
      );
      await waitFor(() => expect(focusedRow(view.container)).toBe("above"));
      await waitForRows(view.container);
      await sizes.laidOut();
      const tree = view.getByRole("tree");
      const aboveRow = rowsFor(view.container, "above")[0];
      const targetRow = rowsFor(view.container, "target")[0];
      if (aboveRow === undefined || targetRow === undefined) {
        throw new Error("the rows were not drawn");
      }
      frames = framesByHand();
      document.addEventListener("focusin", nativeFocusScroll, true);
      await pressOnFocus("j");
      expect(beforeCommit).toEqual([350]);
      expect(focusedRow(view.container)).toBe("target");
      expect(aboveRow.querySelector("[data-row-acts]")).toBeNull();
      expect(targetRow.querySelector("[data-row-acts]")).not.toBeNull();
      expect(targetRow.getBoundingClientRect().top).toBe(350);
      expect(page.scrolledTo()).toBe(202);
      // The native notification arrives after the focus commit, before rendering resolves the
      // height the row above lost. Neither the commit nor the notification gives the final
      // geometry.
      if (input === "early-wheel") {
        await act(async () => window.dispatchEvent(new Event("wheel")));
      }
      await act(async () => document.dispatchEvent(new Event("scroll")));
      page.scrolled.mockClear();
      settled = true;
      await sizes.laidOut();
      expect(targetRow.getBoundingClientRect().top).toBe(298);
      expect(
        page.scrolled,
        "the first laid-out place was corrected against a height read before layout"
      ).not.toHaveBeenCalled();

      if (input === "wheel") {
        await act(async () => window.dispatchEvent(new Event("wheel")));
      } else if (input === "page" || input === "shift") {
        await pressOnFocus(input === "page" ? "PageDown" : "Shift");
      } else if (input === "late") {
        // The place now holds the new focused row, so this reaches the same-offset branch.
        expect(thePageLeftItThere(null), "the native focus scroll was recorded as the page's").toBe(
          false
        );
        await act(async () => document.dispatchEvent(new Event("scroll")));
      } else if (input === "scroll") {
        await act(async () => {
          window.scrollBy(0, 80);
          document.dispatchEvent(new Event("scroll"));
        });
        page.scrolled.mockClear();
      }
      const readerMoved = input === "scroll" ? 80 : 0;
      aboveGrowth = 3600;
      await sizes.resized(tree);
      expect(page.scrolledTo()).toBe(202 + readerMoved + (kept ? 3600 : 0));
      expect(targetRow.getBoundingClientRect().top).toBe(298 - readerMoved + (kept ? 0 : 3600));
      if (!kept) expect(page.scrolled).not.toHaveBeenCalled();

      page.scrolled.mockClear();
      belowGrowth = 2000;
      await sizes.resized(tree);
      expect(page.scrolled, "a resize below moved the reader's row").not.toHaveBeenCalled();
      expect(targetRow.getBoundingClientRect().top).toBe(298 - readerMoved + (kept ? 0 : 3600));
    } finally {
      cleanUpInOrder(
        () => document.removeEventListener("focusin", nativeFocusScroll, true),
        cleanup,
        () => frames?.restore(),
        () => sizes.restore(),
        () => page.restore(),
        () => {
          if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
          else Object.defineProperty(window, "scrollY", scrollY);
        },
        () => {
          if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
          else Object.defineProperty(window, "innerHeight", innerHeight);
        }
      );
    }
  });
}

// Each newly focused NodeRow installs its own size observer (`useRowOnScreen`), whose initial
// report places it after layout and before paint. Two keys can commit before that report: the
// earlier row releases its observer, and the final row's initial report places that final focus
// against growth arriving in this rendering. The tree keeper can take its first report before
// the row's; the resulting scroll notification then gives it the row's final painted place.
test("two focus commits before the first size report place the final focused row on the first paint despite same-frame growth above", async () => {
  setViewport(1440);
  let firstHeight = 100;
  const page = rowsStackedOnThePage({
    heightOf: (row) => (row.dataset.nodeId === "first" ? firstHeight : 100),
  });
  const sizes = sizesByHand();
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  const rows = ["first", "second", "last"].map((id) => addressedComment(id, id));
  let frames: HeldFrames | undefined;
  try {
    Object.defineProperty(window, "scrollY", { configurable: true, get: page.scrolledTo });
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 900 });
    const view = renderTree(issueOf(rows));
    await waitFor(() => expect(focusedRow(view.container)).toBe("first"));
    await waitForRows(view.container);
    await sizes.laidOut();
    frames = framesByHand();
    await pressOnFocus("j");
    expect(focusedRow(view.container)).toBe("second");
    await pressOnFocus("j");
    expect(focusedRow(view.container)).toBe("last");
    const last = rowsFor(view.container, "last")[0];
    if (last === undefined) throw new Error("the last row was not drawn");
    expect(last.getBoundingClientRect().top).toBe(500);
    expect(page.scrolled, "a key scrolled a row already whole on screen").not.toHaveBeenCalled();

    firstHeight = 3700;
    // One rendering, with both commits complete and the initial reports still waiting.
    // `sizesByHand` keeps creation order: the tree keeper runs first (while `last` is off screen),
    // then `last`'s `useRowOnScreen` observer places it via `bringOnScreen`.
    await sizes.laidOut();
    const paintedTop = window.innerHeight - 100 - CLEARANCE;
    expect(last.getBoundingClientRect().top, "the first paint left the focus off screen").toBe(
      paintedTop
    );
    expect(focusedRow(view.container)).toBe("last");
    expect(page.scrolledTo()).toBe(4100 - paintedTop);
    expect(
      thePageLeftItThere(null),
      "the row's placement scroll was not recorded as the page's"
    ).toBe(true);
    // The row's placement scroll is told before the next rendering, keeping the move hold and
    // retaking at the on-screen row.
    await act(async () => document.dispatchEvent(new Event("scroll")));
    expect(theReaderIsScrolling(), "the key's scroll window ended before the later growth").toBe(
      true
    );
    firstHeight = 4100;
    await sizes.resized(view.getByRole("tree"));
    expect(page.scrolledTo()).toBe(4500 - paintedTop);
    expect(last.getBoundingClientRect().top).toBe(paintedTop);
    expect(focusedRow(view.container)).toBe("last");
  } finally {
    cleanUpInOrder(
      cleanup,
      () => frames?.restore(),
      () => sizes.restore(),
      () => page.restore(),
      () => {
        if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
        else Object.defineProperty(window, "scrollY", scrollY);
      },
      () => {
        if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
        else Object.defineProperty(window, "innerHeight", innerHeight);
      }
    );
  }
});

// No slice of the outline's rows starts by laying the page out. The browser lays the page out at
// the first read of a box after a write, and a slice follows the task before it with no frame
// between them, so a read at its start would lay out, inside the slice's task, whatever the task
// before wrote. The read of the reader's row the hold needs is taken where the layout is laid out
// already (`row-paint.ts`'s `aroundSlices`): for a draw's first slice in a task of its own before
// it, and for a later slice in the batch before it, between that batch's reads and its writes.
// happy-dom lays nothing out, so the case counts reads instead: each read of a row's box or of
// the window's height made while the row the slice under way draws is not in the page yet. The
// clock is held, and with it the time a task draws rows for (`row-paint.ts`'s `ROW_SLICE_MS`),
// so each slice draws every row queued; a read between a slice and the task that ends the draw
// queues a later slice of the same draw, as in "End focuses a row drawn in a later batch before
// the draw ends". Each slice still holds the row the reader is at where it stood.
test("a slice of the outline's rows reads no layout before it draws its first row, and still holds the row the reader is at", async () => {
  setViewport(1440);
  const placed = addressedComment("placed", "The entry the page opened on.");
  const one = addressedComment("one", "The entry a read brought.");
  const two = addressedComment("two", "The entry a later read brought.");
  // The row the slice under way draws, and the reads made while that row is not in the page.
  let drawing: string | undefined;
  let early = 0;
  const page = rowsStackedOnThePage({
    read: () => {
      if (drawing !== undefined && rowsFor(document.body, drawing).length === 0) early += 1;
    },
  });
  const frames = framesByHand();
  try {
    jest.useFakeTimers();
    const view = renderTree(issueOf([placed]));
    const { container } = view;
    const top = () => rowsFor(container, "placed")[0]?.getBoundingClientRect().top;
    const pendingLine = () => container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`);
    // The frame and the task after the render draw the first row, the opening's frame puts the
    // focus on it, and the task after that ends the draw.
    await frames.run();
    await jump(0);
    await frames.run();
    expect(focusedRow(container), "the page did not open on its first row").toBe("placed");
    await jump(0);
    expect(pendingLine(), "the first draw did not end").toBeNull();
    expect(top(), "the row the page opened on stood elsewhere than its draw put it").toBe(300);

    // A read brings a row above it, in a draw of its own: its read before the slice, its frame,
    // then the slice.
    view.reread(issueOf([one, placed]));
    await jump(0);
    await frames.run();
    drawing = "one";
    await jump(0);
    drawing = undefined;
    expect(rowsFor(container, "one"), "the draw's first slice drew no row").toHaveLength(1);
    expect(early, "the draw's first slice read the layout before it drew its row").toBe(0);
    expect(page.scrolledTo(), "the first slice moved the page by other than 100 px").toBe(100);
    expect(top(), "the row the first slice drew above the reader's row moved it").toBe(300);

    // Another read, before the task that ends that draw, brings a row above them both: a later
    // slice of the same draw.
    view.reread(issueOf([two, one, placed]));
    drawing = "two";
    await jump(0);
    drawing = undefined;
    expect(rowsFor(container, "two"), "the later slice drew no row").toHaveLength(1);
    expect(pendingLine(), "the draw ended before its later slice").not.toBeNull();
    expect(early, "the later slice read the layout before it drew its row").toBe(0);
    expect(page.scrolledTo(), "the two slices moved the page by other than 200 px").toBe(200);
    expect(top(), "the row the later slice drew above the reader's row moved it").toBe(300);
  } finally {
    cleanUpInOrder(
      cleanup,
      realClock,
      () => frames.restore(),
      () => page.restore()
    );
  }
});

// The preparatory timer can run before the drawing task, or be overtaken and dropped. Either
// way the first batch must put the pending line below its rows before the landing's next frame.
// happy-dom lays nothing out, so the boxes stack 100 px rows from 300 px down the page.
test.each(["taken", "dropped"] as const)(
  "the first batch places its pending line before the landing's frame with its preparatory read %s",
  async (read) => {
    setViewport(1440);
    const first = addressedComment("first", "The first entry.");
    const target = addressedComment("target", "The entry the address names.");
    const last = addressedComment("last", "The last entry.");
    const root = issueOf([first, target, last]);
    const page = rowsStackedOnThePage({ left: 12 });
    const frames = framesByHand();
    let timers: PageTasks | undefined;
    try {
      jest.useFakeTimers();
      const heldTimers = stepPageTasks();
      timers = heldTimers;
      const view = renderTree(root, { reveal: [root, target] });
      const line = view.getByRole("status");
      expect(drawnRowIds(view.container)).toEqual([]);
      expect(line.style.transform).toBe("translate(12px, 300px)");
      if (read === "taken") {
        await act(async () => {
          for (const id of heldTimers.due()) heldTimers.run(id);
        });
      }
      const beforeFrame = new Set(heldTimers.due());
      await frames.run();
      const task = heldTimers.due().find((id) => !beforeFrame.has(id));
      if (task === undefined) throw new Error("the drawing frame scheduled no task");
      await act(async () => heldTimers.run(task));
      expect(drawnRowIds(view.container)).toEqual(["first", "target", "last"]);
      expect(view.getByRole("status")).toBe(line);
      expect(
        line.style.transform,
        "the first batch left its pending line over the rows until another frame"
      ).toBe("translate(12px, 600px)");
      expect(line.style.width).toBe("800px");
      expect(
        focusedRow(view.container),
        "the address took the focus before its landing frame"
      ).toBeUndefined();
      await frames.run();
      expect(focusedRow(view.container), "the address took no focus in its landing frame").toBe(
        "target"
      );
    } finally {
      cleanUpInOrder(
        cleanup,
        () => timers?.restore(),
        realClock,
        () => frames.restore(),
        () => page.restore()
      );
    }
  }
);

test("End waits for an undrawn row, and a later reader act cancels that pending focus", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const last = addressedComment("last", "The last entry.");
  const later = addressedComment("later", "The entry that arrived after that.");
  let frames: HeldFrames | undefined;
  try {
    const view = renderTree(issueOf([first]));
    await waitFor(() => expect(focusedRow(view.container)).toBe("first"));
    frames = framesByHand();
    view.reread(issueOf([first, last]));
    expect(rowsFor(view.container, "last")).toHaveLength(0);
    await pressOnFocus("End");
    await waitForRows(view.container);
    await frames.run();
    expect(focusedRow(view.container)).toBe("last");

    view.reread(issueOf([first, last, later]));
    await act(async () => {
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "End" })
      );
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "Shift" })
      );
    });
    await waitForRows(view.container);
    await frames.run();
    expect(rowsFor(view.container, "later")).toHaveLength(1);
    expect(focusedRow(view.container)).toBe("last");
  } finally {
    cleanUpInOrder(cleanup, () => frames?.restore());
  }
});

// A read between the first batch and the completion task queues a later batch of the same run.
// End must take the focus when that batch draws its row, while the pending line is still drawn.
test("End focuses a row drawn in a later batch before the draw ends", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const last = addressedComment("last", "The entry a read brought while the rows were drawn.");
  const frames = framesByHand();
  try {
    jest.useFakeTimers();
    const tree = renderTree(node({ children: [first], id: KEY, type: "issue" }));
    const { container } = tree;
    // The frame and the task after the render draw the first row and leave the draw's end to the
    // next task; the opening's frame then puts the focus on that row.
    await frames.run();
    await jump(0);
    await frames.run();
    expect(focusedRow(container), "the page did not open on its first row").toBe("first");
    tree.reread(node({ children: [first, last], id: KEY, type: "issue" }));
    await pressOnFocus("End");
    expect(rowsFor(container, "last"), "End's row was drawn before its batch").toHaveLength(0);
    expect(focusedRow(container)).toBe("first");
    await jump(0);
    expect(focusedRow(container), "End's row did not take focus in its drawing batch").toBe("last");
    expect(
      container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`),
      "the draw ended in the batch that drew End's row"
    ).not.toBeNull();
    await jump(0);
    expect(container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`)).toBeNull();
    expect(focusedRow(container)).toBe("last");
  } finally {
    cleanUpInOrder(cleanup, realClock, () => frames.restore());
  }
});

// Once the reader has taken over from the page's opening, the tree's one tab stop rests on its
// first row. While a read's row above is still to be drawn, a row already drawn holds it, and the
// batch that draws the first row moves it there, before the draw ends.
test("after reader cancellation, a later batch moves the tree's only tab stop to its new first row", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The entry a read brought above.");
  const second = addressedComment("second", "The entry drawn first.");
  const frames = framesByHand();
  try {
    jest.useFakeTimers();
    const tree = renderTree(node({ children: [second], id: KEY, type: "issue" }));
    const { container } = tree;
    const stops = () =>
      [...container.querySelectorAll<HTMLElement>('[data-node-row][tabindex="0"]')].map(
        (row) => row.dataset.nodeId
      );
    // The frame and the task after the render draw the row and leave the draw's end to the next
    // task. A turn of the wheel before the opening's frame leaves the focus where it was.
    await frames.run();
    await jump(0);
    await act(async () => window.dispatchEvent(new Event("wheel")));
    await frames.run();
    expect(document.activeElement, "the opening took the focus after the reader's act").toBe(
      document.body
    );
    tree.reread(node({ children: [first, second], id: KEY, type: "issue" }));
    expect(rowsFor(container, "first"), "the read's row was drawn before its batch").toEqual([]);
    expect(stops(), "the tree lost its single tab stop while waiting for its first row").toEqual([
      "second",
    ]);
    await jump(0);
    expect(rowsFor(container, "first"), "the later batch drew no first row").toHaveLength(1);
    expect(stops(), "the batch that drew the first row left the tab stop elsewhere").toEqual([
      "first",
    ]);
    expect(
      container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`),
      "the draw ended in the batch that drew the first row"
    ).not.toBeNull();
    await jump(0);
    expect(container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`)).toBeNull();
    expect(stops()).toEqual(["first"]);
  } finally {
    cleanUpInOrder(cleanup, realClock, () => frames.restore());
  }
});

test.each(["frame", "task"] as const)(
  "unmounting an outline cancels its undrawn rows before another outline is drawn, with its %s pending",
  async (pending) => {
    setViewport(1440);
    const frames = framesByHand();
    let timers: PageTasks | undefined;
    try {
      const old = renderTree(
        node({
          children: [addressedComment("old", "An entry of the outline that left.")],
          id: KEY,
          type: "issue",
        })
      );
      const queuedFrames = frames.asked();
      expect(queuedFrames, "the old outline queued no drawing frame").not.toEqual([]);
      // Hold only tasks asked for after the draw's frame, not the reads' own timers.
      const heldTimers = stepPageTasks();
      timers = heldTimers;
      if (pending === "task") await frames.run(queuedFrames);
      const queuedTasks = heldTimers.due();
      if (pending === "task") {
        expect(queuedTasks, "the drawing frame queued no task").not.toEqual([]);
      }
      expect(drawnRowIds(old.container), "the old outline drew before its held work ran").toEqual(
        []
      );
      old.unmount();
      expect(frames.asked(), "the old outline still owns a frame after unmount").toEqual([]);
      const remainingTasks = heldTimers.due();
      expect(
        queuedTasks.filter((timer) => remainingTasks.includes(timer)),
        "the old outline still owns a drawing task after unmount"
      ).toEqual([]);
      // Cancelled work cannot schedule another slice when the held turn is released.
      await frames.run(queuedFrames);
      for (const timer of queuedTasks) heldTimers.run(timer);
      expect(frames.asked(), "cancelled work queued another frame").toEqual([]);
      expect(heldTimers.pending(), "cancelled work queued another drawing task").toBe(0);
      heldTimers.restore();
      timers = undefined;

      const next = renderTree(
        node({
          children: [addressedComment("new", "The whole entry of the new outline.")],
          id: KEY,
          type: "issue",
        })
      );
      await waitForRows(next.container);
      await frames.run();
      expect(rowsFor(next.container, "new")).toHaveLength(1);
      expect(
        rowsFor(next.container, "new")[0]?.querySelector("[data-node-words]")?.textContent
      ).toBe("The whole entry of the new outline.");
      expect(focusedRow(next.container)).toBe("new");
    } finally {
      cleanUpInOrder(
        cleanup,
        () => timers?.restore(),
        () => frames.restore()
      );
    }
  }
);

test.each([false, true])(
  "unmounting before restoring the real clock leaves a later zero-delay timer usable, interrupted=%s",
  async (interrupted) => {
    const frames = framesByHand();
    const stopped = new Error("the case ended before its drawing cleanup");
    const leave = async () => {
      try {
        jest.useFakeTimers();
        const view = renderTree(
          node({
            children: [addressedComment("first", "A whole entry before cancellation.")],
            id: KEY,
            type: "issue",
          })
        );
        await frames.run();
        // The slice draws the row and queues its completion for a later zero-delay task.
        await jump(0);
        expect(rowsFor(view.container, "first")).toHaveLength(1);
        expect(view.container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`)).not.toBeNull();
        if (interrupted) throw stopped;
      } finally {
        cleanUpInOrder(cleanup, realClock, () => frames.restore());
      }
    };
    if (interrupted) await expect(leave()).rejects.toBe(stopped);
    else await leave();

    let ran = false;
    window.setTimeout(() => {
      ran = true;
    }, 0);
    // Its timer probe fails with a separate 10 ms timer if happy-dom's grouped timer was stranded.
    await waitForRows(document.body);
    expect(ran, "cancelling the outline stranded a later zero-delay timer").toBe(true);
  }
);

// A row the page itself lands the focus on - the first row it opens on, the node an address
// names - is drawn with its body from its first draw, so it pushes no row drawn under it down
// while later slices are still arriving. The focus lands only in the frame after that draw.
test("a row the page lands on is drawn with its body from its first draw, and takes the focus in the frame after", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const second = addressedComment("second", "The second entry.");
  const root = node({ children: [first, second], id: KEY, type: "issue" });
  for (const [what, reveal, landsOn] of [
    ["the first row the page opens on", undefined, "first"],
    ["the node an address names", [root, second], "second"],
  ] as const) {
    const frames = framesByHand();
    try {
      const view = renderTree(root, reveal === undefined ? {} : { reveal });
      const inserted = rowsAsInserted(view.getByRole("tree"));
      await waitForRows(view.container);
      expect(
        inserted.filter((row) => row.id === landsOn).map((row) => row.body),
        `${what} was drawn without its body`
      ).toEqual([true]);
      expect(focusedRow(view.container), `${what} took the focus before its frame`).toBeUndefined();
      await frames.run();
      expect(focusedRow(view.container), `${what} took no focus in its frame`).toBe(landsOn);
      expect(
        [...view.container.querySelectorAll<HTMLElement>("[data-node-body]")].map(
          (body) => body.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId
        ),
        `a body other than ${what}'s is open`
      ).toEqual([landsOn]);
    } finally {
      cleanUpInOrder(cleanup, () => frames.restore());
    }
  }
});

test.each(["first row", "waiting question"] as const)(
  "a script's focus departure revokes the opening's queued %s before it mounts",
  async (which) => {
    setViewport(1440);
    const target =
      which === "first row"
        ? addressedComment("target", "The first entry.")
        : node({
            id: "target",
            question: true,
            reference: buildDispatchReference({ id: "target", key: KEY, kind: "ask" }),
            text: "Do we ship it behind a flag?",
            type: "ask",
            waiting: true,
          });
    const boxes = htmlBoxes(() => new DOMRect(0, 1000, 800, 100));
    const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
    const frames = framesByHand();
    try {
      const from = controlOutside().control;
      const to = controlOutside().control;
      expect(from, "the outside controls must be distinct").not.toBe(to);
      const view = renderTree(issueOf([target]));
      const inserted = rowsAsInserted(view.getByRole("tree"));
      expect(rowsFor(view.container, "target"), "the opening's row was not queued").toEqual([]);
      await act(async () => {
        from.focus();
        to.focus();
      });
      await waitForRows(view.container);
      expect(inserted, "the opening applied arrival props after focus left").toEqual([
        { body: false, focused: false, id: "target" },
      ]);
      expect(
        scrolled,
        "the opening's row placed itself before cancelling its focus"
      ).not.toHaveBeenCalled();
      await frames.run();
      expect(document.activeElement, "the opening took focus from the second control").toBe(to);
    } finally {
      cleanUpInOrder(
        cleanup,
        () => frames.restore(),
        () => boxes.mockRestore(),
        () => scrolled.mockRestore()
      );
    }
  }
);

// A row still waiting to be drawn whose props change - a read that draws its words again - keeps
// its place in the queue, and its turn draws it by its latest props.
test("a row whose props change while it waits to be drawn keeps its place in the draw order, and is drawn by its new props", async () => {
  setViewport(1440);
  const two = addressedComment("two", "The two entry.");
  const three = addressedComment("three", "The three entry.");
  const issue = (one: TreeNode) => node({ children: [one, two, three], id: KEY, type: "issue" });
  try {
    const view = renderTree(issue(addressedComment("one", "The one entry.")));
    const drawn = rowsAsInserted(view.getByRole("tree"));
    expect(drawnRowIds(view.container), "a row was drawn in the render").toEqual([]);
    // A read draws the first row's words again before any row is drawn: its props alone change.
    view.reread(issue(addressedComment("one", "The one entry, read again.")));
    await waitForRows(view.container);
    expect(
      drawn.map((row) => row.id),
      "the row whose props changed lost its place in the draw order"
    ).toEqual(["one", "two", "three"]);
    expect(
      rowsFor(view.container, "one")[0]?.querySelector("[data-node-words]")?.textContent,
      "the row was drawn by the props it had before its turn"
    ).toBe("The one entry, read again.");
  } finally {
    cleanup();
  }
});

// A read that draws every row still waiting to be drawn again gives each of them new props in
// one commit. The draw goes on as it was: under the same pending line, in the task the frame
// after the render gave it.
test("a commit that changes every row still waiting to be drawn keeps the pending line and the draw under way", async () => {
  setViewport(1440);
  const frames = framesByHand();
  const issue = (read: string) =>
    node({
      children: [
        addressedComment("first", `The first entry${read}.`),
        addressedComment("second", `The second entry${read}.`),
      ],
      id: KEY,
      type: "issue",
    });
  try {
    jest.useFakeTimers();
    const tree = renderTree(issue(""));
    const { container } = tree;
    const pendingLine = () => container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`);
    const line = pendingLine();
    expect(line, "the outline drew no pending line before its rows").not.toBeNull();
    // The frame after the render leaves the draw to the next task.
    await frames.run();
    expect(drawnRowIds(container), "a row was drawn before the draw's task").toEqual([]);
    tree.reread(issue(", read again"));
    expect(
      pendingLine(),
      "the commit that changed every waiting row took the pending line down"
    ).toBe(line);
    await jump(0);
    expect(
      drawnRowIds(container)[0],
      "the commit that changed every waiting row put the draw off to another frame"
    ).toBe("first");
    expect(pendingLine(), "the draw went on under another pending line").toBe(line);
    await waitForRows(container);
    expect(drawnRowIds(container)).toEqual(["first", "second"]);
    expect(
      rowsFor(container, "second")[0]?.querySelector("[data-node-words]")?.textContent,
      "a row was drawn by the props it had before its turn"
    ).toBe("The second entry, read again.");
  } finally {
    cleanUpInOrder(cleanup, realClock, () => frames.restore());
  }
});

// A landing's place lasts as long as its following. A following of another entry - one that
// names no row, as Back to the issue's own address does, or one that names a row its branch
// folds - leaves the page where the browser or that entry's own landing puts it: no later commit
// or batch scrolls it by the earlier row's distance from where its landing left it. happy-dom
// lays nothing out, so each row's box is given: stacked from 1,000 px down the page, 100 px tall
// and the reply 68 px short of the window, less the page's scroll.
test("a following of another entry ends the earlier landing's place: the page stays where the browser puts it, and a folded row it names stands where its own draw put it", async () => {
  setViewport(1440);
  const reply = addressedComment("reply", "The reply the second address names.");
  const first = { ...addressedComment("first", "The entry the reply answers."), children: [reply] };
  const landed = addressedComment("landed", "The entry the first address names.");
  const root = node({ children: [first, landed], id: KEY, type: "issue" });
  const rowHeight = (row: HTMLElement): number =>
    row.dataset.nodeId === "reply" ? window.innerHeight - 68 : 100;
  for (const [what, entry] of [
    ["an entry that names no row", undefined],
    ["an address that names a folded row", [root, first, reply]],
  ] as const) {
    let scrolledTo = 0;
    const boxes = htmlBoxes(function (this: HTMLElement) {
      if (!this.matches("[data-node-row]")) return new DOMRect();
      const rows = [
        ...(this.parentElement?.querySelectorAll<HTMLElement>("[data-node-row]") ?? []),
      ];
      const above = rows.slice(0, rows.indexOf(this));
      const top = above.reduce((sum, row) => sum + rowHeight(row), 1000 - scrolledTo);
      return new DOMRect(0, top, 800, rowHeight(this));
    });
    const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
      scrolledTo += y;
    }) as typeof window.scrollBy);
    const frames = framesByHand();
    try {
      const view = renderTree(root, { addressKey: "first-entry", reveal: [root, landed] });
      const top = (id: string) => rowsFor(view.container, id)[0]?.getBoundingClientRect().top;
      await waitForRows(view.container);
      await frames.run();
      expect(focusedRow(view.container), "the first address did not land on its row").toBe(
        "landed"
      );
      view.follow(entry, "second-entry");
      if (entry === undefined) {
        // The browser puts the entry's page where it stood, at its top, and a read then draws
        // the outline again.
        scrolledTo = 0;
        view.redraw();
        await waitForRows(view.container);
        expect(scrolledTo, `a commit after ${what} moved the page the browser put back`).toBe(0);
      } else {
        await waitForRows(view.container);
        // Where the batch that drew the named row left it.
        const drawn = top("reply") ?? -1;
        expect(drawn, "the named row was drawn above the screen").toBeGreaterThanOrEqual(0);
        await frames.run();
        expect(focusedRow(view.container), `${what} did not land on its row`).toBe("reply");
        expect(top("reply"), `the row ${what} stood elsewhere than its landing leaves it`).toBe(
          drawn
        );
      }
    } finally {
      cleanUpInOrder(
        cleanup,
        () => frames.restore(),
        () => boxes.mockRestore(),
        () => scrolled.mockRestore()
      );
    }
  }
});

// On an address that names no node, the page opens on the first question that waits on the
// reader. Its row is drawn before the rows queued above it, so the opening lands on it while the
// rest of the outline still draws.
test("the page's opening on a waiting question draws the question's row before the rows above it", async () => {
  setViewport(1440);
  const question = node({
    id: "ask-1",
    question: true,
    reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
    text: "Do we ship it behind a flag?",
    type: "ask",
    waiting: true,
  });
  const entries = ["one", "two", "three"].map((id) => addressedComment(id, `The ${id} entry.`));
  const frames = framesByHand();
  try {
    const view = renderTree(node({ children: [...entries, question], id: KEY, type: "issue" }));
    const drawn = rowsAsInserted(view.getByRole("tree"));
    await waitForRows(view.container);
    expect(
      drawn.map((row) => row.id),
      "the question's row waited for the rows above it"
    ).toEqual(["ask-1", "one", "two", "three"]);
    await frames.run();
    expect(focusedRow(view.container), "the page did not open on the question").toBe("ask-1");
  } finally {
    cleanUpInOrder(cleanup, () => frames.restore());
  }
});

// A key that moves to a row still to be drawn - End, onto the last of the rows a read brought -
// draws that row before the rows queued above it, and the row takes the focus as it is drawn.
test("a key's move to a row still to be drawn draws that row before the rows queued above it", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const brought = ["two", "three", "four"].map((id) => addressedComment(id, `The ${id} entry.`));
  const last = addressedComment("last", "The last entry.");
  let frames: HeldFrames | undefined;
  try {
    const view = renderTree(issueOf([first]));
    await waitFor(() => expect(focusedRow(view.container)).toBe("first"));
    await waitForRows(view.container);
    const drawn = rowsAsInserted(view.getByRole("tree"));
    frames = framesByHand();
    view.reread(issueOf([first, ...brought, last]));
    await pressOnFocus("End");
    await waitForRows(view.container);
    expect(
      drawn.map((row) => row.id),
      "End's row waited for the rows queued above it"
    ).toEqual(["last", "two", "three", "four"]);
    expect(focusedRow(view.container), "End's row took no focus once drawn").toBe("last");
  } finally {
    cleanUpInOrder(cleanup, () => frames?.restore());
  }
});

// The tree's one tab stop rests on the row the reader last stood on. A read that takes that row
// out and brings it back after new rows draws the stop's row before them, so Tab from the page
// enters the tree there while the rest still draw.
test("the tab stop's row, still to be drawn, is drawn before the rows queued ahead of it", async () => {
  setViewport(1440);
  const a = addressedComment("a", "The first entry.");
  const b = addressedComment("b", "The second entry.");
  const c = addressedComment("c", "The entry the reader stood on.");
  const d = addressedComment("d", "An entry a read brought.");
  const e = addressedComment("e", "Another entry a read brought.");
  try {
    const view = renderTree(issueOf([a, b, c]));
    await waitFor(() => expect(focusedRow(view.container)).toBe("a"));
    await pressOnFocus("End");
    await waitFor(() => expect(focusedRow(view.container)).toBe("c"));
    await waitForRows(view.container);
    // A read takes the row the reader stood on out with the focus, which the page's body keeps.
    view.reread(issueOf([a, b]));
    expect(rowsFor(view.container, "c")).toHaveLength(0);
    await waitForRows(view.container);
    const drawn = rowsAsInserted(view.getByRole("tree"));
    view.reread(issueOf([a, b, d, e, c]));
    await waitForRows(view.container);
    expect(
      drawn.map((row) => row.id),
      "the tab stop's row waited for the rows queued ahead of it"
    ).toEqual(["c", "d", "e"]);
    expect(
      [...view.container.querySelectorAll<HTMLElement>('[data-node-row][tabindex="0"]')].map(
        (row) => row.dataset.nodeId
      )
    ).toEqual(["c"]);
  } finally {
    cleanup();
  }
});

// Below 1024 px the tree is read one node at a time, and a key that takes the reader to a node
// the tree may not draw zooms to its parent and unfolds the path to it (`goToNode`). The next
// row j moves to is one the fold draws already, deep on the path to an open question: while it
// is still to be drawn, the key waits for its draw where it stands. The zoom and the branches
// stay as they were, and the row takes the focus once it is drawn.
test("below 1024 px, j onto a deep row still to be drawn zooms nowhere and unfolds nothing, and the row takes the focus once drawn", async () => {
  setViewport(390);
  const question = (open: boolean) =>
    node({
      id: "ask-1",
      question: open,
      reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
      text: "Do we ship it behind a flag?",
      type: "ask",
    });
  const reply = (open: boolean) => ({
    ...addressedComment("reply", "The reply the question is asked under."),
    children: [question(open)],
  });
  const head = (children: TreeNode[]) => ({
    ...addressedComment("head", "The thread's head."),
    children,
  });
  const other = addressedComment("other", "Another thread.");
  let frames: HeldFrames | undefined;
  try {
    const view = renderTree(issueOf([head([]), other]));
    await waitFor(() => expect(focusedRow(view.container)).toBe("head"));
    await waitForRows(view.container);
    frames = framesByHand();
    // A read brings the thread's reply and the open question under it: the path to the
    // question is drawn open at every depth, and its rows are still to be drawn.
    view.reread(issueOf([head([reply(true)]), other]));
    expect(rowsFor(view.container, "reply"), "the reply's row was drawn in the render").toEqual([]);
    await pressOnFocus("j");
    await waitForRows(view.container);
    expect(focusedRow(view.container), "j's row took no focus once drawn").toBe("reply");
    expect(view.container.querySelector("[data-crumb]"), "j zoomed the tree").toBeNull();
    expect(drawnRowIds(view.container), "j changed the rows the tree draws").toEqual([
      "head",
      "reply",
      "ask-1",
      "other",
    ]);
    // The question answered, nothing holds the thread open but the reader's own folds.
    view.reread(issueOf([head([reply(false)]), other]));
    await waitForRows(view.container);
    expect(drawnRowIds(view.container), "j left the thread's branches unfolded").toEqual([
      "head",
      "other",
    ]);
  } finally {
    cleanUpInOrder(cleanup, () => frames?.restore());
  }
});

test("a focus-loss handoff waits for an undrawn row without pinning its frontier ancestors open", async () => {
  setViewport(390);
  const before = ["first", "second", "third"].map((id) => addressedComment(id, `The ${id} entry.`));
  const question = (open: boolean) =>
    node({
      id: "ask-1",
      question: open,
      reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
      text: "Do we ship it behind a flag?",
      type: "ask",
    });
  const after = (open: boolean) =>
    issueOf([
      {
        ...addressedComment("head", "The new thread's head."),
        children: [
          {
            ...addressedComment("reply", "The question's parent."),
            children: [question(open)],
          },
        ],
      },
    ]);
  let frames: HeldFrames | undefined;
  try {
    const tree = renderPageTree(issueOf(before));
    const { container } = tree.view;
    await waitFor(() => expect(focusedRow(container)).toBe("first"));
    await pressOnFocus("Shift");
    await tree.land("third", "self");
    await waitFor(() => expect(focusedRow(container)).toBe("third"));
    await waitForRows(container);
    frames = framesByHand();
    // A read brings a row still to be drawn, so a draw is under way as the next read replaces
    // every row, and the rows it brings wait for the draw's slices too: a read made while no row
    // waits draws the rows it brings in its own commit (`IssueTree.tsx`'s `drawInCommit`).
    tree.redraw(issueOf([...before, addressedComment("later", "An entry a read brought.")]));
    tree.redraw(after(true));
    expect(drawnRowIds(container), "a replacement row mounted before the handoff waited").toEqual(
      []
    );
    await waitForRows(container);
    expect(focusedRow(container), "the selected replacement took no focus once drawn").toBe(
      "ask-1"
    );
    expect(drawnRowIds(container)).toEqual(["head", "reply", "ask-1"]);
    expect(container.querySelector("[data-crumb]"), "the handoff zoomed the tree").toBeNull();
    tree.redraw(after(false));
    await waitForRows(container);
    expect(
      drawnRowIds(container),
      "the handoff pinned ancestors open after the frontier closed"
    ).toEqual(["head"]);
  } finally {
    cleanUpInOrder(cleanup, () => frames?.restore());
  }
});

// Keep open and Let close leave the focus where it is, so the row they pin need not be the
// focused one. The pin is drawn in the press's own commit, while rows a read brought still wait
// to be drawn, so the control's words say what its next press does.
test("Keep open on a row that is not focused is drawn in the press's commit while other rows still wait to be drawn", async () => {
  setViewport(1440);
  const a = addressedComment("a", "The first entry.");
  const b = addressedComment("b", "The second entry.");
  const c = addressedComment("c", "An entry a read brought.");
  let frames: HeldFrames | undefined;
  try {
    const view = renderTree(issueOf([a, b]));
    const control = (label: string) =>
      [...(rowsFor(view.container, "b")[0]?.querySelectorAll("button") ?? [])].find(
        (button) => button.textContent === label
      );
    await waitFor(() => expect(focusedRow(view.container)).toBe("a"));
    // The cycle's second state draws every body down to the second level, the unfocused row's
    // among them.
    await pressOnFocus("z");
    await waitForRows(view.container);
    expect(control(CONTROL_LABELS.keep_open), "the unfocused row drew no Keep open").toBeDefined();
    frames = framesByHand();
    view.reread(issueOf([a, b, c]));
    await act(async () => control(CONTROL_LABELS.keep_open)?.click());
    expect(rowsFor(view.container, "c"), "the read's row was drawn before the press").toEqual([]);
    expect(
      control(CONTROL_LABELS.let_close),
      "the pin waited behind the rows still to be drawn"
    ).toBeDefined();
    expect(focusedRow(view.container), "the press moved the focus").toBe("a");
    await waitForRows(view.container);
  } finally {
    cleanUpInOrder(cleanup, () => frames?.restore());
  }
});

// A reader's act on the tree - the keys that fold and unfold, a fold control's press, the cycle
// key, a zoom - draws the rows it changes or brings in its own task, after its commit, as far as
// that task's time goes (`row-paint.ts`'s `ACT_TASK_MS`, 50 ms from the act's render): whatever
// reads the tree once an act that fits is over reads what the act drew, as a fold control's next
// press, which pressed a control the queue had still to draw again and so undid the fold, and the
// bodies the cycle key opens. The frames and the timers are held, so no later task draws
// anything, and the page's clock moves 20 ms for each body drawn and at nothing else: the cycle
// key's two bodies take 40 ms of its task's 50, and Right's one row, drawn with no body, none.
test("a fold and the cycle key draw what they change or bring in their own task", async () => {
  setViewport(1440);
  const frames = framesByHand();
  let clock: { readonly mockRestore: () => void } | undefined;
  try {
    jest.useFakeTimers();
    const view = renderTree(twoBranchesTree());
    const { container } = view;
    const pendingLine = () => container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`);
    // The frame and the task after the render draw the rows, the opening's frame puts the focus
    // on the first, and the task after that ends the draw.
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(focusedRow(container), "the page did not open on its first row").toBe("comment-1");
    expect(drawnRowIds(container), "the branches were not drawn folded").toEqual([
      "comment-1",
      "comment-2",
    ]);
    clock = spyOn(performance, "now").mockImplementation(
      () => 20 * container.querySelectorAll("[data-node-body]").length
    );
    await pressOnFocus("ArrowRight");
    expect(drawnRowIds(container), "Right left the branch's row to a later task").toEqual([
      "comment-1",
      "reply-1",
      "comment-2",
    ]);
    expect(pendingLine(), "Right left rows to draw").toBeNull();
    await pressOnFocus("z");
    expect(
      ["reply-1", "comment-2"].map(
        (id) => rowsFor(container, id)[0]?.querySelector("[data-node-body]") != null
      ),
      "the cycle key left the bodies it opens to a later task"
    ).toEqual([true, true]);
    expect(pendingLine(), "the cycle key left rows to draw").toBeNull();
    clock.mockRestore();
    clock = undefined;
    await waitForRows(container);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => clock?.mockRestore(),
      realClock,
      () => frames.restore()
    );
  }
});

// The act draws a row it changes in its own task even where that row still waits to be drawn:
// here a read brought it while the frames and the timers are held, and the cycle key opens its
// body. Left to its place in the queue, it showed nothing of the act until its turn came. The
// page's clock moves 20 ms for each body drawn and at nothing else, so the act's two bodies take
// 40 ms of its task's 50, and that task draws the queue's last row and ends the draw.
test("the cycle key draws a row still waiting to be drawn, whose body it opens, in its own task", async () => {
  setViewport(1440);
  const a = addressedComment("a", "The first entry.");
  const b = addressedComment("b", "The second entry.");
  const c = addressedComment("c", "An entry a read brought.");
  const frames = framesByHand();
  let clock: { readonly mockRestore: () => void } | undefined;
  try {
    jest.useFakeTimers();
    const view = renderTree(issueOf([a, b]));
    const { container } = view;
    const pendingLine = () => container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`);
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(focusedRow(container), "the page did not open on its first row").toBe("a");
    view.reread(issueOf([a, b, c]));
    expect(rowsFor(container, "c"), "the read's row was drawn in the render").toEqual([]);
    expect(pendingLine(), "the read left no row to draw").not.toBeNull();
    clock = spyOn(performance, "now").mockImplementation(
      () => 20 * container.querySelectorAll("[data-node-body]").length
    );
    await pressOnFocus("z");
    expect(
      rowsFor(container, "c")[0]?.querySelector("[data-node-body]") != null,
      "the cycle key left a row still waiting to be drawn, whose body it opens, to the queue"
    ).toBe(true);
    expect(pendingLine(), "the act's task drew the last row and left the draw going").toBeNull();
    clock.mockRestore();
    clock = undefined;
    await waitForRows(container);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => clock?.mockRestore(),
      realClock,
      () => frames.restore()
    );
  }
});

// A reader's act on many rows draws in its own task only as many of the rows it changes as that
// task's time allows (`row-paint.ts`'s `ACT_TASK_MS`, 50 ms from the act's render), the reader's
// own row's nearest first, one below before one above; its commit draws none of them. The rest
// wait before every row no act needs, and the queue's later tasks draw them, 25 ms of rows each,
// nearest first. happy-dom takes no time to draw a row, so the page's clock here moves 20 ms for
// each body drawn and at nothing else: the cycle key's task draws three bodies around the
// focused row, and the queue's first task two more.
test("a reader's act on many rows draws in its own task the rows nearest the reader's row its time allows, and the rest in later bounded tasks", async () => {
  setViewport(1440);
  const ids = Array.from({ length: 9 }, (_unused, at) => `entry-${at}`);
  const frames = framesByHand();
  let clock: { readonly mockRestore: () => void } | undefined;
  try {
    jest.useFakeTimers();
    const view = renderTree(issueOf(ids.map((id) => addressedComment(id, `The ${id} words.`))));
    const { container } = view;
    const pendingLine = () => container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`);
    const opened = () =>
      ids.filter((id) => rowsFor(container, id)[0]?.querySelector("[data-node-body]") != null);
    // The frame and the task after the render draw the rows, the opening's frame puts the focus
    // on the first, and the task after that ends the draw.
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(focusedRow(container), "the page did not open on its first row").toBe("entry-0");
    expect(pendingLine(), "the first draw did not end").toBeNull();
    for (let move = 0; move < 4; move += 1) await pressOnFocus("j");
    expect(focusedRow(container), "j did not move the focus to the fifth row").toBe("entry-4");
    expect(opened(), "a row other than the focused one drew its body").toEqual(["entry-4"]);
    clock = spyOn(performance, "now").mockImplementation(
      () => 20 * container.querySelectorAll("[data-node-body]").length
    );
    await pressOnFocus("z");
    expect(
      opened(),
      "the cycle key's task drew other rows than those nearest the focused row its time allows"
    ).toEqual(["entry-3", "entry-4", "entry-5", "entry-6"]);
    expect(pendingLine(), "the cycle key's task left no row to the queue").not.toBeNull();
    // The queue's first task, the frame after: 25 ms of rows, the act's still nearest first.
    await frames.run();
    await jump(0);
    expect(
      opened(),
      "the queue's first task drew other rows than the act's next two nearest the focused row"
    ).toEqual(["entry-2", "entry-3", "entry-4", "entry-5", "entry-6", "entry-7"]);
    clock.mockRestore();
    clock = undefined;
    await waitForRows(container);
    expect(opened(), "the queue did not draw every body the cycle key opens").toEqual(ids);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => clock?.mockRestore(),
      realClock,
      () => frames.restore()
    );
  }
});

// A press on a fold control leaves the focus where it was, so the rows the fold brings are drawn
// nearest the row the reader is at - here the focused row, on screen under the branch, which the
// page holds in place as rows are drawn above it (`readers-row.ts`) - and not nearest the branch.
// Drawn from the branch, the act's own task drew the branch's first rows, which went above the
// screen, and the queue's later tasks drew each of the rest between those and the focused row, on
// the screen, so the screen showed the act's result only once every one of its rows was drawn.
// The rows are stacked on the page (`rowsStackedOnThePage`); the frames and the timers are held,
// so no later task draws anything; and the page's clock moves 20 ms for each row drawn and at
// nothing else, so the act's task, 50 ms from its render (`row-paint.ts`'s `ACT_TASK_MS`), draws
// three of the branch's six rows.
test("a fold control pressed on a branch above the focused row draws first the rows nearest that row", async () => {
  setViewport(1440);
  const replies = Array.from({ length: 6 }, (_unused, at) => `reply-${at + 1}`);
  const page = rowsStackedOnThePage();
  const frames = framesByHand();
  let clock: { readonly mockRestore: () => void } | undefined;
  try {
    jest.useFakeTimers();
    const view = renderTree(
      issueOf([
        {
          ...addressedComment("branch", "The branch the press unfolds."),
          children: replies.map((id) => addressedComment(id, `The ${id} words.`)),
        },
        addressedComment("reader", "The row the reader is at."),
      ])
    );
    const { container } = view;
    // The frame and the task after the render draw the rows, the opening's frame puts the focus
    // on the first, and the task after that ends the draw.
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(drawnRowIds(container), "the branch was not drawn folded").toEqual(["branch", "reader"]);
    await pressOnFocus("j");
    expect(focusedRow(container), "j did not move the focus under the branch").toBe("reader");
    const control = rowsFor(container, "branch")[0]?.querySelector<HTMLElement>(
      "button[data-node-bullet]"
    );
    expect(control?.getAttribute("aria-label"), "the branch drew no Unfold").toBe(
      CONTROL_LABELS.unfold
    );
    clock = spyOn(performance, "now").mockImplementation(
      () => 20 * container.querySelectorAll("[data-node-row]").length
    );
    await act(async () => control?.click());
    expect(focusedRow(container), "the press moved the focus").toBe("reader");
    expect(
      drawnRowIds(container),
      "the press's own task drew other rows than the three nearest the focused row"
    ).toEqual(["branch", "reply-4", "reply-5", "reply-6", "reader"]);
    clock.mockRestore();
    clock = undefined;
    await waitForRows(container);
    expect(drawnRowIds(container), "the queue did not draw every row the press brings").toEqual([
      "branch",
      ...replies,
      "reader",
    ]);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => clock?.mockRestore(),
      realClock,
      () => frames.restore(),
      () => page.restore()
    );
  }
});

// A drawn row whose change still waits to be drawn shows its last drawn state, and its fold
// control does what that state shows (`TreeRows.tsx`'s `actions`): here a read brings an open
// question under a folded branch, the fold draws the path to it open, and the branch's row waits
// to be drawn so while the frames are held, its Unfold still drawn. That Unfold, pressed, folded
// the branch: it toggled the newer state the row had still to show.
test("a fold control on a row whose change still waits to be drawn does what it shows", async () => {
  setViewport(1440);
  const question = node({
    id: "ask-1",
    question: true,
    reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
    text: "Do we ship it behind a flag?",
    type: "ask",
  });
  const issue = (under: TreeNode[]) =>
    issueOf([
      addressedComment("comment-1", "The first words."),
      {
        ...addressedComment("comment-2", "The second words."),
        children: [{ ...addressedComment("reply-2", "Under the second."), children: under }],
      },
    ]);
  const frames = framesByHand();
  try {
    jest.useFakeTimers();
    const view = renderTree(issue([]));
    const { container } = view;
    const branch = () => rowsFor(container, "comment-2")[0];
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(focusedRow(container), "the page did not open on its first row").toBe("comment-1");
    expect(branch()?.getAttribute("aria-expanded"), "the branch was not drawn folded").toBe(
      "false"
    );
    view.reread(issue([question]));
    expect(rowsFor(container, "reply-2"), "the read's rows were drawn in its commit").toEqual([]);
    const control = branch()?.querySelector<HTMLElement>("button[data-node-bullet]");
    expect(
      control?.getAttribute("aria-label"),
      "the branch's row was drawn again in the read's commit"
    ).toBe(CONTROL_LABELS.unfold);
    await act(async () => control?.click());
    expect(
      branch()?.getAttribute("aria-expanded"),
      "the Unfold the row showed did other than unfold it"
    ).toBe("true");
    await waitForRows(container);
    expect(branch()?.getAttribute("aria-expanded"), "the branch was folded once drawn").toBe(
      "true"
    );
    expect(drawnRowIds(container)).toEqual(["comment-1", "comment-2", "reply-2", "ask-1"]);
  } finally {
    cleanUpInOrder(cleanup, realClock, () => frames.restore());
  }
});

/** An issue of two threads, the second's head folded over its reply, and under that reply the
 *  open question `under` holds where it holds one, whose path the fold draws open. */
function foldedOverQuestion(under: TreeNode[], last: TreeNode[] = []): TreeNode {
  return issueOf([
    addressedComment("comment-1", "The first words."),
    {
      ...addressedComment("comment-2", "The second words."),
      children: [{ ...addressedComment("reply-2", "Under the second."), children: under }],
    },
    ...last,
  ]);
}

/** An open question, which the fold draws the path to open, waiting on nobody. */
const OPEN_QUESTION = node({
  id: "ask-1",
  question: true,
  reference: buildDispatchReference({ id: "ask-1", key: KEY, kind: "ask" }),
  text: "Do we ship it behind a flag?",
  type: "ask",
});

// A press on a row gives it the browser's focus as it goes down, and the tree takes that focus
// only once the press has ended, in a task after its end (`press-focus.ts`); a key ends the
// press, so the handoff comes in a task after the key's own. Until then the row shows the props
// it was drawn with: here a read opened the path to a new open question under the folded branch
// while the frames and the timers are held, so the row shows Unfold over a branch the rows hold
// open. The arrows act on the fold the row shows (`useTreeKeymap.ts`'s `rowsDrawnLater`), as its
// Unfold does: Right opens the branch the row shows folded, drawing the row open in the key's
// own task, and does not step into a child the reader cannot see; Left closes nothing hidden.
// Neither opens the row's body under the held pointer, and the focus stays on the row. A row
// drawn folded draws its one line rather than its words (`NodeRow.tsx`'s `oneLine`), so the press
// goes down on that line; Right draws the row open, its words in that line's place, so the press
// is let go on the row itself.
test.each(["ArrowRight", "ArrowLeft"] as const)(
  "%s on a row a held press focused acts on the fold the row shows, and opens no body under the pointer",
  async (key) => {
    setViewport(1440);
    const frames = framesByHand();
    try {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      const view = renderTree(foldedOverQuestion([]));
      const { container } = view;
      const branch = () => rowsFor(container, "comment-2")[0];
      await frames.run();
      await jump(0);
      await frames.run();
      await jump(0);
      expect(focusedRow(container), "the page did not open on its first row").toBe("comment-1");
      view.reread(foldedOverQuestion([OPEN_QUESTION]));
      expect(
        branch()?.getAttribute("aria-expanded"),
        "the branch's row was drawn again in the read's commit"
      ).toBe("false");
      const row = branch();
      const line = row?.querySelector<HTMLElement>("[data-node-first-line]");
      if (row === undefined || line == null) throw new Error("the branch's row draws no one line");
      await user.pointer({ keys: "[MouseLeft>]", target: line });
      expect(focusedRow(container), "the press did not focus the row it went down on").toBe(
        "comment-2"
      );
      await pressOnFocus(key);
      expect(
        branch()?.querySelector("[data-node-body]"),
        `${key} opened the row's body under the held press`
      ).toBeNull();
      if (key === "ArrowRight") {
        expect(
          branch()?.getAttribute("aria-expanded"),
          "Right did other than open the branch the row shows folded, in its own task"
        ).toBe("true");
      }
      await user.pointer({ keys: "[/MouseLeft]", target: row });
      await waitForRows(container);
      expect(focusedRow(container), `${key} moved the focus off the row`).toBe("comment-2");
      expect(
        branch()?.getAttribute("aria-expanded"),
        `${key} closed the branch the row showed folded`
      ).toBe("true");
      expect(drawnRowIds(container)).toEqual(["comment-1", "comment-2", "reply-2", "ask-1"]);
    } finally {
      cleanUpInOrder(cleanup, realClock, () => frames.restore());
    }
  }
);

// A fold control's press keeps the focus where it was (`NodeRow.tsx`), so its row draws nothing
// at once of its own, and the act's task draws a row an arrival or a wait needs before the act's
// own rows, for as long as its time goes. So the act draws the row it is made from, where the
// page shows it with older props, apart from both: in the act's own task, before the page is
// painted, whatever else waits (`RowPaint`'s `endCommit`). Here End waits for the last row, which
// a read brought while the frames and the timers are held; the same read opened the path to a
// new open question under the folded branch; and the page's clock moves 100 ms for each row
// drawn and at nothing else, so the act's task has time for one row, which is End's.
test("a fold control's press draws its own row in the act's task, before a row a wait needs and past the act's time", async () => {
  setViewport(1440);
  const last = [addressedComment("comment-3", "The entry a read brought last.")];
  const frames = framesByHand();
  let clock: { readonly mockRestore: () => void } | undefined;
  try {
    jest.useFakeTimers();
    const view = renderTree(foldedOverQuestion([]));
    const { container } = view;
    const branch = () => rowsFor(container, "comment-2")[0];
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(focusedRow(container), "the page did not open on its first row").toBe("comment-1");
    view.reread(foldedOverQuestion([OPEN_QUESTION], last));
    await pressOnFocus("End");
    expect(rowsFor(container, "comment-3"), "End's row was drawn before its batch").toEqual([]);
    const control = branch()?.querySelector<HTMLElement>("button[data-node-bullet]");
    expect(
      control?.getAttribute("aria-label"),
      "the branch's row was drawn again in the read's commit"
    ).toBe(CONTROL_LABELS.unfold);
    clock = spyOn(performance, "now").mockImplementation(
      () => 100 * container.querySelectorAll("[data-node-row]").length
    );
    await act(async () => control?.click());
    expect(
      branch()?.getAttribute("aria-expanded"),
      "the pressed Unfold's row waited behind the rows a wait needs or past the act's time"
    ).toBe("true");
    expect(focusedRow(container), "the press gave its row the focus").not.toBe("comment-2");
    expect(rowsFor(container, "reply-2"), "the act's task drew past its time").toEqual([]);
    clock.mockRestore();
    clock = undefined;
    await waitForRows(container);
    expect(branch()?.getAttribute("aria-expanded")).toBe("true");
    expect(drawnRowIds(container)).toEqual([
      "comment-1",
      "comment-2",
      "reply-2",
      "ask-1",
      "comment-3",
    ]);
  } finally {
    cleanUpInOrder(
      cleanup,
      () => clock?.mockRestore(),
      realClock,
      () => frames.restore()
    );
  }
});

// A read that takes a row out and brings another, while no row waits to be drawn, draws the row
// it brings in its own commit, as far as one slice's time goes (`row-paint.ts`'s `ROW_SLICE_MS`).
// Queued behind the row it took out, that row left the page shorter than it stands before and
// after the read for as long as it waited, and at the page's foot the browser took the
// difference off the scroll, which no later draw gave back: a read that dropped the focused row,
// with no act of the reader's, scrolled the page. The frames and the timers are held, and with
// them the clock, so the read's one row is drawn within that time and no later task draws it.
test("a read that takes a row out and brings another while no row waits draws the row it brings in its own commit", async () => {
  setViewport(1440);
  const first = addressedComment("first", "The first entry.");
  const gone = addressedComment("gone", "The entry a read takes out.");
  const brought = addressedComment("brought", "The entry the read brings in its place.");
  const frames = framesByHand();
  try {
    jest.useFakeTimers();
    const view = renderTree(issueOf([first, gone]));
    const { container } = view;
    await frames.run();
    await jump(0);
    await frames.run();
    await jump(0);
    expect(focusedRow(container), "the page did not open on its first row").toBe("first");
    expect(
      container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`),
      "the first draw did not end"
    ).toBeNull();
    view.reread(issueOf([first, brought]));
    expect(drawnRowIds(container), "the read left the row it brings to a later task").toEqual([
      "first",
      "brought",
    ]);
    expect(
      container.querySelector(`[${ROW_PAINT_PENDING_ATTRIBUTE}]`),
      "the read left rows to draw"
    ).toBeNull();
    await waitForRows(container);
  } finally {
    cleanUpInOrder(cleanup, realClock, () => frames.restore());
  }
});

// A reader no focused row holds, at the outline's first row and the page's top, is at the top of
// the outline: the rows a later read draws above that row leave the page where it stands, as the
// browser's own scroll anchoring leaves a page at its top, and the row goes down the screen under
// them (`readers-row.ts`'s `readersRow`). Held there, the rows the reads drew as the page opened
// scrolled it down by their whole height. Here the reads have not all answered, so the page has
// put the focus on no row when the last of them draws two rows above the first.
test("rows a read draws above the outline's first row, with no row focused and the page at its top, leave the page at its top", async () => {
  setViewport(1440);
  const second = addressedComment("second", "The entry drawn first.");
  const brought = ["one", "two"].map((id) =>
    addressedComment(id, `The ${id} entry a read brought.`)
  );
  const page = rowsStackedOnThePage();
  try {
    const view = renderTree(issueOf([second]), { readsSettled: false });
    const { container } = view;
    const top = () => rowsFor(container, "second")[0]?.getBoundingClientRect().top;
    await waitForRows(container);
    expect(focusedRow(container), "the page took the focus before its reads answered").toBe(
      undefined
    );
    expect(top(), "the first row stood elsewhere than its draw put it").toBe(300);
    view.settle(issueOf([...brought, second]));
    await waitForRows(container);
    expect(drawnRowIds(container), "the read drew no rows above").toEqual(["one", "two", "second"]);
    expect(
      page.scrolled,
      "rows drawn above the outline's first row scrolled the page"
    ).not.toHaveBeenCalled();
    expect(top(), "the first row stood elsewhere than the rows drawn above put it").toBe(500);
  } finally {
    cleanUpInOrder(cleanup, () => page.restore());
  }
});
