import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { gunzipSync } from "node:zlib";
import { z } from "zod";
import {
  type CanonicalTreeRead,
  CHILDREN_INITIAL_WINDOW,
  COMMENT_PAGE_SIZE,
  decodeOutlineResponse,
  failedOutlineRead,
  filterOutlineCount,
  invalidateOutline,
  loadedOutlineCount,
  nextChildrenWindow,
  nextCommentWindow,
  type OutlineNode,
  type OutlineReadResult,
  type OutlineReadState,
  type OutlineTuple,
  type OutlineView,
  openOutline,
  outlinePageKey,
  projectOutline,
  receiveOutlinePage,
  requestOutlinePage,
  viewNeedsOutlineRead,
} from "./outline-source";

const FIXTURES = join(import.meta.dir, "fixtures/tree-read");
const provenance = z
  .object({
    files: z.array(
      z.object({ path: z.string(), kind: z.string(), rows: z.array(z.string()).optional() })
    ),
  })
  .parse(JSON.parse(readFileSync(join(FIXTURES, "provenance.json"), "utf8")));
const responses = provenance.files.filter(
  (entry) => entry.kind === "response" && entry.path.startsWith("answers/")
);

interface CapturedFailure {
  readonly code: string;
  readonly error: string;
  readonly cursor?: string;
}

type CapturedResponse =
  | { readonly ok: true; readonly status: 200; readonly body: CanonicalTreeRead }
  | { readonly ok: false; readonly status: number; readonly body: CapturedFailure };

function capture(path: string): CapturedResponse {
  const bytes = readFileSync(join(FIXTURES, path));
  const http = (path.endsWith(".gz") ? gunzipSync(bytes) : bytes).toString("utf8");
  const separator = /\r?\n\r?\n/.exec(http);
  if (separator === null) throw new Error(`Missing HTTP body: ${path}`);
  const status = Number(/^HTTP\/1\.1 (\d+)/.exec(http)?.[1]);
  const json = http.slice(separator.index + separator[0].length);
  if (status === 200) {
    // These committed captures are the decoder's independent, typed expectations.
    const body: CanonicalTreeRead = JSON.parse(json);
    return { ok: true, status, body };
  }
  const body = z
    .looseObject({ code: z.string(), error: z.string(), cursor: z.string().optional() })
    .parse(JSON.parse(json));
  return { ok: false, status, body };
}

function retryRecorder() {
  let calls = 0;
  return {
    retry: () => {
      calls += 1;
    },
    calls: () => calls,
  };
}

function read(path: string): CanonicalTreeRead {
  const answer = capture(path);
  const result = decodeOutlineResponse(answer.body, retryRecorder(), answer.status);
  if (result.kind !== "loaded") throw new Error(`${path}: ${result.message}`);
  return result.read;
}

function required<T>(value: T | undefined): T {
  if (value === undefined) throw new Error("Required test input is absent.");
  return value;
}

function identity(id: string, kind = "block") {
  return { id, kind };
}

function serves(from: OutlineNode, to: OutlineNode): OutlineTuple {
  return { kind: "serves", from: identity(from.id, from.kind), to: identity(to.id, to.kind) };
}

function loaded(page: CanonicalTreeRead): OutlineReadResult {
  return { kind: "loaded", read: page, nextCursor: page.next_cursor ?? page.cursor ?? null };
}

function receive(state: OutlineReadState, page: CanonicalTreeRead): OutlineReadState {
  return receiveOutlinePage(state, required(state.request), loaded(page));
}

const VERIFICATION = "answers/ru2-client/0028-verification-0.http";
const DEFAULT = "answers/ru2-tree/0037-head.http";
const CHAIN = [
  "0061-paged-verification-0.http",
  "0062-paged-verification-1.http",
  "0063-paged-verification-2.http",
].map((path) => `answers/ru2-client/${path}`);

/** These are controlled projection/state inputs, NOT server responses or API fixtures.
 * Uncaptured Plan and Case X wire forms remain the catalog's W-07/W-16 waits. */
function domainPage(
  nodes: readonly OutlineNode[],
  fields: Partial<CanonicalTreeRead> = {}
): CanonicalTreeRead {
  const base = read(VERIFICATION);
  return {
    ...base,
    nodes,
    tuples: [],
    cursor: null,
    remaining: null,
    comments_before: null,
    ...fields,
  };
}

function ownCheck(page: CanonicalTreeRead): OutlineNode {
  return required(page.nodes.find((node) => node.supertag === "check" && node.issue === undefined));
}

function requirement(page: CanonicalTreeRead, suffix: string): OutlineNode {
  return required(page.nodes.find((node) => node.id.endsWith(suffix)));
}

