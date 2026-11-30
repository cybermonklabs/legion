import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import type { BlockSchemaRead, LensKindRead } from "@legion/contracts";
import type { Transaction } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import {
  hashKey,
  notifyManager,
  type QueryClient,
  QueryClientProvider,
  useQueryClient,
} from "@tanstack/react-query";
import {
  act,
  cleanup,
  type RenderResult,
  render,
  renderHook,
  waitFor,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import {
  Profiler,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import * as Y from "yjs";

import { holdNotifications } from "../../../__tests__/commits";
import { installFakeLiveSockets } from "../../../__tests__/live-socket-harness";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { tellFeedEvent } from "../../../api/feed-listeners";
import { liveFeedUp, liveSocketFor } from "../../../api/live-socket";
import { issueAskThreadsQuery } from "../../../api/queries";
import type { Artifact, Ask, DispatchEvent, IssueDetails } from "../../../api/types";
import type { ConnectDocument } from "../../doc/connection";
import { bindRemoteMarks, createEditor, type EditorHandle } from "../../doc/editor";
import { DocumentRuntime, type DocumentRuntimeValue } from "../../doc/runtime";
import { compiledBlockSchema } from "../../doc/schema";
import { MarginProvider } from "../../margin/margin-context";
import { NOTHING_PUBLISHED } from "../../refs/reference-names";
import { parseIssuePath } from "../../refs/routes";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { useKeymapScope } from "../../shell/keymap";
import {
  issueDetails,
  KEY,
  READER_ACTOR,
  SPEC_DOCUMENT,
} from "../decisions-filter/decisions-fixtures";
import { DocumentAdmissionProvider } from "../document-admission";
import { DocumentStage, DocumentStages } from "../document-stage";
import { FocusedNodeProvider } from "../focused-node";
import { IssueTree } from "../IssueTree";
import { CLEARANCE } from "../identity-block";
import { issueAddress, pathToTarget, presetPath } from "../issue-address";
import * as issueTreeModel from "../issue-tree";
import { buildIssueTree, type TreeAsk, type TreeNode } from "../issue-tree";
import type { LensAct } from "../lenses/LensMenu";
import * as nodeRow from "../NodeRow";
import { NEW_ROW_FIELD_ATTRIBUTE } from "../node-caret";
import { framesByHand, waitInAct } from "../outline-fixtures";
import { OutlineWriterProvider } from "../outline-writer";
import { ANSWER_LINES, CONTROL_LABELS, LENS_WORDS, type Preset } from "../page-words";
import * as presets from "../presets";
import { EditorBox } from "../StagedDocument";
import { ProvidersSlot } from "../slots/providers";
import { StageSlot } from "../slots/stage";
import { AppProviders, focusedRow, stubReads } from "../slots/stage-fixtures";
import { nodeRowSelectorOf } from "../tree-focus";
import { CHILD_PAGE, treeRows } from "../tree-fold";
import { rowKeyOf } from "../tree-keys";
import { outlineQuery, type TreeAnswer, type TreeAnswerNode } from "../tree-read/tree-read";
import { treeReferences } from "../useIssueTree";
import type { OnEditing, OnEditor } from "../useNodeEditing";
import { roomCannotOpen } from "../useNodeEditing";
import {
  fixture,
  fragmentOf,
  type LiveBlock,
  type LiveRoom,
  liveRoom,
  NAMED,
  nodeOf,
  paragraphOf,
  renamed,
  roomBlock,
  signedIn,
} from "./graph-edit-fixtures";
import { useMoveKeyBridge } from "./move-keys";
import { useNewRowEditing } from "./new-row-editing";
import { drawNewRow, newRowsOf, useNewRows } from "./new-rows";
import {
  heldRead,
  nodeBusy,
  readOutlinesAgain,
  serverRead,
  useTakenTree,
  withNodeAt,
} from "./node-writes";
import { ROW_MENU_ATTRIBUTE } from "./RowMenu";
import { GRAPH_EDIT_META } from "./room-writes";
import { type NodeDrawnRow, type RowEdit, useRowEdits } from "./row-edits";

/**
 * The node menu of Graph's focused row, drawn in the outline as Graph draws it (`RowMenu.tsx`;
 * R1, R2, R6, R8 and R12 of this part's spec): the page's own stage at `/issues/CORE-1/graph`
 * under the page's providers (`slots/stage-fixtures.tsx`), its tree read answered by the server's
 * own answer of `__fixtures__/graph-edit.json`, and the two node routes and the lens catalogue
 * answered at `fetch` (`answerRequests`), so each request the menu sends is one the case answers
 * and counts. A request no case answered fails its test.
 *
 * The interface this file expects of `graph-edit/RowMenu.tsx` and its drawing (no word is written
 * here but through `page-words-r.ts`):
 *
 * - `RowMenu.tsx` exports `ROW_MENU_ATTRIBUTE`, the name of the data attribute (`"data-row-menu"`)
 *   that marks the menu's control, as `data-row-lens` marks Lens's.
 * - On the focused row of Graph, among the row's acts and after Copy reference, a button marked
 *   by it, named `CONTROL_LABELS.edit_menu`, `aria-haspopup="menu"`, `aria-expanded` as the menu stands. A
 *   press on it, or `m` while the row holds the focus, opens the menu, which draws as an element
 *   `role="menu"` of entries `role="menuitem"` in R1's order, and the focus goes to the first.
 * - An entry reads its word first (`CONTROL_LABELS.edit_*`; Lens's is `LENS_WORDS.act`). A grey
 *   entry is `aria-disabled="true"` and draws its reason (`ANSWER_LINES.grey_*`) inside the menu;
 *   it is reached by the arrows and picks nothing. Retype and Lens are submenus: Right opens one
 *   (a `role="menu"` of its own, its entries `role="menuitem"`), Left closes it and gives the
 *   focus back to its entry.
 * - Delete reads `CONTROL_LABELS.edit_delete` and `CONTROL_LABELS.delete_counting` while the dry
 *   run is out, then `CONTROL_LABELS.edit_delete`, the count and `CONTROL_LABELS.delete_rows` (or
 *   `delete_row`): "Delete 4 rows". A refused dry run greys it with the refusal's words; a failed
 *   one greys it and draws `ANSWER_LINES.delete_count_failed` as a button whose press asks again.
 * - A pick of Delete opens a dialog (`role="dialog"`, `features/project/ConfirmDialog.tsx`) titled
 *   `ANSWER_LINES.delete_confirm_title`, whose body reads `ANSWER_LINES.confirm_takes`, the count
 *   and the unit; its buttons are `CONTROL_LABELS.confirm_delete` and Cancel.
 * - A refusal of a move or a delete draws `refusalLine`'s text in a `role="status"` element of the
 *   row; the fallback line is a button.
 */

const converted = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
const unconverted = renamed(
  fixture.tree.unconverted.person.body,
  "<unconverted>"
) as unknown as TreeAnswer;
const moved = fixture.moved;
const deleted = fixture.deleted;

const STATEMENT_1 = nodeOf(converted, "<statement-1>");
const STATEMENT_2 = nodeOf(converted, "<statement-2>");
const STATEMENT_3 = nodeOf(converted, "<statement-3>");
const DECISION = nodeOf(converted, "<decision>");
const CRITERION = nodeOf(converted, "<criterion>");
const CHECK_AGENT = nodeOf(converted, "<check-agent>");

/** The id the outline gives the row of `node`: a block of a document its address inside the issue
 *  (`blockNodeId`), its document's slug and its block id; a block of the issue's own fragment its
 *  read id. */
function rowId(node: TreeAnswerNode): string {
  return node.document === undefined || node.document === null
    ? node.id
    : `${node.document.slug}#b-${node.block_id}`;
}

// What stands in for the page's other reads, which the outline's draw needs and no case is about.
let stubs: { mockRestore(): void }[] = [];
// The live feeds a case put up (`liveFeedOn`), each ended once its page is gone.
const feeds: (() => void)[] = [];
beforeEach(() => {
  stubs = stubReads();
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
  for (const end of feeds.splice(0)) end();
});

/** One answer of a route: its status and body as the fixture holds them, held until `gate`
 *  settles where it has one, and told to `returned` as it goes back to the page. */
interface Reply {
  readonly status: number;
  readonly body: unknown;
  readonly gate?: Promise<void>;
  readonly returned?: () => void;
}

/** What one request to a node route carried. */
interface Sent {
  readonly id: string;
  readonly ifMatch: string | null;
  readonly dryRun: boolean;
  readonly expected: string | null;
  readonly body: unknown;
}

/** Answers the two node routes of the issue with the next of each list, keeping each request as it
 *  came. A request with no answer left is an error of the case. */
function answerNodeRoutes(
  replies: { readonly patches?: readonly Reply[]; readonly deletes?: readonly Reply[] } = {}
): { readonly patches: Sent[]; readonly deletes: Sent[] } {
  const sent = { deletes: [] as Sent[], patches: [] as Sent[] };
  const waiting = { deletes: [...(replies.deletes ?? [])], patches: [...(replies.patches ?? [])] };
  async function take(
    kind: "patches" | "deletes",
    request: Request,
    id: unknown
  ): Promise<Response> {
    const url = new URL(request.url);
    const text = await request.text();
    sent[kind].push({
      body: text === "" ? null : JSON.parse(text),
      dryRun: url.searchParams.get("dry_run") === "true",
      expected: url.searchParams.get("expected_count"),
      id: decodeURIComponent(String(id)),
      ifMatch: request.headers.get("If-Match"),
    });
    const reply = waiting[kind].shift();
    if (reply === undefined) throw new Error(`a ${kind} request came that no answer was left for`);
    await reply.gate;
    reply.returned?.();
    return Response.json(renamed(reply.body), { status: reply.status });
  }
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, ({ params, request }) =>
      take("patches", request, params.id)
    ),
    http.delete(`/api/v1/issues/${KEY}/nodes/:id`, ({ params, request }) =>
      take("deletes", request, params.id)
    )
  );
  return sent;
}

/** The reads of the tree the page made, each by the query it named. */
interface TreeReads {
  readonly queries: {
    readonly view?: string;
    readonly cursor?: string;
    readonly kind?: string[];
  }[];
  /** How many of them were Graph's own read: the whole tree, no view, no kind, no cursor. */
  readonly outline: () => number;
}

/** The supertag of the nodes each view of the tree read is the query of: those nodes stand in the
 *  view's answer as the query's own (`role: "query"`), the issue stands beside them, and no other
 *  node does. The fixture holds no read of a view, so a case that draws one is answered from the
 *  whole read in that shape. */
const VIEW_OWN: Readonly<Record<string, string>> = {
  plan: "plan_task",
  spec: "requirement",
  verification: "check",
};

function viewOf(answer: TreeAnswer, view: string): TreeAnswer {
  const own = VIEW_OWN[view];
  if (own === undefined) return answer;
  const nodes = (answer.nodes ?? []).flatMap((node): TreeAnswerNode[] => {
    if (node.supertag === own) return [{ ...node, role: "query" }];
    return node.kind === "issue" && node.id === answer.issue ? [node] : [];
  });
  return { ...answer, nodes, view };
}

/** Answers the page's tree reads with `first`, and each read of the outline after the first with
 *  `later` where a case holds them (a read that never answers leaves the outline as the page drew
 *  it from `first`). */
function answerTreeReads(first: TreeAnswer = converted, later?: Promise<TreeAnswer>): TreeReads {
  const queries: TreeReads["queries"][number][] = [];
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    queries.push(query);
    const outline = queries.filter(isOutline).length;
    if (isOutline(query) && outline > 1 && later !== undefined) return later;
    return query.view === undefined ? first : viewOf(first, query.view);
  });
  return { outline: () => queries.filter(isOutline).length, queries };
}

function isOutline(query: { view?: string; cursor?: string; kind?: string[] }): boolean {
  return query.view === undefined && query.cursor === undefined && query.kind === undefined;
}

/** A read that never answers: what a case leaves the page's re-reads at to read the outline as the
 *  page drew it from an answer. */
const NEVER = Promise.withResolvers<TreeAnswer>().promise;

/** One lens kind of the catalogue. */
function kind(id: string, words: string): LensKindRead {
  return { id, ref: `dispatch://lens_kind/${id}`, sources: null, words };
}

/** The lens catalogue (`GET /api/v1/schema/blocks`), which Lens's submenu reads when it opens. */
const CATALOGUE: readonly LensKindRead[] = [
  kind("trade-off", "trade-off analysis"),
  kind("pre-mortem", "pre-mortem"),
  kind("inversion", "inversion"),
];

function answerCatalogue(): void {
  const schema: BlockSchemaRead = { lens_kinds: [...CATALOGUE], types: [], version: 1 };
  answerRequests(http.get("/api/v1/schema/blocks", () => Response.json(schema)));
}

/** The page's stage at the address the router holds, under the page's own providers and its
 *  issue scope, as the page's root draws it. */
function Stage({ issue }: { issue: IssueDetails }): ReactNode {
  useKeymapScope("issue");
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={issue} route={route}>
      <StageSlot issue={issue} route={route} />
    </ProvidersSlot>
  );
}

/** The live feed of `client` up, as the shell's event feed holds it on the page: its socket open,
 *  and the feed's subscription on it started by Dispatch (`events_start`), as
 *  `useIssueTree.test.tsx`'s `liveFeedOn` puts it up. With it up, the end of a write of the issue
 *  reads again only what the write left owed (`tree-read.ts`' `subscribeTreeFreshness`), as on
 *  the page; with no feed, the harness's default, it reads every outline again. The feed ends,
 *  and the page's WebSocket is put back, after the case. */
function liveFeedOn(client: QueryClient): void {
  const sockets = installFakeLiveSockets();
  const live = liveSocketFor(client);
  feeds.push(() => {
    live.close();
    sockets.restore();
  });
  live.subscribeEvents({ onEvent: () => undefined, onStart: () => undefined, since: () => null });
  const socket = sockets.latest();
  act(() => socket.open());
  const { sub } = socket.subscribed("events");
  act(() => socket.receive({ type: "events_start", sub, since: "1", replay_complete: true }));
  expect(liveFeedUp(client), "the live feed is not up").toBe(true);
}

/** The page at `path` (Graph's where none is given) for `issue`, under `client`; its tree reads
 *  are answered as the case's `answerTreeReads` set them, and its documents are opened by
 *  `runtime` where a case gives one. */
function draw(
  path = `/issues/${KEY}/graph`,
  issue: IssueDetails = issueDetails(),
  client: QueryClient = signedIn(),
  runtime?: DocumentRuntimeValue
): RenderResult {
  const stage = <Stage issue={issue} />;
  return render(
    <MemoryRouter initialEntries={[path]}>
      <AppProviders client={client}>
        {runtime === undefined ? (
          stage
        ) : (
          <DocumentRuntime.Provider value={runtime}>{stage}</DocumentRuntime.Provider>
        )}
      </AppProviders>
    </MemoryRouter>
  );
}

function rowOf(view: RenderResult, node: TreeAnswerNode): HTMLElement | null {
  return view.container.querySelector<HTMLElement>(
    `[data-node-row][data-node-id="${CSS.escape(rowId(node))}"]`
  );
}

/** Focuses the row of `node` once it is drawn, as `j` or a press does. */
async function focusRow(view: RenderResult, node: TreeAnswerNode): Promise<HTMLElement> {
  const row = await waitFor(() => {
    const drawn = rowOf(view, node);
    if (drawn === null) throw new Error(`no row is drawn for ${node.id} (${rowId(node)})`);
    return drawn;
  });
  act(() => row.focus());
  return row;
}

/** The menu's control on the focused row. */
async function menuControl(view: RenderResult): Promise<HTMLElement> {
  return waitFor(() => {
    const control = view.container.querySelector<HTMLElement>(`button[${ROW_MENU_ATTRIBUTE}]`);
    if (control === null || control.textContent !== CONTROL_LABELS.edit_menu) {
      throw new Error("the focused row draws no menu control");
    }
    return control;
  });
}

function menuOf(view: RenderResult): HTMLElement | null {
  return view.container.querySelector<HTMLElement>('[role="menu"]');
}

/** The entries of the open menu itself, in the order it draws them: the entries of a submenu
 *  are not among them. */
function entriesOf(view: RenderResult): HTMLElement[] {
  const menu = menuOf(view);
  if (menu === null) return [];
  return [...menu.querySelectorAll<HTMLElement>('[role="menuitem"]')].filter(
    (entry) => entry.closest('[role="menu"]') === menu
  );
}

/** The entry that reads `word` first. */
function entry(view: RenderResult, word: string): HTMLElement {
  const found = entriesOf(view).find((each) => (each.textContent ?? "").startsWith(word));
  if (found === undefined) throw new Error(`the menu holds no entry that reads ${word}`);
  return found;
}

const ENTRY_WORDS = [
  CONTROL_LABELS.edit_new_below,
  CONTROL_LABELS.edit_new_under,
  CONTROL_LABELS.edit_retype,
  CONTROL_LABELS.edit_indent,
  CONTROL_LABELS.edit_outdent,
  CONTROL_LABELS.edit_move_up,
  CONTROL_LABELS.edit_move_down,
  CONTROL_LABELS.edit_delete,
  LENS_WORDS.act,
];

const isGrey = (each: HTMLElement) => each.getAttribute("aria-disabled") === "true";

/** The row of `node` focused, and its menu opened by a press on its control. */
async function openMenu(
  view: RenderResult,
  user: UserEvent,
  node: TreeAnswerNode = STATEMENT_3
): Promise<HTMLElement> {
  const row = await focusRow(view, node);
  await user.click(await menuControl(view));
  await waitFor(() => expect(menuOf(view)).not.toBeNull());
  return row;
}

/** The node id of each row the page draws, in the order it draws them. */
function rowIds(view: RenderResult): string[] {
  return [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
    (row) => row.dataset.nodeId ?? ""
  );
}

/** The node id of the row the outline draws as its one tab stop - the row it holds the focus on
 *  (`IssueTree.tsx`'s `tabStop`) - or undefined where it draws none. */
function tabStopRow(view: RenderResult): string | undefined {
  const stop = view.container.querySelector<HTMLElement>('[data-node-row][tabindex="0"]');
  return stop?.dataset.nodeId;
}

// R12: no request to the node routes is made by the first load of Graph, whatever rows it draws,
// and none by a row's taking the focus.
test("Graph's first load sends no node request", async () => {
  const reads = answerTreeReads();
  const sent = answerNodeRoutes();
  const view = draw();
  await focusRow(view, STATEMENT_3);
  await waitInAct(50);
  expect(reads.outline(), "Graph's read is made once").toBe(1);
  expect(sent.patches).toEqual([]);
  expect(sent.deletes, "a dry run was sent before a menu opened").toEqual([]);
});

test("the menu holds nine entries in R1's order on a converted issue and Lens alone on another", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user);
  const read = entriesOf(view).map((each) => each.textContent ?? "");
  expect(read).toHaveLength(ENTRY_WORDS.length);
  for (const [at, word] of ENTRY_WORDS.entries()) {
    expect(read[at]?.startsWith(word), `entry ${at} reads ${read[at]}, not ${word}`).toBe(true);
  }
  view.unmount();

  // An issue the conversion has not reached: the menu holds Lens alone.
  answerTreeReads(unconverted);
  const other = draw();
  await openMenu(other, user, nodeOf(unconverted, "<unconverted-statement>"));
  expect(entriesOf(other).map((each) => each.textContent)).toEqual([LENS_WORDS.act]);
});

/** The reads of the spec's document that a view's key may start (Tab on a row of a view opens the
 *  document's editor): the document, its blocks and the reader's place in it, answered empty so a
 *  key's effect on the document is none of this case's. */
function answerDocuments(): void {
  answerRequests(
    http.get("/api/v1/artifacts/:id", () => Response.json(issueDetails().artifacts?.[0])),
    http.get("/api/v1/artifacts/:id/blocks", () => Response.json([])),
    http.get("/api/v1/me/documents/:id/read", () => Response.json({}))
  );
}

// R10 and R4: `m` is taken while the outline has the focus, and the keys of the moves in Graph
// with the caret in a block. Conversation and each filter keep their own keys: no node menu, and
// nothing written.
test("each key of this part acts only where R4 and R10 say", async () => {
  const user = userEvent.setup();
  const keys = [
    "m",
    "{Tab}",
    "{Shift>}{Tab}{/Shift}",
    "{Alt>}{Shift>}{ArrowUp}{/Shift}{/Alt}",
    "{Alt>}{Shift>}{ArrowDown}{/Shift}{/Alt}",
  ];
  for (const preset of ["conversation", "spec", "verification", "plan", "decisions"] as Preset[]) {
    answerTreeReads();
    answerDocuments();
    const sent = answerNodeRoutes();
    const view = draw(presetPath(KEY, preset));
    const row = await waitFor(
      () => {
        const first = view.container.querySelector<HTMLElement>("[data-node-row]");
        if (first === null) throw new Error(`${preset} draws no row`);
        return first;
      },
      { timeout: 10_000 }
    );
    for (const key of keys) {
      act(() => row.focus());
      await user.keyboard(key);
      expect(menuOf(view), `${key} opened a menu in ${preset}`).toBeNull();
    }
    await waitInAct(50);
    expect(sent.patches, `a key wrote in ${preset}`).toEqual([]);
    expect(sent.deletes, `a key asked the server in ${preset}`).toEqual([]);
    view.unmount();
  }
  // In Graph `m` opens it from a row, and from nowhere else: with the focus on a control outside
  // the outline it opens none and sends nothing. The page gives its first row the focus once its
  // reads settle, after its first draw, so the case waits for that focus before it moves the focus
  // out.
  answerTreeReads();
  const sent = answerNodeRoutes();
  const graph = draw();
  await waitFor(() => expect(focusedRow(), "the page gave no row the focus").toBeDefined());
  const outside = document.createElement("button");
  outside.type = "button";
  document.body.append(outside);
  try {
    act(() => outside.focus());
    expect(document.activeElement, "the focus is not on the control outside Graph").toBe(outside);
    await user.keyboard("m");
    expect(menuOf(graph), "m opened a menu from a control outside Graph").toBeNull();
    await waitInAct(50);
    expect(sent.patches, "m outside Graph wrote").toEqual([]);
    expect(sent.deletes, "m outside Graph asked the server").toEqual([]);
  } finally {
    outside.remove();
  }
});

test("m opens the node menu on the focused row", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  const row = await focusRow(view, STATEMENT_3);
  expect(menuOf(view)).toBeNull();
  await user.keyboard("m");
  await waitFor(() => expect(menuOf(view)).not.toBeNull());
  expect(entriesOf(view)[0], "the focus goes to the first entry").toHaveFocus();
  expect(row.contains(menuOf(view)), "the menu is the focused row's").toBe(true);
});

test("a press on the menu control opens the menu", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await focusRow(view, STATEMENT_3);
  const control = await menuControl(view);
  expect(control.getAttribute("aria-expanded")).toBe("false");
  await user.click(control);
  await waitFor(() => expect(menuOf(view)).not.toBeNull());
  expect(control.getAttribute("aria-expanded")).toBe("true");
  expect(entriesOf(view)[0]).toHaveFocus();
});

/** The page's `issue` scope, which every key of the tree is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** The outline alone, as the page's body draws it: `IssueTree` over the tree `buildIssueTree`
 *  makes of the fixture's read, under the page's keymap and the providers a row's editing needs,
 *  with no editor behind it. The page publishes what it does while its names read is out: every
 *  reference the tree cites, asked for and not yet answered (`useIssueTree.ts`'
 *  `treeReferences`), so no row reads one itself. `edited` keeps each document the tree put the
 *  caret in, and `undefined` where the caret leaves (`onEditing`). */
