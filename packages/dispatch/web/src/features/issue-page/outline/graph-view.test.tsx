import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, type WriteBounds } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { useKeymapScope } from "../../shell/keymap";
import { GraphViewBody, type GraphViewBodyProps } from "../graph-view/GraphViewBody";
import {
  type GraphRow,
  isProposedServingActive,
  projectGraphView,
  resolveGraphAddress,
  visibleGraphRows,
} from "../graph-view/graph-model";
import {
  beginSettle,
  clearSettleRefusals,
  forgetSettled,
  maySettle,
  nodeStoreAddress,
  SETTLE_REFUSAL_CODES,
  SettleFailedError,
  type SettleRequest,
  type SettleStates,
  type SettleTransport,
  settleNode,
  settlePhase,
  settleRefusal,
  settleRefused,
  settleRequest,
  settleSucceeded,
} from "../graph-view/node-settle";
import { NoTooltips } from "../NoTooltips";
import { CONTROL_LABELS, GRAPH_WORDS, SETTLE_REFUSAL_SENTENCES, SETTLE_WORDS } from "../page-words";
import { FAILED_READ_RETRY } from "../slots/failed-read-line";
import { AppProviders } from "../slots/stage-fixtures";
import { projectConversation } from "./conversation-model";
import { resolveNodeMarks } from "./node-marks";
import {
  type CanonicalTreeRead,
  decodeOutlineResponse,
  failedOutlineRead,
  type OutlineNode,
  type OutlineSource,
  type OutlineTuple,
  type OutlineView,
  projectOutline,
} from "./outline-source";
import { createReaderFolds, foldNode } from "./reader-fold";

/**
 * Graph over the canonical answer (`graph-view/`): its rows and the node states it draws. The
 * model's cases read real captured answers of the tree read (`fixtures/tree-read`); a case that
 * needs a shape the catalog holds no capture of adds controlled nodes, each a domain object and
 * no server response. The drawn cases stand on controlled nodes and hand the settle a stand-in
 * transport, so no request leaves the test.
 */

const FIXTURES = join(import.meta.dir, "fixtures/tree-read");
const GRAPH = "answers/ru2-client/0047-graph-kinds-0.http";
const VERIFICATION = "answers/ru2-client/0028-verification-0.http";
const OVERTAKEN = "answers/legacy-supplement/0010-overtaken-0.http";
const RESTATING = "answers/legacy-supplement/0018-restating-0.http";
const AUTHOR_VISIBLE = "answers/legacy-supplement/0019-author-visible-0.http";
const AUTHOR_HIDDEN = "answers/legacy-supplement/0020-author-hidden-0.http";

/** A captured answer, decoded as the page decodes it, with the view its request asked for. */
function read(path: string): CanonicalTreeRead {
  const http = readFileSync(join(FIXTURES, path), "utf8");
  const separator = /\r?\n\r?\n/.exec(http);
  if (separator === null) throw new Error(`no body in ${path}`);
  const request = readFileSync(join(FIXTURES, path.replace(/\.http$/, ".request.http")), "utf8");
  const url = new URL(/^GET (\S+)/.exec(request)?.[1] ?? "/", "https://dispatch.example");
  const view = url.searchParams.get("view");
  const decoded = decodeOutlineResponse(
    JSON.parse(http.slice(separator.index + separator[0].length)),
    { retry: () => {}, ...(view === null ? {} : { view: view as OutlineView }) },
    Number(/^HTTP\/1\.1 (\d+)/.exec(http)?.[1])
  );
  if (decoded.kind !== "loaded") throw new Error(`${path}: ${decoded.message}`);
  return decoded.read;
}

function required<T>(value: T | null | undefined): T {
  expect(value).not.toBeNull();
  if (value == null) throw new Error("Required Graph test input is absent.");
  return value;
}

const ISSUE = "WIRE-1";

/** A controlled node: a domain object, not a server response. A block's kind is its supertag. */
function node(
  id: string,
  kind: string,
  parent: string | null,
  fields: Partial<OutlineNode> = {}
): OutlineNode {
  const block = id.includes("#");
  return {
    attributes: {},
    author: [{ id: "alice", kind: "user" }],
    id,
    kind: block ? "block" : kind,
    made_at: null,
    parent: parent === null ? null : { id: parent, kind: "block" },
    rank: null,
    role: "tree",
    state: "live",
    supertag: kind,
    text: `${id} words.`,
    visibility: "project",
    ...fields,
  };
}

function serves(from: string, to: string): OutlineTuple {
  return { from: { id: from, kind: "block" }, kind: "serves", to: { id: to, kind: "block" } };
}

/** A controlled Graph answer of `nodes` under the issue. */
function graph(
  nodes: readonly OutlineNode[],
  fields: Partial<CanonicalTreeRead> = {}
): OutlineSource {
  const page: CanonicalTreeRead = {
    comments_before: null,
    converted: false,
    cursor: null,
    document_nodes: [],
    documents: {},
    issue: ISSUE,
    nodes: [node(ISSUE, "issue", null, { text: "Views of one walk" }), ...nodes],
    remaining: null,
    tuples: [],
    view: "graph",
    ...fields,
  };
  return projectOutline([page], "graph");
}

function rowsOf(model: ReturnType<typeof projectGraphView>, id: string): readonly GraphRow[] {
  return model.placements.get(id) ?? [];
}

const LENS_ON_R1 = "22515650-e2e0-439d-9fdf-aec8e5833edd";
const RISK = "0b172d89-128c-4fdc-8f5f-3ba6509becb4";
const LENS_ON_SPEC = "5c79ee0f-9989-402d-b973-b5ca919e8d83";
const OWN_CHECK = "WIRE-1/verification-md#c1";
const CHILD_CHECK = "WIRE-2/verification-md#c1";
const OWN_RESULT = "0cfb98a8-3eb2-47fa-854d-35bdc7b126ea";
const PLAN_TASK = "WIRE-1/plan-md#same";
const CONSTRAINT = "d12a7d65-bf6e-4b2b-9938-195c67f3acc0";
const APPROVAL = "0f1fad63-9d72-4968-91a9-1ddb931b0516";
const R1 = "WIRE-1/spec#r1";
const R2 = "WIRE-1/spec#r2";