describe("UT-02 complete real-server legacy response catalog", () => {
  test("the catalog covers every committed answer, including compressed answers, and C-01..C-28", () => {
    const walk = (path: string): string[] =>
      readdirSync(join(FIXTURES, path), { withFileTypes: true }).flatMap((entry) =>
        entry.isDirectory() ? walk(`${path}/${entry.name}`) : [`${path}/${entry.name}`]
      );
    const files = walk("answers").filter(
      (path) => /\.http(?:\.gz)?$/.test(path) && !path.endsWith(".request.http")
    );
    expect(responses).toHaveLength(105);
    expect(responses.map((entry) => entry.path).sort()).toEqual(files.sort());
    const rows = new Set(responses.flatMap((entry) => entry.rows ?? []));
    for (let number = 1; number <= 28; number += 1) {
      expect(rows.has(`C-${String(number).padStart(2, "0")}`)).toBe(true);
    }
    for (const row of [
      "W-01",
      "W-02",
      "W-03",
      "W-04",
      "W-05",
      "W-06",
      "W-10",
      "W-11",
      "W-12",
      "W-13",
      "W-14",
      "W-15",
      "W-17",
      "W-18",
      "W-21",
    ]) {
      expect(rows.has(row)).toBe(true);
    }
  });

  for (const entry of responses) {
    test(`decodes unchanged ${entry.path} (${entry.rows?.join(", ")})`, () => {
      const answer = capture(entry.path);
      const before = JSON.stringify(answer.body);
      const requestPath = entry.path.replace(/\.gz$/, "").replace(/\.http$/, ".request.http");
      const request = readFileSync(join(FIXTURES, requestPath), "utf8");
      const url = new URL(required(/^GET (\S+)/.exec(request)?.[1]), "https://dispatch.example");
      const view = url.searchParams.get("view");
      const retry = retryRecorder();
      const result = decodeOutlineResponse(
        answer.body,
        {
          ...retry,
          ...(view === null ? {} : { view: view as OutlineView }),
        },
        answer.status
      );
      if (answer.ok && (view === null || answer.body.view === view)) {
        expect(result.kind).toBe("loaded");
        if (result.kind !== "loaded") throw new Error(result.message);
        expect(result.read).toBe(answer.body);
        expect(result.read.nodes).toBe(answer.body.nodes);
        expect(result.read.tuples).toBe(answer.body.tuples);
        expect(result.nextCursor).toBe(answer.body.next_cursor ?? answer.body.cursor ?? null);
        const source = projectOutline([result.read]);
        expect([...source.nodes.keys()]).toEqual(result.read.nodes.map((node) => node.id));
        for (const node of result.read.nodes) expect(source.nodes.get(node.id)).toBe(node);
        expect(source.pages[0]).toBe(result.read);
      } else if (answer.ok) {
        expect(result.kind).toBe("failed");
        if (result.kind !== "failed") {
          throw new Error("A response missing its view echo was accepted.");
        }
        expect(result.code).toBe("OUTLINE_VIEW_MISMATCH");
        expect(result.status).toBe(200);
        expect(result.retryable).toBe(true);
        result.retry();
        expect(retry.calls()).toBe(1);
      } else {
        expect(result.kind).toBe("failed");
        if (result.kind !== "failed") throw new Error("A refused read was accepted.");
        const body = answer.body;
        expect(result.code).toBe(body.code);
        expect(result.message).toBe(body.error);
        expect(result.status).toBe(answer.status);
        expect(result.retryable).toBe(true);
        result.retry();
        expect(retry.calls()).toBe(1);
        if (answer.status === 413) expect(result.continuation).toBe(body.cursor);
      }
      expect(JSON.stringify(answer.body)).toBe(before);
    });
  }

  test("seed and store oracles keep full own/descendant identities and result payloads", () => {
    const seed = JSON.parse(
      readFileSync(join(FIXTURES, "oracles/ru2-client/seed-oracle.json"), "utf8")
    ) as {
      checks: string[];
      two_served_requirements: string[];
      results: { id: string }[];
    };
    const store = JSON.parse(
      readFileSync(join(FIXTURES, "oracles/ru2-client/store-oracle.json"), "utf8")
    ) as {
      blocks: { node_id: string }[];
    };
    const source = projectOutline([read(VERIFICATION)]);
    for (const id of [...seed.checks, ...seed.two_served_requirements]) {
      expect(source.nodes.has(id)).toBe(true);
      expect(store.blocks.some((block) => block.node_id === id)).toBe(true);
    }
    for (const id of seed.checks) {
      const results = required(source.resultsByTarget.get(id));
      expect(results).toHaveLength(1);
      expect(seed.results.some((result) => result.id === results[0]?.id)).toBe(true);
      expect(results[0]?.result).toBe(source.nodes.get(required(results[0]).id)?.result);
    }
  });
});