function drawOutline(): { readonly edited: (string | undefined)[]; readonly view: RenderResult } {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, converted);
  const edited: (string | undefined)[] = [];
  const root = buildIssueTree({ issue: issueDetails(), tree: converted });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}/graph`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <FocusedNodeProvider>
              <DocumentAdmissionProvider>
                <DocumentStages>
                  <IssueScope />
                  <IssueTree
                    artifacts={new Map([[SPEC_DOCUMENT.slug, SPEC_DOCUMENT]])}
                    context={new Set()}
                    emptyLine={undefined}
                    focusReveal={false}
                    holdsEscape={false}
                    isClosed={false}
                    onEditing={(artifactId) => edited.push(artifactId)}
                    published={{ ...NOTHING_PUBLISHED, asked: new Set(treeReferences(root)) }}
                    readsHeld
                    readsSettled
                    reveal={undefined}
                    root={root}
                    rootRow
                  />
                </DocumentStages>
              </DocumentAdmissionProvider>
            </FocusedNodeProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { edited, view };
}

// R1: from the caret, Escape gives the focus to the row first, which is the tree's own
// `tree-leave-caret` (the caret is where `onEditing` says the tree put it); then `m` opens the menu.
test("Escape from the caret gives the focus to the row", async () => {
  const user = userEvent.setup();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const { edited, view } = drawOutline();
  const row = await focusRow(view, STATEMENT_3);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(edited.at(-1), "Enter put no caret in the row").toBeDefined());
  await user.keyboard("{Escape}");
  await waitFor(() => expect(edited.at(-1), "Escape left the caret in the row").toBeUndefined());
  expect(row, "the focus is on the row").toHaveFocus();
  expect(menuOf(view), "the Escape opened the menu").toBeNull();
  await user.keyboard("m");
  await waitFor(() => expect(menuOf(view)).not.toBeNull());
});

// R1: the arrows move through every entry, a grey one included, and Home and End go to the ends.
// The first statement has no sibling above, so its Indent and Move up are grey.
test("the arrows reach every entry, grey ones included", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user, STATEMENT_1);
  const all = entriesOf(view);
  expect(all[0]).toHaveFocus();
  for (const [at, each] of all.entries()) {
    expect(each, `ArrowDown did not reach entry ${at}`).toHaveFocus();
    await user.keyboard("{ArrowDown}");
  }
  // Past the last entry the focus goes round to the first, as the menu pattern has it.
  expect(all[0]).toHaveFocus();
  await user.keyboard("{ArrowUp}");
  expect(all[all.length - 1], "ArrowUp from the first").toHaveFocus();
  await user.keyboard("{Home}");
  expect(all[0]).toHaveFocus();
  await user.keyboard("{End}");
  expect(all[all.length - 1]).toHaveFocus();
  expect(
    all
      .filter(isGrey)
      .some((each) => (each.textContent ?? "").startsWith(CONTROL_LABELS.edit_indent))
  ).toBe(true);
});

test("Right opens a submenu and Left closes it", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerCatalogue();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user);
  const lens = entry(view, LENS_WORDS.act);
  act(() => lens.focus());
  await user.keyboard("{ArrowRight}");
  await waitFor(() => expect(view.container.querySelectorAll('[role="menu"]')).toHaveLength(2));
  const submenu = view.container.querySelectorAll<HTMLElement>('[role="menu"]')[1];
  const first = submenu?.querySelector<HTMLElement>('[role="menuitem"]');
  await waitFor(() => expect(first, "the focus goes to the first kind").toHaveFocus());
  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(view.container.querySelectorAll('[role="menu"]')).toHaveLength(1));
  expect(lens, "Left gives the focus back to its entry").toHaveFocus();
});

test("a grey entry cannot be picked", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user, STATEMENT_1);
  const indent = entry(view, CONTROL_LABELS.edit_indent);
  expect(isGrey(indent)).toBe(true);
  act(() => indent.focus());
  await user.keyboard("{Enter}");
  await user.click(indent);
  await waitInAct(50);
  expect(sent.patches, "a grey entry wrote").toEqual([]);
  expect(menuOf(view), "a pick of a grey entry closed the menu").not.toBeNull();
});

test("a pick closes the menu and gives the focus back", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run], patches: [moved.indent] });
  const view = draw();
  await openMenu(view, user);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(menuOf(view), "the pick left the menu open").toBeNull();
  await waitFor(() => expect(focusedRow(), "the focus is not on the row").toBe(rowId(STATEMENT_3)));
});

test("Escape closes the menu", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  const row = await openMenu(view, user);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(menuOf(view)).toBeNull());
  expect(row, "the focus is back on the row").toHaveFocus();
});

// R2: a grey entry stays in the menu and in its order, says why, and is in the arrows' path.
test("the menu greys an entry with its reason and keeps it in the arrows' path", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user, STATEMENT_1);
  const menu = menuOf(view);
  const entries = entriesOf(view);
  expect(entries.map((each, at) => each.textContent?.startsWith(ENTRY_WORDS[at] ?? "?"))).toEqual(
    ENTRY_WORDS.map(() => true)
  );
  expect(isGrey(entry(view, CONTROL_LABELS.edit_indent))).toBe(true);
  expect(isGrey(entry(view, CONTROL_LABELS.edit_move_up))).toBe(true);
  expect(isGrey(entry(view, CONTROL_LABELS.edit_move_down))).toBe(false);
  expect(menu?.textContent).toContain(ANSWER_LINES.grey_no_sibling_above);
  expect(menu?.textContent).toContain(ANSWER_LINES.grey_first);
  expect(menu?.textContent, "Retype on a statement says only a paragraph takes a kind").toContain(
    ANSWER_LINES.grey_not_paragraph
  );
  // A node of a kind R2 does not admit, this issue's decision: every editing entry is grey, and
  // says which kinds are edited here.
  view.unmount();
  answerTreeReads();
  const other = draw();
  await openMenu(other, user, DECISION);
  expect(entriesOf(other).filter(isGrey).length).toBeGreaterThanOrEqual(7);
  expect(menuOf(other)?.textContent).toContain(ANSWER_LINES.grey_kind);
});

test("the Lens submenu holds W's kinds", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerCatalogue();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user);
  await user.click(entry(view, LENS_WORDS.act));
  await waitFor(() => expect(view.container.querySelectorAll('[role="menu"]')).toHaveLength(2));
  const submenu = view.container.querySelectorAll<HTMLElement>('[role="menu"]')[1];
  await waitFor(() =>
    expect(
      [...(submenu?.querySelectorAll('[role="menuitem"]') ?? [])].map((each) => each.textContent)
    ).toEqual(CATALOGUE.map((one) => expect.stringContaining(one.words)))
  );
});

// R4: a folded new parent unfolds, so the row stays in view.
test("a folded new parent unfolds", async () => {
  const user = userEvent.setup();
  // The re-read never answers, so the outline stays as the answer of the move draws it.
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run], patches: [moved.indent] });
  const view = draw();
  await focusRow(view, STATEMENT_2);
  // Fold the second statement: its check is no longer drawn.
  if (rowOf(view, CHECK_AGENT) !== null) await user.keyboard("{ArrowLeft}");
  await waitFor(() =>
    expect(rowOf(view, CHECK_AGENT), "the second statement did not fold").toBeNull()
  );
  await openMenu(view, user, STATEMENT_3);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  // The node stands under the folded statement now, and its row is drawn: the statement unfolded.
  await waitFor(() =>
    expect(rowOf(view, STATEMENT_3), "the moved row is not drawn").not.toBeNull()
  );
  expect(rowOf(view, CHECK_AGENT), "the second statement stayed folded").not.toBeNull();
});

// R8: any other code, a 5xx and no answer draw one line that says the change was not made, and a
// press on it tries the act again. The server gives no such code, so the answer is made here.
test("a press on the fallback line tries the act again", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ body: { code: "TEAPOT", error: "short and stout" }, status: 418 }, moved.indent],
  });
  const view = draw();
  await openMenu(view, user);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  const line = await waitFor(() => {
    const found = [...view.container.querySelectorAll<HTMLElement>('[role="status"] button')].find(
      (each) => (each.textContent ?? "").includes(ANSWER_LINES.not_made)
    );
    if (found === undefined) throw new Error("the row draws no fallback line");
    return found;
  });
  expect(line.textContent).toContain("TEAPOT");
  await user.click(line);
  await waitFor(() => expect(sent.patches, "the press did not try the act again").toHaveLength(2));
  expect(sent.patches[1]?.ifMatch).toBe(sent.patches[0]?.ifMatch);
  expect(sent.patches[1]?.body).toEqual(sent.patches[0]?.body);
});

/** `held` as the server reads it once it took the move `answer` of `node`, made since the page
 *  read `held`: the node and what stands under it, which the walk keeps together, under the
 *  answer's `parent`, first among that parent's children - an `after` of null, on a block of the
 *  spec, whose band stands first under any parent (the tree model's R7) - with the answer's
 *  `placement_seq`, and the parent named as the read names it on the children it holds already;
 *  every other node as `held` holds it. The parent holds no conversation node, which the walk
 *  reads before its ranked children. */
function movedRead(
  held: TreeAnswer,
  node: TreeAnswerNode,
  answer: {
    readonly after: string | null;
    readonly parent: string;
    readonly placement_seq: unknown;
  }
): TreeAnswer {
  const nodes = held.nodes ?? [];
  const at = nodes.indexOf(node);
  if (answer.after !== null || node.document?.slug !== SPEC_DOCUMENT.slug || at === -1) {
    throw new Error(`movedRead places a block of the spec first under its parent, not ${node.id}`);
  }
  const inside = new Set([node.id]);
  let end = at + 1;
  for (; end < nodes.length; end += 1) {
    const parent = nodes[end]?.parent;
    if (parent === null || parent === undefined || !inside.has(parent.id)) break;
    inside.add(nodes[end]?.id ?? "");
  }
  const rest = [...nodes.slice(0, at), ...nodes.slice(end)];
  const parentAt = rest.findIndex((each) => each.id === answer.parent);
  const ref = rest.find((each) => each.parent?.id === answer.parent)?.parent;
  if (parentAt === -1 || ref === null || ref === undefined) {
    throw new Error(`the read holds no parent ${answer.parent} with a child under it`);
  }
  const placed: TreeAnswerNode = {
    ...node,
    parent: ref,
    placement_seq: answer.placement_seq as TreeAnswerNode["placement_seq"],
  };
  return {
    ...held,
    nodes: [
      ...rest.slice(0, parentAt + 1),
      placed,
      ...nodes.slice(at + 1, end),
      ...rest.slice(parentAt + 1),
    ],
  };
}

/** The row the page draws of `child` right under the row of `parent`, by its key, or null. */
function rowUnder(
  view: RenderResult,
  parent: TreeAnswerNode,
  child: TreeAnswerNode
): HTMLElement | null {
  const rows = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
  return (
    rows.find(
      (row, at) =>
        row.dataset.nodeId === rowId(child) && parentRow(rows, at)?.dataset.nodeId === rowId(parent)
    ) ?? null
  );
}

/** The row `rows` draws `rows[at]` under: the nearest row before it at a level above its own
 *  (`aria-level`), which is what the outline draws a row under. Undefined for a row at the
 *  outline's top level, which stands under the issue and under no row. A row's key says it no
 *  more: a row under no node that sits under two parents is told apart by its node
 *  (`rowKeyOf`). */
function parentRow(rows: readonly HTMLElement[], at: number): HTMLElement | undefined {
  const level = Number(rows[at]?.getAttribute("aria-level") ?? "0");
  for (let above = at - 1; above >= 0; above -= 1) {
    if (Number(rows[above]?.getAttribute("aria-level") ?? "0") < level) return rows[above];
  }
  return undefined;
}

// R8: a 412 says the node moved since the page read it and reads the tree again, which draws the
// node where the server holds it, under another parent; the focus stays on the node's row there,
// where the reader was, and the move queued behind the refused one, from the menu opened again,
// is dropped unsent. The 412 is the fixture's: the third statement's Indent sent with the
// `placement_seq` the page read before that same Indent was taken, whose answer the read again
// draws. The live feed is up, as on the page, so the refusal reads the outline once.
test("a 412 keeps the focus on the row where the server holds it", async () => {
  const user = userEvent.setup();
  const precondition = fixture.refused.PRECONDITION_FAILED;
  const refused = Promise.withResolvers<void>();
  const reads = answerTreeReads(
    converted,
    refused.promise.then(() => movedRead(converted, STATEMENT_3, moved.indent.body))
  );
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run, deleted.dry_run],
    patches: [{ ...precondition, gate: out.promise, returned: () => refused.resolve() }],
  });
  const client = signedIn();
  liveFeedOn(client);
  const view = draw(undefined, undefined, client);
  await openMenu(view, user);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  // While the Indent is out, a second move waits behind it, picked from the menu opened again:
  // Outdent, since the Indent is drawn at its press, first under the second statement, where Move
  // up is grey.
  await user.click(await menuControl(view));
  await waitFor(() => expect(menuOf(view)).not.toBeNull());
  await user.click(entry(view, CONTROL_LABELS.edit_outdent));
  await waitFor(() =>
    expect(focusedRow(), "the pick left the focus off the row").toBe(rowId(STATEMENT_3))
  );
  out.resolve();
  // The read again draws the third statement under the second, and the focus is on that row.
  const under = await waitFor(() => {
    const found = rowUnder(view, STATEMENT_2, STATEMENT_3);
    if (found === null) throw new Error("the read again draws no row of it under the second");
    return found;
  });
  await waitFor(() => expect(document.activeElement, "the focus left the row").toBe(under));
  expect(under.textContent, "the row says the node moved and one move was not sent").toContain(
    `${ANSWER_LINES.refused_precondition_failed} 1 ${ANSWER_LINES.dropped_move}`
  );
  await waitInAct(50);
  expect(document.activeElement, "the focus did not stay on the refused row").toBe(under);
  expect(sent.patches, "the queued move was sent").toEqual([
    {
      body: precondition.request.body,
      dryRun: false,
      expected: null,
      id: "<statement-3>",
      ifMatch: precondition.request.if_match,
    },
  ]);
  expect(reads.outline(), "the refusal did not read the outline once").toBe(2);
});

/** The row the page draws of `child` right under the row of `parent`, once it is drawn. */
function drawnUnder(
  view: RenderResult,
  parent: TreeAnswerNode,
  child: TreeAnswerNode
): Promise<HTMLElement> {
  return waitFor(() => {
    const found = rowUnder(view, parent, child);
    if (found === null) throw new Error(`no row of ${child.id} is drawn under ${parent.id}`);
    return found;
  });
}

// R2: the focus follows the row of a refused move through both of its moves. The Indent, picked
// from the menu with nothing queued behind it, is drawn at its press under the second statement,
// focused; its 412 draws the row back at its held place, under the criterion, and the focus with
// it; and the one read of the loaded pages after the refusal draws the row where the server holds
// it, under the second statement, where another writer's Indent took it, and the focus there
// too, where it stays. The 412 is the fixture's, as above, and the live feed is up.
test("a 412 of a move drawn at its new place keeps the focus on the row through its move back and its move where the server holds it", async () => {
  const user = userEvent.setup();
  const precondition = fixture.refused.PRECONDITION_FAILED;
  const read = Promise.withResolvers<void>();
  const reads = answerTreeReads(
    converted,
    read.promise.then(() => movedRead(converted, STATEMENT_3, moved.indent.body))
  );
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ ...precondition, gate: out.promise }],
  });
  const client = signedIn();
  liveFeedOn(client);
  const view = draw(undefined, undefined, client);
  await openMenu(view, user);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  const pressed = await drawnUnder(view, STATEMENT_2, STATEMENT_3);
  await waitFor(() => expect(document.activeElement, "the press left the row").toBe(pressed));
  out.resolve();
  const back = await drawnUnder(view, CRITERION, STATEMENT_3);
  await waitFor(() =>
    expect(document.activeElement, "the focus did not follow the row back").toBe(back)
  );
  expect(back.textContent).toContain(ANSWER_LINES.refused_precondition_failed);
  await waitFor(() => expect(reads.outline(), "the refusal read no outline").toBe(2));
  read.resolve();
  const held = await drawnUnder(view, STATEMENT_2, STATEMENT_3);
  await waitFor(() =>
    expect(
      document.activeElement,
      "the focus did not follow the row where the server holds it"
    ).toBe(held)
  );
  await waitInAct(50);
  expect(document.activeElement, "the focus left the row").toBe(held);
  expect(reads.outline(), "the refusal read the outline more than once").toBe(2);
});

// R6, the dry run's table: closed -> counting -> (failed -> counting) -> ready.
test("delete reads counting while the dry run is out and asks again after a failed read", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [
      { ...deleted.dry_run, gate: out.promise },
      { body: { code: "UNAVAILABLE", error: "the read is refused" }, status: 503 },
      deleted.dry_run,
    ],
  });
  const view = draw();
  await openMenu(view, user);
  await waitFor(() => expect(sent.deletes).toHaveLength(1));
  const counting = entry(view, CONTROL_LABELS.edit_delete);
  expect(counting.textContent).toBe(
    `${CONTROL_LABELS.edit_delete} ${CONTROL_LABELS.delete_counting}`
  );
  expect(isGrey(counting), "Delete is pickable while the count is out").toBe(true);
  out.resolve();
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toBe(
      `${CONTROL_LABELS.edit_delete} ${deleted.dry_run.body.count} ${CONTROL_LABELS.delete_rows}`
    )
  );
  // Closed and opened again, the menu asks again; the second answer fails.
  await user.keyboard("{Escape}");
  await user.click(await menuControl(view));
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  const line = await waitFor(() => {
    const found = [...view.container.querySelectorAll<HTMLElement>("button")].find(
      (each) => each.textContent === ANSWER_LINES.delete_count_failed
    );
    if (found === undefined) throw new Error("no line says the count could not be read");
    return found;
  });
  expect(isGrey(entry(view, CONTROL_LABELS.edit_delete))).toBe(true);
  // A press on the line asks again.
  await user.click(line);
  await waitFor(() => expect(sent.deletes).toHaveLength(3));
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toContain(
      String(deleted.dry_run.body.count)
    )
  );
  expect(
    sent.deletes.every((each) => each.dryRun),
    "a request was no dry run"
  ).toBe(true);
});

test("a node R2 greys sends no dry run", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  const sent = answerNodeRoutes();
  const view = draw();
  await openMenu(view, user, DECISION);
  const grey = entry(view, CONTROL_LABELS.edit_delete);
  expect(isGrey(grey)).toBe(true);
  expect(menuOf(view)?.textContent).toContain(ANSWER_LINES.grey_kind);
  await waitInAct(50);
  expect(sent.deletes, "the menu sent a dry run for a node R2 greys").toEqual([]);
});

test("delete names the dry run's count", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  await openMenu(view, user);
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toBe(
      `${CONTROL_LABELS.edit_delete} 4 ${CONTROL_LABELS.delete_rows}`
    )
  );
  expect(deleted.dry_run.body.count).toBe(4);
  expect(isGrey(entry(view, CONTROL_LABELS.edit_delete))).toBe(false);
  // One dry run, the node's own, with no precondition and no count (R12).
  expect(sent.deletes).toEqual([
    { body: null, dryRun: true, expected: null, id: "<statement-3>", ifMatch: null },
  ]);
});

test("a refused dry run greys delete with its reason", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  // The first statement holds a result under its check, which is never deleted.
  answerNodeRoutes({ deletes: [deleted.refused["NODE_HOLDS_RESULT statement"]] });
  const view = draw();
  await openMenu(view, user, STATEMENT_1);
  await waitFor(() => expect(isGrey(entry(view, CONTROL_LABELS.edit_delete))).toBe(true));
  await waitFor(() =>
    expect(menuOf(view)?.textContent).toContain(ANSWER_LINES.refused_node_holds_result)
  );
});

test("a dry run answering gone reads the tree again", async () => {
  const user = userEvent.setup();
  const reads = answerTreeReads(converted, NEVER);
  answerNodeRoutes({ deletes: [deleted.refused.NODE_GONE] });
  const view = draw();
  await focusRow(view, STATEMENT_3);
  expect(reads.outline()).toBe(1);
  await user.click(await menuControl(view));
  await waitFor(() => expect(reads.outline(), "the page did not read the tree again").toBe(2));
  await waitInAct(50);
  expect(reads.outline(), "the page read the tree more than once").toBe(2);
});

test("a failed dry run says the count could not be read", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({
    deletes: [{ body: { code: "UNAVAILABLE", error: "the read is refused" }, status: 503 }],
  });
  const view = draw();
  await openMenu(view, user);
  await waitFor(() =>
    expect(
      [...view.container.querySelectorAll("button")].some(
        (each) => each.textContent === ANSWER_LINES.delete_count_failed
      )
    ).toBe(true)
  );
  expect(isGrey(entry(view, CONTROL_LABELS.edit_delete))).toBe(true);
});

test("closing the menu drops the dry run", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [{ ...deleted.dry_run, gate: out.promise }, deleted.dry_run],
  });
  const view = draw();
  await openMenu(view, user);
  await waitFor(() => expect(sent.deletes).toHaveLength(1));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(menuOf(view)).toBeNull());
  out.resolve();
  await waitInAct(50);
  // An answer that comes after the close is drawn nowhere.
  expect(menuOf(view)).toBeNull();
  expect(view.container.textContent).not.toContain(CONTROL_LABELS.delete_rows);
  // The next opening asks again, and draws its own answer.
  await user.click(await menuControl(view));
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toContain(
      CONTROL_LABELS.delete_rows
    )
  );
});

/** The confirm a pick of Delete opens, once it is drawn. */
function openedDialog(): Promise<HTMLElement> {
  return waitFor(() => {
    const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
    if (dialog === null) throw new Error("the pick opened no confirm");
    return dialog;
  });
}

/** The confirm's button that confirms the delete. */
function confirmButton(dialog: HTMLElement): HTMLElement {
  const found = [...dialog.querySelectorAll<HTMLElement>("button")].find(
    (each) => each.textContent === CONTROL_LABELS.confirm_delete
  );
  if (found === undefined) throw new Error("the confirm has no button that confirms the delete");
  return found;
}

/** The menu opened on the third statement, its dry run answered, and Delete picked: the confirm. */
async function confirmDialog(view: RenderResult, user: UserEvent): Promise<HTMLElement> {
  await openMenu(view, user);
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toContain(
      CONTROL_LABELS.delete_rows
    )
  );
  await user.click(entry(view, CONTROL_LABELS.edit_delete));
  return openedDialog();
}

test("the confirm names the dry run's count", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  const dialog = await confirmDialog(view, user);
  expect(dialog.textContent).toContain(ANSWER_LINES.delete_confirm_title);
  expect(dialog.textContent).toContain(
    `${ANSWER_LINES.confirm_takes} 4 ${CONTROL_LABELS.delete_rows}`
  );
});

test("cancel sends nothing", async () => {
  const user = userEvent.setup();
  answerTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw();
  const dialog = await confirmDialog(view, user);
  const cancel = [...dialog.querySelectorAll("button")].find(
    (each) => each.textContent === "Cancel"
  );
  if (cancel === undefined) throw new Error("the confirm has no Cancel");
  await user.click(cancel);
  await waitFor(() => expect(document.querySelector('[role="dialog"]')).toBeNull());
  await waitInAct(50);
  expect(sent.deletes, "Cancel sent a request beyond the dry run").toHaveLength(1);
  expect(sent.patches).toEqual([]);
});

test("confirm sends one DELETE with If-Match and expected_count", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.taken] });
  const view = draw();
  const dialog = await confirmDialog(view, user);
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  expect(sent.deletes[1]).toEqual({
    body: null,
    dryRun: false,
    expected: "4",
    id: "<statement-3>",
    ifMatch: `"${STATEMENT_3.placement_seq}"`,
  });
});

// R6: the nodes the server marks gone leave Graph, and the focus goes to the nearest row, with
// one read of the outline after the answer, since the statement holds a comment Dispatch keeps
// (this issue's R3). The read answers the tree after the delete, which the fixture holds as
// `deleted.tree_after`, and so only once the taken delete's answer has gone back to the page. The
// live feed is up, as on the page, so the refused delete before it reads nothing.
test("a taken delete drops the gone nodes and moves the focus to the nearest row", async () => {
  const user = userEvent.setup();
  const after = renamed(deleted.tree_after.body) as unknown as TreeAnswer;
  const taken = Promise.withResolvers<void>();
  const reads = answerTreeReads(
    converted,
    taken.promise.then(() => after)
  );
  const sent = answerNodeRoutes({
    deletes: [
      deleted.dry_run,
      deleted.refused.DELETE_COUNT_MOVED,
      { ...deleted.taken, returned: () => taken.resolve() },
    ],
  });
  const client = signedIn();
  liveFeedOn(client);
  const view = draw(undefined, undefined, client);
  let dialog = await confirmDialog(view, user);
  // Where the deleted row stands among the rows, which the nearest row stands at once it is gone.
  const at = rowIds(view).indexOf(rowId(STATEMENT_3));
  expect(at, "the third statement's row is not drawn").toBeGreaterThanOrEqual(0);
  await user.click(confirmButton(dialog));
  // The count moved: the confirm opens again, with the new count, and is confirmed again.
  await waitFor(() =>
    expect(document.querySelector('[role="dialog"]')?.textContent ?? "").toContain(
      String(deleted.refused.DELETE_COUNT_MOVED.body.count)
    )
  );
  dialog = await openedDialog();
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(sent.deletes).toHaveLength(3));
  await waitFor(() =>
    expect(rowOf(view, STATEMENT_3), "the deleted row is still drawn").toBeNull()
  );
  // Rows that stand under it left with it.
  for (const gone of ["<lens>", "<finding>", "<risk>"]) {
    expect(
      view.container.querySelector(
        `[data-node-row][data-node-id*="${nodeOf(converted, gone).block_id ?? gone}"]`
      ),
      `${gone} is still drawn`
    ).toBeNull();
  }
  // The focus is on a row of the outline, the one nearest where the deleted row stood: the row
  // now at its place, or the last where none is (`IssueTree.tsx`'s drop rule).
  await waitFor(() => expect(focusedRow(), "the focus is on no row").toBeDefined());
  expect(focusedRow()).not.toBe(rowId(STATEMENT_3));
  const left = rowIds(view);
  expect(focusedRow(), "the focus is not on the nearest row").toBe(
    left[Math.min(at, left.length - 1)]
  );
  // One re-read of the outline after the answer, and none besides the first load.
  await waitInAct(50);
  expect(reads.outline()).toBe(2);
});

test("the confirm asks again with the new count", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run, deleted.refused.DELETE_COUNT_MOVED, deleted.taken],
  });
  const view = draw();
  const first = await confirmDialog(view, user);
  await user.click(confirmButton(first));
  const count = deleted.refused.DELETE_COUNT_MOVED.body.count;
  await waitFor(() =>
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain(
      `${ANSWER_LINES.confirm_takes} ${count} ${CONTROL_LABELS.delete_rows}`
    )
  );
  // The reader confirms again: one DELETE more, with the count the answer gave.
  await user.click(confirmButton(await openedDialog()));
  await waitFor(() => expect(sent.deletes).toHaveLength(3));
  expect(sent.deletes.map((each) => each.expected)).toEqual([null, "4", String(count)]);
});

test("a delete answering gone reads the tree again", async () => {
  const user = userEvent.setup();
  const reads = answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.refused.NODE_GONE] });
  const view = draw();
  const dialog = await confirmDialog(view, user);
  expect(reads.outline()).toBe(1);
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  await waitFor(() => expect(reads.outline(), "the page did not read the tree again").toBe(2));
  expect(document.querySelector('[role="dialog"]')).toBeNull();
});

for (const { early, reply, movedOn } of [
  { early: true, movedOn: false, reply: deleted.refused.NODE_GONE },
  { early: false, movedOn: false, reply: deleted.refused.NOT_FOUND },
  { early: false, movedOn: true, reply: deleted.refused.NODE_GONE },
]) {
  const order = early ? "before" : "after";
  const result = movedOn ? "leaves focus where the reader moved" : "focuses the nearest row";
  test(`${reply.body.code} ${result} when the row drops ${order} close`, async () => {
    const user = userEvent.setup();
    const out = Promise.withResolvers<void>();
    const read = Promise.withResolvers<TreeAnswer>();
    const after = renamed(deleted.tree_after.body) as unknown as TreeAnswer;
    const reads = answerTreeReads(converted, read.promise);
    const sent = answerNodeRoutes({ deletes: [deleted.dry_run, { ...reply, gate: out.promise }] });
    const client = signedIn();
    liveFeedOn(client);
    const view = draw(undefined, undefined, client);
    const dialog = await confirmDialog(view, user);
    const at = rowIds(view).indexOf(rowId(STATEMENT_3));
    expect(at).toBeGreaterThanOrEqual(0);
    await user.click(confirmButton(dialog));
    await waitFor(() => expect(sent.deletes).toHaveLength(2));

    // Simulate a cache update that got there ahead of the counted DELETE's answer.
    if (early) {
      act(() => client.setQueryData(outlineQuery(KEY, "graph").queryKey, after));
      await waitFor(() => expect(rowOf(view, STATEMENT_3)).toBeNull());
      expect(dialog.isConnected, "the confirm stayed open after its press").toBe(false);
    }
    await act(async () => out.resolve());
    await waitFor(() => expect(dialog.isConnected).toBe(false));
    await waitFor(() => expect(reads.outline()).toBe(2));
    if (!early) {
      const rows = view.container.querySelectorAll<HTMLElement>("[data-node-row]");
      expect(document.activeElement).toBe(rows[Math.min(at, rows.length - 1)]);
    }
    const elsewhere = rowOf(view, STATEMENT_1);
    if (movedOn) {
      if (elsewhere === null) throw new Error("the first statement has no row");
      await user.click(elsewhere);
      expect(document.activeElement).toBe(elsewhere);
    }
    await act(async () => read.resolve(after));
    await waitFor(() => expect(rowOf(view, STATEMENT_3)).toBeNull());
    if (movedOn) {
      expect(document.activeElement).toBe(elsewhere);
    } else {
      const rows = view.container.querySelectorAll<HTMLElement>("[data-node-row]");
      expect(document.activeElement).toBe(rows[Math.min(at, rows.length - 1)]);
    }
  });
}

test("a refused delete keeps the tree and draws its line", async () => {
  const user = userEvent.setup();
  const reads = answerTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.refused.PARENT_CONTENDED] });
  // The live feed is up, as on the page: the end of a refused write owes no read.
  const client = signedIn();
  liveFeedOn(client);
  const view = draw(undefined, undefined, client);
  const dialog = await confirmDialog(view, user);
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  await waitFor(() => expect(document.querySelector('[role="dialog"]')).toBeNull());
  // The row stands where it did, with its line, and the tree was read no more.
  const row = await waitFor(() => {
    const found = rowOf(view, STATEMENT_3);
    if (found === null) throw new Error("the refused delete did not draw its row again");
    return found;
  });
  await waitFor(() => expect(row.textContent).toContain(ANSWER_LINES.refused_parent_contended));
  await waitInAct(50);
  expect(reads.outline()).toBe(1);
  expect(focusedRow(), "the focus left the row the press gave it").toBe(
    rowId(nodeOf(converted, "<prose-under-criterion>"))
  );
});

// R6: the delete takes the placement_seq of the newest answer of the node's moves, and is sent once
// the queue is empty.
test("a delete waits for the node's moves", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run, deleted.dry_run, deleted.taken],
    patches: [{ ...moved.indent, gate: out.promise }],
  });
  const view = draw();
  await openMenu(view, user);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  // The move is out. The reader opens the menu again and confirms a delete.
  await user.click(await menuControl(view));
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toContain(
      CONTROL_LABELS.delete_rows
    )
  );
  await user.click(entry(view, CONTROL_LABELS.edit_delete));
  await user.click(confirmButton(await openedDialog()));
  await waitInAct(50);
  const real = () => sent.deletes.filter((each) => !each.dryRun);
  expect(real(), "the delete was sent while a move was out").toEqual([]);
  out.resolve();
  await waitFor(() => expect(real()).toHaveLength(1));
  // It carries the placement_seq the move's answer gave.
  expect(real()[0]?.ifMatch).toBe(`"${moved.indent.body.placement_seq}"`);
});

// R1 and the Design's "Delete": the press of the confirm's Delete is one commit of the outline,
// which draws the confirm closed and the row out of the drawing together, and the DELETE leaves
// the page in the press's own handler, before that commit. The focus then goes to the nearest
// row, as the confirm's hold on the row has it (`RowReveal.deleting`).
test("the confirm's press draws the delete in one commit, after its DELETE has gone", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  answerNodeRoutes({ deletes: [deleted.dry_run, { ...deleted.taken, gate: out.promise }] });
  const send = spyOn(api, "send");
  stubs.push(send);
  const commits: string[] = [];
  let heard: (() => void) | undefined;
  const live = drawLive(undefined, undefined, converted, () => heard?.());
  const dialog = await confirmDialog(live.view, user);
  const at = rowIds(live.view).indexOf(rowId(STATEMENT_3));
  expect(at, "the third statement's row is not drawn").toBeGreaterThanOrEqual(0);
  // At each commit: whether the counted DELETE has gone (the dry run goes with `api.send` too, with
  // no count), whether the row is drawn, and whether the confirm is open.
  heard = () =>
    commits.push(
      [
        send.mock.calls.some(
          ([request]) => request.method === "DELETE" && request.path.includes("expected_count")
        )
          ? "DELETE sent"
          : "no DELETE",
        rowOf(live.view, STATEMENT_3) === null ? "row out" : "row drawn",
        document.querySelector('[role="dialog"]') === null ? "confirm closed" : "confirm open",
      ].join(", ")
    );
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(rowOf(live.view, STATEMENT_3)).toBeNull());
  const drawn = commits.findIndex((each) => each.includes("row out"));
  expect(
    commits.slice(0, drawn + 1),
    "the press drew the delete in more than one commit, or before its DELETE"
  ).toEqual(["DELETE sent, row out, confirm closed"]);
  const left = rowIds(live.view);
  await waitFor(() =>
    expect(focusedRow(), "the focus is not on the nearest row").toBe(
      left[Math.min(at, left.length - 1)]
    )
  );
  await act(async () => out.resolve());
});

// R1 and the Design's "Delete": the confirm's press draws the rows out of the drawing and the
// outline's focus on the nearest row in one commit - the outline holds that row from the render
// that cuts the rows, so the focus moving onto it after that commit draws no row again - and the
// focus lands there. The answer is held until the press's own commits are over, and the reads of
// the tree are held out, as every tree read here is.
test("Delete from the confirm draws the rows out and the focus on the nearest row in one commit", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  answerNodeRoutes({ deletes: [deleted.dry_run, { ...deleted.taken, gate: out.promise }] });
  const heard = { current: undefined as (() => void) | undefined };
  const commits: string[] = [];
  const live = drawLive(undefined, undefined, converted, () => heard.current?.());
  const dialog = await confirmDialog(live.view, user);
  const at = rowIds(live.view).indexOf(rowId(STATEMENT_3));
  expect(at, "the third statement's row is not drawn").toBeGreaterThanOrEqual(0);
  // At each commit from the press on: whether the rows are out of the drawing, and whether the
  // outline draws the nearest row as the row it holds the focus on. The record is marked by a
  // listener of the button's own, which hears the press before React does.
  const press = confirmButton(dialog);
  press.addEventListener(
    "click",
    () => {
      heard.current = () => {
        const left = rowIds(live.view);
        commits.push(
          [
            rowOf(live.view, STATEMENT_3) === null ? "rows out" : "rows drawn",
            tabStopRow(live.view) === left[Math.min(at, left.length - 1)]
              ? "the nearest row held"
              : "another row held",
          ].join(", ")
        );
      };
    },
    { capture: true, once: true }
  );
  await user.click(press);
  await waitFor(() => expect(rowOf(live.view, STATEMENT_3)).toBeNull());
  await waitInAct(50);
  const left = rowIds(live.view);
  // The press's one commit draws the rows out and the outline holding the nearest row: the move
  // that puts the focus there after it finds the row held already, so it draws no row again.
  expect(commits, "the press drew the delete in more than one commit").toEqual([
    "rows out, the nearest row held",
  ]);
  expect(focusedRow(), "the focus is not on the nearest row").toBe(
    left[Math.min(at, left.length - 1)]
  );
  await act(async () => out.resolve());
});

/** What the outline drew at the commits `commits` holds, from a press or an answer on, read as
 *  one drawing: the first commit's, and then each later commit that drew something else. A change
 *  is the work of one commit where this holds one drawing alone - the first commit drew it whole,
 *  and no commit after it drew anything else. (A reader's act draws the page once more with
 *  nothing of its own, whatever the act: a fold does it too.) */
function oneDrawing(commits: readonly string[]): readonly string[] {
  const first = commits[0];
  return first === undefined ? [] : [first, ...new Set(commits.filter((each) => each !== first))];
}

/** The menu opened on the third statement with its dry run answered, as `confirmDialog` opens it
 *  before picking Delete. */
async function menuWithCount(view: RenderResult, user: UserEvent): Promise<void> {
  await openMenu(view, user);
  await waitFor(() =>
    expect(entry(view, CONTROL_LABELS.edit_delete).textContent).toContain(
      CONTROL_LABELS.delete_rows
    )
  );
}

// R1: a move picked from the node menu is drawn in one commit of the outline, at the press of its
// entry - the row under its new parent, with the focus on it - and the outline draws nothing else
// for that move until its PATCH answers. The reads of the tree are held out, so the drawing is
// the held read with the move drawn over it, and the PATCH is left out.
test("a menu Indent is one commit at its press", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ ...moved.indent, gate: out.promise }],
  });
  const heard = { current: undefined as (() => void) | undefined };
  const commits: string[] = [];
  const live = drawLive(undefined, undefined, converted, () => heard.current?.());
  await menuWithCount(live.view, user);
  // At each commit from the press on: where the row stands, and whether the focus is on it. The
  // record is marked by a listener of the entry's own, which hears the press before React does.
  const indent = entry(live.view, CONTROL_LABELS.edit_indent);
  indent.addEventListener(
    "click",
    () => {
      heard.current = () =>
        commits.push(
          [
            rowUnder(live.view, STATEMENT_2, STATEMENT_3) === null ? "row held" : "row moved",
            focusedRow() === rowId(STATEMENT_3) ? "focused" : "focus off",
          ].join(", ")
        );
    },
    { capture: true, once: true }
  );
  await user.click(indent);
  await waitFor(() => expect(rowUnder(live.view, STATEMENT_2, STATEMENT_3)).not.toBeNull());
  await waitInAct(50);
  // The press's commit draws the move whole; the one after it is the second commit this page
  // draws after any reader act, with nothing of its own, which this issue leaves (a fold draws
  // ["folded", "folded"] the same way). Before this issue's R1 the landing added a third.
  expect(commits, "the press drew the move in more than one commit").toEqual([
    "row moved, focused",
    "row moved, focused",
  ]);
  await act(async () => out.resolve());
});

/** Each row `height` px tall, one under the next from the top of the page, and every other
 *  element a point at the top: the boxes the harness lays none out for, which leave the last
 *  rows of a long outline below the window. Answers the spy, which the case restores. */
function rowsOfOwnHeight(height: number): { mockRestore(): void } {
  return spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    const at = this.matches("[data-node-row]")
      ? [...document.querySelectorAll("[data-node-row]")].indexOf(this)
      : -1;
    const top = at < 0 ? 0 : height * at;
    const tall = at < 0 ? 0 : height;
    return {
      bottom: top + tall,
      height: tall,
      left: 0,
      right: 0,
      top,
      width: 0,
      x: 0,
      y: top,
    } as DOMRect;
  });
}

/** What the window was scrolled by, in the order it was asked for. */
function recordScrolls(): number[] {
  const scrolls: number[] = [];
  stubs.push(
    spyOn(window, "scrollBy").mockImplementation((...args: unknown[]) => {
      const [first, second] = args;
      scrolls.push(
        typeof first === "object" ? Number((first as ScrollToOptions).top) : Number(second)
      );
    })
  );
  return scrolls;
}

// R1: a move's press draws its change over the tree the page has already built from Graph's held
// read (`new-rows.ts`' `withPendingChanges`), which the press does not change, so the press
// builds no tree at all; the answer writes the move into that held read, and the render of the
// answer builds that read's trees - the tree without the names and the tree with them, as every
// answer of a read the tree is built from does (`useIssueTree.ts`). The reads of the tree after
// the answer are held out, so nothing else builds one.
test("a move's press builds no tree, and its answer builds the tree again", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const out = Promise.withResolvers<void>();
  answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ ...moved.indent, gate: out.promise }],
  });
  // Each tree the page builds, which `useIssueTree.ts` builds alone.
  const builds = spyOn(issueTreeModel, "buildIssueTree");
  stubs.push(builds);
  const built = () => builds.mock.calls.length;
  const view = draw();
  await openMenu(view, user);
  await waitInAct(50);
  const atPress = built();
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(rowUnder(view, STATEMENT_2, STATEMENT_3)).not.toBeNull());
  await waitInAct(50);
  const pressed = built();
  expect(pressed - atPress, "the press built a tree").toBe(0);
  await act(async () => out.resolve());
  await waitFor(() => expect(built(), "the answer built no tree").toBeGreaterThan(pressed));
  await waitInAct(50);
  expect(built() - pressed, "the answer built more than its read's two trees").toBe(2);
});

// The landing (this issue's R1): the row a change lands on holds the focus in the commit that
// draws the change, and is brought on screen in the next animation frame, not in that commit -
// the read of the page's band and of the row's box that `bringOnScreen` makes lays the whole page
// out, which in the commit happens inside the reader's press. Here the row the refusal draws back
// holds the focus throughout, so no other rule places it: the frames are held by hand, and the
// window's scroll is recorded, over boxes the harness lays none out for (`rowsOfOwnHeight`).
test("the landing brings a focused row on screen after the frame", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  const precondition = fixture.refused.PRECONDITION_FAILED;
  answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ ...precondition, gate: out.promise }],
  });
  const live = drawLive();
  await menuWithCount(live.view, user);
  await user.click(entry(live.view, CONTROL_LABELS.edit_indent));
  const pressed = await drawnUnder(live.view, STATEMENT_2, STATEMENT_3);
  await waitFor(() => expect(document.activeElement, "the press left the row").toBe(pressed));
  // Tall enough that the row the refusal draws back stands below the window.
  const ROW_HEIGHT = 100;
  stubs.push(rowsOfOwnHeight(ROW_HEIGHT));
  const scrolls = recordScrolls();
  const frames = framesByHand();
  try {
    out.resolve();
    const back = await drawnUnder(live.view, CRITERION, STATEMENT_3);
    expect(document.activeElement, "the refusal's row lost the focus").toBe(back);
    expect(scrolls, "the refusal's commit brought the row on screen").toEqual([]);
    await frames.run();
    const at = rowIds(live.view).indexOf(rowId(STATEMENT_3));
    // Its bottom is brought 8 px clear of the screen's (`identity-block.ts`'s `bringOnScreen`).
    expect(scrolls, "the frame after the refusal left the row off screen").toEqual([
      ROW_HEIGHT * (at + 1) - window.innerHeight + CLEARANCE,
    ]);
  } finally {
    frames.restore();
  }
});

// R2: a move the server refuses draws its row back at its held place in one commit of the
// outline - the row under the criterion, its line on it and the focus kept on it - and the
// outline draws nothing else for that refusal. The 412 is the fixture's, and the read of the
// loaded pages it starts is held out, as every tree read here is.
test("a refused move draws its row back in one commit at its answer", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  const precondition = fixture.refused.PRECONDITION_FAILED;
  answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ ...precondition, gate: out.promise }],
  });
  const heard = { current: undefined as (() => void) | undefined };
  const commits: string[] = [];
  const live = drawLive(undefined, undefined, converted, () => heard.current?.());
  await menuWithCount(live.view, user);
  await user.click(entry(live.view, CONTROL_LABELS.edit_indent));
  const pressed = await drawnUnder(live.view, STATEMENT_2, STATEMENT_3);
  await waitFor(() => expect(document.activeElement, "the press left the row").toBe(pressed));
  // At each commit from the answer on: where the row stands, whether it draws the refusal's line,
  // and whether the focus is on it.
  heard.current = () => {
    const back = rowUnder(live.view, CRITERION, STATEMENT_3);
    commits.push(
      [
        back === null ? "row at its new place" : "row back",
        (back ?? pressed).textContent?.includes(ANSWER_LINES.refused_precondition_failed) === true
          ? "line drawn"
          : "no line",
        focusedRow() === rowId(STATEMENT_3) ? "focused" : "focus off",
      ].join(", ")
    );
  };
  out.resolve();
  const back = await drawnUnder(live.view, CRITERION, STATEMENT_3);
  await waitInAct(50);
  expect(oneDrawing(commits), "the refusal drew its row back in more than one commit").toEqual([
    "row back, line drawn, focused",
  ]);
  expect(document.activeElement, "the focus did not stay on the row").toBe(back);
});

// R1 and R6: a delete the server refuses with a `409 DELETE_COUNT_MOVED` draws the rows it cut
// back and opens the confirm with the server's count in one commit of the outline, and the
// confirm taking the focus draws no row. The answer is held until the press's own commits are
// over, and the reads of the tree are held out, as every tree read here is.
test("a 409 DELETE_COUNT_MOVED draws the rows again and opens the confirm with the new count in one commit", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  answerNodeRoutes({
    deletes: [deleted.dry_run, { ...deleted.refused.DELETE_COUNT_MOVED, gate: out.promise }],
  });
  const heard = { current: undefined as (() => void) | undefined };
  const commits: string[] = [];
  const live = drawLive(undefined, undefined, converted, () => heard.current?.());
  const dialog = await confirmDialog(live.view, user);
  await user.click(confirmButton(dialog));
  await waitFor(() =>
    expect(rowOf(live.view, STATEMENT_3), "the press kept the deleted row").toBeNull()
  );
  await waitInAct(50);
  const count = deleted.refused.DELETE_COUNT_MOVED.body.count;
  const names = `${ANSWER_LINES.confirm_takes} ${count} ${CONTROL_LABELS.delete_rows}`;
  // At each commit from the answer on: whether the rows the press cut are drawn again, and what
  // the confirm names.
  heard.current = () => {
    const drawn = document.querySelector('[role="dialog"]')?.textContent ?? "";
    commits.push(
      [
        rowOf(live.view, STATEMENT_3) === null ? "rows out" : "rows drawn again",
        drawn === ""
          ? "confirm closed"
          : drawn.includes(names)
            ? "confirm names the new count"
            : "confirm names another count",
      ].join(", ")
    );
  };
  out.resolve();
  await waitFor(() =>
    expect(document.querySelector('[role="dialog"]')?.textContent ?? "").toContain(names)
  );
  expect(rowOf(live.view, STATEMENT_3), "the refusal drew no row back").not.toBeNull();
  await waitInAct(50);
  // The answer's commit draws the rows and the confirm whole; the one after it is the second
  // commit this page draws after a change of its own, with nothing of its own, which draws no
  // row again (as a move's press leaves one, above).
  expect(commits, "the refusal drew its rows and its confirm in more than one commit").toEqual([
    "rows drawn again, confirm names the new count",
    "rows drawn again, confirm names the new count",
  ]);
});

/** Keeps the address the router holds in `into`, its path and its search, at each draw. */
function AddressOf({ into }: { readonly into: { current: string } }): ReactNode {
  const { pathname, search } = useLocation();
  into.current = `${pathname}${search}`;
  return null;
}

/** The page at `path` under `client`, as `draw` draws it, with the address the router holds. */
function drawWithAddress(
  path: string,
  client: QueryClient
): { readonly address: () => string; readonly view: RenderResult } {
  const held = { current: path };
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <AppProviders client={client}>
        <Stage issue={issueDetails()} />
        <AddressOf into={held} />
      </AppProviders>
    </MemoryRouter>
  );
  return { address: () => held.current, view };
}

// R3 and the Design's "Delete": an address whose `?node=` names the node the reader deletes reads
// no next page for it. The press takes the node out of the drawing, and no page holds a node the
// page's own delete took: the address loses its `?node=` at once, as Graph's address does for a
// node no read holds, so the read the taken delete sends - its subtree holds a comment - which
// lacks the node and still names a next page, reads no next page either. The live feed is up, as
// on the page.
test("a delete of the node the address names reads no next page for it and leaves the address", async () => {
  const user = userEvent.setup();
  const after = renamed(deleted.tree_after.body) as unknown as TreeAnswer;
  const taken = Promise.withResolvers<void>();
  const queries: TreeReads["queries"][number][] = [];
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    queries.push(query);
    if (query.cursor !== undefined) return NEVER;
    if (query.view !== undefined) return viewOf(converted, query.view);
    const read =
      queries.filter(isOutline).length > 1 ? await taken.promise.then(() => after) : converted;
    return { ...read, cursor: "<cursor:next>", remaining: 1 };
  });
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run, { ...deleted.taken, returned: () => taken.resolve() }],
  });
  const client = signedIn();
  liveFeedOn(client);
  const { address, view } = drawWithAddress(
    `/issues/${KEY}/graph?node=${encodeURIComponent(STATEMENT_3.id)}`,
    client
  );
  const dialog = await confirmDialog(view, user);
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(rowOf(view, STATEMENT_3)).toBeNull());
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  await waitFor(() =>
    expect(queries.filter(isOutline), "the taken delete read no loaded page").toHaveLength(2)
  );
  await waitInAct(50);
  expect(
    queries.flatMap((query) => (query.cursor === undefined ? [] : [query.cursor])),
    "a next page was read for the deleted node"
  ).toEqual([]);
  expect(address(), "the address still names the deleted node").toBe(`/issues/${KEY}/graph`);
  expect(rowOf(view, STATEMENT_3), "the deleted row is drawn again").toBeNull();
});

// R3 and the Design's "Delete": Graph's address zoomed to the node the reader deletes reads no
// next page for it either. The press takes the node out of the drawing, and no page holds a node
// the page's own delete took, so the zoom asks for none, and Graph's address of the issue, with
// no zoom, replaces the address, as the address of a node no read holds is replaced. The live
// feed is up, as on the page.
test("a delete of the node Graph's address zooms to reads no next page and leaves the zoom", async () => {
  const user = userEvent.setup();
  const after = renamed(deleted.tree_after.body) as unknown as TreeAnswer;
  const taken = Promise.withResolvers<void>();
  const queries: TreeReads["queries"][number][] = [];
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    queries.push(query);
    if (query.cursor !== undefined) return NEVER;
    if (query.view !== undefined) return viewOf(converted, query.view);
    const read =
      queries.filter(isOutline).length > 1 ? await taken.promise.then(() => after) : converted;
    return { ...read, cursor: "<cursor:next>", remaining: 1 };
  });
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run, { ...deleted.taken, returned: () => taken.resolve() }],
  });
  const client = signedIn();
  liveFeedOn(client);
  const { address, view } = drawWithAddress(
    `/issues/${KEY}/graph/${encodeURIComponent(rowId(STATEMENT_3))}`,
    client
  );
  const dialog = await confirmDialog(view, user);
  await user.click(confirmButton(dialog));
  await waitFor(() => expect(rowOf(view, STATEMENT_3)).toBeNull());
  await waitFor(() => expect(sent.deletes).toHaveLength(2));
  await waitInAct(50);
  expect(
    queries.flatMap((query) => (query.cursor === undefined ? [] : [query.cursor])),
    "a next page was read for the deleted node"
  ).toEqual([]);
  expect(address(), "the address still zooms to the deleted node").toBe(`/issues/${KEY}/graph`);
  expect(rowOf(view, STATEMENT_3), "the deleted row is drawn again").toBeNull();
});

// ---------------------------------------------------------------------------------------------
// The keys of the moves in a row's editor (R4, R10): the outline with a live room, as
// `IssueTree.test.tsx`'s `editLive` draws it.
// ---------------------------------------------------------------------------------------------

/** The words the fixture's read gives `node`: the text of the first paragraph of its text. */
function wordsOfNode(node: TreeAnswerNode): string {
  const found: string[] = [];
  const walk = (each: unknown): void => {
    if (found.length > 0 || typeof each !== "object" || each === null) return;
    const { content, text } = each as { content?: unknown[]; text?: unknown };
    if (typeof text === "string") found.push(text);
    for (const child of content ?? []) walk(child);
  };
  walk(node.text_tree);
  return found[0] ?? "";
}

const LIST = nodeOf(converted, "<tree/bullet_list>");
const HEADING = nodeOf(converted, "<tree/heading>");

/** The issue's own fragment: the tree artifact the read names (`tree`), whose blocks - prose - the
 *  outline draws by their read ids and edits in that artifact of the issue's room
 *  (`model-rows/room-target.ts`). */
const TREE_ID = converted.tree ?? "";

/** Holds every read of the tree out, answering none, so the outline stays as the held read and
 *  the answers drawn over it draw it; but the prose read (`kind=prose`), which `prose` answers
 *  where a case gives it - the read a new row's node is read with (`new-rows.ts`). */
function holdTreeReads(prose?: () => TreeAnswer): void {
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
    prose !== undefined && query.kind?.includes("prose") === true ? prose() : NEVER
  );
}

/** The fixture's prose read once the paragraph a new row wrote is indexed (`fixture.prose`), its
 *  node named by the block id the page chose for the new row `blockId`: ranked, with a
 *  placement_seq, under the issue, at the end of the issue's own blocks, where the server keeps it
 *  until its placing PATCH places it. */
function proseWith(blockId: string): TreeAnswer {
  const text = JSON.stringify(renamed(fixture.prose.body)).replaceAll("<typed-prose>", blockId);
  return JSON.parse(text) as TreeAnswer;
}

/** The `If-Match` of a new row's placing PATCH: the placement_seq the prose read gives its node. */
const PROSE_IF_MATCH = '"<seq:typed-prose>"';

/** Hands `live`'s client the version the room's write of a new row publishes for the tree
 *  artifact, as the page's one live feed hands each event it reads to the readers that listen
 *  (`api/feed-listeners.ts`): what sends the new rows' prose read (`new-rows.ts`' `listen`). */
function hearTreeVersion(live: LiveOutline): void {
  // The version's own fields the new rows do not read are left out.
  const event = {
    actor: READER_ACTOR,
    created_at: "2026-11-05T00:00:00Z",
    id: 2,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: TREE_ID, name: "tree", version: 2 },
    project: "CORE",
    seq: 2,
    type: "artifact.version",
  } as unknown as DispatchEvent;
  act(() => tellFeedEvent(live.client, event));
}

/** The two documents the cases edit in, as their rooms hold them: the spec's criterion and its
 *  statements, each block by the block id the read gives its node, and the issue's own fragment's
 *  heading and list, the list's two items holding a paragraph each. */
const LIVE_DOCUMENTS: Readonly<Record<string, readonly LiveBlock[]>> = {
  [SPEC_DOCUMENT.id]: [CRITERION, STATEMENT_1, STATEMENT_2, STATEMENT_3].map((node) =>
    paragraphOf(wordsOfNode(node), node.block_id ?? undefined)
  ),
  [TREE_ID]: [
    {
      attrs: { blockId: HEADING.block_id ?? "", level: 2 },
      content: [{ text: wordsOfNode(HEADING), type: "text" }],
      type: "heading",
    },
    {
      attrs: { blockId: LIST.block_id ?? "" },
      content: [
        { content: [paragraphOf("The first item of the list.")], type: "list_item" },
        { content: [paragraphOf("The second item of the list.")], type: "list_item" },
      ],
      type: "bullet_list",
    },
  ],
};

/** What a case does to the making of the row's editor (`drawLive`): `opens` holds it until that
 *  promise settles, so a pick made while the room is still opening draws its own field (R3); and
 *  `hands` false makes the editor and hands it to no row, as a room that refuses the socket
 *  leaves it (R2). Where `document` names one, that is done to the editor of that document alone,
 *  and every other document's editor is made at once. */
interface RoomOpening {
  readonly document?: string;
  readonly opens?: Promise<unknown>;
  readonly hands?: boolean;
}

/** The document's own editor (`doc/editor.ts`), made as `ProofDocument` makes it for the row, over
 *  a room that holds `blocks` before it is made, handed to the row (`onEditor`) once made - and
 *  `opening` says where a case holds that making, or hands the editor to no row. */
function LiveEditor({
  blocks,
  onEditor,
  opening,
  room,
}: {
  blocks: readonly LiveBlock[];
  onEditor: OnEditor;
  opening: RoomOpening | undefined;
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
    const hands = opening?.hands !== false;
    void Promise.resolve(opening?.opens)
      .then(() =>
        createEditor(parent, {
          awareness: null,
          blockSchema: compiledBlockSchema,
          onAskBlockHosts: () => {},
          user: { color: "#f59e0b", name: "alice" },
          watchPicture: () => () => {},
          ydoc: room.browser,
        })
      )
      .then((handle) => {
        if (!live) {
          void handle.destroy();
          return;
        }
        made = handle;
        room.editor = handle;
        if (hands) onEditor(handle);
        unbindMarks = bindRemoteMarks(room.browser, handle);
      });
    return () => {
      live = false;
      if (made === undefined) return;
      unbindMarks();
      void made.destroy();
      if (hands) onEditor(undefined);
    };
  }, [blocks, onEditor, opening, room]);
  return <div ref={root} />;
}

/** What a live outline case reads: the page, its query client, the room of each document, and
 *  each document the tree asked the page to draw the editor of (`onEditing`), `undefined` where
 *  it let one go. */
interface LiveOutline {
  readonly client: QueryClient;
  readonly edited: (string | undefined)[];
  readonly rooms: ReadonlyMap<string, LiveRoom>;
  readonly view: RenderResult;
}

const ARTIFACTS: ReadonlyMap<string, Artifact> = new Map([[SPEC_DOCUMENT.slug, SPEC_DOCUMENT]]);

const OUTLINE_HASH = hashKey(outlineQuery(KEY, "graph").queryKey);

const handsNothing: OnEditor = () => {};

/** The outline at the address the router holds, drawn from the outline read the page's client
 *  holds with each taken move written over it, as the page's body builds Graph's tree
 *  (`useTakenTree`; the changes pressed and not answered yet are drawn over that tree by the
 *  outline itself, `new-rows.ts`' `useChangesDrawn`), told of each write of the read as the
 *  body's own observer of the read is (`useQuery`), in TanStack Query's flush after the write,
 *  which a browser runs a timer on (`holdNotifications`), and of each change of the moves at
 *  once; with the editor of the document a row is edited in drawn on that document's stage. */
function HeldOutline({
  asks,
  edited,
  opening,
  rooms,
}: {
  asks: readonly TreeAsk[] | undefined;
  edited: (string | undefined)[];
  opening: RoomOpening | undefined;
  rooms: ReadonlyMap<string, LiveRoom>;
}): ReactNode {
  const client = useQueryClient();
  const read = useSyncExternalStore(
    (changed) => {
      const tell = notifyManager.batchCalls(changed);
      return client.getQueryCache().subscribe((event) => {
        if (event.type === "updated" && event.query.queryHash === OUTLINE_HASH) tell();
      });
    },
    () => client.getQueryData<TreeAnswer>(outlineQuery(KEY, "graph").queryKey) ?? converted
  );
  const tree = useTakenTree(KEY, read) ?? converted;
  const root = useMemo(
    () => buildIssueTree({ ...(asks === undefined ? {} : { asks }), issue: issueDetails(), tree }),
    [asks, tree]
  );
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  const reveal = pathToTarget(root, issueAddress(route, search, hash, undefined).target);
  const published = useMemo(
    () => ({ ...NOTHING_PUBLISHED, asked: new Set(treeReferences(root)) }),
    [root]
  );
  const [drawnDocument, setDrawnDocument] = useState<{
    artifactId: string;
    onEditor?: OnEditor;
  }>();
  const onEditing = useCallback<OnEditing>(
    (artifactId, onEditor) => {
      edited.push(artifactId);
      setDrawnDocument(artifactId === undefined ? undefined : { artifactId, onEditor });
    },
    [edited]
  );
  const room = drawnDocument === undefined ? undefined : rooms.get(drawnDocument.artifactId);
  return (
    <>
      <IssueScope />
      <IssueTree
        artifacts={ARTIFACTS}
        context={new Set()}
        emptyLine={undefined}
        focusReveal={false}
        holdsEscape={false}
        isClosed={false}
        onEditing={onEditing}
        published={published}
        readsHeld
        readsSettled
        reveal={reveal}
        root={root}
        rootRow
      />
      {drawnDocument === undefined || room === undefined ? null : (
        <DocumentStage artifactId={drawnDocument.artifactId}>
          <EditorBox>
            <LiveEditor
              blocks={LIVE_DOCUMENTS[drawnDocument.artifactId] ?? []}
              onEditor={drawnDocument.onEditor ?? handsNothing}
              opening={
                opening?.document === undefined || opening.document === drawnDocument.artifactId
                  ? opening
                  : undefined
              }
              room={room}
            />
          </EditorBox>
        </DocumentStage>
      )}
    </>
  );
}

/** The outline of the fixture's converted issue at `path` (Graph's where none is given), its read
 *  - `held`, the converted read where a case gives none - held by a signed-in client under the
 *  page's row writer, so a row is edited in the issue's room as the page edits it
 *  (`model-rows/room-target.ts`), with a live room for each document, and the asks read `asks`
 *  where a case gives one. `onCommit`, where a case gives one, is called at each commit of the
 *  outline, once React has written it to the page. */
function drawLive(
  path = `/issues/${KEY}/graph`,
  asks?: readonly TreeAsk[],
  held: TreeAnswer = converted,
  onCommit?: () => void,
  opening?: RoomOpening
): LiveOutline {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, held);
  // The writer's own reads, answered empty, so it asks the network for nothing.
  for (const read of ["asks", "comments", "issue-messages"]) client.setQueryData([read, KEY], []);
  client.setQueryData(issueAskThreadsQuery(KEY).queryKey, []);
  const edited: (string | undefined)[] = [];
  const rooms = new Map(
    [SPEC_DOCUMENT.id, TREE_ID].map((id): [string, LiveRoom] => [id, liveRoom()])
  );
  const outline = <HeldOutline asks={asks} edited={edited} opening={opening} rooms={rooms} />;
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <FocusedNodeProvider>
              <DocumentAdmissionProvider>
                <OutlineWriterProvider issueKey={KEY}>
                  <DocumentStages>
                    {onCommit === undefined ? (
                      outline
                    ) : (
                      <Profiler id="outline" onRender={onCommit}>
                        {outline}
                      </Profiler>
                    )}
                  </DocumentStages>
                </OutlineWriterProvider>
              </DocumentAdmissionProvider>
            </FocusedNodeProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, edited, rooms, view };
}

/** Where the selection's anchor and its focus stand, each as its block's id, the words of the
 *  text it is in and its offset there (`IssueTree.test.tsx`'s `selected`, with the words, since the
 *  items of a list carry no id of their own). No node is compared, only where it stands. */
function caretPlace(): [anchor: string, focus: string] {
  const selection = window.getSelection();
  const placeOf = (node: Node | null | undefined, offset: number | undefined) => {
    const element = node instanceof Element ? node : node?.parentElement;
    const block = element?.closest("[data-block-id]")?.getAttribute("data-block-id") ?? "-";
    const words = node instanceof Text ? node.data : "(element)";
    return `${block}|${words}|${offset}`;
  };
  return [
    placeOf(selection?.anchorNode, selection?.anchorOffset),
    placeOf(selection?.focusNode, selection?.focusOffset),
  ];
}

/** The first text of the item of the list or the block `blockId` of `editable` that reads
 *  `words`, or of the block itself where no words are given. */
function textIn(editable: HTMLElement, blockId: string, words?: string): Text {
  const block = editable.querySelector(`[data-block-id="${CSS.escape(blockId)}"]`);
  if (block === null) throw new Error(`the editor draws no block ${blockId}`);
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof Text && (words === undefined || node.data === words)) return node;
  }
  throw new Error(`the block ${blockId} draws no text ${words ?? ""}`);
}

/** A move of the selection to `offset` in `text`, the browser reporting it. */
function caretAt(text: Text, offset: number): Promise<void> {
  return act(async () => {
    window.getSelection()?.setBaseAndExtent(text, offset, text, offset);
    document.dispatchEvent(new Event("selectionchange"));
  });
}

/** Presses `key` in the row's `editable`, and answers whether it is left to the editor and the
 *  browser: false where the row took it, or refused it. */
function pressIn(editable: HTMLElement, key: string, modifiers: KeyboardEventInit = {}): boolean {
  let left = true;
  act(() => {
    left = editable.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...modifiers })
    );
  });
  return left;
}

/** Each block of `view`'s document, in order, with its depth, its id and its words: strings,
 *  never nodes, are what a case compares (`IssueTree.test.tsx`'s `blocksOf`). */
function blocksOf(view: EditorView): string[] {
  const blocks: string[] = [];
  const { doc } = view.state;
  doc.descendants((node, position) => {
    if (!node.isBlock) return false;
    const id = typeof node.attrs.blockId === "string" ? node.attrs.blockId : "-";
    const depth = doc.resolve(position).depth;
    blocks.push(
      `${depth} ${id} ${node.type.name}${node.isTextblock ? `: ${node.textContent}` : ""}`
    );
    return true;
  });
  return blocks;
}

/** Enter on the row of `node`, once the editor of the document `artifactId` has drawn its block
 *  and the caret is in it. Answers the editor's editable and its view. The editor loads its library
 *  on its first use, which can take more than a second. */
async function editRow(
  live: LiveOutline,
  user: UserEvent,
  node: TreeAnswerNode,
  artifactId: string
): Promise<{ readonly editable: HTMLElement; readonly view: EditorView }> {
  const row = await focusRow(live.view, node);
  await user.keyboard("{Enter}");
  const editable = await waitFor(
    () => {
      const found = rowOf(live.view, node)?.querySelector<HTMLElement>('[contenteditable="true"]');
      if (found === null || found === undefined) throw new Error(`${node.id}'s row took no editor`);
      const caret = window.getSelection()?.anchorNode ?? null;
      const block = found.querySelector(`[data-block-id="${CSS.escape(node.block_id ?? "")}"]`);
      expect(
        document.activeElement === found && block !== null && block.contains(caret),
        `Enter put no caret in ${node.id}`
      ).toBe(true);
      return found;
    },
    { timeout: 10_000 }
  );
  expect(row.contains(editable)).toBe(true);
  const view = live.rooms.get(artifactId)?.editor?.view;
  if (view === undefined) throw new Error(`the editor of ${artifactId} was never made`);
  return { editable, view };
}