describe("Graph's rows over the canonical answer", () => {
  test("GV-03, GV-07: every node the read holds is a row under its returned parent, nodes outside Conversation among them", () => {
    const page = read(GRAPH);
    const source = projectOutline([page], "graph");
    const model = projectGraphView(source);
    // Nothing the read places is lost, and each row is the read's own node.
    for (const placement of source.placements) {
      expect(model.placements.has(placement.nodeId), `${placement.nodeId} lost`).toBe(true);
    }
    for (const [id, rows] of model.placements) {
      for (const row of rows) expect(row.node).toBe(required(source.nodes.get(id)));
    }
    const kinds = new Set(
      [...model.placements.values()].flatMap((rows) => rows.map((row) => row.kind))
    );
    for (const kind of [
      "ask",
      "callout",
      "check",
      "comment",
      "constraint",
      "decision",
      "issue",
      "lens",
      "lens_block",
      "message",
      "plan_task",
      "reading",
      "requirement",
      "result",
      "risk",
    ] as const) {
      expect(kinds.has(kind), `no ${kind} row`).toBe(true);
    }
    // Each stands under the drawn node its read returned: a risk under its lens, the lens under
    // the statement it is on, the statement under its callout, a result under its check.
    expect(rowsOf(model, RISK).map((row) => row.parentId)).toEqual([LENS_ON_R1]);
    expect(rowsOf(model, LENS_ON_R1).map((row) => row.parentId)).toEqual([R1]);
    expect(rowsOf(model, R1).map((row) => row.parentId)).toEqual(["WIRE-1/spec#outer"]);
    expect(rowsOf(model, "WIRE-1/spec#g1").map((row) => row.parentId)).toEqual(["WIRE-1/spec#d1"]);
    expect(rowsOf(model, OWN_RESULT).every((row) => row.parentId === OWN_CHECK)).toBe(true);
    expect(rowsOf(model, OWN_RESULT).length).toBe(rowsOf(model, OWN_CHECK).length);
    expect(rowsOf(model, PLAN_TASK).some((row) => row.parentId === null)).toBe(true);
    // A node the read returns under the issue or under a document, which are no rows, stands at
    // the top; no parent is worked out for it.
    for (const top of [CONSTRAINT, APPROVAL, LENS_ON_SPEC, "WIRE-2"]) {
      expect(rowsOf(model, top).map((row) => [row.parentId, row.level])).toEqual([[null, 1]]);
    }
    expect(rowsOf(model, LENS_ON_SPEC)[0]?.children.map((row) => row.kind)).toEqual([
      "lens_block",
      "lens_block",
    ]);
    // Data of other rows and the issue itself draw no row.
    for (const none of ["WIRE-1", "WIRE-1/spec", "alice", "pre-mortem", "trade-off"]) {
      expect(model.placements.has(none), `${none} drew a row`).toBe(false);
    }
    // Conversation leaves these out; Graph is where they stand.
    const conversation = projectConversation(projectOutline([page], "conversation"));
    for (const graphOnly of [OWN_RESULT, PLAN_TASK, CONSTRAINT, RISK]) {
      expect(conversation.placements.has(graphOnly)).toBe(false);
      expect(model.placements.has(graphOnly)).toBe(true);
    }
  });

  test("GV-01: the memo the server marks is surface data and no row; any other callout is a whole row", () => {
    const page = read(GRAPH);
    // The capture is of an unconverted issue, whose answer marks no memo: unmarked, it is a row.
    expect(
      projectGraphView(projectOutline([page], "graph")).placements.has("WIRE-1/spec#memo")
    ).toBe(true);
    const memo = {
      ...required(page.nodes.find((one) => one.id === "WIRE-1/spec#memo")),
      memo: true,
    };
    const marked = { ...page, nodes: page.nodes.map((one) => (one.id === memo.id ? memo : one)) };
    const model = projectGraphView(projectOutline([marked], "graph"));
    expect(model.memo).toBe(memo);
    expect(model.placements.has(memo.id)).toBe(false);
    const callout = rowsOf(model, "WIRE-1/spec#outer")[0];
    expect(callout?.kind).toBe("callout");
    expect(callout?.node.text).toContain("callout");
    expect(callout?.children.map((row) => row.nodeId)).toContain(R1);
  });

  test("GV-04: a shared node is one stored node on each placement, with a key of its own there", () => {
    const source = projectOutline([read(VERIFICATION)], "graph");
    const model = projectGraphView(source);
    const child = rowsOf(model, CHILD_CHECK);
    expect(new Set(child.map((row) => row.parentId))).toEqual(new Set([R1, R2]));
    expect(child).toHaveLength(2);
    expect(new Set(child.map((row) => row.placementKey)).size).toBe(2);
    expect(child.every((row) => row.node === source.nodes.get(CHILD_CHECK))).toBe(true);
    // The descendant's own row holds no placement of its check (R16.5).
    expect(rowsOf(model, "WIRE-2").flatMap((row) => row.children)).toEqual([]);
    // What stands under a shared node is drawn under each placement, each row keyed apart.
    const results = child.flatMap((row) => row.children.filter((under) => under.kind === "result"));
    const resultIds = new Set(results.map((row) => row.nodeId));
    expect(resultIds.size).toBeGreaterThan(0);
    expect(results).toHaveLength(resultIds.size * 2);
    expect(new Set(results.map((row) => row.placementKey)).size).toBe(results.length);
    // The issue's own check stands at its returned parent and under each statement it serves.
    const own = rowsOf(model, OWN_CHECK);
    const parents = new Set(own.map((row) => row.parentId));
    expect(parents.has(R1) && parents.has(R2)).toBe(true);
    expect(new Set(own.map((row) => row.placementKey)).size).toBe(own.length);
    expect(own.every((row) => row.node === source.nodes.get(OWN_CHECK))).toBe(true);
  });

  test("GV-05: a zoom draws one row with what stands under it, under its ancestors from the issue down", () => {
    const source = projectOutline([read(GRAPH)], "graph");
    const model = projectGraphView(source, { zoomRootId: LENS_ON_R1 });
    expect(model.zoomRootId).toBe(LENS_ON_R1);
    expect(model.rows.map((row) => [row.nodeId, row.level])).toEqual([[LENS_ON_R1, 1]]);
    expect(model.rows[0]?.children.map((row) => [row.nodeId, row.level])).toEqual([[RISK, 2]]);
    expect(model.placements.has(R1)).toBe(false);
    expect(model.breadcrumbs.map((crumb) => [crumb.nodeId, crumb.current])).toEqual([
      [null, false],
      ["WIRE-1/spec#outer", false],
      [R1, false],
      [LENS_ON_R1, true],
    ]);
    expect(model.breadcrumbs[0]?.line).toBe("Views of one walk");
    expect(model.breadcrumbs[2]?.line).toBe("First requirement.");
    // A zoom root the read holds none of draws the whole graph, with no path.
    const gone = projectGraphView(source, { zoomRootId: "WIRE-1/spec#no-such-block" });
    expect(gone.zoomRootId).toBeUndefined();
    expect(gone.breadcrumbs).toEqual([]);
    expect(gone.placements.has(R1)).toBe(true);
  });

  test("NS-10, NS-13: the first focus skips an overtaken node and what stands under it; an address lands on it", () => {
    const captured = projectOutline([read(OVERTAKEN)], "graph");
    const overtaken = rowsOf(projectGraphView(captured), R2)[0];
    expect(overtaken?.node.state).toBe("overtaken");
    expect(overtaken?.node.text).toContain("Second requirement.");
    expect(
      resolveNodeMarks(required(overtaken).node.state, required(overtaken).node.visibility).map(
        (mark) => mark.word
      )
    ).toEqual(["Overtaken"]);
    expect(projectGraphView(captured).firstFocusNodeId).not.toBe(R2);
    const addressed = projectGraphView(captured, { addressedNodeId: R2 });
    expect([addressed.addressedNodeId, addressed.firstFocusNodeId]).toEqual([R2, R2]);

    // Controlled: an overtaken post holding an open question, then a live post holding one.
    const source = graph([
      node("post-old", "comment", ISSUE, { state: "overtaken" }),
      node("q-old", "ask", "post-old"),
      node("q-answered", "ask", ISSUE, { attributes: { answer_state: "answered" } }),
      node("post-live", "comment", ISSUE),
      node("q-live", "ask", "post-live"),
    ]);
    const model = projectGraphView(source);
    // The overtaken node is drawn where the read puts it, whole, with its subtree.
    expect(rowsOf(model, "post-old")[0]?.children.map((row) => row.nodeId)).toEqual(["q-old"]);
    expect(model.firstFocusNodeId).toBe("q-live");
    expect(model.addressedNodeId).toBeUndefined();
    for (const named of ["post-old", "q-old"]) {
      const landing = projectGraphView(source, { addressedNodeId: named });
      expect([landing.addressedNodeId, landing.firstFocusNodeId]).toEqual([named, named]);
    }
    // With no open question the first row that is not overtaken takes the first focus.
    expect(
      projectGraphView(
        graph([node("a", "comment", ISSUE, { state: "overtaken" }), node("b", "comment", ISSUE)])
      ).firstFocusNodeId
    ).toBe("b");
    expect(
      projectGraphView(graph([node("a", "comment", ISSUE, { state: "overtaken" })]))
        .firstFocusNodeId
    ).toBeUndefined();
  });

  test("an address of a restating decision lands on the question it restates, and a block's address resolves by its document", () => {
    const source = projectOutline([read(RESTATING)]);
    const ask = "9fb73315-7266-464d-a09f-1940fc4dbd2b";
    const model = projectGraphView(source, { addressedNodeId: "WIRE-1/restating-md#restated" });
    expect(model.placements.has("WIRE-1/restating-md#restated")).toBe(false);
    expect(model.addressedNodeId).toBe(ask);
    expect(resolveGraphAddress(source, { id: ask, kind: "item" })).toBe(ask);
    expect(resolveGraphAddress(source, { id: "no-such-item", kind: "item" })).toBeUndefined();
    expect(resolveGraphAddress(source, { document: "spec", id: "d1", kind: "block" })).toBe(
      "WIRE-1/spec#d1"
    );
    expect(
      resolveGraphAddress(source, { document: "plan-md", id: "d1", kind: "block" })
    ).toBeUndefined();
  });

  test("NS-14, NS-15: a reserved node is a row for its author and nothing at all for another reader", () => {
    const own = projectGraphView(projectOutline([read(AUTHOR_VISIBLE)], "graph"));
    const reserved = required(rowsOf(own, "WIRE-1/spec#not-memo")[0]);
    expect(reserved.node.visibility).toBe("author");
    expect(
      resolveNodeMarks(reserved.node.state, reserved.node.visibility).map((mark) => mark.word)
    ).toEqual(["Only you"]);
    const other = projectGraphView(projectOutline([read(AUTHOR_HIDDEN)], "graph"));
    expect(other.placements.has("WIRE-1/spec#not-memo")).toBe(false);
  });

  test("NS-05: a proposed check serves nothing, and its row is still drawn", () => {
    const source = graph(
      [
        node("WIRE-1/spec#s1", "requirement", ISSUE),
        node("WIRE-1/verification-md#p1", "check", ISSUE, { state: "proposed" }),
        node("WIRE-1/spec#s2", "requirement", ISSUE),
        node("WIRE-1/verification-md#l1", "check", ISSUE),
      ],
      {
        tuples: [
          serves("WIRE-1/verification-md#p1", "WIRE-1/spec#s1"),
          serves("WIRE-1/verification-md#l1", "WIRE-1/spec#s2"),
        ],
      }
    );
    const model = projectGraphView(source);
    const serving = (statement: string) =>
      required(rowsOf(model, statement)[0]).children.filter(
        (row) => row.kind === "check" && isProposedServingActive(row.node)
      );
    expect(rowsOf(model, "WIRE-1/spec#s1")[0]?.children.map((row) => row.nodeId)).toEqual([
      "WIRE-1/verification-md#p1",
    ]);
    expect(serving("WIRE-1/spec#s1")).toEqual([]);
    expect(serving("WIRE-1/spec#s2").map((row) => row.nodeId)).toEqual([
      "WIRE-1/verification-md#l1",
    ]);
    expect(isProposedServingActive({ state: "settled" })).toBe(true);
  });

  test("a node's children are drawn 50 at a time with the exact remaining count, and no row under a reader's fold", () => {
    const wide = Array.from({ length: 60 }, (_, at) => node(`reply-${at}`, "comment", "post"));
    const source = graph([
      node("post", "comment", ISSUE),
      ...wide,
      node("under", "comment", "reply-0"),
    ]);
    const model = projectGraphView(source);
    const drawn = visibleGraphRows(model, { folds: createReaderFolds(), shown: new Map() });
    expect(drawn.filter((entry) => entry.kind === "row")).toHaveLength(52);
    expect(drawn.at(-1)).toEqual({
      kind: "more",
      level: 2,
      pageKey: "post",
      remaining: 10,
      shown: 50,
    });
    // A named node is drawn with every sibling before it.
    const named = visibleGraphRows(projectGraphView(source, { addressedNodeId: "reply-54" }), {
      folds: createReaderFolds(),
      revealNodeId: "reply-54",
      shown: new Map(),
    });
    expect(named.at(-1)).toEqual({
      kind: "more",
      level: 2,
      pageKey: "post",
      remaining: 5,
      shown: 55,
    });
    const next = visibleGraphRows(model, {
      folds: createReaderFolds(),
      shown: new Map([["post", 100]]),
    });
    expect(next.every((entry) => entry.kind === "row")).toBe(true);
    expect(next).toHaveLength(62);
    const folded = visibleGraphRows(model, {
      folds: foldNode(createReaderFolds(), "post"),
      shown: new Map(),
    });
    expect(folded.map((entry) => (entry.kind === "row" ? entry.row.nodeId : entry.kind))).toEqual([
      "post",
    ]);
  });
});