describe("UT-02 placement identity and returned-parent truth", () => {
  test("multi-serves checks retain one identity under both served requirements", () => {
    const page = read(VERIFICATION);
    const check = ownCheck(page);
    const source = projectOutline([page]);
    const placements = source.placements.filter((row) => row.nodeId === check.id);
    expect(placements.map((row) => row.parentId)).toEqual([
      "WIRE-1",
      "WIRE-1/spec#r1",
      "WIRE-1/spec#r2",
    ]);
    expect(new Set(placements.map((row) => row.placementKey)).size).toBe(3);
    expect(placements.every((row) => row.node === check && row.nodeId === check.id)).toBe(true);
    // Fold/focus are keyed by the stored identity, not by either placement.
    const folded = new Set([check.id]);
    expect(placements.every((row) => folded.has(row.nodeId))).toBe(true);
  });

  test("a coincident canonical parent and repeated serves tuple create one placement", () => {
    const page = read(VERIFICATION);
    const target = requirement(page, "#r1");
    const check = { ...ownCheck(page), parent: identity(target.id) };
    const source = projectOutline([
      domainPage([target, check], { tuples: [serves(check, target), serves(check, target)] }),
    ]);
    expect(source.placements.filter((row) => row.nodeId === check.id)).toHaveLength(1);
    expect(source.nodes.get(check.id)?.parent).toBe(check.parent);
  });

  test("plan tasks use the same serves placement rule without changing their stored parent", () => {
    const page = read(VERIFICATION);
    const targets = [requirement(page, "#r1"), requirement(page, "#r2")];
    const task = required(read(DEFAULT).nodes.find((node) => node.supertag === "plan_task"));
    const source = projectOutline([
      domainPage([...targets, task], { tuples: targets.map((target) => serves(task, target)) }),
    ]);
    expect(
      source.placements.filter((row) => row.nodeId === task.id).map((row) => row.parentId)
    ).toEqual([task.parent?.id ?? null, ...targets.map((target) => target.id)]);
    expect(source.nodes.get(task.id)).toBe(task);
  });

  test("a descendant serving check stands ONLY under the opened issue's served statements", () => {
    const page = read(VERIFICATION);
    const child = required(
      page.nodes.find((node) => node.supertag === "check" && node.issue === "WIRE-2")
    );
    const source = projectOutline([page]);
    const placements = source.placements.filter((row) => row.nodeId === child.id);
    expect(placements.map((row) => row.parentId)).toEqual(["WIRE-1/spec#r1", "WIRE-1/spec#r2"]);
    expect(placements.every((row) => row.node === child)).toBe(true);
    expect(
      source.childrenByParent.get("WIRE-2")?.some((row) => row.nodeId === child.id) ?? false
    ).toBe(false);
    expect(child.parent?.id).toBe("WIRE-2");
    expect(source.nodes.get("WIRE-1/verification-md#c1")).not.toBe(child);
  });

  test("controlled X stays under returned A even when its words and a part_of tuple name B", () => {
    const page = read(DEFAULT);
    const exchanges = page.nodes.filter((node) => node.kind === "message");
    const a = required(exchanges[0]);
    const b = required(exchanges[1]);
    const original = required(page.nodes.find((node) => node.supertag === "requirement"));
    const x = { ...original, parent: identity(a.id, a.kind), text: `These words name ${b.id}.` };
    const input = domainPage([a, b, x], {
      tuples: [{ kind: "part_of", from: identity(x.id), to: identity(b.id, b.kind) }],
    });
    for (const view of ["conversation", "graph"] as const) {
      const source = projectOutline([input], view);
      expect(
        source.placements.filter((row) => row.nodeId === x.id).map((row) => row.parentId)
      ).toEqual([a.id]);
      expect(source.nodes.get(x.id)).toBe(x);
    }
  });

  test("captured Y stays under the issue; naming an exchange gives it no Conversation placement", () => {
    const page = read(DEFAULT);
    const y = required(page.nodes.find((node) => node.id === "RUONE-1/spec#r1"));
    expect(y.parent?.id).toBe(page.issue);
    const exchange = required(page.nodes.find((node) => node.kind === "message"));
    const controlledY = { ...y, text: `A statement naming ${exchange.id}.` };
    const input = domainPage([exchange, controlledY], { issue: page.issue });
    expect(
      projectOutline([input], "graph")
        .placements.filter((row) => row.nodeId === y.id)
        .map((row) => row.parentId)
    ).toEqual([page.issue]);
    expect(
      projectOutline([input], "conversation").placements.some((row) => row.nodeId === y.id)
    ).toBe(false);
  });
});