/** The documents the tree asked the page to draw the editor of, from `artifactId`'s on: the one
 *  document alone where the editing never let its editor go. */
function editorsFrom(live: LiveOutline, artifactId: string): (string | undefined)[] {
  return live.edited.slice(live.edited.indexOf(artifactId));
}

/** The row under `parent` that holds the focus and the caret once a move has drawn `node` there,
 *  with the document's editor in it. */
async function editedUnder(
  live: LiveOutline,
  parent: TreeAnswerNode,
  node: TreeAnswerNode
): Promise<HTMLElement> {
  return waitFor(() => {
    const under = rowUnder(live.view, parent, node);
    if (under === null) throw new Error(`no row of ${node.id} is drawn under ${parent.id}`);
    const editable = under.querySelector<HTMLElement>('[contenteditable="true"]');
    expect(editable, "the moved row does not hold the editor").not.toBeNull();
    expect(document.activeElement, "the editor in the moved row lost the focus").toBe(editable);
    return under;
  });
}

// R4 and R10: in Graph, with the caret in a statement's text, Tab indents the statement - one
// PATCH of the node, with its If-Match - and the editing goes on in the row the move draws it at
// under the second statement, a row of another key under a parent that was folded, which unfolds:
// the document's one editor, the focus and the caret where the reader left it, with no editor let
// go. In Conversation and in a filter the keys are the editor's own: Tab leaves the editor,
// Alt+Shift+Down extends the selection to the block's end, and nothing is written.
test("the keys of the moves are taken in Graph alone", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ patches: [moved.indent] });
  const live = drawLive();
  await focusRow(live.view, STATEMENT_2);
  await user.keyboard("{ArrowLeft}");
  await waitFor(() =>
    expect(rowOf(live.view, CHECK_AGENT), "the statement is not folded").toBeNull()
  );
  const { editable } = await editRow(live, user, STATEMENT_3, SPEC_DOCUMENT.id);
  const words = wordsOfNode(STATEMENT_3);
  await caretAt(textIn(editable, "s3"), 5);
  const before = caretPlace();
  expect(before).toEqual([`s3|${words}|5`, `s3|${words}|5`]);
  expect(pressIn(editable, "Tab"), "Tab was left to the editor or the browser").toBe(false);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]).toEqual({
    body: moved.indent.request.body,
    dryRun: false,
    expected: null,
    id: "<statement-3>",
    ifMatch: moved.indent.request.if_match,
  });
  const under = await editedUnder(live, STATEMENT_2, STATEMENT_3);
  await waitFor(() => expect(caretPlace(), "the caret moved").toEqual(before));
  expect(rowOf(live.view, CHECK_AGENT), "the folded new parent stayed folded").not.toBeNull();
  expect(rowUnder(live.view, STATEMENT_2, STATEMENT_3)).toBe(under);
  expect(editorsFrom(live, SPEC_DOCUMENT.id), "the move let the document's editor go").toEqual([
    SPEC_DOCUMENT.id,
  ]);
  await waitInAct(50);
  expect(caretPlace(), "the caret moved once the move settled").toEqual(before);
  live.view.unmount();

  for (const preset of ["conversation", "spec"] as Preset[]) {
    holdTreeReads();
    const none = answerNodeRoutes();
    const other = drawLive(presetPath(KEY, preset));
    const edited = await editRow(other, user, STATEMENT_3, SPEC_DOCUMENT.id);
    const end = words.length;
    await caretAt(textIn(edited.editable, "s3"), 5);
    pressIn(edited.editable, "ArrowDown", { altKey: true, shiftKey: true });
    expect(caretPlace(), `Alt+Shift+Down in ${preset} is not today's`).toEqual([
      `s3|${words}|5`,
      `s3|${words}|${end}`,
    ]);
    await caretAt(textIn(edited.editable, "s3"), 5);
    pressIn(edited.editable, "Tab");
    await waitFor(() =>
      expect(
        edited.editable.contains(document.activeElement),
        `Tab in ${preset} kept the focus`
      ).toBe(false)
    );
    await waitInAct(50);
    expect(none.patches, `a key wrote in ${preset}`).toEqual([]);
    other.view.unmount();
  }
});

