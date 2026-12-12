import { describe, expect, test } from "bun:test";
import { act, type RenderResult, render, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useMemo, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { DeletedReference } from "../graph-editing/DeletedReference";
import { GraphDeleteDialog } from "../graph-editing/GraphDeleteDialog";
import { GraphDraftNode } from "../graph-editing/GraphDraftNode";
import { GraphEditStatus } from "../graph-editing/GraphEditStatus";
import { GraphNodeMenu } from "../graph-editing/GraphNodeMenu";
import {
  buildGraphNodeMenu,
  type CreateAnswer,
  type CreateWrite,
  countAnswered,
  type DeleteAnswer,
  type DeleteWrite,
  type DryRunAnswer,
  deleteAnswered,
  deleteConfirmed,
  deletedReferenceView,
  deletePicked,
  draftCancelled,
  draftOpened,
  entersDraftBelow,
  GRAPH_EDIT_WORDS,
  type GraphEditTransport,
  type GraphNodeFacts,
  graphNodeFacts,
  IDLE_MOVES,
  isOneParagraphProse,
  type MoveAnswer,
  type MoveWrite,
  moveRequested,
  moveRetried,
  type RetypeAnswer,
  type RetypeWrite,
  readLastHeld,
  retypeOptions,
  structuralRefusal,
} from "../graph-editing/graph-editing-model";
import { useGraphEditing } from "../graph-editing/useGraphEditing";
import { type GraphRow, projectGraphView } from "../graph-view/graph-model";
import { NodeEditor } from "../node-editor/NodeEditor";
import type { NodeSaveAnswer, NodeText, OwnerMode } from "../node-editor/node-editor-state";
import {
  type CanonicalTreeRead,
  type OutlineHost,
  type OutlineNode,
  type OutlineSource,
  projectOutline,
} from "./outline-source";

/** Synthetic domain nodes and held operation answers; no server routes or document writes are
 *  substituted. These tests exercise the public components as a Graph host integrates them. */
const ISSUE = "TREE-10";
const PREVIOUS = `${ISSUE}/spec#previous`;
const TARGET = `${ISSUE}/spec#target`;
const BELOW = `${ISSUE}/spec#below`;
const THREAD = "ask-10";
const THREADED = `${ISSUE}/spec#threaded`;
const STATEMENT = `${ISSUE}/spec#statement`;
const CHILD = `${ISSUE}/spec#child`;
const MULTI = `${ISSUE}/spec#multi`;
const FOREIGN = "TREE-11/spec#foreign";
const SHARED = `${ISSUE}/verification#shared`;

function required<T>(value: T | null | undefined): T {
  if (value === undefined || value === null) {
    throw new Error("Required graph edit input is absent.");
  }
  return value;
}

function node(
  id: string,
  kind: string,
  parent = ISSUE,
  fields: Partial<OutlineNode> = {}
): OutlineNode {
  const block = id.includes("#");
  return {
    attributes: {},
    author: [{ id: "someone-else", kind: "user" }],
    id,
    issue: ISSUE,
    kind: block ? "block" : kind,
    made_at: null,
    parent: parent === "" ? null : { id: parent, kind: parent === ISSUE ? "issue" : "block" },
    placement_seq: 10,
    rank: null,
    role: "tree",
    state: "live",
    supertag: block && kind !== "block" ? kind : "",
    text: `${id} words.`,
    visibility: "project",
    ...fields,
  };
}

function source(fields: Partial<CanonicalTreeRead> = {}): OutlineSource {
  const page: CanonicalTreeRead = {
    comments_before: null,
    converted: true,
    cursor: null,
    document_nodes: [],
    documents: {},
    issue: ISSUE,
    nodes: [
      node(ISSUE, "issue", ""),
      node(PREVIOUS, "block"),
      node(TARGET, "block"),
      node(BELOW, "block"),
      node(THREAD, "ask"),
      node(THREADED, "block", THREAD),
      node(STATEMENT, "requirement"),
      node(CHILD, "block", STATEMENT),
      node(MULTI, "block", ISSUE, { text: "First paragraph.\n\nSecond paragraph." }),
      node(FOREIGN, "block", ISSUE, { issue: "TREE-11" }),
      node(SHARED, "check", TARGET),
    ],
    remaining: null,
    tuples: [
      {
        from: { id: SHARED, kind: "block" },
        kind: "serves",
        to: { id: STATEMENT, kind: "block" },
      },
    ],
    view: "graph",
    ...fields,
  };
  return projectOutline([page], "graph");
}

function facts(id = TARGET, held = source()): GraphNodeFacts {
  const row = required(projectGraphView(held).placements.get(id)?.[0]);
  return graphNodeFacts(row, held, {
    closed: false,
    issueKey: ISSUE,
    ownerMode: "node",
    transportReady: true,
  });
}

interface HeldAnswer<A> {
  readonly promise: Promise<A>;
  readonly resolve: (answer: A) => void;
  readonly reject: (error: unknown) => void;
}

interface HeldCall<W, A> {
  readonly write: W;
  readonly answer: HeldAnswer<A>;
}

function record<W, A>(calls: HeldCall<W, A>[], write: W): Promise<A> {
  const answer = Promise.withResolvers<A>();
  calls.push({ answer, write });
  return answer.promise;
}

interface HeldTransport {
  readonly creates: HeldCall<CreateWrite, CreateAnswer>[];
  readonly saves: HeldCall<{ nodeId: string; write: NodeText }, NodeSaveAnswer>[];
  readonly moves: HeldCall<MoveWrite, MoveAnswer>[];
  readonly retypes: HeldCall<RetypeWrite, RetypeAnswer>[];
  readonly counts: HeldCall<string, DryRunAnswer>[];
  readonly deletes: HeldCall<DeleteWrite, DeleteAnswer>[];
  readonly transport: GraphEditTransport;
}

function heldTransport(): HeldTransport {
  const creates: HeldCall<CreateWrite, CreateAnswer>[] = [];
  const saves: HeldCall<{ nodeId: string; write: NodeText }, NodeSaveAnswer>[] = [];
  const moves: HeldCall<MoveWrite, MoveAnswer>[] = [];
  const retypes: HeldCall<RetypeWrite, RetypeAnswer>[] = [];
  const counts: HeldCall<string, DryRunAnswer>[] = [];
  const deletes: HeldCall<DeleteWrite, DeleteAnswer>[] = [];
  const transport: GraphEditTransport = {
    createNode: (write) => record(creates, write),
    deleteNode: (write) => record(deletes, write),
    dryRunDelete: (id) => record(counts, id),
    moveNode: (write) => record(moves, write),
    retypeNode: (write) => record(retypes, write),
    saveNode: (nodeId, write) => record(saves, { nodeId, write }),
  };
  return { counts, creates, deletes, moves, retypes, saves, transport };
}

async function answer<W, A>(call: HeldCall<W, A> | undefined, value: NoInfer<A>): Promise<void> {
  const pending = required(call);
  await act(async () => {
    pending.answer.resolve(value);
    await pending.answer.promise;
  });
}

async function fail<W, A>(call: HeldCall<W, A> | undefined): Promise<void> {
  const pending = required(call);
  await act(async () => {
    pending.answer.reject(new Error("The connection failed."));
    await pending.answer.promise.catch(() => undefined);
  });
}

interface HostProps {
  readonly held: HeldTransport;
  readonly source: OutlineSource;
  readonly ownerMode: OwnerMode;
  readonly view: OutlineHost;
  readonly ready: boolean;
  readonly closed: boolean;
  readonly editor: boolean;
  readonly rereads: string[];
  readonly focused: string[];
  readonly unfolded: string[];
  readonly gone: string[];
}

function flatten(rows: readonly GraphRow[]): readonly GraphRow[] {
  return rows.flatMap((row) => [row, ...flatten(row.children)]);
}

function Host(props: HostProps): ReactNode {
  const tree = useRef<HTMLDivElement>(null);
  const rowFor = (id: string): HTMLElement | null => {
    const rows = tree.current?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [];
    return [...rows].find((row) => row.dataset.nodeId === id) ?? null;
  };
  const editing = useGraphEditing({
    onFocusNode(id) {
      props.focused.push(id);
      rowFor(id)?.focus({ preventScroll: true });
    },
    onGone: (id) => props.gone.push(id),
    onReread: () => props.rereads.push("read loaded pages"),
    onUnfold: (id) => props.unfolded.push(id),
    reader: "alice",
    transport: props.ready ? props.held.transport : undefined,
    view: props.view,
  });
  const targetText = useMemo(() => props.source.nodes.get(TARGET)?.text ?? "", [props.source]);
  const nodeEditorTransport = useMemo(
    () => ({
      readNode: async () => ({
        content: targetText,
        kind: "read" as const,
        revision: "r1",
      }),
      saveNode: (id: string, write: Parameters<typeof props.held.transport.saveNode>[1]) =>
        props.held.transport.saveNode(id, write),
    }),
    [props.held.transport, targetText]
  );
  return (
    <>
      <div aria-label="Graph" ref={tree} role="tree" tabIndex={-1}>
        {flatten(projectGraphView(props.source).rows).map((row) => {
          const rowFacts = graphNodeFacts(row, props.source, {
            closed: props.closed,
            issueKey: ISSUE,
            ownerMode: props.ownerMode,
            transportReady: props.ready,
          });
          return (
            <div
              data-node-id={row.nodeId}
              data-node-row=""
              key={row.placementKey}
              role="treeitem"
              tabIndex={0}
            >
              {props.editor && row.nodeId === TARGET ? (
                <NodeEditor
                  nodeId={row.nodeId}
                  onReturnToRow={() => rowFor(row.nodeId)?.focus()}
                  ownerMode={props.ownerMode}
                  transport={nodeEditorTransport}
                >
                  {row.node.text}
                </NodeEditor>
              ) : (
                <span>{row.node.text}</span>
              )}
              <GraphNodeMenu
                editing={editing}
                facts={rowFacts}
                placementKey={row.placementKey}
                renderLensItems={(close) => (
                  <button onClick={close} role="menuitem" tabIndex={-1} type="button">
                    Inspect
                  </button>
                )}
                view={props.view}
              />
              <GraphEditStatus editing={editing} nodeId={row.nodeId} />
            </div>
          );
        })}
        <GraphDraftNode editing={editing} returnTo={rowFor} />
      </div>
      <GraphDeleteDialog editing={editing} returnTo={rowFor} />
    </>
  );
}

interface Drawn extends Omit<HostProps, "view"> {
  readonly view: RenderResult;
  redraw(fields: Partial<HostProps>): void;
}

function draw(fields: Partial<HostProps> = {}): Drawn {
  const defaults: HostProps = {
    closed: false,
    editor: false,
    focused: [],
    gone: [],
    held: heldTransport(),
    ownerMode: "node",
    ready: true,
    rereads: [],
    source: source(),
    unfolded: [],
    view: "graph",
    ...fields,
  };
  const body = (more: Partial<HostProps>) => (
    <MemoryRouter>
      <Host {...defaults} {...more} />
    </MemoryRouter>
  );
  const view = render(body({}));
  return { ...defaults, redraw: (more: Partial<HostProps>) => view.rerender(body(more)), view };
}

function rowOf(view: RenderResult, id = TARGET, occurrence = 0): HTMLElement {
  const matches = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
  return required(matches.filter((row) => row.dataset.nodeId === id)[occurrence]);
}

function menuOf(view: RenderResult): HTMLElement {
  return view.getByRole("menu", { name: GRAPH_EDIT_WORDS.menu });
}

function item(view: RenderResult, name: string): HTMLElement {
  return within(menuOf(view)).getByRole("menuitem", { name: new RegExp(`^${name}(?:\\s|$)`) });
}

async function openMenu(user: UserEvent, view: RenderResult, id = TARGET, occurrence = 0) {
  act(() => rowOf(view, id, occurrence).focus());
  await user.keyboard("m");
  return menuOf(view);
}

function statusOf(view: RenderResult, id = TARGET): HTMLElement {
  const row = rowOf(view, id);
  return required(row.querySelector<HTMLElement>('[data-graph-edit-status] [role="status"]'));
}

async function countAndPick(user: UserEvent, drawn: Drawn, count = 7) {
  await openMenu(user, drawn.view);
  await answer(drawn.held.counts.at(-1), { count, kind: "counted", placement_seq: 42 });
  await user.click(item(drawn.view, "Delete"));
  return drawn.view.getByRole("dialog");
}

const LABELS = [
  "New node below",
  "New node under",
  "Retype",
  "Indent",
  "Outdent",
  "Move up",
  "Move down",
  "Delete",
  "Lens",
];

describe("Graph editing model", () => {
  test("GE-01, GE-03: D5 holds Lens alone; node mode keeps all nine entries in order", () => {
    const documentMenu = buildGraphNodeMenu({ ...facts(), ownerMode: "document" }, undefined);
    expect(documentMenu.map((one) => one.label)).toEqual(["Lens"]);
    expect(buildGraphNodeMenu(facts(), undefined).map((one) => one.label)).toEqual(LABELS);
    const unavailable = buildGraphNodeMenu({ ...facts(), transportReady: false }, undefined);
    const structural = unavailable.slice(0, 8);
    expect(structural.every((one) => !one.enabled && one.reason !== undefined)).toBe(true);
    expect(unavailable[8]?.enabled).toBe(true);
  });

  test("GE-08: drafts keep first-child/next-sibling placement; Enter never splits", () => {
    expect(draftOpened(facts(), "under")).toEqual({
      phase: "empty",
      slot: { afterId: null, anchorId: TARGET, parentId: TARGET, where: "under" },
    });
    const below = draftOpened(facts(), "below");
    expect(below).toEqual({
      phase: "empty",
      slot: { afterId: TARGET, anchorId: TARGET, parentId: ISSUE, where: "below" },
    });
    expect(draftCancelled(below).draft).toEqual({ phase: "closed" });
    expect(entersDraftBelow("Words.", 2)).toBe(false);
    expect(entersDraftBelow("Words.", 6)).toBe(true);
  });

  test("GE-09: Retype guards prose paragraphs and preserves the parent/serves attribute", () => {
    expect(isOneParagraphProse(node(TARGET, "block"))).toBe(true);
    expect(isOneParagraphProse(node(TARGET, "block", ISSUE, { text: "One.\n\nTwo." }))).toBe(false);
    expect(isOneParagraphProse(node(TARGET, "check"))).toBe(false);
    expect(isOneParagraphProse(node(TARGET, "block", ISSUE, { text: " " }))).toBe(false);
    const threaded = retypeOptions(facts(THREADED));
    expect(threaded.map((one) => one.label)).toEqual([
      "Criterion",
      "Statement",
      "Check",
      "Plan task",
    ]);
    expect(threaded.every((one) => one.attribute?.name === "parent")).toBe(true);
    expect(threaded.every((one) => one.attribute?.value === THREAD)).toBe(true);
    const child = retypeOptions(facts(CHILD));
    expect(child.every((one) => one.attribute?.name === "serves")).toBe(true);
    expect(child[0]?.enabled).toBe(false);
    const ancestor = facts(CHILD);
    const options = retypeOptions({
      ...ancestor,
      retype: { ...ancestor.retype, underAncestor: true },
    });
    expect(options.find((one) => one.kind === "requirement")?.enabled).toBe(false);
  });

  test("GE-13: a move retried after a new read keeps its original placement precondition", () => {
    const first = moveRequested(IDLE_MOVES, TARGET, "down", 10, undefined);
    const write = required(first.send);
    const retried = moveRetried(IDLE_MOVES, write);
    expect(retried.send).toBe(write);
    expect(retried.send?.placement_seq).toBe(10);
  });

  test("GE-15, GE-25: an old dry-run answer cannot replace the current count and placement", () => {
    const counting = { phase: "counting" as const, run: 2 };
    const stale = countAnswered(counting, 1, { count: 1, kind: "counted", placement_seq: 9 });
    expect(stale).toBe(counting);
    const counted = countAnswered(counting, 2, { count: 97, kind: "counted", placement_seq: 42 });
    const confirm = deletePicked(counted);
    expect(deleteConfirmed(TARGET, confirm)?.write).toEqual({
      expected_count: 97,
      nodeId: TARGET,
      placement_seq: 42,
    });
  });

  test("GE-17: even a count-moved code cannot turn a 412 at the same count into consent", () => {
    const state = { count: 7, moved: false, phase: "deleting" as const, placement: 10 };
    const result = deleteAnswered(state, {
      code: "DELETE_COUNT_MOVED",
      count: 7,
      kind: "refused",
      placement_seq: 11,
      status: 412,
    });
    expect(result.state).toBeUndefined();
    expect(result.taken).toBe(false);
    expect(result.refusal?.sentence).toBe(GRAPH_EDIT_WORDS.refusals.moved);
    expect(result.refusal?.effect).toBe("reread");
  });

  test("GE-19: only an authorized last_held becomes a Deleted link", () => {
    const lastHeld = "/issues/TREE-10/spec@v4#target";
    expect(deletedReferenceView({ lastHeld, nameVisible: true })).toEqual({
      href: lastHeld,
      kind: "link",
      words: "Deleted",
    });
    expect(deletedReferenceView({ lastHeld, nameVisible: false })).toEqual({
      kind: "plain",
      words: "Deleted",
    });
    expect(readLastHeld({ href: lastHeld })).toBe(lastHeld);
    expect(readLastHeld(null)).toBeUndefined();
  });
});

describe("Graph node menu and structural keys", () => {
  test("GE-01, GE-02: menu controls, arrow keys and submenu focus", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    const { view, held } = drawn;
    try {
      await user.click(within(rowOf(view)).getByRole("button", { name: "Node menu" }));
      expect(menuOf(view)).toBeVisible();
      await user.keyboard("{Escape}");
      expect(rowOf(view)).toHaveFocus();
      await openMenu(user, view);
      for (const [key, label] of [
        ["{Home}", "New node below"],
        ["{ArrowDown}", "New node under"],
        ["{ArrowUp}", "New node below"],
        ["{End}", "Lens"],
        ["{Home}", "New node below"],
      ]) {
        await user.keyboard(key);
        expect(item(view, label)).toHaveFocus();
      }
      await user.keyboard("{ArrowDown}{ArrowDown}{ArrowRight}");
      expect(view.getAllByRole("menu")).toHaveLength(2);
      await user.keyboard("{ArrowLeft}");
      expect(item(view, "Retype")).toHaveFocus();
      expect(view.getAllByRole("menu")).toHaveLength(1);
      await user.keyboard("{End}{Enter}");
      expect(view.getAllByRole("menu")).toHaveLength(2);
      expect(view.getByRole("menuitem", { name: "Inspect" })).toHaveFocus();
      await user.keyboard("{Escape}{Escape}");
      expect(view.queryByRole("menu")).toBeNull();
      expect(rowOf(view)).toHaveFocus();
      expect(held.counts).toHaveLength(2);
    } finally {
      view.unmount();
    }
  });

  test("GE-03: document mode offers Lens alone and never reads or writes structure", async () => {
    const user = userEvent.setup();
    const { view, held } = draw({ ownerMode: "document" });
    try {
      await openMenu(user, view);
      const labels = within(menuOf(view)).getAllByRole("menuitem");
      expect(labels.map((one) => one.textContent)).toEqual(["Lens"]);
      await user.keyboard("{Escape}{Tab}{Shift>}{Tab}{/Shift}");
      await user.keyboard("{Alt>}{Shift>}{ArrowDown}{/Shift}{/Alt}");
      expect(held.counts).toHaveLength(0);
      expect(held.moves).toHaveLength(0);
      expect(held.creates).toHaveLength(0);
      expect(held.retypes).toHaveLength(0);
      expect(held.deletes).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("GE-05, GE-06, GE-24: grey entries explain why and never read or write", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      await openMenu(user, view, FOREIGN);
      for (const name of LABELS.slice(0, 8)) {
        const control = item(view, name);
        expect(control).toHaveAttribute("aria-disabled", "true");
        expect(control).toHaveTextContent("edited on its own issue");
        act(() => control.focus());
        await user.keyboard("{Enter}");
        expect(menuOf(view)).toBeVisible();
      }
      expect(held.counts).toHaveLength(0);
      expect(held.moves).toHaveLength(0);
      await user.keyboard("{Escape}");
      await openMenu(user, view, THREAD);
      expect(item(view, "New node below")).toHaveAttribute("aria-disabled", "true");
      expect(item(view, "New node under")).not.toHaveAttribute("aria-disabled", "true");
      expect(held.counts).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("GE-06: a closed issue greys every structural entry, including both creates", async () => {
    const user = userEvent.setup();
    const { view, held } = draw({ closed: true });
    try {
      await openMenu(user, view);
      for (const name of LABELS.slice(0, 8)) {
        expect(item(view, name)).toHaveAttribute("aria-disabled", "true");
        expect(item(view, name)).toHaveTextContent("closed");
      }
      expect(held.counts).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("GE-07: a second serves placement cannot move the same node from that row", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      await openMenu(user, view, SHARED, 1);
      for (const name of ["Indent", "Outdent", "Move up", "Move down"]) {
        expect(item(view, name)).toHaveAttribute("aria-disabled", "true");
        expect(item(view, name)).toHaveTextContent("moves from its own row");
      }
      await user.keyboard("{Escape}");
      await user.keyboard("{Tab}{Shift>}{Tab}{/Shift}");
      await user.keyboard("{Alt>}{Shift>}{ArrowUp}{ArrowDown}{/Shift}{/Alt}");
      expect(held.moves).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("GE-09: Retype guards paragraphs, preserves id and attribute, and keeps focus", async () => {
    const user = userEvent.setup();
    const { view, held, focused, rereads } = draw();
    try {
      await openMenu(user, view, MULTI);
      expect(item(view, "Retype")).toHaveAttribute("aria-disabled", "true");
      expect(item(view, "Retype")).toHaveTextContent("one paragraph");
      await user.keyboard("{Escape}");
      await openMenu(user, view, CHILD);
      await user.click(item(view, "Retype"));
      const submenu = view.getByRole("menu", { name: /^Retype$/ });
      const criterion = within(submenu).getByRole("menuitem", { name: /^Criterion/ });
      expect(criterion).toHaveAttribute("aria-disabled", "true");
      expect(criterion).toHaveTextContent("serves");
      await user.click(criterion);
      expect(held.retypes).toHaveLength(0);
      await user.click(within(submenu).getByRole("menuitem", { name: /^Statement/ }));
      expect(held.retypes[0]?.write).toEqual({
        attribute: { name: "serves", value: STATEMENT },
        kind: "requirement",
        nodeId: CHILD,
      });
      await answer(held.retypes[0], { kind: "retyped" });
      expect(rowOf(view, CHILD)).toHaveFocus();
      expect(focused).toEqual([CHILD]);
      expect(rereads).toHaveLength(1);
    } finally {
      view.unmount();
    }
  });

  test("GE-10: structural keys work in Graph's editor, never in other views", async () => {
    const user = userEvent.setup();
    const drawn = draw({ editor: true });
    try {
      act(() => rowOf(drawn.view).focus());
      await user.keyboard("{Enter}");
      const editor = await drawn.view.findByRole("textbox", { name: "Edit text" });
      expect(editor).toHaveFocus();
      await user.keyboard("{Tab}");
      expect(drawn.held.moves[0]?.write.direction).toBe("indent");
      await answer(drawn.held.moves[0], { kind: "moved", placement_seq: 11 });
      await user.keyboard("{Escape}");
      expect(rowOf(drawn.view)).toHaveFocus();
      for (const view of ["conversation", "spec", "verification", "decisions", "plan"] as const) {
        drawn.redraw({ editor: false, view });
        act(() => rowOf(drawn.view).focus());
        await user.keyboard("{Tab}");
        act(() => rowOf(drawn.view).focus());
        await user.keyboard("{Alt>}{Shift>}{ArrowDown}{/Shift}{/Alt}");
      }
      expect(drawn.held.moves).toHaveLength(1);
    } finally {
      drawn.view.unmount();
    }
  });

  test("GE-11: a grey edge writes nothing, keeps focus, and says why", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      act(() => rowOf(view, PREVIOUS).focus());
      await user.keyboard("{Shift>}{Tab}{/Shift}");
      expect(statusOf(view, PREVIOUS)).toHaveTextContent(GRAPH_EDIT_WORDS.edges.outdent);
      expect(rowOf(view, PREVIOUS)).toHaveFocus();
      expect(held.moves).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });
});

describe("Graph timed create states", () => {
  test("graph-create/empty-cancel: Escape or blur stores nothing", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      for (const name of ["New node below", "New node under"]) {
        await openMenu(user, view);
        await user.click(item(view, name));
        expect(view.getByRole("textbox")).toHaveFocus();
        expect(held.creates).toHaveLength(0);
        await user.keyboard("{Escape}");
        expect(view.queryByRole("textbox")).toBeNull();
        expect(rowOf(view)).toHaveFocus();
      }
      await openMenu(user, view);
      await user.click(item(view, "New node below"));
      act(() => rowOf(view, PREVIOUS).focus());
      expect(view.container.querySelector("[data-transient-node]")).toBeNull();
      expect(held.creates).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("graph-create/first-character: one atomic create with placement and reader", async () => {
    const user = userEvent.setup();
    const { view, held, focused, rereads } = draw();
    try {
      await openMenu(user, view);
      await user.click(item(view, "New node under"));
      const box = view.getByRole("textbox");
      await user.keyboard("A");
      expect(held.creates[0]?.write).toEqual({
        afterId: null,
        author: "alice",
        parentId: TARGET,
        text: "A",
      });
      await user.keyboard("spen");
      expect(held.creates).toHaveLength(1);
      expect(held.saves).toHaveLength(0);
      await answer(held.creates[0], { kind: "created", nodeId: "new-node", revision: "r1" });
      expect(held.saves[0]?.write).toEqual({
        nodeId: "new-node",
        write: { content: "Aspen", revision: "r1" },
      });
      await answer(held.saves[0], { kind: "saved", revision: "r2" });
      expect(box).toHaveTextContent("Aspen");
      expect(box).toHaveFocus();
      expect(focused).toEqual([]);
      await user.keyboard(" tree");
      expect(held.saves[1]?.write.write).toEqual({ content: "Aspen ", revision: "r2" });
      expect(box).toHaveTextContent("Aspen tree");
      expect(held.saves).toHaveLength(2);
      await answer(held.saves[1], { kind: "saved", revision: "r3" });
      expect(held.saves[2]?.write.write).toEqual({ content: "Aspen tree", revision: "r3" });
      await answer(held.saves[2], { kind: "saved", revision: "r4" });
      await user.keyboard("{Escape}");
      expect(view.queryByRole("textbox")).toBeNull();
      expect(focused).toEqual(["new-node"]);
      expect(rereads).toHaveLength(4);
    } finally {
      view.unmount();
    }
  });

  test("graph-create/first-write-refused: keep words and the refusal reason", async () => {
    const user = userEvent.setup();
    const { view, held, rereads } = draw();
    try {
      await openMenu(user, view);
      await user.click(item(view, "New node below"));
      const box = view.getByRole("textbox");
      await user.type(box, "Aspen refused create words.");
      await answer(held.creates[0], {
        code: "ISSUE_CLOSED",
        error: "This issue is closed.",
        kind: "refused",
        status: 409,
      });
      expect(box).toHaveTextContent("Aspen refused create words.");
      expect(box.parentElement).toHaveTextContent("This issue is closed.");
      expect(held.creates).toHaveLength(1);
      expect(held.saves).toHaveLength(0);
      expect(rereads).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });
});

describe("Graph timed move states", () => {
  test("graph-move/first: send the read version; unfold the accepted new parent", async () => {
    const user = userEvent.setup();
    const { view, held, unfolded, rereads } = draw();
    try {
      act(() => rowOf(view).focus());
      await user.keyboard("{Tab}");
      expect(held.moves).toHaveLength(1);
      expect(held.moves[0]?.write).toEqual({
        direction: "indent",
        nodeId: TARGET,
        placement_seq: 10,
        under: PREVIOUS,
      });
      expect(statusOf(view)).toHaveTextContent("Moving…");
      expect(unfolded).toEqual([]);
      expect(rereads).toEqual([]);
      await answer(held.moves[0], { kind: "moved", placement_seq: 11 });
      expect(unfolded).toEqual([PREVIOUS]);
      expect(rereads).toHaveLength(1);
    } finally {
      view.unmount();
    }
  });

  test("graph-move/ordered-queue: keys queue in order with one write at a time", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      act(() => rowOf(view).focus());
      await user.keyboard("{Alt>}{Shift>}{ArrowDown}{ArrowDown}{ArrowUp}{/Shift}{/Alt}");
      expect(held.moves).toHaveLength(1);
      expect(statusOf(view)).toHaveTextContent("2 more queued.");
      await answer(held.moves[0], { kind: "moved", placement_seq: 11 });
      expect(held.moves).toHaveLength(2);
      expect(held.moves[1]?.write.direction).toBe("down");
      await answer(held.moves[1], { kind: "moved", placement_seq: 12 });
      expect(held.moves).toHaveLength(3);
      expect(held.moves[2]?.write.direction).toBe("up");
      await answer(held.moves[2], { kind: "moved", placement_seq: 13 });
      expect(rowOf(view).querySelector("[data-graph-edit-status]")).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("graph-move/queue-advance: use the preceding answer's version", async () => {
    const user = userEvent.setup();
    const { view, held, rereads } = draw();
    try {
      act(() => rowOf(view).focus());
      await user.keyboard("{Alt>}{Shift>}{ArrowDown}{ArrowDown}{/Shift}{/Alt}");
      expect(held.moves).toHaveLength(1);
      await answer(held.moves[0], { kind: "moved", placement_seq: 51 });
      expect(held.moves[1]?.write.placement_seq).toBe(51);
      expect(rereads).toHaveLength(1);
      await answer(held.moves[1], { kind: "moved", placement_seq: 52 });
      expect(rereads).toHaveLength(2);
    } finally {
      view.unmount();
    }
  });

  test("graph-move/refusal-drops-queue: announce the refusal and exact dropped count", async () => {
    const user = userEvent.setup();
    const { view, held, rereads } = draw();
    try {
      act(() => rowOf(view).focus());
      await user.keyboard("{Alt>}{Shift>}{ArrowDown}{ArrowDown}{ArrowUp}{/Shift}{/Alt}");
      await answer(held.moves[0], { code: "PLACEMENT_MOVED", kind: "refused", status: 412 });
      const sentence = "Move down: Moved since this page read it. 2 queued moves dropped.";
      expect(statusOf(view).textContent).toBe(sentence);
      expect(held.moves).toHaveLength(1);
      expect(rowOf(view)).toHaveFocus();
      expect(rereads).toHaveLength(1);
    } finally {
      view.unmount();
    }
  });

  test("GE-13, GE-20: unknown answers offer Retry with the original precondition", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    try {
      act(() => rowOf(drawn.view).focus());
      await user.keyboard("{Alt>}{Shift>}{ArrowDown}{/Shift}{/Alt}");
      await answer(drawn.held.moves[0], {
        code: "UNRECOGNIZED_OPERATION",
        error: "Synthetic unknown refusal.",
        kind: "refused",
        status: 400,
      });
      expect(statusOf(drawn.view)).toHaveTextContent("Not made: UNRECOGNIZED_OPERATION.");
      const original = required(drawn.held.moves[0]).write;
      const old = source().pages[0];
      const nodes = required(old).nodes.map((one) => ({ ...one, placement_seq: 99 }));
      drawn.redraw({ source: source({ nodes }) });
      await user.click(within(rowOf(drawn.view)).getByRole("button", { name: "Retry" }));
      expect(drawn.held.moves[1]?.write).toBe(original);
      expect(drawn.held.moves[1]?.write.placement_seq).toBe(10);
    } finally {
      drawn.view.unmount();
    }
  });
});

describe("Graph timed delete states", () => {
  test("graph-menu/open-and-count: opening sends one dry run, never one per menu key", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      await openMenu(user, view);
      expect(held.counts.map((one) => one.write)).toEqual([TARGET]);
      expect(item(view, "Delete")).toHaveTextContent("counting");
      expect(item(view, "Delete")).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{End}{Home}{ArrowDown}{ArrowUp}");
      expect(held.counts).toHaveLength(1);
      expect(held.deletes).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("graph-delete/dry-run-answer: use the answer's count and placement", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    try {
      const dialog = await countAndPick(user, drawn, 97);
      expect(dialog).toHaveTextContent("97 nodes");
      await user.click(within(dialog).getByRole("button", { name: /^Delete$/ }));
      expect(drawn.held.deletes[0]?.write).toEqual({
        expected_count: 97,
        nodeId: TARGET,
        placement_seq: 42,
      });
      expect(drawn.gone).toEqual([]);
      await answer(drawn.held.deletes[0], { kind: "deleted" });
      expect(drawn.view.queryByRole("dialog")).toBeNull();
      expect(drawn.gone).toEqual([TARGET]);
      expect(drawn.rereads).toHaveLength(1);
    } finally {
      drawn.view.unmount();
    }
  });

  test("graph-delete/dry-run-failed: Delete stays grey; Retry keeps its slot", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      await openMenu(user, view);
      await fail(held.counts[0]);
      const control = item(view, "Delete");
      expect(control).toHaveAttribute("aria-disabled", "true");
      const retry = within(menuOf(view)).getByRole("button", { name: "Retry" });
      expect(retry.parentElement).toBe(control.parentElement);
      await user.click(retry);
      expect(held.counts).toHaveLength(2);
      await answer(held.counts[1], { count: 8, kind: "counted", placement_seq: 43 });
      expect(item(view, "Delete")).toHaveTextContent("8 nodes");
      expect(item(view, "Delete")).not.toHaveAttribute("aria-disabled", "true");
      expect(held.deletes).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("graph-delete/changed-count: a new count needs a fresh confirmation", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    try {
      const dialog = await countAndPick(user, drawn);
      await user.click(within(dialog).getByRole("button", { name: /^Delete$/ }));
      await answer(drawn.held.deletes[0], {
        code: "DELETE_COUNT_MOVED",
        count: 12,
        kind: "refused",
        placement_seq: 44,
        status: 409,
      });
      expect(drawn.view.getByRole("dialog")).toHaveTextContent("12 nodes");
      expect(drawn.held.deletes).toHaveLength(1);
      expect(drawn.gone).toEqual([]);
      await user.click(within(dialog).getByRole("button", { name: /^Delete$/ }));
      expect(drawn.held.deletes[1]?.write).toEqual({
        expected_count: 12,
        nodeId: TARGET,
        placement_seq: 44,
      });
    } finally {
      drawn.view.unmount();
    }
  });

  test("graph-delete/same-count-new-revision: 412 refuses and reads again", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    try {
      const dialog = await countAndPick(user, drawn);
      await user.click(within(dialog).getByRole("button", { name: /^Delete$/ }));
      await answer(drawn.held.deletes[0], {
        code: "PLACEMENT_MOVED",
        kind: "refused",
        status: 412,
      });
      expect(drawn.view.queryByRole("dialog")).toBeNull();
      expect(statusOf(drawn.view).textContent).toBe(GRAPH_EDIT_WORDS.refusals.moved);
      expect(rowOf(drawn.view)).toHaveFocus();
      expect(drawn.gone).toEqual([]);
      expect(drawn.rereads).toHaveLength(1);
      expect(drawn.held.deletes).toHaveLength(1);
    } finally {
      drawn.view.unmount();
    }
  });

  test("graph-delete/protected-subtree, result holder: keep every row", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    try {
      const dialog = await countAndPick(user, drawn);
      const before = [...drawn.view.container.querySelectorAll("[data-node-row]")].map((one) =>
        one.getAttribute("data-node-id")
      );
      await user.click(within(dialog).getByRole("button", { name: /^Delete$/ }));
      expect(drawn.gone).toEqual([]);
      await answer(drawn.held.deletes[0], {
        code: "NODE_HOLDS_RESULT",
        kind: "refused",
        status: 409,
      });
      expect(statusOf(drawn.view).textContent).toBe(GRAPH_EDIT_WORDS.refusals.holdsResult);
      const after = [...drawn.view.container.querySelectorAll("[data-node-row]")].map((one) =>
        one.getAttribute("data-node-id")
      );
      expect(after).toEqual(before);
      expect(drawn.gone).toEqual([]);
      expect(rowOf(drawn.view)).toHaveFocus();
    } finally {
      drawn.view.unmount();
    }
  });

  test("graph-delete/protected-subtree, container: link only when visible", async () => {
    const user = userEvent.setup();
    for (const visible of [true, false]) {
      const drawn = draw();
      try {
        const dialog = await countAndPick(user, drawn);
        await user.click(within(dialog).getByRole("button", { name: /^Delete$/ }));
        await answer(drawn.held.deletes[0], {
          code: "CONTAINER_WOULD_EMPTY",
          container: visible
            ? { href: "/issues/TREE-10#container", visible: true, words: "Protected container" }
            : { visible: false },
          kind: "refused",
          status: 409,
        });
        const status = statusOf(drawn.view);
        expect(status).toHaveTextContent("container empty");
        const link = within(status).queryByRole("link");
        if (visible) expect(link).toHaveAttribute("href", "/issues/TREE-10#container");
        else {
          expect(link).toBeNull();
          expect(status).not.toHaveTextContent("Protected container");
        }
        expect(drawn.gone).toEqual([]);
      } finally {
        drawn.view.unmount();
      }
    }
  });

  test("GE-15: a result-holder dry run greys Delete with its refusal", async () => {
    const user = userEvent.setup();
    const { view, held } = draw();
    try {
      await openMenu(user, view);
      await answer(held.counts[0], { code: "NODE_HOLDS_RESULT", kind: "refused", status: 409 });
      expect(item(view, "Delete")).toHaveAttribute("aria-disabled", "true");
      expect(item(view, "Delete")).toHaveTextContent("holds a result");
      await user.click(item(view, "Delete"));
      expect(held.deletes).toHaveLength(0);
      expect(view.queryByRole("dialog")).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("GE-16: Cancel and Escape close the count-confirm without any delete", async () => {
    const user = userEvent.setup();
    const drawn = draw();
    try {
      const dialog = await countAndPick(user, drawn);
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      expect(drawn.view.queryByRole("dialog")).toBeNull();
      expect(rowOf(drawn.view)).toHaveFocus();
      await countAndPick(user, drawn);
      await user.keyboard("{Escape}");
      expect(drawn.view.queryByRole("dialog")).toBeNull();
      expect(drawn.held.deletes).toHaveLength(0);
    } finally {
      drawn.view.unmount();
    }
  });
});

describe("Graph deleted references and refusal privacy", () => {
  test("GE-19: Deleted links to authorized last_held only, never to a hidden name", () => {
    const view = render(
      <MemoryRouter>
        <DeletedReference lastHeld="/issues/TREE-10/spec@v4#target" nameVisible nodeId={TARGET} />
        <DeletedReference
          lastHeld="/issues/hidden/spec@v9#secret"
          nameVisible={false}
          nodeId="hidden"
        />
      </MemoryRouter>
    );
    try {
      expect(view.getAllByText("Deleted")).toHaveLength(2);
      expect(view.getAllByRole("link")).toHaveLength(1);
      expect(view.getByRole("link")).toHaveAttribute("href", "/issues/TREE-10/spec@v4#target");
      expect(view.container.innerHTML).not.toContain("/issues/hidden");
      expect(view.container.textContent).not.toContain("secret");
    } finally {
      view.unmount();
    }
  });

  test("GE-20, GE-21: known codes have distinct lines and recovery effects", () => {
    const moved = structuralRefusal({ kind: "refused", status: 412 });
    const gone = structuralRefusal({ code: "NODE_GONE", kind: "refused", status: 409 });
    const result = structuralRefusal({ code: "NODE_HOLDS_RESULT", kind: "refused", status: 409 });
    expect(new Set([moved.sentence, gone.sentence, result.sentence]).size).toBe(3);
    expect(moved.effect).toBe("reread");
    expect(gone.effect).toBe("gone");
    expect(result.effect).toBe("keep");
  });
});

describe("Graph editing admission boundaries", () => {
  test("unavailable transport keeps structural entries read-only and explains a key", async () => {
    const user = userEvent.setup();
    const { view, held } = draw({ ready: false });
    try {
      await openMenu(user, view);
      for (const name of LABELS.slice(0, 8)) {
        expect(item(view, name)).toHaveAttribute("aria-disabled", "true");
        expect(item(view, name)).toHaveTextContent("not available here yet");
        await user.click(item(view, name));
      }
      await user.keyboard("{Escape}{Tab}");
      expect(statusOf(view)).toHaveTextContent("not available here yet");
      expect(held.counts).toHaveLength(0);
      expect(held.creates).toHaveLength(0);
      expect(held.moves).toHaveLength(0);
      expect(held.retypes).toHaveLength(0);
      expect(held.deletes).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("switching from a filter into Graph attaches its structural keys", async () => {
    const user = userEvent.setup();
    const drawn = draw({ view: "spec" });
    try {
      act(() => rowOf(drawn.view).focus());
      await user.keyboard("{Tab}");
      expect(drawn.held.moves).toHaveLength(0);
      drawn.redraw({ view: "graph" });
      act(() => rowOf(drawn.view).focus());
      await user.keyboard("{Tab}");
      expect(drawn.held.moves).toHaveLength(1);
    } finally {
      drawn.view.unmount();
    }
  });

  test("a descendant of a second serves placement also stays on its own stored row", () => {
    const id = `${ISSUE}/spec#shared-child`;
    const page = required(source().pages[0]);
    const held = source({ nodes: [...page.nodes, node(id, "block", SHARED)] });
    const rows = required(projectGraphView(held).placements.get(id));
    const context = {
      closed: false,
      issueKey: ISSUE,
      ownerMode: "node" as const,
      transportReady: true,
    };
    const placements = rows.map((row) => graphNodeFacts(row, held, context).secondServes);
    expect(placements).toEqual([false, true]);
  });

  test("Enter before trailing whitespace is not at the end of the block", () => {
    expect(entersDraftBelow("Words. ", 6)).toBe(false);
    expect(entersDraftBelow("Words. ", 7)).toBe(true);
  });
});

describe("Graph recovery at operation boundaries", () => {
  test("GE-21: stale and gone dry runs recover without any delete", async () => {
    const user = userEvent.setup();
    for (const refusal of [
      { code: "PLACEMENT_MOVED", status: 412 },
      { code: "NOT_FOUND", status: 404 },
      { code: "NODE_GONE", status: 409 },
    ]) {
      const drawn = draw();
      try {
        await openMenu(user, drawn.view);
        await answer(drawn.held.counts[0], { ...refusal, kind: "refused" });
        expect(drawn.rereads).toHaveLength(1);
        expect(drawn.held.deletes).toHaveLength(0);
        expect(drawn.view.queryByRole("menu")).toBeNull();
        expect(drawn.gone).toEqual(refusal.status === 412 ? [] : [TARGET]);
      } finally {
        drawn.view.unmount();
      }
    }
  });

  test("queued indents unfold the parent the accepted answer returns", async () => {
    const user = userEvent.setup();
    const { view, held, unfolded } = draw();
    try {
      act(() => rowOf(view).focus());
      await user.keyboard("{Tab}{Tab}");
      expect(held.moves).toHaveLength(1);
      await answer(held.moves[0], {
        kind: "moved",
        parentId: PREVIOUS,
        placement_seq: 11,
      });
      expect(held.moves[1]?.write.placement_seq).toBe(11);
      await answer(held.moves[1], {
        kind: "moved",
        parentId: "accepted-parent",
        placement_seq: 12,
      });
      expect(unfolded).toEqual([PREVIOUS, "accepted-parent"]);
    } finally {
      view.unmount();
    }
  });

  test("a hidden container's detail cannot expose its words", () => {
    const refusal = structuralRefusal({
      code: "CONTAINER_WOULD_EMPTY",
      container: { visible: false },
      error: "Private container words.",
      kind: "refused",
      status: 409,
    });
    expect(refusal.container).toBeUndefined();
    expect(refusal.detail).toBeUndefined();
    expect(refusal.sentence).toBe(GRAPH_EDIT_WORDS.refusals.container);
  });
});