describe("UT-02 scope guards and no-row data", () => {
  test("a missing view echo fails every named view with Retry, never a default fallback", () => {
    const page = read(DEFAULT);
    for (const view of [
      "conversation",
      "graph",
      "spec",
      "verification",
      "decisions",
      "plan",
    ] as const) {
      const retry = retryRecorder();
      const result = decodeOutlineResponse(page, { view, ...retry });
      expect(result.kind).toBe("failed");
      if (result.kind !== "failed") throw new Error("A default response satisfied a named view.");
      expect(result.code).toBe("OUTLINE_VIEW_MISMATCH");
      expect(result.retryable).toBe(true);
      result.retry();
      expect(retry.calls()).toBe(1);
    }
  });

  test("mismatched echoes and the captured unsupported Plan refusal never yield rows", () => {
    const wrong = decodeOutlineResponse(read(VERIFICATION), { view: "graph", ...retryRecorder() });
    expect(wrong).toMatchObject({ kind: "failed", retryable: true, code: "OUTLINE_VIEW_MISMATCH" });
    const refused = capture("answers/ru2-client/0053-plan-not-served.http");
    expect(
      decodeOutlineResponse(refused.body, { view: "plan", ...retryRecorder() }, refused.status)
    ).toMatchObject({ kind: "failed", retryable: true, code: "INVALID_QUERY" });
    expect("read" in wrong).toBe(false);
  });

  test("structural faults are failed reads rather than default-filled nodes", () => {
    const page = read(VERIFICATION);
    const invalid = [
      null,
      { ...page, tuples: null },
      { ...page, documents: [] },
      { ...page, nodes: [{ ...page.nodes[0], parent: "invented" }] },
      { ...page, nodes: [{ ...page.nodes[0], author: null }] },
      { ...page, nodes: [page.nodes[0], page.nodes[0]] },
    ];
    for (const body of invalid) {
      expect(decodeOutlineResponse(body, retryRecorder())).toMatchObject({
        kind: "failed",
        retryable: true,
      });
    }
  });

  test("only an explicit memo mark selects the memo surface, with its lenses kept off rows", () => {
    const page = read("answers/ru2-client/0026-default-0.http");
    const callout = required(page.nodes.find((node) => node.id === "WIRE-1/spec#not-memo"));
    const unmarked = required(page.nodes.find((node) => node.id === "WIRE-1/spec#memo"));
    const legacy = projectOutline([page], "graph");
    expect(legacy.memo).toBeUndefined();
    expect(legacy.placements.some((row) => row.nodeId === unmarked.id)).toBe(true);
    expect(legacy.placements.some((row) => row.nodeId === callout.id)).toBe(true);
    const memo = { ...unmarked, memo: true };
    const lenses = read("answers/ru2-client/0038-kind-lens-0.http");
    const lens = {
      ...required(lenses.nodes.find((node) => node.kind === "lens")),
      parent: identity(memo.id),
    };
    for (const view of [
      "conversation",
      "graph",
      "spec",
      "verification",
      "decisions",
      "plan",
    ] as const) {
      const source = projectOutline([domainPage([memo, callout, lens])], view);
      expect(source.memo).toBe(memo);
      expect(source.noRowNodes.get(memo.id)).toBe(memo);
      expect(source.noRowNodes.get(lens.id)).toBe(lens);
      expect(
        source.placements.some((row) => row.nodeId === memo.id || row.nodeId === lens.id)
      ).toBe(false);
    }
  });

  test("artifacts, anchored comments, results and restating blocks retain structured data", () => {
    const page = read(DEFAULT);
    const source = projectOutline([page]);
    const document = required(page.nodes.find((node) => node.kind === "artifact"));
    const anchored = required(page.tuples.find((tuple) => tuple.kind === "anchored_to"));
    expect(source.documents.get(document.id)).toBe(document);
    expect(source.noRowNodes.get(anchored.from.id)).toBe(source.nodes.get(anchored.from.id));
    expect(
      source.placements.some((row) => row.nodeId === anchored.from.id || row.nodeId === document.id)
    ).toBe(false);
    expect(source.documentNodes).toEqual(page.document_nodes);
    const verification = read(VERIFICATION);
    const result = {
      ...required(verification.nodes.find((node) => node.kind === "result")),
      kind: "check_result",
    };
    const results = projectOutline([domainPage([result])]);
    expect(results.noRowNodes.get(result.id)).toBe(result);
    expect(results.resultsByTarget.get(required(result.parent?.id))).toEqual([result]);
    const restating = projectOutline([read("answers/legacy-supplement/0018-restating-0.http")]);
    const restated = required(restating.nodes.get("WIRE-1/restating-md#restated"));
    expect(restating.noRowNodes.get(restated.id)).toBe(restated);
    expect(restating.placements.some((row) => row.nodeId === restated.id)).toBe(false);
  });
});