test("a Tab after a 412 drops the move while Graph still holds the refused placement", async () => {
  const user = userEvent.setup();
  const refresh = Promise.withResolvers<TreeAnswer>();
  const read = spyOn(api, "getIssueTree").mockReturnValue(refresh.promise);
  const out = Promise.withResolvers<void>();
  const refusal = fixture.refused.PRECONDITION_FAILED;
  const sent = answerNodeRoutes({ patches: [{ ...refusal, gate: out.promise }, refusal] });
  const live = drawLive();
  const { editable } = await editRow(live, user, STATEMENT_3, SPEC_DOCUMENT.id);
  await caretAt(textIn(editable, "s3"), 5);
  const caret = caretPlace();
  expect(pressIn(editable, "Tab")).toBe(false);
  expect(rowUnder(live.view, STATEMENT_2, STATEMENT_3)).not.toBeNull();

  out.resolve();
  const back = await editedUnder(live, CRITERION, STATEMENT_3);
  expect(back.textContent).toContain(ANSWER_LINES.refused_precondition_failed);
  await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
  expect(sent.patches).toHaveLength(1);

  // The refusal has ended the chain, but the read with the new placement has not answered.
  const active = document.activeElement as HTMLElement;
  expect(pressIn(active, "Tab")).toBe(false);
  const dropped = `${ANSWER_LINES.refused_precondition_failed} 1 ${ANSWER_LINES.dropped_move}`;
  await waitFor(() => {
    expect(sent.patches.length > 1 || back.textContent?.includes(dropped)).toBe(true);
  });
  expect(sent.patches, "the second Tab reused the refused placement").toHaveLength(1);
  expect(back.textContent).toContain(dropped);
  expect(rowUnder(live.view, CRITERION, STATEMENT_3)).toBe(back);
  expect(active).toHaveFocus();
  expect(caretPlace()).toEqual(caret);
  expect(read).toHaveBeenCalledTimes(1);

  refresh.resolve(movedRead(converted, STATEMENT_3, moved.indent.body));
  await editedUnder(live, STATEMENT_2, STATEMENT_3);
  const fresh = answerNodeRoutes({ patches: [moved.outdent] });
  expect(pressIn(document.activeElement as HTMLElement, "Tab", { shiftKey: true })).toBe(false);
  await waitFor(() => expect(fresh.patches).toHaveLength(1));
  expect(fresh.patches[0]?.ifMatch).toBe(moved.outdent.request.if_match);
});

// R4: in Graph, with the caret in a list item of a prose block R2 admits, Tab indents the node -
// one PATCH, under the heading above it - and the list keeps its items as they were, none sunk
// into the one before it; the editing goes on in the row the move draws the list at, the caret in
// the item where it was.
test("in Graph Tab in a list item indents the node", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const placed = `${String(LIST.placement_seq)}@2`;
  const sent = answerNodeRoutes({
    patches: [{ body: { after: null, parent: HEADING.id, placement_seq: placed }, status: 200 }],
  });
  const live = drawLive();
  const { editable, view } = await editRow(live, user, LIST, TREE_ID);
  const second = "The second item of the list.";
  await caretAt(textIn(editable, LIST.block_id ?? "", second), 4);
  const before = caretPlace();
  const blocks = blocksOf(view);
  expect(pressIn(editable, "Tab"), "Tab was left to the editor").toBe(false);
  expect(blocksOf(view), "Tab sank the list item").toEqual(blocks);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]).toEqual({
    body: { after: null, parent: HEADING.id },
    dryRun: false,
    expected: null,
    id: LIST.id,
    ifMatch: `"${String(LIST.placement_seq)}"`,
  });
  await editedUnder(live, HEADING, LIST);
  await waitFor(() => expect(caretPlace(), "the caret moved").toEqual(before));
  expect(blocksOf(view), "the list's items changed").toEqual(blocks);
  expect(editorsFrom(live, TREE_ID), "the move let the document's editor go").toEqual([TREE_ID]);
});

/** The fixture's converted read with `count` ranked blocks of the issue's own fragment placed
 *  under `HEADING`, so a move that puts `LIST` after them lands it past `HEADING`'s first 50
 *  drawn children (part T's `CHILD_PAGE`). Answers the read and the last block's id. */
function headingWithManyChildren(count: number): {
  readonly last: string;
  readonly read: TreeAnswer;
} {
  const nodes = converted.nodes ?? [];
  const at = nodes.findIndex((each) => each.id === HEADING.id);
  const headingParent: TreeAnswerNode["parent"] = {
    first_line: wordsOfNode(HEADING),
    id: HEADING.id,
    kind: HEADING.kind,
    supertag: HEADING.supertag,
  };
  const extras = Array.from({ length: count }, (_, index) => {
    const tag = String(index).padStart(3, "0");
    const id = `<extra-under-heading-${tag}>`;
    return {
      ...PARAGRAPH,
      block_id: id,
      id,
      parent: headingParent,
      rank: `20${tag}`,
    };
  });
  return {
    last: extras.at(-1)?.id ?? "",
    read: {
      ...converted,
      nodes: [...nodes.slice(0, at + 1), ...extras, ...nodes.slice(at + 1)],
    },
  };
}

test.each(["unnamed", "named"])("Outdent draws past the page first (%s row)", async (address) => {
  const user = userEvent.setup();
  holdTreeReads();
  const siblings = Array.from({ length: CHILD_PAGE + 5 }, (_, at) => {
    const id = `extra-own-${at}`;
    return { ...PARAGRAPH, id, block_id: id, rank: `20${String(at).padStart(3, "0")}` };
  });
  const last = siblings.at(-1)?.id;
  const read: TreeAnswer = {
    ...converted,
    nodes: (converted.nodes ?? []).flatMap((node) => {
      if (node.id === HEADING.id) return [{ ...node, parent: CRITERION.parent }];
      return node.id === "<tree/code_block>" ? [node, ...siblings] : [node];
    }),
  };
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    patches: [
      {
        body: {
          after: last,
          parent: `issue/${KEY}`,
          placement_seq: `${String(HEADING.placement_seq)}@2`,
        },
        gate: out.promise,
        status: 200,
      },
    ],
  });
  let onCommit: (() => void) | undefined;
  const path =
    address === "named" ? `/issues/${KEY}/graph?node=${encodeURIComponent(HEADING.id)}` : undefined;
  const live = drawLive(path, undefined, read, () => onCommit?.());
  const { editable } = await editRow(live, user, HEADING, TREE_ID);
  const before = rowIds(live.view);
  const page = live.view.container.querySelector('[data-tree-page][aria-level="1"]');
  const pageWords = page?.textContent?.trim();
  expect(pageWords).toBe(
    `${siblings.filter(({ id }) => !before.includes(id)).length + 2} ${CONTROL_LABELS.page_rows}`
  );
  const row = rowOf(live.view, HEADING);
  const caret = caretPlace();
  const scrolls = recordScrolls();
  let offset = 0;
  stubs.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      const top = this === row ? offset + 4 * rowIds(live.view).indexOf(rowId(HEADING)) : 0;
      return new DOMRect(0, top, 0, 2);
    })
  );
  const frames = framesByHand();
  try {
    let first: { added: number; previous: string } | undefined;
    onCommit = () => {
      if (row?.getAttribute("aria-level") !== "1") return;
      first ??= {
        added: rowIds(live.view).filter((id) => !before.includes(id)).length,
        previous: row.previousElementSibling?.textContent?.trim() ?? "",
      };
    };
    const passedOn = pressIn(editable, "Tab", { shiftKey: true });
    expect(passedOn, "Shift+Tab went to the editor").toBe(false);
    expect(first?.added, "the Outdent's first commit mounted other rows").toBe(0);
    expect(first?.previous).toBe(pageWords);
    expect(focusedRow()).toBe(rowId(HEADING));
    expect(caretPlace()).toEqual(caret);
    const atPress = rowIds(live.view).indexOf(rowId(HEADING));

    await frames.run();
    expect(row?.previousElementSibling?.textContent?.trim()).toBe(first?.previous);
    await frames.run();
    const children = childKeys(live.view, KEY);
    const at = children.indexOf(rowId(HEADING));
    expect(at).toBe(CHILD_PAGE + (pageWords ? Number.parseInt(pageWords, 10) - 2 : 0));
    expect(children.slice(at - siblings.length, at)).toEqual(siblings.map(({ id }) => id));
    expect(rowOf(live.view, HEADING) === row, "the moved row was remounted").toBe(true);
    expect(row?.getAttribute("aria-level")).toBe("1");
    expect(focusedRow()).toBe(rowId(HEADING));
    expect(caretPlace()).toEqual(caret);
    expect(scrolls).toEqual([4 * (rowIds(live.view).indexOf(rowId(HEADING)) - atPress)]);
    expect(sent.patches[0]?.body).toEqual({ parent: `issue/${KEY}` });
    // Draw again while the PATCH is still out. The hold has already ended.
    const scrolled = [...scrolls];
    offset = 40;
    await act(async () => {
      live.client.setQueryData(outlineQuery(KEY, "graph").queryKey, {
        ...read,
        nodes: (read.nodes ?? []).map((node) => (node === MEMO ? { ...node, rank: "00" } : node)),
      });
    });
    await waitInAct(30);
    expect(scrolls, "a later commit still held the row").toEqual(scrolled);
  } finally {
    frames.restore();
    await act(async () => out.resolve());
  }
});

// A move past a parent's drawn page still keeps the caret in its text, and the next letter goes
// into the moved block.
test("a move by key that puts the node past a parent's drawn children draws its row and keeps the caret", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const { last, read } = headingWithManyChildren(CHILD_PAGE + 5);
  const placed = `${String(LIST.placement_seq)}@2`;
  const sent = answerNodeRoutes({
    patches: [{ body: { after: last, parent: HEADING.id, placement_seq: placed }, status: 200 }],
  });
  const live = drawLive(undefined, undefined, read);
  const tree = live.rooms.get(TREE_ID);
  const { editable, view } = await editRow(live, user, LIST, TREE_ID);
  const second = "The second item of the list.";
  await caretAt(textIn(editable, LIST.block_id ?? "", second), 4);
  const before = caretPlace();
  expect(pressIn(editable, "Tab"), "Tab was left to the editor").toBe(false);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]).toEqual({
    body: { after: last, parent: HEADING.id },
    dryRun: false,
    expected: null,
    id: LIST.id,
    ifMatch: `"${String(LIST.placement_seq)}"`,
  });
  await editedUnder(live, HEADING, LIST);
  await waitFor(() => expect(caretPlace(), "the caret moved").toEqual(before));
  expect(editorsFrom(live, TREE_ID), "the move let the document's editor go").toEqual([TREE_ID]);
  typeInEditor(view, "Z");
  expect(
    fragmentOf(tree).some(
      (block) => block.includes(LIST.block_id ?? "") && block.includes("The Zsecond")
    ),
    "the next letter did not land in the moved block"
  ).toBe(true);
  await waitInAct(50);
  expect(
    rowUnder(live.view, HEADING, LIST),
    "the moved row left after the move settled"
  ).not.toBeNull();
});

// R4: a move from the menu that puts the node past its new parent's first 50 drawn children
// ("N more rows") draws the rows up to it and focuses the moved row.
test("a move from the menu that puts the node past a parent's drawn children draws and focuses its row", async () => {
  const user = userEvent.setup();
  const { last, read } = headingWithManyChildren(CHILD_PAGE + 5);
  answerTreeReads(read, NEVER);
  const placed = `${String(LIST.placement_seq)}@2`;
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [{ body: { after: last, parent: HEADING.id, placement_seq: placed }, status: 200 }],
  });
  const view = draw();
  await openMenu(view, user, LIST);
  await user.click(entry(view, CONTROL_LABELS.edit_indent));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  await waitFor(() => {
    const under = rowUnder(view, HEADING, LIST);
    expect(under, "the moved row is not drawn under its new parent").not.toBeNull();
    expect(document.activeElement, "the moved row did not take the focus").toBe(under);
  });
});

/** Holds the Outdent's answer and each of the pages read for its place.
 * Answers the first outline read with `underQuestion`, the page before the move.
 * Later outline reads never answer. */
function pagedOutdent(withWords = (node: TreeAnswerNode) => node) {
  const firstPage = renamed(fixture.paged.pages[0]?.body) as unknown as TreeAnswer;
  const secondPage = renamed(fixture.paged.pages[1]?.body) as unknown as TreeAnswer;
  const lastOwn = nodeOf(secondPage, "<tree/code_block>");
  const paragraph = nodeOf(secondPage, "<tree/paragraph>");
  const firstNodes = firstPage.nodes ?? [];
  const contextAt = firstNodes.findIndex((node) => node.role === "context");
  // The first page as the page holds it: the paragraph under the question, at the end of the
  // issue's subtree on that page, so its Outdent puts it last among the issue's own blocks.
  const underQuestion: TreeAnswer = {
    ...firstPage,
    nodes: [
      ...firstNodes.slice(0, contextAt),
      { ...paragraph, parent: nodeOf(firstPage, CRITERION.id).parent },
      ...firstNodes.slice(contextAt),
    ],
  };
  // The server's second page once it took the Outdent - the paragraph right after the code block -
  // as two pages, the first up to the heading.
  const rest = (secondPage.nodes ?? [])
    .filter((node) => node.id !== paragraph.id)
    .map(withWords)
    .flatMap((node) => (node.id === lastOwn.id ? [node, paragraph] : [node]));
  const split = rest.findIndex((node) => node.id === HEADING.id);
  const SPLIT_CURSOR = "<cursor:block:<tree/heading>>";
  const pages = { first: Promise.withResolvers<void>(), second: Promise.withResolvers<void>() };
  let served = false;
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    if (query.cursor === firstPage.cursor) {
      await pages.first.promise;
      return {
        ...secondPage,
        cursor: SPLIT_CURSOR,
        nodes: rest.slice(0, split),
        remaining: rest.length - split,
      };
    }
    if (query.cursor === SPLIT_CURSOR) {
      await pages.second.promise;
      return { ...secondPage, nodes: rest.slice(split) };
    }
    if (isOutline(query) && !served) {
      served = true;
      return underQuestion;
    }
    return NEVER;
  });
  const out = Promise.withResolvers<void>();
  answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      {
        body: {
          after: lastOwn.id,
          parent: `issue/${KEY}`,
          placement_seq: "<seq:tree/paragraph>@2",
        },
        gate: out.promise,
        status: 200,
      },
    ],
  });
  return { lastOwn, out, pages, paragraph, underQuestion };
}

// R1: a row moved past the loaded pages is drawn after the last row the page draws, and the rows
// of the pages the page then reads for its place are drawn before it while the row keeps its place
// in the viewport: the render that draws them scrolls the window by as much as they moved the row's
// top, found by its node wherever the move draws it, until the reader acts. The harness lays
// nothing out, so each row's top is made here from its place among the rows the page draws, and
// the window's scroll is only recorded: that the row's top then stands still on the screen is the
// browser's to show. The fixture's second page is answered as two pages here, so the reader acts
// between them.
test("a row moved past the loaded pages keeps its place in the viewport as the pages read for it are drawn, until the reader acts", async () => {
  const user = userEvent.setup();
  const { out, pages, paragraph, underQuestion } = pagedOutdent();
  // Each row's top: 4 px for each row drawn before it, which keeps every row on the screen.
  const tops = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    const top = this.matches("[data-node-row]")
      ? 4 * [...document.querySelectorAll("[data-node-row]")].indexOf(this)
      : 0;
    return {
      bottom: top + 2,
      height: 2,
      left: 0,
      right: 0,
      top,
      width: 0,
      x: 0,
      y: top,
    } as DOMRect;
  });
  stubs.push(tops);
  const scrolls = recordScrolls();
  const live = drawLive(undefined, undefined, underQuestion);
  const at = () => rowIds(live.view).indexOf(rowId(paragraph));
  await pickOn(live, user, paragraph, CONTROL_LABELS.edit_outdent);
  await waitFor(() =>
    expect(rowIds(live.view).at(-1), "the Outdent was not drawn after the last row").toBe(
      rowId(paragraph)
    )
  );
  const pressed = at();
  await waitInAct(50);
  expect(scrolls, "the window scrolled before a page was drawn").toEqual([]);
  // The first page read for its place draws its rows before the row: the window scrolls by as much.
  await act(async () => pages.first.resolve());
  await waitFor(() =>
    expect(at(), "the first page drew no row before the row").toBeGreaterThan(pressed)
  );
  const drawn = at();
  await waitFor(() =>
    expect(scrolls, "the window did not keep the row in place").toEqual([4 * (drawn - pressed)])
  );
  // The reader presses a key: the next page draws its rows before the row, and the window stays.
  act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Shift" }));
  });
  await act(async () => pages.second.resolve());
  await waitFor(() =>
    expect(at(), "the second page drew no row before the row").toBeGreaterThan(drawn)
  );
  await waitInAct(50);
  expect(scrolls, "the window scrolled after the reader acted").toEqual([4 * (drawn - pressed)]);
  await act(async () => out.resolve());
});