describe("the settle of a proposed node", () => {
  test("NS-09: the route's four refusal codes, a 404 and every other answer each read as their one sentence", () => {
    // The codes the server's settle route answers with (`node_state.go`).
    expect(Object.keys(SETTLE_REFUSAL_CODES).sort()).toEqual([
      "ASK_HOLDS_STATE",
      "NODE_GONE",
      "NODE_NOT_PROPOSED",
      "SETTLE_NOT_PERMITTED",
    ]);
    const answers: readonly [number, string, string][] = [
      [403, "SETTLE_NOT_PERMITTED", "You may not settle this."],
      [409, "NODE_NOT_PROPOSED", "This is no longer proposed."],
      [409, "NODE_GONE", "This is no longer here."],
      [404, "NOT_FOUND", "This is no longer here."],
      [409, "ASK_HOLDS_STATE", "Could not settle this."],
      [500, "INJECTED_SETTLE_FAILURE", "Could not settle this."],
    ];
    for (const [status, code, sentence] of answers) {
      const refusal = settleRefusal(new ApiError(status, { code, error: "refused" }));
      expect([refusal.status, refusal.code, refusal.sentence]).toEqual([status, code, sentence]);
    }
    expect(settleRefusal(new Error("the send was stopped")).sentence).toBe(
      "Could not settle this."
    );
    expect(new Set(Object.values(SETTLE_REFUSAL_SENTENCES)).size).toBe(4);
  });

  test("the write is one POST of the node's store address as one path segment", async () => {
    expect(nodeStoreAddress({ id: R1, kind: "block" })).toBe(R1);
    expect(nodeStoreAddress({ id: `lens/${LENS_ON_SPEC}#f1`, kind: "lens_block" })).toBe(
      `lens/${LENS_ON_SPEC}#f1`
    );
    expect(nodeStoreAddress({ id: APPROVAL, kind: "ask" })).toBe(`ask/${APPROVAL}`);
    expect(nodeStoreAddress({ id: CONSTRAINT, kind: "constraint" })).toBe(
      `constraint/${CONSTRAINT}`
    );
    const request = settleRequest(ISSUE, R1);
    expect(request.method).toBe("POST");
    expect(request.path).toBe(`/api/v1/issues/${ISSUE}/nodes/${encodeURIComponent(R1)}/settle`);
    expect("body" in request).toBe(false);
    const sent: SettleRequest[] = [];
    const bounds = { key: "settle-test" } as WriteBounds;
    await settleNode(ISSUE, R1, bounds, async (one) => {
      sent.push(one);
      return {};
    });
    expect(sent.map((one) => one.path)).toEqual([request.path]);
    // A server failure ends the write at once; the route's own refusal is passed on as it is.
    const failing: SettleTransport = () =>
      Promise.reject(new ApiError(500, { code: "INJECTED_SETTLE_FAILURE", error: "Injected." }));
    await expect(settleNode(ISSUE, R1, bounds, failing)).rejects.toBeInstanceOf(SettleFailedError);
    const refused = new ApiError(409, { code: "NODE_GONE", error: "gone" });
    await expect(settleNode(ISSUE, R1, bounds, () => Promise.reject(refused))).rejects.toBe(
      refused
    );
  });

  test("idle, settling, then settled or refused: a second press while the write is out changes nothing", () => {
    const idle: SettleStates = new Map();
    expect(settlePhase(idle, R1)).toBe("idle");
    const settling = beginSettle(idle, R1);
    expect(settlePhase(settling, R1)).toBe("settling");
    expect(maySettle(settling, R1)).toBe(false);
    expect(beginSettle(settling, R1)).toBe(settling);
    const settled = settleSucceeded(settling, R1);
    expect(settlePhase(settled, R1)).toBe("settled");
    expect(beginSettle(settled, R1)).toBe(settled);
    // The read answers the node at another state: it may be settled again once proposed again.
    expect(forgetSettled(settled, () => true)).toBe(settled);
    expect(
      settlePhase(
        forgetSettled(settled, () => false),
        R1
      )
    ).toBe("idle");
    const refused = settleRefused(
      settling,
      R1,
      new ApiError(403, { code: "SETTLE_NOT_PERMITTED" })
    );
    const held = refused.get(R1);
    expect(held?.phase === "refused" ? held.refusal.sentence : undefined).toBe(
      "You may not settle this."
    );
    expect(maySettle(refused, R1)).toBe(true);
    // The reader's next act takes the sentence away, and leaves a write that is out alone.
    expect(settlePhase(clearSettleRefusals(refused), R1)).toBe("idle");
    expect(clearSettleRefusals(settling)).toBe(settling);
    // An answer for a node that is not settling is no change.
    expect(settleSucceeded(idle, R1)).toBe(idle);
    expect(settleRefused(idle, R1, new Error("late"))).toBe(idle);
  });
});