describe("UT-02 page/count arithmetic and read state", () => {
  test("children show 50 then 50 more with the exact loaded remainder, never wire remaining", () => {
    expect(CHILDREN_INITIAL_WINDOW).toBe(50);
    expect(nextChildrenWindow(123)).toEqual({ shown: 50, remaining: 73 });
    expect(nextChildrenWindow(123, 50)).toEqual({ shown: 100, remaining: 23 });
    expect(nextChildrenWindow(123, 100)).toEqual({ shown: 123, remaining: 0 });
    expect(nextChildrenWindow(0)).toEqual({ shown: 0, remaining: 0 });
    expect(nextChildrenWindow(51)).toEqual({ shown: 50, remaining: 1 });
  });

  test("comment windows contain 200 then the exact remainder", () => {
    expect(COMMENT_PAGE_SIZE).toBe(200);
    expect(nextCommentWindow(451)).toEqual({ shown: 200, remaining: 251 });
    expect(nextCommentWindow(451, 200)).toEqual({ shown: 400, remaining: 51 });
    expect(nextCommentWindow(451, 400)).toEqual({ shown: 451, remaining: 0 });
  });

  test("wire remaining is neither a filter nor parent count; loaded prefixes stay provisional", () => {
    const source = projectOutline([read(required(CHAIN[0]))]);
    expect(source.pages[0]?.remaining).toBe(6);
    expect(filterOutlineCount(source, "verification")).toBeUndefined();
    expect(loadedOutlineCount(source.nodes.size, source.nextCursor)).toEqual({
      value: 5,
      provisional: true,
      label: "more may follow",
    });
    const complete = projectOutline(CHAIN.map(read));
    expect(loadedOutlineCount(complete.nodes.size, complete.nextCursor)).toEqual({
      value: 11,
      provisional: false,
      label: undefined,
    });
    expect(loadedOutlineCount(11, null, "older-window")).toEqual({
      value: 11,
      provisional: true,
      label: "more may follow",
    });
    const check = ownCheck(read(VERIFICATION));
    // Four totals on a controlled domain input do not claim a captured counts wire form.
    const framed = projectOutline([
      domainPage([check], {
        counts: { spec: 19, verification: 7, decisions: 3, plan: null },
        cursor: "next",
      }),
    ]);
    expect(filterOutlineCount(framed, "verification")).toBe(7);
    expect(filterOutlineCount(framed, "spec")).toBe(19);
    expect(filterOutlineCount(framed, "decisions")).toBe(3);
    expect(filterOutlineCount(framed, "plan")).toBeUndefined();
    expect(loadedOutlineCount(framed.nodes.size, framed.nextCursor).provisional).toBe(true);
  });

  test("only the opened outline view gets one first/newest request and filters request their frame", () => {
    for (const view of ["dashboard", "threads", "documents"] as const) {
      expect(viewNeedsOutlineRead(view)).toBe(false);
      expect(openOutline("WIRE-1", view)).toBeUndefined();
    }
    for (const view of [
      "conversation",
      "graph",
      "spec",
      "verification",
      "decisions",
      "plan",
    ] as const) {
      expect(viewNeedsOutlineRead(view)).toBe(true);
      const state = required(openOutline("WIRE-1", view, 4));
      const request = required(state.request);
      expect(request).toMatchObject({
        view,
        cursor: null,
        commentsBefore: null,
        frame: view !== "conversation" && view !== "graph",
        version: 4,
      });
      expect(outlinePageKey(request)).toEqual([
        "issue",
        "WIRE-1",
        "tree",
        view,
        4,
        null,
        null,
        request.frame,
      ]);
      expect(requestOutlinePage(state, "press")).toBe(state);
    }
  });

  test("later pages require a press, consume repeated input once and preserve server page positions", () => {
    let state = receive(required(openOutline("WIRE-1", "verification")), read(required(CHAIN[0])));
    expect(state.request).toBeUndefined();
    const held = required(state.source).placements;
    const pending = requestOutlinePage(state, "press");
    expect(pending.source?.placements).toBe(held);
    expect(requestOutlinePage(pending, "press")).toBe(pending);
    expect(pending.request?.cursor).toBe(state.source?.nextCursor);
    expect(pending.request?.commentsBefore).toBeNull();
    state = receive(pending, read(required(CHAIN[1])));
    expect(state.source?.placements.slice(0, held.length)).toEqual([...held]);
    expect(state.request).toBeUndefined();
  });

  test("an initial failure stays unknown, not an empty outline, and Retry is the real action", () => {
    const initial = required(openOutline("WIRE-1", "verification"));
    let state = initial;
    const retry = () => {
      state = requestOutlinePage(state, "retry");
    };
    const failure = failedOutlineRead(
      { view: "verification", retry },
      new Error("Connection ended.")
    );
    state = receiveOutlinePage(state, required(state.request), failure);
    expect(state.source).toBeUndefined();
    expect(state.failure).toBe(failure);
    failure.retry();
    expect(state.request?.cursor).toBeNull();
    expect(state.pages).toEqual([]);
  });

  test("a later-page failure keeps every row, page and exact remainder; Retry adds no duplicate", () => {
    let state = receive(required(openOutline("WIRE-1", "verification")), read(required(CHAIN[0])));
    const source = state.source;
    const pages = state.pages;
    state = requestOutlinePage(state, "press");
    const failure = failedOutlineRead(
      {
        view: "verification",
        retry: () => {
          state = requestOutlinePage(state, "retry");
        },
      },
      new Error("Offline.")
    );
    state = receiveOutlinePage(state, required(state.request), failure);
    expect(state.source).toBe(source);
    expect(state.pages).toBe(pages);
    expect(state.pages[0]?.remaining).toBe(6);
    failure.retry();
    expect(state.request?.cursor).toBe(source?.nextCursor);
    state = receive(state, read(required(CHAIN[1])));
    const request = required(requestOutlinePage(state, "press").request);
    // The same reply cannot be applied twice after its outstanding request has settled.
    expect(receiveOutlinePage(state, request, loaded(read(required(CHAIN[1]))))).toBe(state);
    expect(new Set(state.source?.placements.map((row) => row.placementKey)).size).toBe(
      required(state.source).placements.length
    );
  });

  test("writes restart page one, hold old rows until extent and focus return, and reject stale answers", () => {
    let state = receive(required(openOutline("WIRE-1", "verification")), read(required(CHAIN[0])));
    state = receive(requestOutlinePage(state, "press"), read(required(CHAIN[1])));
    const oldSource = required(state.source);
    const focus = ownCheck(read(VERIFICATION)).id;
    const stale = requestOutlinePage(state, "press");
    state = invalidateOutline(stale, focus);
    expect(state.request).toMatchObject({
      cursor: null,
      commentsBefore: null,
      generation: 1,
      frame: true,
    });
    expect(state.source).toBe(oldSource);
    expect(state.focusedNodeId).toBe(focus);
    expect(
      receiveOutlinePage(state, required(stale.request), loaded(read(required(CHAIN[2]))))
    ).toBe(state);
    state = receive(state, read(required(CHAIN[0])));
    expect(state.source).toBe(oldSource);
    expect(state.rebuilding).toHaveLength(1);
    expect(state.request?.cursor).toBe(read(required(CHAIN[0])).cursor);
    state = receive(state, read(required(CHAIN[1])));
    expect(state.rebuilding).toBeUndefined();
    expect(state.source?.nodes.size).toBe(oldSource.nodes.size);
    expect(state.source?.placements.map((row) => row.placementKey)).toEqual(
      oldSource.placements.map((row) => row.placementKey)
    );
    expect(state.focusedNodeId).toBe(focus);
    expect(state.source?.nodes.has(focus)).toBe(true);
    expect(state.request).toBeUndefined();
  });

  test("named unloaded nodes keep walking, while held nodes require no new read", () => {
    for (const reason of ["address", "chip", "key", "write"] as const) {
      const target = required(read(required(CHAIN[2])).nodes.at(-1)).id;
      let state = receive(
        required(openOutline("WIRE-1", "verification")),
        read(required(CHAIN[0]))
      );
      state = requestOutlinePage(state, reason, target);
      state = receive(state, read(required(CHAIN[1])));
      expect(state.request).toBeDefined();
      state = receive(state, read(required(CHAIN[2])));
      expect(state.request).toBeUndefined();
      expect(state.source?.nodes.has(target)).toBe(true);
      expect(state.focusedNodeId).toBe(target);
      expect(requestOutlinePage(state, reason, target).request).toBeUndefined();
    }
  });

  test("a captured stale-cursor refusal restarts, while a 413 offers only its explicit continuation", () => {
    let state = receive(required(openOutline("WIRE-1", "verification")), read(required(CHAIN[0])));
    state = requestOutlinePage(state, "press");
    const stale = capture("answers/ru2-tree/0216-head.http");
    const failure = decodeOutlineResponse(
      stale.body,
      { view: "verification", ...retryRecorder() },
      stale.status
    );
    state = receiveOutlinePage(state, required(state.request), failure);
    expect(state.request?.cursor).toBeNull();
    expect(state.pages).toHaveLength(1);
    expect(state.source?.nodes.size).toBe(5);
    const oversized = capture("answers/ru2-tree/0750-head.http");
    const refused = decodeOutlineResponse(oversized.body, retryRecorder(), oversized.status);
    state = receiveOutlinePage(state, required(state.request), refused);
    expect(state.request).toBeUndefined();
    const continued = requestOutlinePage(state, "continuation");
    expect(continued.request?.cursor).toBe(oversized.body.cursor);
    expect(continued.source).toBe(state.source);
  });

  test("older comment controls share one window request and writes restore opened windows", () => {
    const first = read("answers/ru2-tree/0681-head.http");
    const older = read("answers/ru2-tree/0710-head.http");
    // Controlled completed windows isolate state arithmetic from the capture's cap-7 walk.
    const newestWindow = { ...first, cursor: null };
    const olderWindow = { ...older, cursor: null, comments_before: null };
    let state = receive(required(openOutline(first.issue, "conversation")), newestWindow);
    state = requestOutlinePage(state, "older-comments");
    expect(state.request?.commentsBefore).toBe(first.comments_before);
    expect(requestOutlinePage(state, "older-comments")).toBe(state);
    state = receive(state, olderWindow);
    state = invalidateOutline(state);
    expect(state.request?.commentsBefore).toBeNull();
    state = receive(state, newestWindow);
    expect(state.request?.commentsBefore).toBe(first.comments_before);
    state = receive(state, olderWindow);
    expect(state.pages).toHaveLength(2);
    expect(state.request).toBeUndefined();
  });
});