// R1: the names of the rows drawn for a move past the loaded pages are part of their drawing. After
// the move's answer and its pages are drawn, two rows above the moved row take a reference's name
// in one answer of the names read and grow; the window scrolls once by as much as they moved the
// row's top. After the reader acts, a later name moves the row and the window stays. Each row's
// box is made from the titles its words hold, since the harness lays nothing out.
test("reference names keep a moved row in place after its pages are drawn, until the reader acts", async () => {
  const firstRef = "dispatch://CORE-901";
  const secondRef = "dispatch://CORE-902";
  const firstTitle = "The first reference title";
  const secondTitle = "The second reference title";
  const { lastOwn, out, pages, paragraph } = pagedOutdent((node) => {
    if (node.id !== HEADING.id && node.id !== DECISION.id) return node;
    const text = node.id === HEADING.id ? firstRef : `${firstRef} and ${secondRef}`;
    return { ...node, text, text_tree: { content: [paragraphOf(text)], type: "doc" } };
  });
  const firstName = Promise.withResolvers<void>();
  const titles = new Map([[firstRef, firstTitle]]);
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => {
    if (!refs.includes(firstRef)) return { targets: [] };
    await firstName.promise;
    const targets = [];
    for (const ref of refs) {
      const name = titles.get(ref);
      if (name !== undefined) targets.push({ gone: false, kind: "issue" as const, name, ref });
    }
    return { targets };
  });
  // The DOM harness has no layout. Each row is 4 px tall plus 22 px per title in its words.
  stubs.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (!this.matches("[data-node-row]")) return new DOMRect();
      const rows = [...document.querySelectorAll("[data-node-row]")];
      const at = rows.indexOf(this);
      if (at < 0) return new DOMRect();
      const height = (row: Element) => {
        const words = row.querySelector("[data-node-words]")?.textContent ?? "";
        return 4 + 22 * [firstTitle, secondTitle].filter((title) => words.includes(title)).length;
      };
      const top = rows.slice(0, at).reduce((sum, row) => sum + height(row), 0);
      return new DOMRect(0, top, 0, height(this));
    })
  );
  const scrolls = recordScrolls();
  const client = signedIn();
  const view = draw(undefined, undefined, client);
  const user = userEvent.setup();
  await openMenu(view, user, paragraph);
  await user.click(entry(view, CONTROL_LABELS.edit_outdent));
  await waitFor(() => expect(rowIds(view).at(-1)).toBe(rowId(paragraph)));

  await act(async () => {
    out.resolve();
    pages.first.resolve();
    pages.second.resolve();
  });
  await waitFor(() => {
    expect(rowOf(view, HEADING)).not.toBeNull();
    expect(rowOf(view, paragraph)?.previousElementSibling).toBe(rowOf(view, lastOwn));
    expect(nodeBusy(client, KEY, paragraph.id)).toBe(false);
    expect(names.mock.calls.some(([refs]) => refs.includes(firstRef))).toBe(true);
  });
  const row = rowOf(view, paragraph);
  const settledTop = row?.getBoundingClientRect().top ?? 0;
  scrolls.length = 0;

  await act(async () => firstName.resolve());
  await waitFor(() => {
    expect(rowOf(view, HEADING)?.textContent).toContain(firstTitle);
    expect(rowOf(view, DECISION)?.textContent).toContain(firstTitle);
  });
  expect(row?.getBoundingClientRect().top).toBe(settledTop + 44);
  expect(scrolls, "the window did not scroll once for both names").toEqual([44]);

  act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Shift" }));
  });
  titles.set(secondRef, secondTitle);
  await act(async () => client.invalidateQueries({ queryKey: ["reference-targets"] }));
  await waitFor(() => expect(rowOf(view, DECISION)?.textContent).toContain(secondTitle));
  expect(row?.getBoundingClientRect().top).toBe(settledTop + 66);
  expect(scrolls, "the window scrolled after the reader acted").toEqual([44]);
});

// R4: Move up and Move down keep the node's parent, so the server answers the `placement_seq` the
// move was sent under: it reads the sequence again only for a move that changes the parent. The
// tree draws the row its tab stop rests on wherever it stands, so the case moves a row the stop
// is not on. Move down from the menu, on the last of the 50 children the heading draws, is refused
// with the fallback line; the reader goes to the row above, and a press on the moved row's line
// makes the move again. It puts the node right after the first child past the 50 ("N more rows"):
// the page draws the rows up to the node, at that place, and the moved row takes the focus.
test("a move down from the menu made again from its line, keeping the placement_seq and putting the node past its parent's drawn children, draws and focuses its row", async () => {
  const user = userEvent.setup();
  const { read } = headingWithManyChildren(CHILD_PAGE + 5);
  const children = (read.nodes ?? []).filter((each) => each.parent?.id === HEADING.id);
  const above = children[CHILD_PAGE - 2];
  const moving = children[CHILD_PAGE - 1];
  const below = children[CHILD_PAGE];
  if (above === undefined || moving === undefined || below === undefined) {
    throw new Error("the heading holds no child past its first page");
  }
  answerTreeReads(read, NEVER);
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      { body: { code: "TEAPOT", error: "short and stout" }, status: 418 },
      {
        body: { after: below.id, parent: HEADING.id, placement_seq: moving.placement_seq },
        status: 200,
      },
    ],
  });
  const view = draw();
  await openMenu(view, user, moving);
  await user.click(entry(view, CONTROL_LABELS.edit_move_down));
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]?.body).toEqual({ after: below.id, parent: HEADING.id });
  const line = await waitFor(() => {
    const buttons = rowOf(view, moving)?.querySelectorAll<HTMLElement>('[role="status"] button');
    const found = [...(buttons ?? [])].find((each) =>
      (each.textContent ?? "").includes(ANSWER_LINES.not_made)
    );
    if (found === undefined) throw new Error("the moved row draws no fallback line");
    return found;
  });
  await user.keyboard("{ArrowUp}");
  await waitFor(() =>
    expect(focusedRow(), "the key left the focus off the row above").toBe(rowId(above))
  );
  await user.click(line);
  await waitFor(() =>
    expect(sent.patches, "the press did not make the move again").toHaveLength(2)
  );
  expect(sent.patches[1]?.body).toEqual(sent.patches[0]?.body);
  await waitFor(() => {
    const under = rowUnder(view, HEADING, moving);
    expect(under, "the moved row is not drawn under its parent").not.toBeNull();
    expect(document.activeElement, "the moved row did not take the focus").toBe(under);
  });
  const heading = rowOf(view, HEADING)?.dataset.rowKey ?? "";
  expect(
    childKeys(view, heading).slice(CHILD_PAGE - 1, CHILD_PAGE + 1),
    "the moved row is not drawn right after the sibling it moved past"
  ).toEqual([below.id, moving.id]);
});

// R4: at a grey edge the key writes nothing, the caret stays where it was with the focus, and the
// row shows the entry's reason: the first statement has no sibling above to indent under, and is
// the first to move up.
test("a key at a grey edge writes nothing and shows the reason", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes();
  const live = drawLive();
  const { editable } = await editRow(live, user, STATEMENT_1, SPEC_DOCUMENT.id);
  const words = wordsOfNode(STATEMENT_1);
  await caretAt(textIn(editable, "s1"), 3);
  for (const [name, key, modifiers, reason] of [
    ["Tab", "Tab", {}, ANSWER_LINES.grey_no_sibling_above],
    ["Alt+Shift+Up", "ArrowUp", { altKey: true, shiftKey: true }, ANSWER_LINES.grey_first],
  ] as const) {
    expect(pressIn(editable, key, modifiers), `${name} was left to the editor`).toBe(false);
    await waitFor(() =>
      expect(rowOf(live.view, STATEMENT_1)?.textContent, `${name} shows no reason`).toContain(
        reason
      )
    );
    expect(document.activeElement, `${name} took the focus`).toBe(editable);
    expect(caretPlace(), `${name} moved the caret`).toEqual([`s1|${words}|3`, `s1|${words}|3`]);
  }
  await waitInAct(50);
  expect(sent.patches, "a key at a grey edge wrote").toEqual([]);
  expect(editorsFrom(live, SPEC_DOCUMENT.id)).toEqual([SPEC_DOCUMENT.id]);
});

// R4: a move key pressed while the move of the key before it is out waits for that move's answer
// and is judged on it, as a menu pick is. With the caret at the end of the third statement, the
// last block of its document under the criterion, Alt+Shift+Up and then Alt+Shift+Down, pressed
// before the first PATCH is answered, send two PATCHes: the second once the first answer came,
// under the placement_seq it answered. The row never says the statement is already the last, the
// caret stays in its text, and the criterion's children stand as they stood before.
test("a move key pressed before the answer of the key before it is judged on that answer", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const out = Promise.withResolvers<void>();
  // The second answer's placement_seq is one of its own, so the case can tell when it is taken.
  const down = "<seq:statement-3@4>";
  const sent = answerNodeRoutes({
    patches: [
      { ...moved.move_up, gate: out.promise },
      { ...moved.move_down, body: { ...moved.move_down.body, placement_seq: down } },
    ],
  });
  const live = drawLive();
  const { editable } = await editRow(live, user, STATEMENT_3, SPEC_DOCUMENT.id);
  const words = wordsOfNode(STATEMENT_3);
  await caretAt(textIn(editable, "s3"), words.length);
  const before = caretPlace();
  expect(before).toEqual([`s3|${words}|${words.length}`, `s3|${words}|${words.length}`]);
  const criterionKey = rowOf(live.view, CRITERION)?.dataset.rowKey ?? "";
  const children = childKeys(live.view, criterionKey);
  const alt = { altKey: true, shiftKey: true };

  expect(pressIn(editable, "ArrowUp", alt), "Alt+Shift+Up was left to the editor").toBe(false);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(pressIn(editable, "ArrowDown", alt), "Alt+Shift+Down was left to the editor").toBe(false);
  expect(
    rowOf(live.view, STATEMENT_3)?.textContent,
    "Alt+Shift+Down was judged on the read before the first answer"
  ).not.toContain(ANSWER_LINES.grey_last);
  await waitInAct(50);
  expect(sent.patches, "Alt+Shift+Down went before Alt+Shift+Up's answer").toHaveLength(1);

  out.resolve();
  await waitFor(() => expect(sent.patches).toHaveLength(2));
  expect(sent.patches).toEqual([
    {
      body: moved.move_up.request.body,
      dryRun: false,
      expected: null,
      id: "<statement-3>",
      ifMatch: `"${String(STATEMENT_3.placement_seq)}"`,
    },
    {
      body: moved.move_down.request.body,
      dryRun: false,
      expected: null,
      id: "<statement-3>",
      ifMatch: `"${moved.move_up.body.placement_seq}"`,
    },
  ]);
  await waitFor(() =>
    expect(heldSeq(live, STATEMENT_3.id), "Alt+Shift+Down's answer was not taken").toBe(down)
  );
  expect(cached(live), "a move was written into the cache").toEqual(converted);
  await waitFor(() => expect(caretPlace(), "the caret moved").toEqual(before));
  await waitInAct(50);
  expect(caretPlace(), "the caret moved once the moves settled").toEqual(before);
  expect(
    rowOf(live.view, STATEMENT_3)?.contains(document.activeElement),
    "the statement's row lost the focus"
  ).toBe(true);
  expect(
    rowOf(live.view, STATEMENT_3)?.textContent,
    "the row says the statement is already the last"
  ).not.toContain(ANSWER_LINES.grey_last);
  expect(childKeys(live.view, criterionKey), "Up and Down moved the statement elsewhere").toEqual(
    children
  );
  expect(editorsFrom(live, SPEC_DOCUMENT.id), "the moves let the document's editor go").toEqual([
    SPEC_DOCUMENT.id,
  ]);
});

// ---------------------------------------------------------------------------------------------
// A new row (R3, with a live room): drawn at once at its place, with the caret in the editor of
// the tree artifact, the issue's own fragment; its block written on the reader's first character;
// and its node placed by one PATCH once a read holds it, the row and the caret kept throughout.
// ---------------------------------------------------------------------------------------------

/** The row the caret is in once a new row has taken it, and the editable: the row around the
 *  focused editable, which holds no read id while the read holds no node of it. */
async function caretInNewRow(
  live: LiveOutline
): Promise<{ readonly editable: HTMLElement; readonly row: HTMLElement }> {
  return waitFor(
    () => {
      const editable = document.activeElement;
      const row =
        editable instanceof HTMLElement ? editable.closest<HTMLElement>("[data-node-row]") : null;
      if (
        !(editable instanceof HTMLElement) ||
        editable.getAttribute("contenteditable") !== "true" ||
        row === null ||
        !live.view.container.contains(row)
      ) {
        throw new Error("no caret is in a row's editor");
      }
      expect(row.hasAttribute("data-node-read-id"), "the caret is in a row the read holds").toBe(
        false
      );
      return { editable, row };
    },
    { timeout: 10_000 }
  );
}

/** Types `text` in the editor `view` at its selection, as the editor takes a key's letter
 *  (`IssueTree.test.tsx`'s `typeInEditor`): happy-dom types nothing into an editable itself. */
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

/** Focuses the row of `node`, opens its menu by a press and picks the entry that reads `word`. */
async function pickOn(
  live: LiveOutline,
  user: UserEvent,
  node: TreeAnswerNode,
  word: string
): Promise<void> {
  await openMenu(live.view, user, node);
  await user.click(entry(live.view, word));
}

/** The keys of the rows drawn right under the row of key `parent` (the issue's key for the
 *  outline's top), in the order they are drawn. */
function childKeys(view: RenderResult, parent: string): string[] {
  const rows = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
  return rows.flatMap((row, at) => {
    const key = row.dataset.rowKey;
    const above = parentRow(rows, at)?.dataset.rowKey;
    return key !== undefined && (above ?? KEY) === parent ? [key] : [];
  });
}

/** The node the fixture's server read for a paragraph the page wrote into the tree artifact
 *  (`owed.indexed`), named by the block id the page chose for the new row `blockId`, under this
 *  issue - ranked, with a placement_seq, at the end of the issue's own blocks, where the server
 *  keeps it. */
function writtenNode(blockId: string): TreeAnswerNode {
  const written = fixture.owed.indexed.body.nodes?.find((node) => node.id === "<owed-paragraph>");
  if (written === undefined)
    throw new Error("the fixture's indexed read holds no written paragraph");
  return JSON.parse(
    JSON.stringify(written).replaceAll("<owed-paragraph>", blockId).replaceAll("<owed-issue>", KEY)
  ) as TreeAnswerNode;
}

/** The `placement_seq` the placing PATCH of a new row answers, the one after the indexed read's. */
const PLACED_SEQ = "<seq:owed-paragraph>@2";

/** The node `id` as Graph's held read gives it as the page draws it (`heldRead`): the server's
 *  read with each taken move drawn over it. */
function heldNode(live: LiveOutline, id: string): TreeAnswerNode | undefined {
  return heldRead(live.client, KEY)?.nodes?.find((node) => node.id === id);
}

/** Graph's read as the cache holds it: the server's answers alone, which no move writes into. */
function cached(live: LiveOutline): TreeAnswer | undefined {
  return serverRead(live.client, KEY);
}

/** The `placement_seq` Graph's held read gives the node `id`. */
function heldSeq(live: LiveOutline, id: string): unknown {
  return heldNode(live, id)?.placement_seq;
}

/** Whether the row of the node `id` holds the focus, the caret in its text. */
function holdsCaret(live: LiveOutline, id: string): boolean {
  return (
    live.view.container.querySelector(nodeRowSelectorOf(id))?.contains(document.activeElement) ===
    true
  );
}

// R3: New row below and New row under from the menu of a row with no caret, and Enter with the
// caret at the end of a statement's text, each draw a new row at once at R3's place - right after
// the heading under the issue, first under the heading, right after the third statement under the
// criterion, the spec's last block there - with the caret in the tree artifact's editor, the row
// holding no read id; and none writes anything: no block in the room and no request.
test("a new row is drawn with the caret and writes nothing", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);
  const headingKey = HEADING.id;

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const below = await caretInNewRow(live);
  const fragment = fragmentOf(tree);
  const top = childKeys(live.view, KEY);
  expect(top.indexOf(below.row.dataset.nodeId ?? ""), "New row below stands elsewhere").toBe(
    top.indexOf(headingKey) + 1
  );
  expect(live.edited.at(-1), "the new row is not edited in the tree artifact").toBe(TREE_ID);
  pressIn(below.editable, "Escape");
  await waitFor(() => expect(rowIds(live.view)).not.toContain(below.row.dataset.nodeId));

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_under);
  const under = await caretInNewRow(live);
  expect(childKeys(live.view, headingKey), "New row under stands elsewhere").toEqual([
    under.row.dataset.nodeId ?? "",
  ]);
  pressIn(under.editable, "Escape");
  await waitFor(() => expect(rowIds(live.view)).not.toContain(under.row.dataset.nodeId));

  const spec = live.rooms.get(SPEC_DOCUMENT.id);
  const { editable } = await editRow(live, user, STATEMENT_3, SPEC_DOCUMENT.id);
  const statement = fragmentOf(spec);
  await caretAt(textIn(editable, "s3"), wordsOfNode(STATEMENT_3).length);
  expect(pressIn(editable, "Enter"), "Enter at the end was left to the editor").toBe(false);
  const enter = await caretInNewRow(live);
  const criterionKey = rowOf(live.view, CRITERION)?.dataset.rowKey ?? "";
  const children = childKeys(live.view, criterionKey);
  expect(children.indexOf(enter.row.dataset.nodeId ?? ""), "Enter's row").toBe(
    children.indexOf(rowId(STATEMENT_3)) + 1
  );
  expect(live.edited.at(-1), "Enter's row is not edited in the tree artifact").toBe(TREE_ID);

  await waitInAct(50);
  expect(fragmentOf(tree), "a new row wrote in the issue's own fragment").toEqual(fragment);
  expect(fragmentOf(spec), "Enter at the end wrote in the spec").toEqual(statement);
  expect(sent.patches, "a new row sent a request").toEqual([]);
});

// R3 and this issue's R1: Enter at the end of a prose row's text draws the new row below it with
// the editing already in that row - the editor of the issue's own fragment, which the row the key
// was pressed in holds too - in one commit of the outline, and the caret lands in it; the outline
// draws nothing else for that press.
test("Enter at the end of a row's text draws the new row with the caret in it in one commit", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const heard = { current: undefined as (() => void) | undefined };
  const commits: string[] = [];
  const live = drawLive(undefined, undefined, converted, () => heard.current?.());
  const { editable } = await editRow(live, user, HEADING, TREE_ID);
  await caretAt(textIn(editable, HEADING.block_id ?? ""), wordsOfNode(HEADING).length);
  const before = rowIds(live.view);
  // At each commit from the press on: whether the new row is drawn, and whether it holds the
  // editing, the editor the caret goes into.
  heard.current = () => {
    const made = [...live.view.container.querySelectorAll<HTMLElement>("[data-node-row]")].find(
      (row) => !before.includes(row.dataset.nodeId ?? "")
    );
    commits.push(
      made === undefined
        ? "no new row"
        : made.querySelector('[contenteditable="true"]') === null
          ? "new row drawn, the editing elsewhere"
          : "new row drawn, the editing in it"
    );
  };
  expect(pressIn(editable, "Enter"), "Enter at the end was left to the editor").toBe(false);
  const made = await caretInNewRow(live);
  expect(before, "Enter drew no new row").not.toContain(made.row.dataset.nodeId);
  await waitInAct(50);
  // The press's one commit draws the row and the editing in it whole: the focus moving into the
  // row after it finds the outline holding that row already, so it draws no row again.
  expect(commits, "the press drew the new row in more than one commit").toEqual([
    "new row drawn, the editing in it",
  ]);
});

// R3: a new row the reader leaves before its first character - by Escape, which gives the focus
// back to the row it was made from, or by the focus going to another row - goes, and nothing is
// written.
test("a new row left empty goes and writes nothing", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const escaped = await caretInNewRow(live);
  const fragment = fragmentOf(tree);
  pressIn(escaped.editable, "Escape");
  await waitFor(() => expect(rowIds(live.view)).not.toContain(escaped.row.dataset.nodeId));
  await waitFor(() => expect(focusedRow(), "Escape left the focus elsewhere").toBe(HEADING.id));

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const left = await caretInNewRow(live);
  act(() => rowOf(live.view, LIST)?.focus());
  await waitFor(() => expect(rowIds(live.view)).not.toContain(left.row.dataset.nodeId));
  expect(focusedRow(), "the focus did not stay where it went").toBe(LIST.id);

  await waitInAct(50);
  expect(fragmentOf(tree), "a new row left empty wrote in the room").toEqual(fragment);
  expect(sent.patches).toEqual([]);
});

// R3: the first character is written in the room as one paragraph at the end of the issue's own
// fragment, under the block id the row carries, with the caret after it; the reader's next letters
// go into it.
test("the first character writes one paragraph in the issue's own fragment", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);
  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  const before = fragmentOf(tree);
  expect(pressIn(editable, "Q"), "the first character was left to the editor").toBe(false);
  expect(fragmentOf(tree)).toEqual([...before, `paragraph ${id}: Q`]);
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  const view = tree?.editor?.view;
  if (view === undefined) throw new Error("the tree artifact's editor was never made");
  typeInEditor(view, "uick");
  expect(fragmentOf(tree)).toEqual([...before, `paragraph ${id}: Quick`]);
  expect(document.activeElement, "the new row lost the caret").toBe(editable);
  await waitInAct(50);
  expect(sent.patches, "the first character sent a request").toEqual([]);
});

// R3 and this issue's R1: until a PATCH places it, a typed new row takes Tab, Shift+Tab,
// Alt+Shift+Up and Alt+Shift+Down at once, drawn where each puts the row, with the caret kept,
// and Enter at its end makes a new row; none sends a request or writes in the room, and the row
// does not say that it is not placed yet.
test("a new row not yet placed takes its moves and Enter at its end, and sends nothing", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);
  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  pressIn(editable, "Q");
  const caret: [anchor: string, focus: string] = [`${id}|Q|1`, `${id}|Q|1`];
  await waitFor(() => expect(caretPlace()).toEqual(caret));
  const fragment = fragmentOf(tree);
  const keyed = () => document.activeElement as HTMLElement;
  const editor = tree?.editor?.view;
  if (editor === undefined) throw new Error("the tree artifact's editor was never made");
  const selection = [editor.state.selection.anchor, editor.state.selection.head];
  // Where each key draws the row: under the heading, back under the issue right after it, right
  // before it, and right after it again.
  const headingKey = HEADING.id;
  for (const [name, key, modifiers, parent, before] of [
    ["Tab", "Tab", {}, headingKey, undefined],
    ["Shift+Tab", "Tab", { shiftKey: true }, KEY, headingKey],
    ["Alt+Shift+Up", "ArrowUp", { altKey: true, shiftKey: true }, KEY, undefined],
    ["Alt+Shift+Down", "ArrowDown", { altKey: true, shiftKey: true }, KEY, headingKey],
  ] as const) {
    expect(pressIn(keyed(), key, modifiers), `${name} was left to the editor`).toBe(false);
    await waitInAct(50);
    const drawn = live.view.container.querySelector(nodeRowSelectorOf(id));
    expect(drawn?.textContent ?? "", `${name} says the row is not placed`).not.toContain(
      ANSWER_LINES.grey_not_placed
    );
    const keys = childKeys(live.view, parent);
    const at = keys.indexOf(id);
    expect(at, `${name} drew the row elsewhere`).toBeGreaterThanOrEqual(0);
    if (before !== undefined) expect(keys[at - 1], `${name} drew the row elsewhere`).toBe(before);
    else if (parent === KEY)
      expect(keys[at + 1], `${name} drew the row elsewhere`).toBe(headingKey);
    // The row drawn at its new place draws the editor's selection again, so the caret is read
    // from the editor and its block.
    expect(
      caretPlace().every((point) => point.startsWith(`${id}|`)),
      `${name} took the caret out of the row's block`
    ).toBe(true);
    expect(
      [editor.state.selection.anchor, editor.state.selection.head],
      `${name} moved the caret`
    ).toEqual(selection);
  }
  expect(pressIn(keyed(), "Enter"), "Enter at the end was left to the editor").toBe(false);
  const made = await caretInNewRow(live);
  expect(made.row.dataset.nodeId, "Enter at the end made no new row").not.toBe(id);
  await waitInAct(50);
  expect(sent.patches, "a key of a row not placed sent a PATCH").toEqual([]);
  expect(fragmentOf(tree), "a key of a row not placed wrote in the room").toEqual(fragment);
});

// R3: once a read holds the node with a rank and a placement_seq, one PATCH places it where the
// row stands, and the row - the same element, at the same place - holds the editor and the caret
// as they were, now the node's own row.
test("the placed node keeps its row and its caret", async () => {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      {
        body: { after: HEADING.id, parent: `issue/${NAMED}`, placement_seq: PLACED_SEQ },
        status: 200,
      },
    ],
  });
  const live = drawLive();
  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  typed.id = id;
  pressIn(editable, "Q");
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  const before = caretPlace();
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]).toEqual({
    body: { after: HEADING.id, parent: `issue/${KEY}` },
    dryRun: false,
    expected: null,
    id,
    ifMatch: PROSE_IF_MATCH,
  });
  await waitFor(() =>
    expect(heldSeq(live, id), "the PATCH's answer was not taken").toBe(PLACED_SEQ)
  );
  expect(cached(live), "the placing was written into the cache").toEqual(converted);
  await waitInAct(50);
  expect(row.isConnected, "the placed node is drawn in another row").toBe(true);
  expect(row.dataset.nodeReadId, "the row is not the placed node's").toBe(id);
  const top = childKeys(live.view, KEY);
  expect(top.indexOf(row.dataset.rowKey ?? ""), "the row moved").toBe(top.indexOf(HEADING.id) + 1);
  expect(document.activeElement, "the row lost the caret").toBe(editable);
  expect(caretPlace(), "the caret moved").toEqual(before);
  expect(editorsFrom(live, TREE_ID), "the placing let the editor go").toEqual([TREE_ID]);
});

// R3 and R6: a menu opened on a new row before its node is placed draws Delete grey, not placed
// yet, and asks no count. When the PATCH places the node while that menu stays open, Delete is
// the node's own and asks its count: it is never drawn counting with no dry run out.
test("a menu open while its new row is placed asks Delete's count", async () => {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run, deleted.dry_run],
    patches: [
      {
        body: { after: HEADING.id, parent: `issue/${NAMED}`, placement_seq: PLACED_SEQ },
        status: 200,
      },
    ],
  });
  const live = drawLive();
  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  typed.id = id;
  pressIn(editable, "Q");
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  // The heading's menu, which made the new row, asked its own count.
  const asked = sent.deletes.length;
  await user.click(await menuControl(live.view));
  await waitFor(() => expect(menuOf(live.view)).not.toBeNull());
  expect(
    entry(live.view, CONTROL_LABELS.edit_delete).textContent,
    "Delete on a new row not placed yet does not say so"
  ).toContain(ANSWER_LINES.grey_not_placed);
  expect(sent.deletes, "the menu asked the count of a node not placed").toHaveLength(asked);

  hearTreeVersion(live);
  await waitFor(() =>
    expect(heldSeq(live, id), "the PATCH's answer was not taken").toBe(PLACED_SEQ)
  );
  expect(menuOf(live.view), "the placing closed the menu").not.toBeNull();
  await waitFor(() =>
    expect(
      entry(live.view, CONTROL_LABELS.edit_delete).textContent,
      "Delete stays counting once its row was placed"
    ).not.toContain(CONTROL_LABELS.delete_counting)
  );
  expect(sent.deletes, "the menu sent no dry run once its row was placed").toHaveLength(asked + 1);
});

const QUESTION = nodeOf(converted, "<question>");
const QUESTION_BLOCK = nodeOf(converted, "<question-block>");

/** The asks read of the fixture's question as the page reads it, naming the block of the spec the
 *  ask was indexed from (`block_artifact`, `block_id`): the outline then draws the ask and that
 *  block in one row, by the block's id in the spec (`tree-nodes.ts`' `askNodeId`), with the read id
 *  of the first of the two the read's walk reaches, the ask, which the criterion under it names as
 *  its parent in the read. */
const QUESTION_ASK: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: READER_ACTOR,
  block_artifact: { id: SPEC_DOCUMENT.id, primary: true, slug: SPEC_DOCUMENT.slug },
  block_id: QUESTION_BLOCK.block_id ?? "",
  created_at: "2026-11-05T00:00:00Z",
  edited_at: null,
  id: QUESTION.id,
  issue_key: KEY,
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: QUESTION.text,
  state: "open",
  urgency: "med",
};