const STRUCTURAL_ACTIONS = [
  "New node below",
  "New node under",
  "Retype",
  "Indent",
  "Outdent",
  "Move up",
  "Move down",
  "Delete",
];

/** The page's scope on the keymap's stack, as the issue page pushes it. */
function IssueScope({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  return children;
}

const plain = (one: OutlineNode): ReactNode => <p>{one.text}</p>;

interface Drawn {
  readonly view: RenderResult;
  readonly settled: string[];
  readonly redraw: (source: OutlineSource | undefined, props?: Partial<GraphViewBodyProps>) => void;
  readonly close: () => void;
}

function draw(source: OutlineSource | undefined, props: Partial<GraphViewBodyProps> = {}): Drawn {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const settled: string[] = [];
  const body = (held: OutlineSource | undefined, more: Partial<GraphViewBodyProps>) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <IssueScope>
            <GraphViewBody
              allocatedFrameWidthPx={1200}
              issueKey={ISSUE}
              onSettled={(id) => settled.push(id)}
              renderText={plain}
              source={held}
              {...props}
              {...more}
            />
          </IssueScope>
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  const view = render(body(source, {}));
  return {
    close: () => {
      view.unmount();
      client.clear();
    },
    redraw: (held, more = {}) => view.rerender(body(held, more)),
    settled,
    view,
  };
}

function rowsDrawn(view: RenderResult, id?: string): HTMLElement[] {
  return [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")].filter(
    (row) => id === undefined || row.dataset.nodeId === id
  );
}

function rowDrawn(view: RenderResult, id: string): HTMLElement {
  return required(rowsDrawn(view, id)[0]);
}

/** The id of the row `id` stands under, read as the browser rows read it: the nearest row before
 *  it one level up. */
function parentDrawn(view: RenderResult, row: HTMLElement): string | null {
  const rows = rowsDrawn(view);
  const level = Number(row.getAttribute("aria-level"));
  for (let before = rows.indexOf(row) - 1; before >= 0; before -= 1) {
    const candidate = rows[before];
    if (Number(candidate?.getAttribute("aria-level")) === level - 1) {
      return candidate?.dataset.nodeId ?? null;
    }
  }
  return null;
}

interface Deferred<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T | PromiseLike<T>) => void;
  readonly reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((onResolve, onReject) => {
    resolve = onResolve;
    reject = onReject;
  });
  return { promise, resolve, reject };
}