describe("UT-02 Task 29 real-server scopes, counts, memo and descendant captures", () => {
  const readScoped = (path: string, view: OutlineView): CanonicalTreeRead => {
    const answer = capture(path);
    const result = decodeOutlineResponse(answer.body, { view, ...retryRecorder() }, answer.status);
    if (result.kind !== "loaded") throw new Error(`${path}: ${result.message}`);
    return result.read;
  };

  test("W-01, W-02, W-05, W-10: v1/v2 Conversation and Graph scopes echo view, mark memo and keep non-memo callout in Graph", () => {
    const convV1 = readScoped("answers/task29-scopes/0082-head.http", "conversation");
    const convV2 = readScoped("answers/task29-scopes/0083-head.http", "conversation");
    const graphV1 = readScoped("answers/task29-scopes/0084-head.http", "graph");
    const graphV2 = readScoped("answers/task29-scopes/0085-head.http", "graph");
    expect(convV2).toEqual(convV1);
    expect(graphV2).toEqual(graphV1);
    expect(convV2.view).toBe("conversation");
    expect(graphV2.view).toBe("graph");

    const conv = projectOutline([convV2], "conversation");
    const graph = projectOutline([graphV2], "graph");
    expect(conv.memo?.id).toBe("NSCOPES-1/spec#memo");
    expect(conv.memo?.memo).toBe(true);
    expect(conv.noRowNodes.has("NSCOPES-1/spec#memo")).toBe(true);
    expect(conv.placements.some((row) => row.nodeId === "NSCOPES-1/spec#memo")).toBe(false);
    expect(conv.nodes.has("NSCOPES-1/spec#not-memo")).toBe(false);

    expect(graph.memo?.id).toBe("NSCOPES-1/spec#memo");
    expect(graph.memo?.memo).toBe(true);
    expect(graph.noRowNodes.has("NSCOPES-1/spec#memo")).toBe(true);
    expect(graph.placements.some((row) => row.nodeId === "NSCOPES-1/spec#memo")).toBe(false);
    expect(
      graph.placements
        .filter((row) => row.nodeId === "NSCOPES-1/spec#not-memo")
        .map((row) => row.parentId)
    ).toEqual(["NSCOPES-1"]);
    expect(graph.noRowNodes.has("NSCOPES-1/plan-md#role")).toBe(true);
  });

  test("W-03: child issue rows carry status and empty author across lifecycle states", () => {
    const cases = [
      ["answers/task29-scopes/0085-head.http", "triage"],
      ["answers/task29-scopes/0046-head.http", "in_progress"],
      ["answers/task29-scopes/0050-head.http", "done"],
    ] as const;
    for (const [path, status] of cases) {
      const source = projectOutline([readScoped(path, "graph")], "graph");
      const child = required(source.nodes.get("NSCOPES-2"));
      const grandchild = required(source.nodes.get("NSCOPES-4"));
      expect(child.status).toBe(status);
      expect(child.author).toEqual([]);
      expect(child.parent?.id).toBe("NSCOPES-1");
      expect(grandchild.status).toBe("triage");
      expect(grandchild.author).toEqual([]);
      expect(grandchild.parent?.id).toBe("NSCOPES-2");
    }
  });

  test("W-04, W-21: filter counts and frame=1 marked memo decode on scopes, comment windows and cold filters", () => {
    const convFirst = readScoped("answers/task29-scopes/0410-head.http", "conversation");
    const convOlder = readScoped("answers/task29-scopes/0411-head.http", "conversation");
    expect(convFirst.counts).toEqual({ spec: 4, verification: 4, decisions: 4 });
    expect(convFirst.comments_before).not.toBeNull();
    expect(convOlder.counts).toBeUndefined();
    const convMerged = projectOutline([convFirst, convOlder], "conversation");
    expect(filterOutlineCount(convMerged, "spec")).toBe(4);
    expect(filterOutlineCount(convMerged, "verification")).toBe(4);
    expect(filterOutlineCount(convMerged, "decisions")).toBe(4);
    expect(filterOutlineCount(convMerged, "plan")).toBeUndefined();

    const graphFirst = readScoped("answers/task29-scopes/0619-head.http", "graph");
    const graphOlder = readScoped("answers/task29-scopes/0620-head.http", "graph");
    expect(graphFirst.counts).toEqual({ spec: 1, verification: 0, decisions: 0 });
    expect(graphOlder.counts).toBeUndefined();

    const convPage1 = readScoped("answers/task29-scopes/0101-head.http", "conversation");
    const convPage2 = readScoped("answers/task29-scopes/0102-head.http", "conversation");
    expect(convPage1.counts).toEqual({ spec: 3, verification: 3, decisions: 6 });
    expect(convPage2.counts).toEqual({ spec: 3, verification: 3, decisions: 6 });

    const framedCases = [
      ["answers/task29-scopes/0651-head.http", "spec", "query"],
      ["answers/task29-scopes/0666-head.http", "spec", "query"],
      ["answers/task29-scopes/0655-head.http", "verification", "context"],
      ["answers/task29-scopes/0670-head.http", "verification", "context"],
      ["answers/task29-scopes/0661-head.http", "decisions", "context"],
      ["answers/task29-scopes/0676-head.http", "decisions", "context"],
    ] as const;
    for (const [path, view, memoRole] of framedCases) {
      const page = readScoped(path, view);
      const source = projectOutline([page], view);
      expect(filterOutlineCount(source, "spec")).toBe(3);
      expect(filterOutlineCount(source, "verification")).toBe(3);
      expect(filterOutlineCount(source, "decisions")).toBe(6);
      expect(filterOutlineCount(source, "plan")).toBeUndefined();
      expect(source.memo?.id).toBe("NSCOPES-1/spec#memo");
      expect(source.memo?.memo).toBe(true);
      expect(source.memo?.role).toBe(memoRole);
      expect(source.placements.some((row) => row.nodeId === "NSCOPES-1/spec#memo")).toBe(false);
    }

    const specPage1 = readScoped("answers/task29-scopes/0666-head.http", "spec");
    const specPage2 = readScoped("answers/task29-scopes/0667-head.http", "spec");
    expect(specPage2.counts).toEqual({ spec: 3, verification: 3, decisions: 6 });
    let state = receive(required(openOutline("NSCOPES-1", "spec")), specPage1);
    expect(state.source?.memo?.id).toBe("NSCOPES-1/spec#memo");
    expect(filterOutlineCount(required(state.source), "spec")).toBe(3);
    state = receive(requestOutlinePage(state, "press"), specPage2);
    expect(state.pages).toHaveLength(2);
    expect(filterOutlineCount(required(state.source), "decisions")).toBe(6);
  });

  test("W-06: descendant plan tasks share a block id safely and place under canonical and served parents", () => {
    const page = readScoped("answers/task29-scopes/0085-head.http", "graph");
    const source = projectOutline([page], "graph");
    const ownTask = required(source.nodes.get("NSCOPES-1/plan-md#same"));
    const childTask = required(source.nodes.get("NSCOPES-2/plan-md#same"));
    expect(ownTask.block_id).toBe("same");
    expect(childTask.block_id).toBe("same");
    expect(childTask.issue).toBe("NSCOPES-2");
    expect(ownTask).not.toBe(childTask);
    expect(
      source.placements.filter((row) => row.nodeId === ownTask.id).map((row) => row.parentId)
    ).toEqual(["NSCOPES-1"]);
    expect(
      source.placements.filter((row) => row.nodeId === childTask.id).map((row) => row.parentId)
    ).toEqual(["NSCOPES-2", "NSCOPES-1/spec#r1"]);
    expect(
      source.placements
        .filter((row) => row.nodeId === "NSCOPES-4/verification-md#deep")
        .map((row) => row.parentId)
    ).toEqual(["NSCOPES-1/spec#r1"]);
  });

  test("W-11: descendant result states keep retracted, older-word and grandchild-recorded payloads", () => {
    const page = readScoped("answers/task29-scopes/0077-head.http", "graph");
    const source = projectOutline([page], "graph");
    const results = required(source.resultsByTarget.get("NSCOPES-6/verification-md#cx"));
    expect(results).toHaveLength(3);
    const resultPayload = z.looseObject({
      issue_key: z.string(),
      check_issue_key: z.string(),
      verdict: z.string(),
      currency: z.string().optional(),
      check_words_moved: z.boolean().optional(),
      retracted: z.looseObject({ reason: z.string() }).optional(),
    });
    const parsed = results.map((node) => resultPayload.parse(node.result));
    expect(
      parsed.some(
        (item) =>
          item.issue_key === "NSCOPES-7" &&
          item.check_issue_key === "NSCOPES-6" &&
          item.verdict === "pass" &&
          item.check_words_moved === false
      )
    ).toBe(true);
    expect(
      parsed.some(
        (item) =>
          item.issue_key === "NSCOPES-6" &&
          item.verdict === "fail" &&
          item.currency === "older" &&
          item.check_words_moved === true &&
          item.retracted === undefined
      )
    ).toBe(true);
    expect(
      parsed.some(
        (item) =>
          item.issue_key === "NSCOPES-6" &&
          item.verdict === "pass" &&
          item.retracted?.reason === "Superseded pass."
      )
    ).toBe(true);
  });

  test("W-12: visible grandchild stands under root when intermediate issue is hidden", () => {
    const page = readScoped("answers/task29-scopes/0696-head.http", "graph");
    const source = projectOutline([page], "graph");
    expect(source.nodes.has("NSCOPES-2")).toBe(false);
    expect(
      source.placements.filter((row) => row.nodeId === "NSCOPES-4").map((row) => row.parentId)
    ).toEqual(["NSCOPES-1"]);
    expect(filterOutlineCount(source, "verification")).toBe(2);
  });

  test("W-05: QUERY_KEY_UNKNOWN, RU1 missing view echo and RU1 /api/v2 404 fail cleanly, and scopes oracle binds ids", () => {
    const unknownKey = capture("answers/task29-scopes/0086-head.http");
    const unknownDecoded = decodeOutlineResponse(
      unknownKey.body,
      { view: "graph", ...retryRecorder() },
      unknownKey.status
    );
    expect(unknownDecoded).toMatchObject({
      kind: "failed",
      status: 400,
      code: "QUERY_KEY_UNKNOWN",
      retryable: true,
      restart: false,
    });

    const ru1Graph = capture("answers/task29-scopes/0087-baseline.http");
    const ru1GraphDecoded = decodeOutlineResponse(
      ru1Graph.body,
      { view: "graph", ...retryRecorder() },
      ru1Graph.status
    );
    expect(ru1GraphDecoded).toMatchObject({
      kind: "failed",
      status: 200,
      code: "OUTLINE_VIEW_MISMATCH",
      retryable: true,
    });

    const ru1V2 = capture("answers/task29-scopes/0088-baseline.http");
    const ru1V2Decoded = decodeOutlineResponse(
      ru1V2.body,
      { view: "graph", ...retryRecorder() },
      ru1V2.status
    );
    expect(ru1V2Decoded).toMatchObject({
      kind: "failed",
      status: 404,
      code: "NO_ROUTE",
      retryable: true,
    });

    const oracle = z
      .object({
        Issue: z.string(),
        Child: z.string(),
        Grandchild: z.string(),
        Task: z.string(),
        ChildTask: z.string(),
        GrandchildCheck: z.string(),
      })
      .parse(
        JSON.parse(
          readFileSync(join(FIXTURES, "oracles/task29-scopes/scopes-source-oracle.json"), "utf8")
        )
      );
    const graph = projectOutline([readScoped("answers/task29-scopes/0085-head.http", "graph")]);
    for (const id of [
      oracle.Issue,
      oracle.Child,
      oracle.Grandchild,
      oracle.Task,
      oracle.ChildTask,
      oracle.GrandchildCheck,
    ]) {
      expect(graph.nodes.has(id)).toBe(true);
    }
  });
});