// R3: Enter at the end of the criterion's text draws the new row right after the criterion, under
// the row the criterion stands in: the person's question, which the outline draws once, in the row
// of the block the asks read indexed it from. That row's id is the block's id in the spec, not the
// ask's own id, and its read id is the ask's, the first of the two the read's walk reaches and the
// parent the read gives the criterion. The caret is in the new row; its one placing PATCH names the
// ask, and the placed node keeps the row and the caret.
test("a new row below a criterion under a question stands in the question's row, read as the ask", async () => {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  const parent = `ask/${QUESTION.id}`;
  const sent = answerNodeRoutes({
    patches: [{ body: { after: null, parent, placement_seq: PLACED_SEQ }, status: 200 }],
  });
  const live = drawLive(undefined, [QUESTION_ASK]);
  const question = await waitFor(() => {
    const row = rowOf(live.view, QUESTION_BLOCK);
    if (row === null) throw new Error("no row is drawn for the question's block");
    return row;
  });
  expect(CRITERION.parent?.id, "the read gives the criterion another parent").toBe(QUESTION.id);
  expect(question.dataset.nodeId, "the question's row is the ask's own").not.toBe(QUESTION.id);
  expect(question.dataset.nodeReadId, "the question's row is not read as the ask").toBe(
    QUESTION.id
  );
  expect(rowOf(live.view, QUESTION), "the ask is drawn in a row of its own").toBeNull();
  const readAs = [...live.view.container.querySelectorAll<HTMLElement>("[data-node-row]")].filter(
    (row) => row.dataset.nodeReadId === QUESTION.id || row.dataset.nodeReadId === QUESTION_BLOCK.id
  );
  expect(
    readAs.map((row) => row.dataset.rowKey),
    "the question is drawn other than once"
  ).toEqual([question.dataset.rowKey]);
  const questionKey = question.dataset.rowKey ?? "";
  const criterionKey = rowId(CRITERION);
  expect(childKeys(live.view, questionKey), "the criterion stands elsewhere").toContain(
    criterionKey
  );

  const { editable } = await editRow(live, user, CRITERION, SPEC_DOCUMENT.id);
  await caretAt(textIn(editable, CRITERION.block_id ?? ""), wordsOfNode(CRITERION).length);
  expect(pressIn(editable, "Enter"), "Enter at the end was left to the editor").toBe(false);
  const fresh = await caretInNewRow(live);
  const id = fresh.row.dataset.nodeId ?? "";
  typed.id = id;
  const children = childKeys(live.view, questionKey);
  expect(children.indexOf(id), "Enter's row stands elsewhere").toBe(
    children.indexOf(criterionKey) + 1
  );
  expect(live.edited.at(-1), "Enter's row is not edited in the tree artifact").toBe(TREE_ID);

  pressIn(fresh.editable, "Q");
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  const before = caretPlace();
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]).toEqual({
    body: { after: null, parent },
    dryRun: false,
    expected: null,
    id,
    ifMatch: PROSE_IF_MATCH,
  });
  await waitFor(() =>
    expect(heldSeq(live, id), "the PATCH's answer was not taken").toBe(PLACED_SEQ)
  );
  await waitInAct(50);
  expect(heldNode(live, id)?.parent?.id).toBe(QUESTION.id);
  expect(cached(live), "the placing was written into the cache").toEqual(converted);
  expect(fresh.row.isConnected, "the placed node is drawn in another row").toBe(true);
  expect(fresh.row.dataset.rowKey, "the placed node's row moved").toBe(id);
  expect(document.activeElement, "the row lost the caret").toBe(fresh.editable);
  expect(caretPlace(), "the caret moved").toEqual(before);
});

const MEMO = nodeOf(converted, "<memo>");
const PARAGRAPH = nodeOf(converted, "<tree/paragraph>");

/** The fixture's read with the question's block the last block of the spec under the issue: the
 *  criterion, with all that stands under it, moved from under the ask to stand right under the
 *  issue after the memo, and the decision and its reading left out. The criterion is then a block
 *  of the spec before the question's block under the issue, and the paragraph of the issue's own
 *  fragment the ranked node right after that block. */
function questionLastInSpec(): TreeAnswer {
  const under = new Set([CRITERION.id]);
  const moved: TreeAnswerNode[] = [];
  const kept: TreeAnswerNode[] = [];
  for (const node of converted.nodes ?? []) {
    const parent = node.parent?.id;
    if (node === CRITERION || (parent !== undefined && under.has(parent))) {
      under.add(node.id);
      moved.push(node === CRITERION ? { ...node, parent: MEMO.parent } : node);
    } else if (node !== DECISION && parent !== DECISION.id) {
      kept.push(node);
    }
  }
  const at = kept.indexOf(MEMO) + 1;
  return { ...converted, nodes: [...kept.slice(0, at), ...moved, ...kept.slice(at)] };
}

// R4 and R8: Indent of the ranked node right after the question's block puts it under the block,
// which the outline draws in the question's row, the one row of the ask and its block, read as
// the ask. Once the move is taken, the node's row there takes the focus, as after any taken move,
// although the parent the read gives the node is the block and not the ask the row is read as.
test("a node indented under the question's block takes the focus in the question's row", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const placed = `${String(PARAGRAPH.placement_seq)}@2`;
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      { body: { after: null, parent: QUESTION_BLOCK.id, placement_seq: placed }, status: 200 },
    ],
  });
  const live = drawLive(undefined, [QUESTION_ASK], questionLastInSpec());
  const question = await waitFor(() => {
    const row = rowOf(live.view, QUESTION_BLOCK);
    if (row === null) throw new Error("no row is drawn for the question's block");
    return row;
  });
  expect(question.dataset.nodeReadId, "the question's row is not read as the ask").toBe(
    QUESTION.id
  );
  await pickOn(live, user, PARAGRAPH, CONTROL_LABELS.edit_indent);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]?.body, "Indent names another parent").toEqual({
    after: null,
    parent: QUESTION_BLOCK.id,
  });
  const under = await waitFor(() => {
    const found = rowUnder(live.view, QUESTION_BLOCK, PARAGRAPH);
    if (found === null) throw new Error("the question's row draws no row of the paragraph");
    return found;
  });
  expect(heldNode(live, PARAGRAPH.id)?.parent?.id, "the read gives another parent").toBe(
    QUESTION_BLOCK.id
  );
  expect(cached(live), "the move was written into the cache").toEqual(questionLastInSpec());
  await waitFor(() =>
    expect(document.activeElement, "the moved row does not hold the focus").toBe(under)
  );
  await waitInAct(50);
  expect(document.activeElement, "the focus left the moved row").toBe(under);
});

// R3: New row below on a block of the spec draws the new row right after the spec's last block
// under the parent. Where that block is the question's, the new row is drawn right after the
// question's row, the one row of the ask and its block, read as the ask.
test("a new row below a block of the spec stands right after the question's row where the question's block is the spec's last", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const live = drawLive(undefined, [QUESTION_ASK], questionLastInSpec());
  const question = await waitFor(() => {
    const row = rowOf(live.view, QUESTION_BLOCK);
    if (row === null) throw new Error("no row is drawn for the question's block");
    return row;
  });
  expect(question.dataset.nodeReadId, "the question's row is not read as the ask").toBe(
    QUESTION.id
  );
  await pickOn(live, user, CRITERION, CONTROL_LABELS.edit_new_below);
  const below = await caretInNewRow(live);
  const top = childKeys(live.view, KEY);
  expect(top.indexOf(below.row.dataset.nodeId ?? ""), "New row below stands elsewhere").toBe(
    top.indexOf(question.dataset.rowKey ?? "") + 1
  );
});

// R3: the reader typing on while the placing PATCH is out, and after it lands, loses no character,
// and the block is written once.
test("typing across the placing PATCH loses no character", async () => {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      {
        body: { after: HEADING.id, parent: `issue/${NAMED}`, placement_seq: PLACED_SEQ },
        gate: out.promise,
        status: 200,
      },
    ],
  });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);
  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  typed.id = id;
  pressIn(editable, "Q");
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  const view = tree?.editor?.view;
  if (view === undefined) throw new Error("the tree artifact's editor was never made");
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  typeInEditor(view, "ui");
  out.resolve();
  await waitFor(() =>
    expect(heldSeq(live, id), "the PATCH's answer was not taken").toBe(PLACED_SEQ)
  );
  expect(cached(live), "the placing was written into the cache").toEqual(converted);
  typeInEditor(view, "ck");
  await waitInAct(50);
  expect(fragmentOf(tree).filter((block) => block.includes(id))).toEqual([
    `paragraph ${id}: Quick`,
  ]);
  expect(document.activeElement, "typing across the PATCH lost the focus").toBe(editable);
  // The letters typed after the first carry Proof's authored mark in their own text node, so the
  // caret's place in the block is read from the editor's selection as well as the DOM's block.
  expect(caretPlace().every((point) => point.startsWith(`${id}|`))).toBe(true);
  const end = view.state.doc.content.size - 1;
  expect([view.state.selection.anchor, view.state.selection.head]).toEqual([end, end]);
  expect(sent.patches, "the placing PATCH went again").toHaveLength(1);
});

// R3: the outline hears of each write of Graph's held read in TanStack Query's flush after it, a
// timer on in a browser (`holdNotifications`), where the new rows tell the tree at once. A new row
// under the heading - whose node the server keeps under the issue, under another row's key, until
// its PATCH places it - is typed in while the read that holds the node, and then the PATCH's
// answer, each land a flush before the outline draws them: the row stays the same element under
// its key with the editor and the caret, the editing never lets the editor go, and every letter
// goes into the block.
test("typing in a new row under a node while its placing settles keeps the row and its editor", async () => {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      {
        body: { after: null, parent: HEADING.id, placement_seq: PLACED_SEQ },
        gate: out.promise,
        status: 200,
      },
    ],
  });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);
  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_under);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  typed.id = id;
  const key = id;
  expect(row.dataset.rowKey, "New row under stands elsewhere").toBe(key);
  pressIn(editable, "Q");
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  const view = tree?.editor?.view;
  if (view === undefined) throw new Error("the tree artifact's editor was never made");
  // The row, at each step: the same element under its key, the editor in it holding the focus,
  // and the document's one editor never let go.
  const kept = (step: string) => {
    expect(row.isConnected, `${step}: the row was drawn anew`).toBe(true);
    expect(row.dataset.rowKey, `${step}: the row moved`).toBe(key);
    expect(document.activeElement, `${step}: the row lost the caret`).toBe(editable);
    expect(editorsFrom(live, TREE_ID), `${step}: the editing let the editor go`).toEqual([TREE_ID]);
  };

  let notifications = holdNotifications();
  try {
    hearTreeVersion(live);
    await waitFor(() => expect(sent.patches).toHaveLength(1));
    typeInEditor(view, "u");
    kept("the read that holds the node landed");
    notifications.tell();
    expect(row.dataset.nodeReadId, "the row does not draw the read's node").toBe(id);
    kept("the outline drew the read that holds the node");
    typeInEditor(view, "i");

    notifications = holdNotifications();
    out.resolve();
    await waitFor(() =>
      expect(heldSeq(live, id), "the PATCH's answer was not taken").toBe(PLACED_SEQ)
    );
    expect(cached(live), "the placing was written into the cache").toEqual(converted);
    await waitInAct(50);
    kept("the PATCH's answer landed");
    typeInEditor(view, "c");
    notifications.tell();
  } finally {
    notifications.tell();
  }
  await waitInAct(50);
  kept("the outline drew the placed node");
  typeInEditor(view, "k");
  expect(fragmentOf(tree).filter((block) => block.includes(id))).toEqual([
    `paragraph ${id}: Quick`,
  ]);
  const end = view.state.doc.content.size - 1;
  expect([view.state.selection.anchor, view.state.selection.head], "the caret moved").toEqual([
    end,
    end,
  ]);
  expect(sent.patches.map((patch) => patch.body)).toEqual([{ after: null, parent: HEADING.id }]);
});

const MESSAGE = nodeOf(converted, "<message>");
const AGENT_REPLY = nodeOf(converted, "<agent-reply>");

/** The message as the node routes name it (`placement.ts`' `routeId`), and its own block. */
const MESSAGE_ROUTE = `message/${MESSAGE.id}`;
const MESSAGE_BLOCK = `${MESSAGE_ROUTE}#b1`;

/** A new row that New row under made on the row of `parent`, with `Q` typed in it, the read that
 *  holds its node landed, and its placing PATCH answered with `answer` and taken: the page, the
 *  room of the issue's own fragment and its editor, the new row and its editable, the keys of the
 *  rows right under `parent`'s before the new row was made and as it was first drawn, the caret as
 *  the reader left it, and what the PATCH carried. */
async function placedUnder(
  parent: TreeAnswerNode,
  answer: { readonly after: string | null; readonly parent: string }
) {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  const sent = answerNodeRoutes({
    patches: [{ body: { ...answer, placement_seq: PLACED_SEQ }, status: 200 }],
  });
  const live = drawLive();
  const tree = live.rooms.get(TREE_ID);
  const above = await waitFor(() => {
    const row = rowOf(live.view, parent);
    if (row === null) throw new Error(`no row is drawn for ${parent.id}`);
    return row;
  });
  const parentKey = above.dataset.rowKey ?? "";
  const before = childKeys(live.view, parentKey);

  await pickOn(live, user, parent, CONTROL_LABELS.edit_new_under);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  typed.id = id;
  const drawn = childKeys(live.view, parentKey);
  pressIn(editable, "Q");
  await waitFor(() => expect(caretPlace()).toEqual([`${id}|Q|1`, `${id}|Q|1`]));
  const caret = caretPlace();
  const view = tree?.editor?.view;
  if (view === undefined) throw new Error("the tree artifact's editor was never made");
  const selection = [view.state.selection.anchor, view.state.selection.head];
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  await waitFor(() =>
    expect(heldSeq(live, id), "the PATCH's answer was not taken").toBe(PLACED_SEQ)
  );
  expect(cached(live), "the placing was written into the cache").toEqual(converted);
  await waitInAct(50);
  return {
    before,
    caret,
    drawn,
    editable,
    id,
    key: id,
    live,
    parentKey,
    row,
    selection,
    sent,
    tree,
    view,
  };
}

// R3: the read answers a node's conversation - an item's own blocks, its replies - before its
// ranked children. New row under a message that holds its block and a reply draws the new row
// after the reply, where the read answers the node once its PATCH places it first of the issue's
// own fragment there. The placed node keeps the row, the same element under the same key at the
// same place, with the caret, and the next letter the reader types goes into its block.
test("a new row under a node with conversation children stands after them and keeps the caret once placed", async () => {
  expect(
    (converted.nodes ?? []).flatMap((node) => (node.parent?.id === MESSAGE.id ? [node.id] : [])),
    "the fixture's message holds another conversation"
  ).toEqual([MESSAGE_BLOCK, AGENT_REPLY.id]);
  const placed = await placedUnder(MESSAGE, { after: null, parent: MESSAGE_ROUTE });
  const reply = AGENT_REPLY.id;
  expect(placed.before, "the reply stands elsewhere").toEqual([reply]);
  expect(placed.drawn, "New row under stands elsewhere among the message's children").toEqual([
    reply,
    placed.key,
  ]);
  expect(placed.sent.patches.map((patch) => patch.body)).toEqual([
    { after: null, parent: MESSAGE_ROUTE },
  ]);
  expect(heldNode(placed.live, placed.id)?.parent?.id).toBe(MESSAGE.id);
  expect(placed.row.isConnected, "the placed node is drawn in another row").toBe(true);
  expect(childKeys(placed.live.view, placed.parentKey), "the placed node's row moved").toEqual([
    reply,
    placed.key,
  ]);
  expect(document.activeElement, "the row lost the caret").toBe(placed.editable);
  expect(caretPlace(), "the caret moved").toEqual(placed.caret);
  typeInEditor(placed.view, "u");
  expect(fragmentOf(placed.tree).filter((block) => block.includes(placed.id))).toEqual([
    `paragraph ${placed.id}: Qu`,
  ]);
  expect(document.activeElement, "the next letter took the caret out of the row").toBe(
    placed.editable
  );
});

// R3: where the PATCH's answer places the node under another parent - right after the heading
// under the issue - the outline draws the node's own row there, under another key, and the
// editing follows it with the document's one editor and the caret where the reader had it.
test("a placed node drawn under another row's key takes the editing and the caret with it", async () => {
  const placed = await placedUnder(MESSAGE, { after: HEADING.id, parent: `issue/${NAMED}` });
  const key = placed.id;
  const top = childKeys(placed.live.view, KEY);
  expect(top.indexOf(key), "the placed node stands elsewhere").toBe(top.indexOf(HEADING.id) + 1);
  expect(document.activeElement, "the placed node's row lost the caret").toBe(placed.editable);
  expect(placed.editable.closest<HTMLElement>("[data-node-row]")?.dataset.rowKey).toBe(key);
  // The row drawn anew draws the editor's selection again, which names the end of the block's
  // text as the paragraph's own point: the caret is read from the editor and its block.
  expect(
    caretPlace().every((point) => point.startsWith(`${placed.id}|`)),
    "the caret left the node's block"
  ).toBe(true);
  expect(
    [placed.view.state.selection.anchor, placed.view.state.selection.head],
    "the caret moved"
  ).toEqual(placed.selection);
  expect(editorsFrom(placed.live, TREE_ID), "the placing let the editor go").toEqual([TREE_ID]);
  typeInEditor(placed.view, "u");
  expect(fragmentOf(placed.tree).filter((block) => block.includes(placed.id))).toEqual([
    `paragraph ${placed.id}: Qu`,
  ]);
});

/** A comment on the issue, tied to no text, which the outline draws as a row of its own, and the
 *  node routes' name of it (`placement.ts`' `routeId`). */
const COMMENT = "<comment-on-issue>";
const COMMENT_ROUTE = `comment/${COMMENT}`;

/** How many replies the comment holds. */
const REPLIES = 21;

/** The cursors of the second and the third page of `commentRead`'s read: each names the node its
 *  page starts at. */
const PAGE_CURSORS = ["<cursor:block:<tree/paragraph>>", "<cursor:block:<tree/table>>"] as const;

/** `PLACED_SEQ` where a node of a read carries it: the fixture names each sequence, where the
 *  read's type holds a number. */
const PLACED_NODE_SEQ = PLACED_SEQ as unknown as TreeAnswerNode["placement_seq"];

/**
 * The fixture's converted read on three pages, as the read of an issue too large for one answers
 * it, with a comment on the issue among its conversation: tied to no text, it holds its own block,
 * `REPLIES` replies, which hold no rank, and six blocks of the issue's own fragment placed under
 * it before, ranked, which the read answers after the replies. The first page holds the issue,
 * its conversation and the spec's blocks under it, the second the first blocks of the issue's own
 * fragment, and the third the rest of them, then its unranked children and the context: the node
 * of a new row's block stands on the third, at the end of the issue's own blocks (`third`), until
 * its PATCH places it. `across` is the three pages as a read gives them that read its first page
 * before the move put the node under the comment and its third after the move took it from there:
 * it holds the node on none. `placed` is the three pages read after the move, the node right after
 * the comment's replies, first of the blocks under it.
 */
function commentRead() {
  const nodes = converted.nodes ?? [];
  const at = (id: string) => nodes.findIndex((node) => node.id === id);
  const { anchor: _anchor, ...onNoText } = nodeOf(converted, "<comment-on-statement-3>");
  const itsBlock = nodeOf(converted, "comment/<comment-on-statement-3>#b1");
  const under = (id: string): TreeAnswerNode["parent"] => ({
    first_line: itsBlock.text,
    id,
    kind: "comment",
    supertag: "comment",
  });
  const comment = (id: string, parent: TreeAnswerNode["parent"]): TreeAnswerNode[] => [
    { ...onNoText, id, parent },
    { ...itsBlock, id: `comment/${id}#b1`, parent: under(id) },
  ];
  const replies = Array.from({ length: REPLIES }, (_, index) =>
    comment(`<reply-${index}>`, under(COMMENT))
  );
  const placedBefore = ["20U", "21", "22", "23", "24", "25"].map((rank, index) => ({
    ...PARAGRAPH,
    block_id: `<placed-under-comment-${index}>`,
    id: `<placed-under-comment-${index}>`,
    parent: under(COMMENT),
    rank,
  }));
  const firstNodes = (moved?: TreeAnswerNode): TreeAnswerNode[] => [
    ...nodes.slice(0, at("<question-block>")),
    ...comment(COMMENT, MESSAGE.parent),
    ...replies.flat(),
    ...(moved === undefined ? [] : [moved]),
    ...placedBefore,
    ...nodes.slice(at("<question-block>"), at("<tree/paragraph>")),
  ];
  const secondNodes = nodes.slice(at("<tree/paragraph>"), at("<tree/table>"));
  const rest = nodes.slice(at("<tree/table>"));
  const unranked = rest.findIndex((node) => node.id === "<constraint>");
  const first: TreeAnswer = {
    ...converted,
    cursor: PAGE_CURSORS[0],
    nodes: firstNodes(),
    remaining: secondNodes.length + rest.length,
  };
  const whole = (head: TreeAnswerNode[]): TreeAnswer => ({
    ...first,
    cursor: null,
    nodes: [...head, ...secondNodes, ...rest],
    remaining: undefined,
  });
  const second: TreeAnswer = {
    ...converted,
    cursor: PAGE_CURSORS[1],
    nodes: secondNodes,
    remaining: rest.length,
    tuples: [],
  };
  return {
    across: whole(firstNodes()),
    first,
    placed: (written: TreeAnswerNode) =>
      whole(
        firstNodes({
          ...written,
          parent: under(COMMENT),
          placement_seq: PLACED_NODE_SEQ,
          rank: "20",
        })
      ),
    second,
    third: (written: TreeAnswerNode | undefined): TreeAnswer => ({
      ...converted,
      cursor: null,
      nodes:
        written === undefined
          ? rest
          : [...rest.slice(0, unranked), written, ...rest.slice(unranked)],
      remaining: undefined,
      tuples: [],
    }),
  };
}

// R3: a new row under a comment on the issue - which holds its own block, its replies, with no
// rank, and the blocks placed under it before, ranked - in a read of three pages, whose node
// first stands on the third, at the end of the issue's own blocks, and which the prose read holds.
// While the one placing PATCH is out, a read of the three pages that was out as it went answers
// with the node on none: its first page was read before the move put the node under the comment,
// its third after the move took it from there. The answer is taken on that read, which holds no
// node to write it into, so the node as the prose read gave it is written at the body's place.
// Every render from the answer to the next read draws a row of the node with the caret in it, and
// the letter the reader types goes into its block; the next read, which holds the node under the
// comment, draws it in that same row.
test("a new row under a comment keeps its row and its caret until a read holds its placed node", async () => {
  const user = userEvent.setup();
  const read = commentRead();
  // The new row's node, once the page has chosen its block id: the third page holds it.
  let written: TreeAnswerNode | undefined;
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    if (query.kind?.includes("prose") === true) return proseWith(written?.id ?? "");
    // A read from the first page is the case's to answer, which it does by writing the read.
    if (query.cursor === undefined) return NEVER;
    return query.cursor === PAGE_CURSORS[0] ? read.second : read.third(written);
  });
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    patches: [
      {
        body: { after: null, parent: COMMENT_ROUTE, placement_seq: PLACED_SEQ },
        gate: out.promise,
        status: 200,
      },
    ],
  });
  // Whether each commit of the outline from the PATCH's answer on drew a row of the node with the
  // caret in it.
  const commits: boolean[] = [];
  let heard: (() => void) | undefined;
  const live = drawLive(undefined, undefined, read.first, () => heard?.());
  const tree = live.rooms.get(TREE_ID);
  const commentKey = COMMENT;
  const afterReplies = (keys: readonly string[]) => keys.indexOf(`<reply-${REPLIES - 1}>`) + 1;
  await pickOn(live, user, nodeOf(read.first, COMMENT), CONTROL_LABELS.edit_new_under);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  const key = id;
  const drawn = childKeys(live.view, commentKey);
  expect(drawn.indexOf(key), "New row under stands elsewhere among the comment's children").toBe(
    afterReplies(drawn)
  );
  const node = writtenNode(id);
  written = node;
  pressIn(editable, "Q");
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  expect(sent.patches[0]).toEqual({
    body: { after: null, parent: COMMENT_ROUTE },
    dryRun: false,
    expected: null,
    id,
    ifMatch: PROSE_IF_MATCH,
  });
  const view = tree?.editor?.view;
  if (view === undefined) throw new Error("the tree artifact's editor was never made");
  const { queryKey } = outlineQuery(KEY, "graph");
  await act(async () => {
    live.client.setQueryData(queryKey, read.across);
  });
  expect(holdsCaret(live, id), "the read out as the PATCH went took the row's caret").toBe(true);

  heard = () => commits.push(holdsCaret(live, id));
  out.resolve();
  // A taken answer is kept with the issue's taken moves, and reads no outline.
  await waitFor(() =>
    expect(heldSeq(live, id), "the page took no answer of the PATCH").toBe(PLACED_SEQ)
  );
  await waitInAct(50);
  expect(commits, "a render after the answer drew no row of the node with the caret").not.toContain(
    false
  );
  expect(row.isConnected, "the node's row was drawn anew").toBe(true);
  expect(document.activeElement, "the row lost the caret").toBe(editable);
  typeInEditor(view, "u");
  expect(fragmentOf(tree).filter((block) => block.includes(id))).toEqual([`paragraph ${id}: Qu`]);

  const notifications = holdNotifications();
  try {
    await act(async () => {
      live.client.setQueryData(queryKey, read.placed(node));
    });
  } finally {
    notifications.tell();
  }
  await waitInAct(50);
  expect(commits, "a render of the next read drew no row of the node with the caret").not.toContain(
    false
  );
  expect(newRowsOf(live.client, KEY), "the new row stayed once a read held its node").toEqual([]);
  expect(row.isConnected, "the placed node is drawn in another row").toBe(true);
  expect(row.dataset.nodeReadId, "the row is not the placed node's").toBe(id);
  const placed = childKeys(live.view, commentKey);
  expect(placed.indexOf(key), "the placed node's row moved").toBe(afterReplies(placed));
  expect(document.activeElement, "the placed node's row lost the caret").toBe(editable);
  typeInEditor(view, "i");
  expect(fragmentOf(tree).filter((block) => block.includes(id))).toEqual([`paragraph ${id}: Qui`]);
});

// R3: the same new row under the comment, with a read of Graph's tree out as its one placing PATCH
// goes: made again from the first page before the page read the node's next pages, it reads those
// pages again too, its first page answered before the move put the node under the comment and its
// third after the move took the node from there, so it answers with the node on no page, here only
// once the PATCH's answer is taken and the new row let go. The page gives that read up before the
// PATCH goes, so it never takes the place of the read the answer is drawn over: every render
// from the answer on draws a row of the node with the caret in it, and the letter the reader types
// goes into its block.
test("a new row under a comment keeps its row and its caret when a read out as its PATCH went answers after it", async () => {
  const user = userEvent.setup();
  const read = commentRead();
  // The new row's node, once the page has chosen its block id: the third page holds it until the
  // PATCH moves it.
  let written: TreeAnswerNode | undefined;
  let moved = false;
  // The read out as the PATCH goes, held until the case lets it answer, and the signal it went
  // with. Every read from the first page after it is the one after the answer (R7), which never
  // answers here.
  const spanning = Promise.withResolvers<void>();
  const signals: AbortSignal[] = [];
  spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}, init = {}) => {
    if (query.kind?.includes("prose") === true) return proseWith(written?.id ?? "");
    if (query.cursor !== undefined) {
      if (query.cursor === PAGE_CURSORS[0]) return read.second;
      return read.third(moved ? undefined : written);
    }
    if (!isOutline(query) || init.signal === undefined || signals.length > 0) return NEVER;
    signals.push(init.signal);
    await spanning.promise;
    return read.first;
  });
  const out = Promise.withResolvers<void>();
  const sent = answerNodeRoutes({
    patches: [
      {
        body: { after: null, parent: COMMENT_ROUTE, placement_seq: PLACED_SEQ },
        gate: out.promise,
        status: 200,
      },
    ],
  });
  // Whether each commit of the outline from the PATCH's answer on drew a row of the node with the
  // caret in it.
  const commits: boolean[] = [];
  let heard: (() => void) | undefined;
  const live = drawLive(undefined, undefined, read.first, () => heard?.());
  const tree = live.rooms.get(TREE_ID);
  await pickOn(live, user, nodeOf(read.first, COMMENT), CONTROL_LABELS.edit_new_under);
  const { editable, row } = await caretInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  written = writtenNode(id);
  act(() => readOutlinesAgain(live.client, KEY, ["graph"]));
  expect(signals, "Graph's read was not read again").toHaveLength(1);
  pressIn(editable, "Q");
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(1));
  const view = tree?.editor?.view;
  if (view === undefined) throw new Error("the tree artifact's editor was never made");
  heard = () => commits.push(holdsCaret(live, id));
  moved = true;
  out.resolve();
  await waitFor(() =>
    expect(heldSeq(live, id), "the page took no answer of the PATCH").toBe(PLACED_SEQ)
  );
  await waitFor(() =>
    expect(newRowsOf(live.client, KEY), "the new row stayed once the answer placed it").toEqual([])
  );
  await act(async () => {
    spanning.resolve();
  });
  await waitInAct(50);
  expect(commits, "a render after the answer drew no row of the node with the caret").not.toContain(
    false
  );
  expect(signals[0]?.aborted, "the read out as the PATCH went was not given up").toBe(true);
  expect(row.isConnected, "the placed node is drawn in another row").toBe(true);
  expect(document.activeElement, "the row lost the caret").toBe(editable);
  typeInEditor(view, "u");
  expect(fragmentOf(tree).filter((block) => block.includes(id))).toEqual([`paragraph ${id}: Qu`]);
});