/** A settle transport the test answers by hand. */
function heldTransport() {
  const calls: SettleRequest[] = [];
  const answers: Deferred<unknown>[] = [];
  const transport: SettleTransport = (request) => {
    calls.push(request);
    const answer = deferred<unknown>();
    answers.push(answer);
    return answer.promise;
  };
  return {
    calls,
    refuse: (error: unknown) => required(answers.at(-1)).reject(error),
    release: () => required(answers.at(-1)).resolve({}),
    transport,
  };
}

const POST = "post-1";
const STATEMENT = "WIRE-1/spec#s1";
const CHECK = "WIRE-1/verification-md#k1";

/** Controlled nodes of every drawn family but the two shared cards, with a shared check. */
function everyKind(): OutlineSource {
  return graph(
    [
      node("WIRE-1/spec#memo", "callout", ISSUE, {
        memo: true,
        text: "The memo's three sentences.",
      }),
      node("WIRE-1/spec#note", "callout", ISSUE, { text: "A note that is not the memo." }),
      node(POST, "comment", ISSUE, { text: "A post on the issue." }),
      node(STATEMENT, "requirement", POST, { text: "A statement the post produced." }),
      node("lens-1", "lens", STATEMENT, { text: "the pre-mortem over failure modes" }),
      node("risk-1", "risk", "lens-1", { text: "The migration locks the table." }),
      node("WIRE-1/spec#s2", "requirement", ISSUE, { text: "A statement nobody produced." }),
      node(CHECK, "check", ISSUE, { text: "A check of both statements." }),
      node("result-1", "result", CHECK, { text: "The real process answered." }),
      node("WIRE-1/plan-md#t1", "plan_task", ISSUE, { text: "Ship the read." }),
      node("constraint-1", "constraint", ISSUE, { text: "RFC 9110" }),
      node("WIRE-2", "issue", ISSUE, { text: "Child with its own spec" }),
    ],
    { tuples: [serves(CHECK, STATEMENT), serves(CHECK, "WIRE-1/spec#s2")] }
  );
}