// R3: Enter in the middle of a block's text is the editor's own key - in a statement's paragraph
// the editor refuses the split - and makes no new row; nothing is sent.
test("Enter in the middle of a block's text keeps today's behaviour", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes();
  const live = drawLive();
  const unread = () =>
    live.view.container.querySelectorAll("[data-node-row]:not([data-node-read-id])");
  const drawnBefore = unread().length;
  const { editable, view } = await editRow(live, user, STATEMENT_3, SPEC_DOCUMENT.id);
  const blocks = blocksOf(view);
  const words = wordsOfNode(STATEMENT_3);
  await caretAt(textIn(editable, "s3"), 5);
  pressIn(editable, "Enter");
  expect(blocksOf(view), "Enter split the statement").toEqual(blocks);
  await waitInAct(50);
  expect(unread().length, "Enter in the middle made a new row").toBe(drawnBefore);
  expect(caretPlace(), "the caret left the statement").toEqual([`s3|${words}|5`, `s3|${words}|5`]);
  expect(sent.patches).toEqual([]);
});

// ---------------------------------------------------------------------------------------------
// A new row picked where no row's editor is open (R3, the spec's "A new row's node"): drawn at
// the pick with the caret in a field of its own, which takes the reader's typing while the room
// opens; the editor made of that room takes the field's words and its caret in one render; the
// outline's keys act in the field at once; and a room that does not open leaves the pick a
// refusal with the words kept (R2).
// ---------------------------------------------------------------------------------------------

/** The field the row a pick drew takes the reader's typing in (R3), with its row: the field that
 *  holds the caret now, which the pick's own commit put it in - no waiting, since the pick draws
 *  the row and its caret. */
function fieldInNewRow(live: Pick<LiveOutline, "view">): {
  readonly field: HTMLTextAreaElement;
  readonly row: HTMLElement;
} {
  const field = document.activeElement;
  const row = field instanceof HTMLElement ? field.closest<HTMLElement>("[data-node-row]") : null;
  if (
    !(field instanceof HTMLTextAreaElement) ||
    row === null ||
    !live.view.container.contains(row)
  ) {
    throw new Error("the pick put no caret in a new row's field");
  }
  expect(row.hasAttribute("data-node-read-id"), "the field is in a row the read holds").toBe(false);
  return { field, row };
}

/** The editor of the issue's own fragment once the room has made it (`drawLive`'s `opening`). */
function roomEditor(live: LiveOutline): Promise<EditorView> {
  return waitFor(
    () => {
      const view = live.rooms.get(TREE_ID)?.editor?.view;
      if (view === undefined) throw new Error("the room's editor was never made");
      return view;
    },
    { timeout: 10_000 }
  );
}

/** The field the row of the new row `id` draws, or null where it draws none. */
function fieldOf(live: LiveOutline, id: string): HTMLTextAreaElement | null {
  return (
    live.view.container.querySelector<HTMLTextAreaElement>(
      `${nodeRowSelectorOf(id)} [${NEW_ROW_FIELD_ATTRIBUTE}]`
    ) ?? null
  );
}

// R3: the pick draws the row at its place with the caret in a field of the row, before any editor
// of the room is made, and the reader's typing goes in there at once; nothing is written and no
// request goes.
test("a new row picked from the menu before the room opens is drawn with the caret at the pick", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  // The blocks the room holds, read once the pick has drawn its editor's place in the row.
  const fragment = fragmentOf(tree);
  expect(tree?.editor, "the room's editor was made before the caret").toBeUndefined();
  expect(live.edited.at(-1), "the pick opened no room").toBe(TREE_ID);
  const top = childKeys(live.view, KEY);
  expect(top.indexOf(row.dataset.nodeId ?? ""), "the new row stands elsewhere").toBe(
    top.indexOf(HEADING.id) + 1
  );

  await user.type(field, "Quick");
  expect(field.value, "the field took no typing").toBe("Quick");
  expect(document.activeElement, "the field lost the caret").toBe(field);
  expect(tree?.editor, "the room's editor was made").toBeUndefined();
  expect(fragmentOf(tree), "the field's words were written in the room").toEqual(fragment);
  expect(sent.patches, "the pick sent a request").toEqual([]);
});

// R3 and this issue's R1: New row below picked from the node menu draws the new row, the field it
// takes the reader's typing in and the focus on that row in one commit of the outline - the focus
// goes into the field in one move, and the outline holds that row from the render that drew it -
// and the outline draws nothing else for the pick.
test("New row below from the menu draws the new row with the focus in its field in one commit", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const heard = { current: undefined as (() => void) | undefined };
  const commits: string[] = [];
  const live = drawLive(undefined, undefined, converted, () => heard.current?.(), {
    opens: opening.promise,
  });
  await openMenu(live.view, user, HEADING);
  const before = rowIds(live.view);
  // At each commit from the press on: whether the new row is drawn, and whether it draws the
  // field the reader types in. The record is marked by a listener of the entry's own, which hears
  // the press before React does.
  const picked = entry(live.view, CONTROL_LABELS.edit_new_below);
  picked.addEventListener(
    "click",
    () => {
      heard.current = () => {
        const made = [...live.view.container.querySelectorAll<HTMLElement>("[data-node-row]")].find(
          (row) => !before.includes(row.dataset.nodeId ?? "")
        );
        commits.push(
          made === undefined
            ? "no new row"
            : made.querySelector(`[${NEW_ROW_FIELD_ATTRIBUTE}]`) === null
              ? "new row drawn, no field"
              : "new row drawn with its field"
        );
      };
    },
    { capture: true, once: true }
  );
  await user.click(picked);
  const { field, row } = fieldInNewRow(live);
  await waitInAct(50);
  // The pick's commit draws the row and its field whole; the one after it is the second commit
  // this page draws after a reader's act, with nothing of its own, which draws no row again (as a
  // move's press leaves one, above).
  expect(commits, "the pick drew the new row in more than one commit").toEqual([
    "new row drawn with its field",
    "new row drawn with its field",
  ]);
  expect(document.activeElement, "the field does not hold the caret").toBe(field);
  expect(tabStopRow(live.view), "the outline holds another row").toBe(row.dataset.nodeId);
});

test("New row below draws its field past the page before drawing the preceding children", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const siblings = Array.from({ length: CHILD_PAGE + 5 }, (_, at) => {
    const block_id = `extra-spec-${at}`;
    return { ...STATEMENT_3, id: block_id, block_id, rank: `20${String(at).padStart(3, "0")}` };
  });
  const preceding = `spec#b-extra-spec-${CHILD_PAGE + 4}`;
  const read: TreeAnswer = {
    ...converted,
    nodes: (converted.nodes ?? []).flatMap((node) =>
      node.id === "<prose-under-criterion>" ? [...siblings, node] : [node]
    ),
  };
  const opening = Promise.withResolvers<void>();
  let onCommit: (() => void) | undefined;
  const live = drawLive(undefined, undefined, read, () => onCommit?.(), { opens: opening.promise });
  await openMenu(live.view, user, STATEMENT_1);
  const pageWords = `${siblings.length + 4 - CHILD_PAGE} ${CONTROL_LABELS.page_rows}`;
  const before = rowIds(live.view);
  const frames = framesByHand();
  try {
    let first: { added: number; previous: string } | undefined;
    onCommit = () => {
      const row = live.view.container
        .querySelector(`[${NEW_ROW_FIELD_ATTRIBUTE}]`)
        ?.closest("[data-node-row]");
      if (row === null || row === undefined) return;
      first ??= {
        added: rowIds(live.view).length - before.length,
        previous: row.previousElementSibling?.textContent?.trim() ?? "",
      };
    };
    await user.click(entry(live.view, CONTROL_LABELS.edit_new_below));
    const { field, row } = fieldInNewRow(live);
    expect(first?.added, "the new row's first commit mounted other rows").toBe(1);
    expect(first?.previous, "the new row was not drawn after the page control").toBe(pageWords);

    await frames.run();
    expect(row.previousElementSibling?.textContent?.trim()).toBe(first?.previous);
    await frames.run();
    expect(row.previousElementSibling?.getAttribute("data-node-id")).toBe(preceding);
    expect(row.nextElementSibling?.textContent?.trim()).toBe(`1 ${CONTROL_LABELS.page_row}`);
    expect(document.activeElement === field, "the new row's field lost focus").toBe(true);
    expect(field.isConnected, "the new row's field was remounted").toBe(true);
  } finally {
    frames.restore();
  }
});

// This issue's R1, on the focus: New row below and New row under picked from the node menu give the
// focus to no row of the outline before the new row's field takes it. The row the menu was opened
// on, focused first, would hold the focus as the commit that draws the new row moves the outline's
// tab stop off it, which makes the browser recompute every style of the page in the middle of that
// commit. Each focus an element of the outline takes from the press on is recorded, from a listener
// of the entry's own that hears the press before React does.
for (const word of [CONTROL_LABELS.edit_new_below, CONTROL_LABELS.edit_new_under]) {
  test(`${word} from the menu gives the focus to the new row's field and to no row before it`, async () => {
    const user = userEvent.setup();
    holdTreeReads();
    answerNodeRoutes({ deletes: [deleted.dry_run] });
    const opening = Promise.withResolvers<void>();
    const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
    const opened = await openMenu(live.view, user, HEADING);
    const tree = opened.closest<HTMLElement>('[role="tree"]');
    if (tree === null) throw new Error("the row the menu was opened on is in no tree");
    const took: HTMLElement[] = [];
    const record = (event: FocusEvent) => {
      if (event.target instanceof HTMLElement) took.push(event.target);
    };
    const picked = entry(live.view, word);
    picked.addEventListener("click", () => tree.addEventListener("focusin", record), {
      capture: true,
      once: true,
    });
    await user.click(picked);
    const { field } = fieldInNewRow(live);
    tree.removeEventListener("focusin", record);
    const named = took.map((each) =>
      each === field
        ? "the new row's field"
        : each === opened
          ? "the row the menu was opened on"
          : each.hasAttribute("data-node-row")
            ? "another row"
            : "another element of the outline"
    );
    expect(named, "the pick gave the focus to a row before the new row's field").toEqual([
      "the new row's field",
    ]);
  });
}

// The same pick where its place is known and the outline draws no row there: New row below on the
// row Graph's address zooms to, whose place stands under that node's parent, outside the zoom. The
// menu closes, no row is drawn, and the focus is back on the row the menu was opened on, not on the
// page's body.
test("New row below from the menu on the row the zoom stands on draws no row and gives the focus back to that row", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const view = draw(`/issues/${KEY}/graph/${encodeURIComponent(rowId(STATEMENT_3))}`);
  const opened = await openMenu(view, user, STATEMENT_3);
  const before = rowIds(view);
  await user.click(entry(view, CONTROL_LABELS.edit_new_below));
  await waitInAct(50);
  expect(menuOf(view), "the menu is still open").toBeNull();
  expect(rowIds(view), "the pick drew a row").toEqual(before);
  const holder = document.activeElement;
  expect(
    holder === opened
      ? "the row the menu was opened on"
      : holder === document.body
        ? "the page's body"
        : "another element",
    "the row the menu was opened on lost the focus"
  ).toBe("the row the menu was opened on");
});

/** `NodeRow` as its module defines it, read before a case's spy stands in for the module's
 *  export, which `TreeRows` - this file's own draws included - reads from then on. */
const NodeRowItself = nodeRow.NodeRow;

/** Counts every row the outline draws, by the row's key, from before the page is drawn, so that
 *  each row is drawn through the stand-in from its first draw on. `keys` is emptied by a case to
 *  count the draws of one act alone. */
function countRowDraws(): { readonly keys: string[]; readonly mockRestore: () => void } {
  const keys: string[] = [];
  const spy = spyOn(nodeRow, "NodeRow").mockImplementation((props) => {
    keys.push(props.rowKey);
    return NodeRowItself(props);
  });
  return { keys, mockRestore: () => spy.mockRestore() };
}

/** How many times the outline drew its rows, `keys` holding the key of each row drawn: the draws
 *  of the row drawn most often, one where the outline drew every row once. */
function outlineDraws(keys: readonly string[]): number {
  const counts = new Map<string, number>();
  for (const key of keys) counts.set(key, (counts.get(key) ?? 0) + 1);
  return Math.max(0, ...counts.values());
}

// R3 and this issue's R1, on the page itself rather than on the outline alone: a pick of New row
// below draws the outline's rows once. The body above the outline holds the editing a row asks
// for and draws the editor of the document it names (`IssuePresetPanels.tsx`'
// `useOutlineEditing`), and the pick's editing, with the document read it starts, drew the body
// again twice over, each time drawing every row of the outline with nothing of the page to
// change. The room is held: the document read of the issue's own fragment never answers, so no
// editor of it is ever made and the new row keeps the field it takes the reader's typing in.
test("a pick of New row below from the menu with the room held renders the outline once", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  // The room of the issue's own fragment, held: its document read never answers, so the body
  // draws no editor for it and the row waits for one that is never made.
  stubs.push(spyOn(api, "getArtifact").mockReturnValue(Promise.withResolvers<Artifact>().promise));
  const drawn = countRowDraws();
  try {
    const view = draw();
    await openMenu(view, user, HEADING);
    const before = rowIds(view);
    // From the pick on.
    drawn.keys.length = 0;
    await user.click(entry(view, CONTROL_LABELS.edit_new_below));
    await waitInAct(50);
    const field = document.activeElement;
    expect(
      field instanceof HTMLTextAreaElement && field.hasAttribute(NEW_ROW_FIELD_ATTRIBUTE),
      "the pick put no caret in a new row's field"
    ).toBe(true);
    expect(rowIds(view).length, "the pick drew no new row").toBe(before.length + 1);
    expect(outlineDraws(drawn.keys), "the pick drew the outline's rows more than once").toBe(1);
  } finally {
    drawn.mockRestore();
  }
});

/** `tagFilter` as its module defines it, read before a case's spy stands in for the module's
 *  export, which `NodeRow.tsx` reads from then on. */
const tagFilterItself = presets.tagFilter;

/** Counts every row's card the outline draws (`NodeRow.tsx`' `RowCard`), by the id of the row's
 *  node: a card reads the view its node's kind tag opens (`presets.ts`' `tagFilter`) once at each
 *  draw, and nothing else on the page reads it. `ids` is emptied by a case to count the cards of
 *  one act alone. */
function countCardDraws(): { readonly ids: string[]; readonly mockRestore: () => void } {
  const ids: string[] = [];
  const spy = spyOn(presets, "tagFilter").mockImplementation((node) => {
    ids.push(node.id);
    return tagFilterItself(node);
  });
  return { ids, mockRestore: () => spy.mockRestore() };
}

// R3 and this issue's R1, on each row's card: a pick of New row below or New row under from the
// node menu, with the room held, draws the card of the new row and of the row the menu was opened
// on, which gives up the focus, and no other row's card - every other row is handed what it was
// handed before the pick. On a preview of a large issue the pick drew every row's card, and
// everything inside each, about 4,900 components, for those two rows.
for (const word of [CONTROL_LABELS.edit_new_below, CONTROL_LABELS.edit_new_under]) {
  test(`a pick of ${word} from the menu with the room held draws no card but the new row's and the picked row's`, async () => {
    const user = userEvent.setup();
    answerTreeReads(converted, NEVER);
    answerNodeRoutes({ deletes: [deleted.dry_run] });
    // The room of the issue's own fragment, held, as in the case above.
    stubs.push(
      spyOn(api, "getArtifact").mockReturnValue(Promise.withResolvers<Artifact>().promise)
    );
    const cards = countCardDraws();
    try {
      const view = draw();
      await openMenu(view, user, HEADING);
      const before = rowIds(view);
      // From the pick on.
      cards.ids.length = 0;
      await user.click(entry(view, word));
      await waitInAct(50);
      const made = rowIds(view).filter((id) => !before.includes(id));
      expect(made.length, "the pick drew no new row").toBe(1);
      expect(cards.ids, "the pick drew no card of the new row").toContain(made[0]);
      expect(
        [...new Set(cards.ids)].filter((id) => id !== rowId(HEADING) && !made.includes(id)),
        "the pick drew the card of a row it does not change"
      ).toEqual([]);
    } finally {
      cards.mockRestore();
    }
  });
}

// R3: the editor made of the room takes the field's words and the caret's offset in them: its
// block holds the words, the caret stands where it stood in the field, and the field is gone.
test("the words typed before the room opens are in the block when its editor is made, with the caret where it was", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "Quick brown");
  // The reader's caret, six letters in, where their next letter would go.
  act(() => field.setSelectionRange(6, 6));

  opening.resolve();
  await roomEditor(live);
  await waitFor(() =>
    expect(fragmentOf(tree)).toEqual([...fragment, `paragraph ${id}: Quick brown`])
  );
  await waitFor(() =>
    expect(caretPlace(), "the caret is not where the field had it").toEqual([
      `${id}|Quick brown|6`,
      `${id}|Quick brown|6`,
    ])
  );
  expect(fieldOf(live, id), "the field is still drawn").toBeNull();
  expect(row.isConnected, "the row is drawn anew").toBe(true);
});

// R3: a key pressed in the render that gives the row its editor goes to that editor: the caret is
// the editor's by then, and the letter follows the field's words in the block.
test("a key pressed as the room's editor is made goes to the editor", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "ab");

  opening.resolve();
  const view = await roomEditor(live);
  await waitFor(() => expect(fragmentOf(tree)).toEqual([...fragment, `paragraph ${id}: ab`]));
  const editable = row.querySelector<HTMLElement>('[contenteditable="true"]');
  expect(document.activeElement, "the next key would not reach the editor").toBe(editable);
  typeInEditor(view, "c");
  expect(fragmentOf(tree), "the key lost or doubled a character").toEqual([
    ...fragment,
    `paragraph ${id}: abc`,
  ]);
});

// R3: Enter at the end of a statement of the spec makes the new row in the issue's own fragment
// while the spec's editor still stands in the outline. That editor is no editor of the row's
// document, whose room is still opening: the row draws a field of its own and takes the reader's
// typing there, as a row made where no editor is open does, and the editor made of the room then
// takes the field's words.
test("a new row made while another document's editor is open takes typing in its field while its room opens", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, {
    document: TREE_ID,
    opens: opening.promise,
  });
  const tree = live.rooms.get(TREE_ID);
  const { editable } = await editRow(live, user, STATEMENT_3, SPEC_DOCUMENT.id);
  await caretAt(textIn(editable, "s3"), wordsOfNode(STATEMENT_3).length);
  expect(pressIn(editable, "Enter"), "Enter at the end was left to the editor").toBe(false);
  const { field, row } = await waitFor(() => fieldInNewRow(live));
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "Quick");
  expect(field.value, "the field took no typing").toBe("Quick");

  opening.resolve();
  await roomEditor(live);
  await waitFor(() => expect(fragmentOf(tree)).toEqual([...fragment, `paragraph ${id}: Quick`]));
});

// R3 and R2: a room whose editor the page hands to no row - its socket refused - leaves the pick
// a refusal: the row goes, the row it was made from draws the line, and a press on that line
// makes the row again with the words the reader typed. Nothing is written in the room.
test("a room that does not open draws the new row's line, and a press on it makes the row again with its words", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, {
    hands: false,
    opens: opening.promise,
  });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "Quick");

  // The room's editor is made and handed to no row: its socket was refused.
  opening.resolve();
  await waitFor(() => expect(rowIds(live.view), "the refused row stayed").not.toContain(id));
  const line = await waitFor(() => {
    const said = rowOf(live.view, HEADING)?.querySelector<HTMLElement>(
      "[data-row-edit-line] button"
    );
    if (said === null || said === undefined) throw new Error("the row drew no line");
    return said;
  });
  expect(line.textContent).toBe(ANSWER_LINES.room_not_opened);
  expect(focusedRow(), "the refusal left the focus elsewhere").toBe(HEADING.id);
  expect(fragmentOf(tree), "the refused row wrote in the room").toEqual(fragment);

  // The press is one commit of the outline, before the room can draw an editor for the row
  // again, so the row it makes is read as it is drawn.
  act(() => line.click());
  const again = fieldInNewRow(live);
  expect(again.field.value, "the row made again lost the reader's words").toBe("Quick");
  expect(
    rowOf(live.view, HEADING)?.querySelector("[data-row-edit-line]"),
    "the line stayed once the row was made again"
  ).toBeNull();
  expect(sent.patches, "the refusal sent a request").toEqual([]);
});

// R3 and R2: a room whose read the server refuses draws no editor at all - the page draws its
// reason in the row's place - and the page says so (`IssuePresetPanels.tsx`' `onUnavailable`,
// from `doc/ProofDocument.tsx`): the pick is refused as a room that hands over no editor is, and
// a press on the line makes the row again with the words the reader typed.
test("a refused room read draws the new row's line, and a press on it makes the row again with its words", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  // The room's read is refused, so no editor of it is ever made.
  const live = drawLive(undefined, undefined, converted, undefined, { opens: NEVER });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "Quick");

  // What the page tells the row once the document cannot be opened: the reason reaches it from
  // the editor's own admission (`ProofDocument`'s `onUnavailable`, which `IssuePresetPanels`
  // reports as `roomCannotOpen`).
  act(() => roomCannotOpen(TREE_ID));
  await waitFor(() => expect(rowIds(live.view), "the refused row stayed").not.toContain(id));
  const line = await waitFor(() => {
    const said = rowOf(live.view, HEADING)?.querySelector<HTMLElement>(
      "[data-row-edit-line] button"
    );
    if (said === null || said === undefined) throw new Error("the row drew no line");
    return said;
  });
  expect(line.textContent).toBe(ANSWER_LINES.room_not_opened);
  expect(focusedRow(), "the refusal left the focus elsewhere").toBe(HEADING.id);
  expect(fragmentOf(tree), "the refused row wrote in the room").toEqual(fragment);

  act(() => line.click());
  const again = fieldInNewRow(live);
  expect(again.field.value, "the row made again lost the reader's words").toBe("Quick");
  expect(sent.patches, "the refusal sent a request").toEqual([]);
});

/** The tree document the issue's own fragment is edited in, as the artifact read answers it. */
const TREE_DOCUMENT: Artifact = { ...SPEC_DOCUMENT, id: TREE_ID, name: "tree", primary: false };

/** Types `words` in the field of the row New row below makes from the heading on the page `view`,
 *  and then has `refuse` say the room of the tree document cannot open: the row goes, the heading
 *  draws the line that it was not written, and a press on that line makes the row again, whose
 *  field holds `words`. No request goes for either row. */
async function refusedWithWords(
  view: RenderResult,
  user: UserEvent,
  sent: { readonly patches: Sent[] },
  refuse: () => void
): Promise<void> {
  const words = "Quick";
  await openMenu(view, user, HEADING);
  await user.click(entry(view, CONTROL_LABELS.edit_new_below));
  const { field, row } = fieldInNewRow({ view });
  const id = row.dataset.nodeId ?? "";
  await user.type(field, words);
  act(refuse);
  await waitFor(() => expect(rowIds(view), "the refused row stayed").not.toContain(id));
  const line = await waitFor(() => {
    const said = rowOf(view, HEADING)?.querySelector<HTMLElement>("[data-row-edit-line] button");
    if (said === null || said === undefined) throw new Error("the row drew no line");
    return said;
  });
  expect(line.textContent).toBe(ANSWER_LINES.room_not_opened);
  act(() => line.click());
  const again = fieldInNewRow({ view });
  expect(again.field.value, "the row made again lost the reader's words").toBe(words);
  expect(sent.patches, "the refusal sent a request").toEqual([]);
  // The reads the row made again starts land before the case ends.
  await waitInAct(50);
}

// R3 and R2, through the page's own panels (`IssuePresetPanels.tsx`' `useOutlineEditing`): the
// first read of the tree document - the artifact read the body draws its editor from
// (`model-rows/room-target.ts`' `useEditedTree`) - is refused, so no editor of it is ever drawn,
// and the page says the room cannot open: the new row goes, the heading draws the line, and a
// press on it makes the row again with the words the reader typed. The row made again reads the
// document again, which is held.
test("a refused first read of the tree document draws the new row's line, and a press on it makes the row again with its words", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  const read = Promise.withResolvers<Artifact>();
  stubs.push(
    spyOn(api, "getArtifact")
      .mockReturnValue(Promise.withResolvers<Artifact>().promise)
      .mockReturnValueOnce(read.promise)
  );
  const view = draw();
  await refusedWithWords(view, user, sent, () =>
    read.reject(new Error("the server refused the artifact read"))
  );
});

// The same through the tree document's own editor (`doc/ProofDocument.tsx`), drawn by the page's
// panels once the artifact read answers: its load fails - the transport its room connects by does
// not load - and the page says the room cannot open, as of a refused first read. The row made
// again draws the document again, whose load is held.
test("a failed load of the tree document's editor draws the new row's line, and a press on it makes the row again with its words", async () => {
  const user = userEvent.setup();
  answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  stubs.push(
    spyOn(api, "getArtifact").mockResolvedValue(TREE_DOCUMENT),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "sha256:tree-text",
      version: null,
    }),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([])
  );
  const load = Promise.withResolvers<ConnectDocument>();
  const loads: Promise<ConnectDocument>[] = [load.promise];
  const runtime: DocumentRuntimeValue = {
    createEditor,
    loadTransport: () => loads.shift() ?? Promise.withResolvers<ConnectDocument>().promise,
  };
  const view = draw(undefined, undefined, undefined, runtime);
  await refusedWithWords(view, user, sent, () => {
    expect(loads, "the tree document's editor was not drawn").toEqual([]);
    load.reject(new Error("the document's transport did not load"));
  });
});

// R3: an input method's composition open as the room's editor is made ends in the field first:
// the editor takes the words the composition committed, once, with no character doubled or lost.
test("a composition open when the room's editor is made ends with its committed text in the block, with no character doubled or lost", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  // The input method's own text stands in the field while its composition is open.
  act(() => field.dispatchEvent(new Event("compositionstart", { bubbles: true })));
  await user.type(field, "nihon");

  opening.resolve();
  await roomEditor(live);
  await waitInAct(50);
  expect(fragmentOf(tree), "the editor took the field's words while composing").toEqual(fragment);
  expect(document.activeElement, "the composition lost the caret").toBe(field);

  // The input method commits its text, and its composition ends.
  await user.clear(field);
  await user.type(field, "日本");
  act(() => field.dispatchEvent(new Event("compositionend", { bubbles: true })));
  await waitFor(() => expect(fragmentOf(tree)).toEqual([...fragment, `paragraph ${id}: 日本`]));
  expect(fieldOf(live, id), "the field is still drawn").toBeNull();
});

// R3 and this issue's R1: Tab, Shift+Tab, Alt+Shift+Up and Alt+Shift+Down in the field are drawn
// where they put the row at the press, with the caret kept in the field, and Enter makes a new row
// below with its own field; none of them sends a request while the row is not placed. Once the
// room's editor is made and the block written, the one placing `PATCH` goes, and the four moves
// follow it on the node's chain in press order.
test("Enter, Tab, Shift-Tab, Move up and Move down in the field are drawn at the press and go after the placing, in press order", async () => {
  const user = userEvent.setup();
  const typed = { id: "" };
  holdTreeReads(() => proseWith(typed.id));
  // The server's answer of each `PATCH`, in press order: the placing right after the heading,
  // then the four moves, each where it puts the node, so the move after it is judged on it.
  const answer = (body: { readonly after: string | null; readonly parent: string }) =>
    ({ body: { ...body, placement_seq: PLACED_SEQ }, status: 200 }) as const;
  const sent = answerNodeRoutes({
    deletes: [deleted.dry_run],
    patches: [
      answer({ after: HEADING.id, parent: `issue/${NAMED}` }),
      answer({ after: null, parent: HEADING.id }),
      answer({ after: HEADING.id, parent: `issue/${NAMED}` }),
      answer({ after: PARAGRAPH.id, parent: `issue/${NAMED}` }),
      answer({ after: HEADING.id, parent: `issue/${NAMED}` }),
    ],
  });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  typed.id = id;
  await user.type(field, "Quick");
  const headingKey = HEADING.id;
  // Where each key draws the row: under the heading, back under the issue right after it, right
  // before it, and right after it again.
  for (const [name, key, modifiers, parent, before] of [
    ["Tab", "Tab", {}, headingKey, undefined],
    ["Shift+Tab", "Tab", { shiftKey: true }, KEY, headingKey],
    ["Alt+Shift+Up", "ArrowUp", { altKey: true, shiftKey: true }, KEY, undefined],
    ["Alt+Shift+Down", "ArrowDown", { altKey: true, shiftKey: true }, KEY, headingKey],
  ] as const) {
    const field = fieldOf(live, id);
    if (field === null) throw new Error(`${name} found no field`);
    // The press is in an `act`: the row a move draws keeps its element (`rowKeyOf`), so React
    // moves it and puts the focus back inside the press, and the focus moving in the tree is a
    // change of the page's own state.
    let taken = true;
    act(() => {
      taken = pressIn(field, key, modifiers);
    });
    expect(taken, `${name} was left to the browser`).toBe(false);
    await waitInAct(50);
    const keys = childKeys(live.view, parent);
    const at = keys.indexOf(id);
    expect(at, `${name} drew the row elsewhere`).toBeGreaterThanOrEqual(0);
    if (before !== undefined) expect(keys[at - 1], `${name} drew the row elsewhere`).toBe(before);
    else if (parent === KEY)
      expect(keys[at + 1], `${name} drew the row elsewhere`).toBe(headingKey);
    const drawn = fieldOf(live, id);
    expect(document.activeElement, `${name} took the caret out of the field`).toBe(drawn);
    expect(drawn?.value, `${name} lost the field's words`).toBe("Quick");
  }
  expect(sent.patches, "a key of a row not placed sent a PATCH").toEqual([]);

  // Enter at the end of the field's words makes a new row below with its own field and caret.
  const kept = fieldOf(live, id);
  if (kept === null) throw new Error("Enter found no field");
  act(() => kept.setSelectionRange(5, 5));
  // In an `act` that outlives the press: the row the key draws keeps its element (`rowKeyOf`),
  // so React puts the focus back into it inside the press, and the tree takes that focus once
  // the press has ended, a task later (`press-focus.ts`).
  let enter = true;
  await act(async () => {
    enter = pressIn(kept, "Enter");
    await waitInAct(0);
  });
  expect(enter, "Enter was left to the browser").toBe(false);
  await waitInAct(50);
  const made = fieldInNewRow(live);
  expect(made.row.dataset.nodeId, "Enter made no new row").not.toBe(id);
  expect(sent.patches, "Enter sent a PATCH for a row not placed").toEqual([]);

  // The room opens: the words of the first row are written, its node is read and placed, and the
  // four moves go after that placing, in press order.
  opening.resolve();
  await roomEditor(live);
  await waitFor(() => expect(newRowsOf(live.client, KEY)[0]?.stage).toBe("typed"));
  hearTreeVersion(live);
  await waitFor(() => expect(sent.patches).toHaveLength(5));
  expect(sent.patches[0]?.ifMatch, "the placing went under another sequence").toBe(PROSE_IF_MATCH);
  expect(
    sent.patches.map((patch) => patch.body),
    "the moves went in another order"
  ).toEqual([
    { after: HEADING.id, parent: `issue/${KEY}` },
    { after: null, parent: HEADING.id },
    { after: HEADING.id, parent: `issue/${KEY}` },
    { after: PARAGRAPH.id, parent: `issue/${KEY}` },
    { after: HEADING.id, parent: `issue/${KEY}` },
  ]);
});

// R3: Enter in the middle of the field's words makes a new row below with the words after the
// caret, which leave the first row's field; the caret stands before them in the new field.
test("Enter in the middle of the field's words makes a new row below with the words after the caret", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "Quick brown");
  act(() => field.setSelectionRange(6, 6));
  // The press draws the row Enter makes, and moves the caret into its field, in the commit it
  // asks for: the whole of it is settled here.
  await act(async () => {
    expect(
      field.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter" })
      ),
      "Enter was left to the browser"
    ).toBe(false);
  });
  await waitInAct(50);

  const made = fieldInNewRow(live);
  const below = made.row.dataset.nodeId ?? "";
  expect(below, "Enter made no new row").not.toBe(id);
  expect(made.field.value, "the words after the caret stayed behind").toBe("brown");
  expect(made.field.selectionStart, "the caret is elsewhere in the new field").toBe(0);
  expect(fieldOf(live, id)?.value, "the first row kept the words after the caret").toBe("Quick ");
  const top = childKeys(live.view, KEY);
  expect(top.indexOf(below), "the new row stands elsewhere").toBe(top.indexOf(id) + 1);
  expect(sent.patches, "Enter in a field sent a request").toEqual([]);
});

// R3: Enter in a field asks the move keys' bridge for the row below (`bridge.take`), which may
// make none: it refuses where the issue closed while the field was open, and handles a grey entry
// with no row made. The field then keeps its words and its caret as the reader left them, and so
// does the row's stored draft: the words after the caret leave them only with the row made from
// those words (the case above).
test("Enter in a new row's field where the bridge makes no row leaves the field's words and caret as they were", () => {
  const root = buildIssueTree({ issue: issueDetails(), tree: converted });
  const rows = treeRows(root);
  const blockId = "<field-row>";
  for (const taken of [false, true]) {
    const client = signedIn();
    client.setQueryData(outlineQuery(KEY, "graph").queryKey, converted);
    act(() =>
      drawNewRow(client, KEY, {
        blockId,
        entry: "new_below",
        field: true,
        from: HEADING.id,
        parent: KEY,
        place: { after: HEADING.id, body: { after: HEADING.id, parent: `issue/${KEY}` } },
        under: root.id,
      })
    );
    const asked: [string, string, string | undefined][] = [];
    const view = renderHook(
      () => {
        const bridge = useMoveKeyBridge();
        // The move keys' bridge, which makes no row: it refuses, or takes the key as a grey entry.
        bridge.take = (row, move, words) => {
          asked.push([row, move, words]);
          return taken;
        };
        return useNewRowEditing({
          body: { current: null },
          bridge,
          closed: NOTHING_FOLDED,
          drawTo: DOES_NOTHING,
          edit: DOES_NOTHING,
          editing: undefined,
          holdFocus: DOES_NOTHING,
          issue: KEY,
          newRows: useNewRows(KEY),
          reader: READER_ACTOR.id,
          reveal: undefined,
          root,
          rows,
          stopEditing: DOES_NOTHING,
          unfoldPath: DOES_NOTHING,
        });
      },
      {
        wrapper: ({ children }: { readonly children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    const acts = view.result.current?.field;
    if (acts === undefined) throw new Error("the outline gives the new row no field");
    const field = document.createElement("textarea");
    document.body.append(field);
    field.value = "Quick brown";
    field.setSelectionRange(6, 6);
    act(() => {
      acts.hold(blockId, field);
      acts.typed(blockId, field.value, 6);
    });
    const enter = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter" });
    act(() => acts.key(blockId, enter));
    expect(enter.defaultPrevented, "Enter was left to the field").toBe(true);
    expect(asked, "Enter asked the bridge for no row below").toEqual([
      [blockId, "new_below", "brown"],
    ]);
    expect(
      [field.value, field.selectionStart, field.selectionEnd],
      `the field once the bridge answered ${taken}`
    ).toEqual(["Quick brown", 6, 6]);
    const row = newRowsOf(client, KEY).find((each) => each.blockId === blockId);
    expect([row?.words, row?.caret], `the row's draft once the bridge answered ${taken}`).toEqual([
      "Quick brown",
      6,
    ]);
    field.remove();
    view.unmount();
  }
});

// R3: Escape in a field with words lets the caret go and keeps the row, with the focus on it; the
// room writes its block with those words when its editor is made, and the editing ends there.
test("Escape in a field with words keeps the row, and the room writes its block with the words when it opens", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  await user.type(field, "Quick");
  expect(pressIn(field, "Escape"), "Escape was left to the page").toBe(false);
  await waitInAct(50);
  expect(rowIds(live.view), "Escape took the row out").toContain(id);
  expect(document.activeElement, "Escape left the focus elsewhere").toBe(
    live.view.container.querySelector(nodeRowSelectorOf(id))
  );

  opening.resolve();
  await roomEditor(live);
  await waitFor(() => expect(fragmentOf(tree)).toEqual([...fragment, `paragraph ${id}: Quick`]));
  await waitFor(() => expect(live.edited.at(-1), "the editing stayed open").toBeUndefined());
  expect(rowIds(live.view), "the row went once its block was written").toContain(id);
});

// R3: Escape in a field with no words takes the row out, with the focus back on the row it was
// made from, and the room writes no block for it when its editor is made.
test("Escape in a field with no words takes the row out, and the room writes no block for it when it opens", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });
  const tree = live.rooms.get(TREE_ID);

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const fragment = fragmentOf(tree);
  const id = row.dataset.nodeId ?? "";
  expect(pressIn(field, "Escape"), "Escape was left to the page").toBe(false);
  await waitFor(() => expect(rowIds(live.view), "the row stayed").not.toContain(id));
  expect(focusedRow(), "Escape left the focus elsewhere").toBe(HEADING.id);

  opening.resolve();
  await waitInAct(200);
  expect(fragmentOf(tree), "the room wrote a block for the row").toEqual(fragment);
  expect(rowIds(live.view), "the row came back").not.toContain(id);
});

// R3: Backspace in a field with no words takes the row out and puts the focus on the row before
// it, whose caret comes at the end of its text once the room's editor is made.
test("Backspace in a field with no words takes the row out and puts the focus on the row before it", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const opening = Promise.withResolvers<void>();
  const live = drawLive(undefined, undefined, converted, undefined, { opens: opening.promise });

  await pickOn(live, user, HEADING, CONTROL_LABELS.edit_new_below);
  const { field, row } = fieldInNewRow(live);
  const id = row.dataset.nodeId ?? "";
  expect(pressIn(field, "Backspace"), "Backspace was left to the browser").toBe(false);
  await waitFor(() => expect(rowIds(live.view), "the row stayed").not.toContain(id));
  expect(focusedRow(), "the focus is not on the row before it").toBe(HEADING.id);

  // The caret comes at the end of that row's text once the room's editor is made.
  opening.resolve();
  await roomEditor(live);
  const words = wordsOfNode(HEADING);
  await waitFor(() =>
    expect(caretPlace(), "the caret is not at the end of the row's text").toEqual([
      `${HEADING.block_id ?? ""}|${words}|${words.length}`,
      `${HEADING.block_id ?? ""}|${words}|${words.length}`,
    ])
  );
});

// ---------------------------------------------------------------------------------------------
// Retype (R5): the kinds the editor's schema for the issue lets it make, and a pick of one from a
// row with no caret, which opens the row's editing in the issue's room, retypes the block there
// with Graph's own meta key (`GRAPH_EDIT_META`), which the edit hold admits, reads the outline
// reads once (R7), sends no request of its own (R12), and leaves the focus on the row.
// ---------------------------------------------------------------------------------------------

/** The paragraph of the issue's own fragment under the criterion, which Retype is offered on. */
const PROSE = nodeOf(converted, "<prose-under-criterion>");
const PROSE_BLOCK = PROSE.block_id ?? "";
const PROSE_WORDS = wordsOfNode(PROSE);

/** The address a statement under the criterion serves (`placement.ts`' `serves`). */
const SERVES = `dispatch://${KEY}/spec#b-${CRITERION.block_id}`;

/** The room of the issue's own fragment, holding the paragraph under the criterion by the block id
 *  the read gives its node, before its editor is made. */
function proseRoom(live: LiveOutline): LiveRoom {
  const room = live.rooms.get(TREE_ID);
  if (room === undefined) throw new Error("the outline holds no room of the tree artifact");
  room.server
    .getXmlFragment("prosemirror")
    .insert(0, [roomBlock(paragraphOf(PROSE_WORDS, PROSE_BLOCK))]);
  return room;
}

/** Opens the menu of the row of `node` by a press, and Retype's submenu by a press on Retype, and
 *  answers the submenu's entries once it is drawn. */
async function retypeKindsOn(
  live: LiveOutline,
  user: UserEvent,
  node: TreeAnswerNode
): Promise<HTMLElement[]> {
  await pickOn(live, user, node, CONTROL_LABELS.edit_retype);
  return waitFor(() => {
    const submenu = live.view.container.querySelectorAll<HTMLElement>('[role="menu"]')[1];
    if (submenu === undefined) throw new Error("Retype opened no submenu");
    return [...submenu.querySelectorAll<HTMLElement>('[role="menuitem"]')];
  });
}

/** The kind of Retype's submenu on the row of `node` that reads `word`, picked by a press. */
async function retypeTo(
  live: LiveOutline,
  user: UserEvent,
  node: TreeAnswerNode,
  word: string
): Promise<void> {
  const kinds = await retypeKindsOn(live, user, node);
  const kind = kinds.find((each) => (each.textContent ?? "").startsWith(word));
  if (kind === undefined) throw new Error(`Retype's submenu offers no ${word}`);
  await user.click(kind);
}

/** Whether the document `transaction` leaves holds the paragraph's block as a statement. */
function retypedIn(transaction: Transaction): boolean {
  let found = false;
  transaction.doc.descendants((node) => {
    found ||= node.type.name === "requirement" && node.attrs.blockId === PROSE_BLOCK;
    return !found;
  });
  return found;
}

// R5: Retype's submenu lists the kinds the editor's schema for the issue lets it make, as Graph's
// read answers `view_of`: on the issue, a statement serving the criterion among them; on a child
// that is a view of its ancestor's spec, whose editor's schema makes no requirement, no statement,
// and a criterion grey, since that child's agent writes its spec.
test("retype offers the kinds the editor's schema lets it make, so a view offers no statement", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run, deleted.dry_run] });
  const live = drawLive();
  const drawn = (kinds: readonly HTMLElement[]) =>
    kinds.map((kind) => [isGrey(kind), kind.textContent]);
  expect(drawn(await retypeKindsOn(live, user, PROSE)), "the issue's kinds").toEqual([
    [true, `${CONTROL_LABELS.retype_criterion}${ANSWER_LINES.grey_criterion_parent}`],
    [false, CONTROL_LABELS.retype_statement],
    [true, `${CONTROL_LABELS.retype_check}${ANSWER_LINES.grey_check_parent}`],
    [true, `${CONTROL_LABELS.retype_plan_task}${ANSWER_LINES.grey_plan_task_parent}`],
  ]);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(menuOf(live.view)).toBeNull());

  act(() =>
    live.client.setQueryData(outlineQuery(KEY, "graph").queryKey, {
      ...converted,
      view_of: "CORE-0",
    })
  );
  expect(drawn(await retypeKindsOn(live, user, PROSE)), "the view's kinds").toEqual([
    [true, `${CONTROL_LABELS.retype_criterion}${ANSWER_LINES.grey_view_criterion}`],
    [true, `${CONTROL_LABELS.retype_check}${ANSWER_LINES.grey_check_parent}`],
    [true, `${CONTROL_LABELS.retype_plan_task}${ANSWER_LINES.grey_plan_task_parent}`],
  ]);
});

// R5: the retype is a transaction of the editor's own, made with the editor's typed-block
// commands in the row's editing, which carries Graph's own meta key (`GRAPH_EDIT_META`), so the
// row's edit hold, which refuses every other change of the block's type, admits it: the handle's
// own retype, which carries none, is refused with the caret in the block, and the menu's pick from
// the row writes the statement in the issue's room, its id kept and its serves naming the
// criterion.
test("retype dispatches with this part's meta key and the edit hold admits it", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  answerNodeRoutes({ deletes: [deleted.dry_run] });
  const live = drawLive();
  const room = proseRoom(live);
  const dispatched: Transaction[] = [];
  const dispatch = EditorView.prototype.dispatch;
  EditorView.prototype.dispatch = function (this: EditorView, transaction: Transaction) {
    dispatched.push(transaction);
    dispatch.call(this, transaction);
  };
  try {
    const { editable } = await editRow(live, user, PROSE, TREE_ID);
    const before = fragmentOf(room);
    expect(before).toEqual([`paragraph ${PROSE_BLOCK}: ${PROSE_WORDS}`]);
    act(() => {
      room.editor?.retypeBlock(PROSE_BLOCK, "requirement", { serves: [SERVES] });
    });
    expect(fragmentOf(room), "the hold admitted a retype with no meta key").toEqual(before);
    pressIn(editable, "Escape");
    await waitFor(() => expect(live.edited.at(-1), "Escape left the editing").toBeUndefined());

    await retypeTo(live, user, PROSE, CONTROL_LABELS.retype_statement);
    await waitFor(
      () =>
        expect(fragmentOf(room), "the pick wrote no statement in the room").toEqual([
          `requirement ${PROSE_BLOCK}: ${PROSE_WORDS}`,
        ]),
      { timeout: 10_000 }
    );
    const statement = room.server.getXmlFragment("prosemirror").get(0);
    // The room keeps a pointer attribute as the list it holds, whatever Yjs' typing says of it.
    const serves: unknown =
      statement instanceof Y.XmlElement ? statement.getAttribute("serves") : undefined;
    expect(serves).toEqual([SERVES]);
    expect(
      dispatched
        .filter((transaction) => transaction.docChanged && retypedIn(transaction))
        .map((transaction) => transaction.getMeta(GRAPH_EDIT_META)),
      "the handle's retype and the menu's, in that order"
    ).toEqual([undefined, true]);
  } finally {
    EditorView.prototype.dispatch = dispatch;
  }
});

// R7 and R12: once the room's editor has taken the retype, the page reads the outline read it
// holds again once, whether or not an event came, and sends no request of its own: the menu's
// opening sent its dry run, and nothing else goes. The editing the pick opened ends, the focus on
// the row.
test("a taken retype reads the outline reads once", async () => {
  const user = userEvent.setup();
  const reads = answerTreeReads(converted, NEVER);
  const sent = answerNodeRoutes({ deletes: [deleted.dry_run] });
  const live = drawLive();
  const room = proseRoom(live);
  await waitInAct(50);
  const before = reads.outline();
  await retypeTo(live, user, PROSE, CONTROL_LABELS.retype_statement);
  await waitFor(
    () =>
      expect(fragmentOf(room), "the pick wrote no statement in the room").toEqual([
        `requirement ${PROSE_BLOCK}: ${PROSE_WORDS}`,
      ]),
    { timeout: 10_000 }
  );
  await waitFor(() => expect(live.edited.at(-1), "the editing did not end").toBeUndefined());
  await waitInAct(50);
  expect(reads.outline() - before, "the outline was not read again once").toBe(1);
  expect(sent.patches, "the retype sent a PATCH").toEqual([]);
  expect(
    sent.deletes.map((each) => each.dryRun),
    "the retype sent a DELETE"
  ).toEqual([true]);
  expect(document.activeElement, "the row lost the focus").toBe(rowOf(live.view, PROSE));
});

// ---------------------------------------------------------------------------------------------
// What every row of Graph shares for its menu (`row-edits.tsx`' `useRowEdits`): one `RowEdit` per
// placement while the outline stands, so a row drawn again takes the same object.
// ---------------------------------------------------------------------------------------------

/** One drawn row of the outline, as `useRowEdits` reads it (`placementRowOf`): the node `id`
 *  under the trail `trail`, a second row of a node it serves where `transcluded`. */
function outlineRow(id: string, trail: readonly string[], transcluded: boolean): NodeDrawnRow {
  return {
    kind: "node",
    level: trail.length + 1,
    node: {
      alsoUnder: [],
      children: [],
      chips: [],
      facts: [],
      gaps: [],
      held: 0,
      id,
      question: false,
      replaced: false,
      text: "",
      transcluded,
      type: "prose",
      waiting: false,
    },
    trail: [...trail],
  };
}

// R1: the menu's data for a row is one object for as long as the outline's own stands - the node
// menu and the row's line read it on every draw - for a second row of a node under one it serves
// as for a node's own row, so a row drawn again is handed the same `edit` and draws no second time
// for it.
test("two renders give a transcluded row the same edit object", () => {
  const act: LensAct = {
    invocations: new Map(),
    issueKey: KEY,
    outline: "graph",
    standing: { current: undefined },
  };
  const second = outlineRow(STATEMENT_1.id, [CRITERION.id], true);
  const own = outlineRow(PROSE.id, [CRITERION.id], false);
  const rows = [own, second];
  const edits = { act, editor: undefined, isClosed: false, reveal: undefined, zoomRoot: undefined };
  const client = signedIn();
  const view = renderHook(() => useRowEdits({ ...edits, rows }), {
    wrapper: ({ children }: { readonly children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const drawn = view.result.current.editOf(second);
  const ownEdit = view.result.current.editOf(own);
  expect(drawn?.row, "the second row is read as its node's own").toEqual({ under: CRITERION.id });
  view.rerender();
  expect(view.result.current.editOf(second), "the second row's edit was made again").toBe(drawn);
  expect(view.result.current.editOf(own), "the own row's edit was made again").toBe(ownEdit);
  view.unmount();
});

/** The outline's own acts, which the probe below gives nothing to do: it folds nothing, draws to
 *  nowhere, and edits and stops editing no row. One object, as the outline's own acts are. */
const DOES_NOTHING = (): void => {};

/** Nothing folded, as the probe draws the tree it is given. */
const NOTHING_FOLDED: ReadonlySet<string> = new Set();

/** What the outline hands each of its rows for the node menu, as `IssueTree.tsx` wires it: the
 *  room editor of the issue's new rows (`new-row-editing.ts`) and, over it, the `RowEdit` of each
 *  row the tree `root` draws (`useRowEdits`), by the key the outline knows that row by. A case
 *  draws it with the tree of one drawing and draws it again with the next one's, which is what a
 *  move, a delete and a refusal leave the outline with. */
function useEditsGiven(act: LensAct, root: TreeNode): ReadonlyMap<string, RowEdit | undefined> {
  const body = useRef<HTMLElement | null>(null);
  const bridge = useMoveKeyBridge();
  const newRows = useNewRows(KEY);
  const rows = useMemo(() => treeRows(root), [root]);
  const editor = useNewRowEditing({
    body,
    bridge,
    closed: NOTHING_FOLDED,
    drawTo: DOES_NOTHING,
    edit: DOES_NOTHING,
    editing: undefined,
    holdFocus: DOES_NOTHING,
    issue: KEY,
    newRows,
    reader: READER_ACTOR.id,
    reveal: undefined,
    root,
    rows,
    stopEditing: DOES_NOTHING,
    unfoldPath: DOES_NOTHING,
  });
  const { editOf } = useRowEdits({
    act,
    editor,
    isClosed: false,
    reveal: undefined,
    rows,
    zoomRoot: undefined,
  });
  return new Map(
    rows
      .filter((row): row is NodeDrawnRow => row.kind === "node")
      .map((row) => [rowKeyOf(row), editOf(row)])
  );
}

/** Which rows a drawing gave an `edit` object they were not handed before it: each row the
 *  drawing before it drew too, by its key, whose object is not the one it was handed then, and
 *  each row drawn under a key none of them had, whose object none of them was handed either. */
function rowsGivenNewEdits(
  before: ReadonlyMap<string, RowEdit | undefined>,
  after: ReadonlyMap<string, RowEdit | undefined>
): string[] {
  const held = new Set(before.values());
  return [...after]
    .filter(([key, edit]) => (before.has(key) ? edit !== before.get(key) : !held.has(edit)))
    .map(([key]) => key);
}

// R1 and this issue's: the editor the outline hands its rows is one object for as long as it
// draws the same issue, so every row keeps through a move the `edit` object it was given before
// its press, and a row whose own props the move leaves alone is drawn again for nothing. Each
// drawing builds the tree anew (`IssueTree.tsx`), and what the editor does reads the tree drawn
// now as it is asked (`new-row-editing.ts`' `latest`) rather than being made again with it.
test("a move keeps every row's edit object", () => {
  const act: LensAct = {
    invocations: new Map(),
    issueKey: KEY,
    outline: "graph",
    standing: { current: undefined },
  };
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, converted);
  const drawn = (tree: TreeAnswer): TreeNode => buildIssueTree({ issue: issueDetails(), tree });
  const view = renderHook(({ root }) => useEditsGiven(act, root), {
    initialProps: { root: drawn(converted) },
    wrapper: ({ children }: { readonly children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const before = view.result.current;
  expect(before.size, "the outline drew no rows").toBeGreaterThan(1);
  expect(
    [...before].filter(([, edit]) => edit === undefined).map(([key]) => key),
    "these rows were handed no menu"
  ).toEqual([]);
  // The same read drawn again, which every answer of a read and every write drawn over it leaves
  // the outline with: one more tree, of the same rows.
  view.rerender({ root: drawn(converted) });
  expect(
    rowsGivenNewEdits(before, view.result.current),
    "a drawing of the same rows gave these rows a new edit object"
  ).toEqual([]);
  // The Indent itself: the third statement under the second, as the press draws it over the read
  // (`node-writes.ts`' `withNodeAt`).
  view.rerender({ root: drawn(withNodeAt(converted, STATEMENT_3, moved.indent.request.body)) });
  expect(
    rowsGivenNewEdits(before, view.result.current),
    "the move gave these rows a new edit object"
  ).toEqual([]);
  view.unmount();
});

// R4 and the landing: a move key draws the row far down the page - here past its new parent's
// first 50 drawn children ("N more rows"), as an Outdent past the loaded pages draws it after the
// last row - and the page takes the reader there, so the row is brought on screen as every
// landing is. The row keeps its key through the move (`tree-keys.ts`' `rowKeyOf`), so it is the
// element it was and its own placing (`NodeRow.tsx`'s `useRowOnScreen`), which places a row as it
// takes the focus, does not run. The harness lays nothing out, so each row's box is given here
// (`rowsOfOwnHeight`) and the window's scroll is only recorded: that the row is then on the
// screen is the browser's to show.
test("a move by key that draws its row below the window lands it on screen", async () => {
  const user = userEvent.setup();
  holdTreeReads();
  const { last, read } = headingWithManyChildren(CHILD_PAGE + 5);
  const placed = `${String(LIST.placement_seq)}@2`;
  answerNodeRoutes({
    patches: [{ body: { after: last, parent: HEADING.id, placement_seq: placed }, status: 200 }],
  });
  // Tall enough that the rows the move draws before it reach well past the window.
  const ROW_HEIGHT = 100;
  const live = drawLive(undefined, undefined, read);
  const { editable } = await editRow(live, user, LIST, TREE_ID);
  await caretAt(textIn(editable, LIST.block_id ?? "", "The second item of the list."), 4);
  stubs.push(rowsOfOwnHeight(ROW_HEIGHT));
  const scrolls = recordScrolls();
  const frames = framesByHand();
  try {
    expect(pressIn(editable, "Tab"), "Tab was left to the editor").toBe(false);
    await editedUnder(live, HEADING, LIST);
    const atPress = rowIds(live.view).indexOf(rowId(LIST));
    await frames.run();
    // The landing brings the press's row 8 px clear of the bottom of the screen.
    const landing = ROW_HEIGHT * (atPress + 1) - window.innerHeight + CLEARANCE;
    expect(scrolls, "the first frame did not bring the row on screen").toEqual([landing]);
    await frames.run();
    const after = rowIds(live.view).indexOf(rowId(LIST));
    expect(after, "the next frame drew no children before the row").toBeGreaterThan(atPress);
    expect(scrolls, "the row moved on screen when the children were drawn").toEqual([
      landing,
      ROW_HEIGHT * (after - atPress),
    ]);
  } finally {
    frames.restore();
  }
});