describe("Graph as drawn", () => {
  test("GV-01, GV-03, GV-04: one tree of whole rows under their returned parents, the memo on its surface", () => {
    const { close, view } = draw(everyKind());
    try {
      const tree = required(view.container.querySelector<HTMLElement>('[role="tree"]'));
      expect(tree.hasAttribute("data-graph-view")).toBe(true);
      expect(tree.getAttribute("aria-label")).toBe(CONTROL_LABELS.tree);
      expect(view.container.querySelector('[data-view="graph"]')).not.toBeNull();
      // The memo feeds its surface and draws no row; the other callout is a whole row.
      const memo = required(view.container.querySelector<HTMLElement>("[data-memo-surface]"));
      expect(memo.getAttribute("data-memo-node-id")).toBe("WIRE-1/spec#memo");
      expect(memo.textContent).toBe("The memo's three sentences.");
      expect(rowsDrawn(view, "WIRE-1/spec#memo")).toEqual([]);
      const note = rowDrawn(view, "WIRE-1/spec#note");
      expect(note.querySelector("[data-node-words]")?.textContent).toBe(
        "A note that is not the memo."
      );
      expect(note.parentElement?.getAttribute("data-node-renderer")).toBe("callout-row");
      // Every kind Conversation leaves out is a row here, each one whole and unfolded.
      for (const id of [
        "result-1",
        "WIRE-1/plan-md#t1",
        "constraint-1",
        "lens-1",
        "risk-1",
        "WIRE-1/spec#s2",
        "WIRE-2",
      ]) {
        expect(rowsDrawn(view, id).length, `${id} drew no row`).toBeGreaterThan(0);
      }
      for (const row of rowsDrawn(view)) {
        expect(row.getAttribute("role")).toBe("treeitem");
        expect(row.getAttribute("aria-expanded")).not.toBe("false");
        expect(row.querySelector("[data-node-fold-preview]")).toBeNull();
      }
      expect(parentDrawn(view, rowDrawn(view, STATEMENT))).toBe(POST);
      expect(parentDrawn(view, rowDrawn(view, "lens-1"))).toBe(STATEMENT);
      expect(parentDrawn(view, rowDrawn(view, "risk-1"))).toBe("lens-1");
      // The shared check stands at its returned parent and under each statement it serves, one
      // node on each, and its result under each of them.
      const checks = rowsDrawn(view, CHECK);
      expect(checks.map((row) => parentDrawn(view, row)).sort()).toEqual(
        [STATEMENT, "WIRE-1/spec#s2", null].sort()
      );
      expect(rowsDrawn(view, "result-1").map((row) => parentDrawn(view, row))).toEqual([
        CHECK,
        CHECK,
        CHECK,
      ]);
      // A child issue's row draws its key and no author line.
      const child = rowDrawn(view, "WIRE-2");
      expect(child.querySelector("[data-node-key]")?.textContent).toBe("WIRE-2");
      expect(child.querySelector("[data-node-author]")).toBeNull();
      expect(rowDrawn(view, POST).querySelector("[data-node-author]")).not.toBeNull();
      // Exactly one row holds the tree's tab stop.
      expect(rowsDrawn(view).filter((row) => row.tabIndex === 0)).toHaveLength(1);
    } finally {
      close();
    }
  });

  test("GV-04, OF-02: a fold is the stored node's, so every placement folds and unfolds together", async () => {
    const user = userEvent.setup();
    const { close, view } = draw(everyKind());
    try {
      expect(rowsDrawn(view, "result-1")).toHaveLength(3);
      const first = rowDrawn(view, CHECK);
      const fold = required(
        [...first.querySelectorAll<HTMLElement>("button")].find(
          (button) => button.getAttribute("aria-label") === CONTROL_LABELS.fold
        )
      );
      await user.click(fold);
      expect(rowsDrawn(view, CHECK)).toHaveLength(3);
      expect(rowsDrawn(view, CHECK).map((row) => row.getAttribute("aria-expanded"))).toEqual([
        "false",
        "false",
        "false",
      ]);
      expect(rowsDrawn(view, "result-1")).toEqual([]);
      // → on another placement of the same node unfolds every one.
      const last = required(rowsDrawn(view, CHECK).at(-1));
      await act(async () => last.focus());
      await user.keyboard("{ArrowRight}");
      await waitFor(() => expect(rowsDrawn(view, "result-1")).toHaveLength(3));
      // ← folds it again from the keyboard, and `z` unfolds all the reader folded.
      await user.keyboard("{ArrowLeft}");
      await waitFor(() => expect(rowsDrawn(view, "result-1")).toEqual([]));
      await user.keyboard("z");
      await waitFor(() => expect(rowsDrawn(view, "result-1")).toHaveLength(3));
    } finally {
      close();
    }
  });

  test("GV-05: zoom draws the row alone under a breadcrumb of its ancestors, and a crumb returns", async () => {
    const user = userEvent.setup();
    const { close, view } = draw(everyKind());
    try {
      expect(view.container.querySelector("nav")).toBeNull();
      const zoom = required(
        rowDrawn(view, STATEMENT).querySelector<HTMLElement>('[data-row-action="zoom"]')
      );
      expect(zoom.textContent).toBe(GRAPH_WORDS.zoom_in);
      // A row that holds nothing has nothing to zoom into.
      expect(rowDrawn(view, "risk-1").querySelector('[data-row-action="zoom"]')).toBeNull();
      await user.click(zoom);
      const path = required(
        view.container.querySelector<HTMLElement>('nav[aria-label="Zoom path"]')
      );
      expect(path.hasAttribute("data-zoom-breadcrumbs")).toBe(true);
      expect(
        [...path.querySelectorAll("[data-zoom-crumb]")].map((crumb) => crumb.textContent)
      ).toEqual(["Views of one walk", "A post on the issue.", "A statement the post produced."]);
      expect(path.querySelector('[aria-current="location"]')?.textContent).toBe(
        "A statement the post produced."
      );
      expect(rowsDrawn(view, POST)).toEqual([]);
      expect(rowDrawn(view, STATEMENT).getAttribute("aria-level")).toBe("1");
      expect(rowDrawn(view, "risk-1").getAttribute("aria-level")).toBe("3");
      // The first crumb is the issue: the whole outline again.
      await user.click(required(path.querySelector<HTMLElement>("button")));
      expect(rowsDrawn(view, POST)).toHaveLength(1);
      expect(view.container.querySelector("nav")).toBeNull();
      expect(rowDrawn(view, STATEMENT).getAttribute("aria-level")).toBe("2");
    } finally {
      close();
    }
  });

  test("NS-10, NS-13: the tab stop skips an overtaken row, and an address puts that row on screen with the focus", async () => {
    const source = graph([
      node("post-old", "comment", ISSUE, { state: "overtaken", text: "Maple overtaken post." }),
      node("reply-old", "comment", "post-old", { text: "A reply under it." }),
      node("post-live", "comment", ISSUE, { text: "A live post." }),
    ]);
    const first = draw(source);
    try {
      const overtaken = rowDrawn(first.view, "post-old");
      expect(overtaken.getAttribute("data-node-state")).toBe("overtaken");
      // Open and whole with its subtree, with its word and its shape on the state line.
      expect(overtaken.getAttribute("aria-expanded")).toBe("true");
      expect(overtaken.querySelector("[data-node-words]")?.textContent).toBe(
        "Maple overtaken post."
      );
      expect(rowsDrawn(first.view, "reply-old")).toHaveLength(1);
      const mark = required(
        overtaken.querySelector<HTMLElement>('[data-node-status] [data-node-state="overtaken"]')
      );
      expect(mark.textContent).toBe("Overtaken");
      expect(mark.querySelector("svg")).not.toBeNull();
      expect(overtaken.querySelector("[data-gap]")).toBeNull();
      expect(overtaken.tabIndex).toBe(-1);
      expect(rowDrawn(first.view, "post-live").tabIndex).toBe(0);
      expect(first.view.container.contains(document.activeElement)).toBe(false);
    } finally {
      first.close();
    }
    for (const named of ["post-old", "reply-old"]) {
      const addressed = draw(source, { addressedNodeId: named });
      try {
        await waitFor(() => expect(document.activeElement).toBe(rowDrawn(addressed.view, named)));
        await waitFor(() => expect(rowDrawn(addressed.view, named).tabIndex).toBe(0));
      } finally {
        addressed.close();
      }
    }
  });

  test("NS-03, NS-04, NS-08: Proposed with no gap; f settles once, reads Settling… while out, and the mark goes with the read", async () => {
    const user = userEvent.setup();
    const proposed = (state: string) =>
      graph([node(STATEMENT, "requirement", ISSUE, { state, text: "A proposed statement." })]);
    const held = heldTransport();
    const { close, redraw, settled, view } = draw(proposed("proposed"), {
      settleTransport: held.transport,
    });
    try {
      const row = rowDrawn(view, STATEMENT);
      expect(row.getAttribute("data-node-state")).toBe("proposed");
      expect(row.getAttribute("data-node-visibility")).toBe("project");
      const mark = required(
        row.querySelector<HTMLElement>('[data-node-status] [data-node-state="proposed"]')
      );
      expect(mark.textContent).toBe("Proposed");
      expect(mark.querySelector("svg")).not.toBeNull();
      // Never between the bullet and the words, and with no gap.
      expect(row.querySelector("[data-node-words]")?.textContent).toBe("A proposed statement.");
      expect(row.querySelector("[data-node-bullet]")?.textContent).toBe("");
      expect(row.querySelector("[data-gap]")).toBeNull();
      // Settle is the focused row's act.
      expect(row.querySelector('[data-row-action="settle"]')).toBeNull();
      await act(async () => row.focus());
      const settle = required(row.querySelector<HTMLElement>('[data-row-action="settle"]'));
      expect(settle.textContent).toBe(SETTLE_WORDS.act);
      await user.keyboard("f");
      await waitFor(() => expect(held.calls).toHaveLength(1));
      expect(held.calls[0]?.method).toBe("POST");
      expect(held.calls[0]?.path).toBe(
        `/api/v1/issues/${ISSUE}/nodes/${encodeURIComponent(STATEMENT)}/settle`
      );
      await waitFor(() => expect(row.textContent).toContain(SETTLE_WORDS.settling));
      // The mark is the read's: it stays while the write is out.
      expect(row.textContent).toContain("Proposed");
      expect(settle.getAttribute("aria-busy")).toBe("true");
      // A second press, by the key or by the control, sends nothing more.
      await user.keyboard("f");
      await user.click(settle);
      expect(held.calls).toHaveLength(1);
      expect(settled).toEqual([]);
      await act(async () => held.release());
      // The write landed: the host is told to read again, and the row no longer says Settling….
      await waitFor(() => expect(settled).toEqual([STATEMENT]));
      await waitFor(() => expect(row.textContent).not.toContain(SETTLE_WORDS.settling));
      expect(row.textContent).toContain("Proposed");
      expect(held.calls).toHaveLength(1);
      // The read answers the node settled: the mark and the act go, with no reload.
      redraw(proposed("settled"));
      const after = rowDrawn(view, STATEMENT);
      expect(after).toBe(row);
      expect(after.getAttribute("data-node-state")).toBe("settled");
      expect(after.textContent).not.toContain("Proposed");
      expect(after.querySelector('[data-row-action="settle"]')).toBeNull();
    } finally {
      close();
    }
  });

  test("NS-09: each refusal keeps the row and its Proposed mark and says its own sentence until the next act", async () => {
    const user = userEvent.setup();
    const sentences: string[] = [];
    const refusals: readonly [number, string, string, string][] = [
      [403, "SETTLE_NOT_PERMITTED", "not_permitted", "You may not settle this."],
      [409, "NODE_NOT_PROPOSED", "not_proposed", "This is no longer proposed."],
      [409, "NODE_GONE", "gone", "This is no longer here."],
      [500, "INJECTED_SETTLE_FAILURE", "failed", "Could not settle this."],
    ];
    for (const [status, code, kind, sentence] of refusals) {
      const held = heldTransport();
      const { close, settled, view } = draw(
        graph([
          node("lens-1", "lens", ISSUE, { state: "proposed", text: "A proposed lens." }),
          node("post-live", "comment", ISSUE, { text: "A live post." }),
        ]),
        { settleTransport: held.transport }
      );
      try {
        const row = rowDrawn(view, "lens-1");
        await act(async () => row.focus());
        await user.keyboard("f");
        await waitFor(() => expect(held.calls).toHaveLength(1));
        expect(held.calls[0]?.path).toBe(
          `/api/v1/issues/${ISSUE}/nodes/${encodeURIComponent("lens/lens-1")}/settle`
        );
        await waitFor(() => expect(row.textContent).toContain(SETTLE_WORDS.settling));
        await act(async () => held.refuse(new ApiError(status, { code, error: "refused" })));
        await waitFor(() =>
          expect(row.querySelector("[data-settle-refusal]")?.textContent).toBe(sentence)
        );
        const said = required(row.querySelector<HTMLElement>("[data-settle-refusal]"));
        expect(said.getAttribute("data-settle-refusal")).toBe(kind);
        expect(said.closest('[role="status"]')).not.toBeNull();
        // The row and its mark stay, nothing reads settled, and no read is asked again.
        expect(row.textContent).not.toContain(SETTLE_WORDS.settling);
        expect(row.querySelector('[data-node-state="proposed"]')?.textContent).toBe("Proposed");
        expect(row.querySelector('[data-node-state="settled"]')).toBeNull();
        expect(settled).toEqual([]);
        expect(held.calls).toHaveLength(1);
        sentences.push(sentence);
        // The reader's next act takes the sentence away.
        await user.keyboard("j");
        await waitFor(() => expect(row.querySelector("[data-settle-refusal]")).toBeNull());
        expect(document.activeElement).toBe(rowDrawn(view, "post-live"));
      } finally {
        close();
      }
    }
    expect(new Set(sentences).size).toBe(4);
  });

  test("NS-14, NS-17: Only you stands beside Proposed, each with its word and its shape, and no token is drawn", () => {
    const { close, view } = draw(
      graph([
        node("post-1", "comment", ISSUE, {
          state: "proposed",
          text: "A reserved post.",
          visibility: "author",
        }),
      ])
    );
    try {
      const row = rowDrawn(view, "post-1");
      expect(row.getAttribute("data-node-visibility")).toBe("author");
      const status = required(row.querySelector<HTMLElement>("[data-node-status]"));
      const only = required(status.querySelector<HTMLElement>('[data-node-visibility="author"]'));
      expect(only.textContent).toBe("Only you");
      expect(only.querySelector("svg")).not.toBeNull();
      expect(status.querySelector('[data-node-state="proposed"]')?.textContent).toBe("Proposed");
      expect(status.textContent).toBe("ProposedOnly you");
      expect(row.textContent).not.toMatch(/\b(?:proposed|overtaken|author|visibility)\b/);
    } finally {
      close();
    }
  });

  test("GV-06: no structural control is drawn, and a document's rows admit Lens alone", async () => {
    const user = userEvent.setup();
    const held = heldTransport();
    const { close, redraw, view } = draw(everyKind(), { settleTransport: held.transport });
    try {
      const drawnControls = () =>
        [...view.container.querySelectorAll<HTMLElement>("button, [role='menuitem']")].map(
          (control) => control.getAttribute("aria-label") ?? control.textContent ?? ""
        );
      for (const name of STRUCTURAL_ACTIONS) expect(drawnControls()).not.toContain(name);
      expect(view.container.querySelector('[role="menu"], [role="menuitem"]')).toBeNull();
      const admissions = () =>
        new Set(
          [...view.container.querySelectorAll("[data-graph-menu]")].map((row) =>
            row.getAttribute("data-graph-menu")
          )
        );
      // The owner is a document: each row's menu holds Lens alone, or nothing.
      expect([...admissions()].sort()).toEqual(["lens-only"]);
      // The keys of the structural acts write nothing.
      await act(async () => rowDrawn(view, STATEMENT).focus());
      await user.keyboard("m");
      await user.keyboard("{Tab}");
      await user.keyboard("{Alt>}{Shift>}{ArrowUp}{/Shift}{/Alt}");
      expect(held.calls).toEqual([]);
      expect(view.container.querySelector('[role="menu"], [role="menuitem"]')).toBeNull();
      // On a node-mode owner the admission is the kind's, and the view still draws no control
      // that writes structure.
      const native = graph(
        [node(STATEMENT, "requirement", ISSUE), node("result-1", "result", ISSUE)],
        { converted: true }
      );
      redraw(native);
      expect([...admissions()].sort()).toEqual(["read-only", "structural"]);
      for (const name of STRUCTURAL_ACTIONS) expect(drawnControls()).not.toContain(name);
      // Live hosts can conservatively override even a positively converted source.
      redraw(native, { ownerMode: "document" });
      expect([...admissions()].sort()).toEqual(["lens-only"]);
      for (const name of STRUCTURAL_ACTIONS) expect(drawnControls()).not.toContain(name);
    } finally {
      close();
    }
  });

  test("OR-15: a failed read draws its line with Retry and never an empty outline; drawn rows stay", async () => {
    const user = userEvent.setup();
    let retried = 0;
    const failure = failedOutlineRead(
      {
        issue: ISSUE,
        retry: () => {
          retried += 1;
        },
        view: "graph",
      },
      new Error("Could not load the outline.")
    );
    const { close, redraw, view } = draw(undefined, { failure });
    try {
      const tree = required(view.container.querySelector<HTMLElement>('[role="tree"]'));
      expect(rowsDrawn(view)).toEqual([]);
      // The failed initial read is no outline of zero nodes: the tree says nothing of its own.
      expect(tree.textContent).toBe("");
      expect(tree.querySelector("[data-failed-read]")).toBeNull();
      await user.click(required(view.container.querySelector<HTMLElement>(FAILED_READ_RETRY)));
      expect(retried).toBe(1);
      // A later page failed: the rows already drawn stay, and the line stands after them.
      redraw(everyKind(), { failure });
      expect(rowsDrawn(view, POST)).toHaveLength(1);
      const line = required(view.container.querySelector<HTMLElement>("[data-graph-unreadable]"));
      expect(tree.contains(line)).toBe(false);
      expect(tree.compareDocumentPosition(line) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    } finally {
      close();
    }
  });
});
