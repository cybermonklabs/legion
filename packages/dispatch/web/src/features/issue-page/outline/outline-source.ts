import { z } from "zod";

import type { FailedRead } from "../tree-read-state";

export const CHILDREN_INITIAL_WINDOW = 50;
export const COMMENT_PAGE_SIZE = 200;

export type OutlineView = "conversation" | "graph" | "spec" | "verification" | "decisions" | "plan";
export type OutlineHost = OutlineView | "dashboard" | "threads" | "documents";
export type FilterView = Extract<OutlineView, "spec" | "verification" | "decisions" | "plan">;

/** The checked fields the projection consumes. Unselected fields remain on the original object. */
export interface OutlineNode {
  readonly id: string;
  readonly kind: string;
  readonly supertag: string;
  readonly role: string;
  readonly parent: OutlineReference | null;
  readonly rank: string | number | null;
  readonly author: readonly Readonly<Record<string, unknown>>[];
  readonly state: string;
  readonly visibility: string;
  readonly made_at: string | null;
  readonly attributes: Readonly<Record<string, unknown>>;
  readonly text: string;
  readonly issue?: string;
  readonly memo?: boolean;
  readonly [field: string]: unknown;
}

export interface OutlineReference {
  readonly kind: string;
  readonly id: string;
  readonly [field: string]: unknown;
}

export interface OutlineTuple {
  readonly kind: string;
  readonly from: OutlineReference;
  readonly to: OutlineReference;
  readonly [field: string]: unknown;
}

/** The answer itself, not an invented row record. Legacy `cursor` is exposed as `nextCursor`
 * beside the answer, never renamed or written into it. */
export interface CanonicalTreeRead {
  readonly issue: string;
  readonly converted: boolean;
  readonly view?: OutlineView;
  readonly documents: Readonly<Record<string, string | null>>;
  readonly nodes: readonly OutlineNode[];
  readonly document_nodes: readonly Readonly<Record<string, unknown>>[];
  readonly tuples: readonly OutlineTuple[];
  readonly cursor?: string | null;
  readonly next_cursor?: string | null;
  readonly remaining: number | null;
  readonly comments_before: string | null;
  readonly counts?: Readonly<Partial<Record<FilterView, number | null>>>;
  readonly [field: string]: unknown;
}

export interface OutlineReadContext {
  readonly view?: OutlineView;
  readonly issue?: string;
  readonly retry: () => void;
  readonly failure?: number;
}

export interface OutlineReadFailure extends FailedRead {
  readonly kind: "failed";
  readonly retryable: true;
  readonly code: string;
  readonly status: number | undefined;
  readonly continuation: string | undefined;
  readonly restart: boolean;
  readonly cause: unknown;
}

export type OutlineReadResult =
  | {
      readonly kind: "loaded";
      readonly read: CanonicalTreeRead;
      readonly nextCursor: string | null;
    }
  | OutlineReadFailure;

const FILTER_VIEWS: readonly FilterView[] = ["spec", "verification", "decisions", "plan"];
const NO_ROW_KINDS: Readonly<Record<string, true>> = {
  artifact: true,
  document: true,
  "document version": true,
  memo: true,
  check_result: true,
  plan_role: true,
  ask_block: true,
  comment_block: true,
  message_block: true,
  interaction: true,
  lens_kind: true,
  person: true,
  role: true,
  session: true,
  component: true,
  page: true,
  supertag: true,
  attribute: true,
  delivery_attempt: true,
};

const referenceSchema = z.looseObject({ kind: z.string(), id: z.string() });
const nodeSchema = z.looseObject({
  id: z.string(),
  kind: z.string(),
  supertag: z.string(),
  role: z.string(),
  parent: referenceSchema.nullable(),
  rank: z.union([z.string(), z.number(), z.null()]),
  author: z.array(z.looseObject({ kind: z.string(), id: z.string() })),
  state: z.string(),
  visibility: z.string(),
  made_at: z.string().nullable(),
  attributes: z.record(z.string(), z.unknown()),
  text: z.string(),
  issue: z.string().optional(),
  memo: z.boolean().optional(),
});
const totalSchema = z.number().int().nonnegative().nullable().optional();
const treeSchema: z.ZodType<CanonicalTreeRead> = z
  .looseObject({
    issue: z.string(),
    converted: z.boolean(),
    view: z.enum(["conversation", "graph", "spec", "verification", "decisions", "plan"]).optional(),
    documents: z.record(z.string(), z.string().nullable()),
    nodes: z.array(nodeSchema),
    document_nodes: z.array(
      z.looseObject({
        artifact_id: z.string(),
        slug: z.string(),
        block_count: z.number().int().nonnegative(),
      })
    ),
    tuples: z.array(
      z.looseObject({ kind: z.string(), from: referenceSchema, to: referenceSchema })
    ),
    cursor: z.string().nullable().optional(),
    next_cursor: z.string().nullable().optional(),
    remaining: z.number().int().nonnegative().nullable(),
    comments_before: z.string().nullable(),
    counts: z
      .strictObject({
        spec: totalSchema,
        verification: totalSchema,
        decisions: totalSchema,
        plan: totalSchema,
      })
      .optional(),
  })
  .refine(
    (value) =>
      (value.cursor !== undefined || value.next_cursor !== undefined) &&
      (value.cursor === undefined ||
        value.next_cursor === undefined ||
        value.cursor === value.next_cursor) &&
      new Set(value.nodes.map((item) => item.id)).size === value.nodes.length
  );

const failureSchema = z.looseObject({
  code: z.string().optional(),
  error: z.string().optional(),
  status: z.number().optional(),
  cursor: z.string().optional(),
});

/** A failed canonical read uses the same Retry line as the existing outline, including when
 * already-held data makes TanStack's generic initial-failure predicate false. */
export function failedOutlineRead(
  context: OutlineReadContext,
  cause: unknown,
  status?: number,
  code = "OUTLINE_READ_FAILED"
): OutlineReadFailure {
  const failure = failureSchema.safeParse(cause);
  const detail = failure.success ? failure.data : undefined;
  const failureCode = typeof detail?.code === "string" ? detail.code : code;
  const message =
    typeof detail?.error === "string"
      ? detail.error
      : cause instanceof Error
        ? cause.message
        : "Could not load the outline.";
  const httpStatus = status ?? (typeof detail?.status === "number" ? detail.status : undefined);
  const continuation =
    httpStatus === 413 &&
    (failureCode === "TREE_NODE_TOO_LARGE" || failureCode === "TREE_NODE_CONTEXT_TOO_LARGE") &&
    typeof detail?.cursor === "string"
      ? detail.cursor
      : undefined;
  return {
    kind: "failed",
    retryable: true,
    code: failureCode,
    status: httpStatus,
    cause,
    continuation,
    restart: httpStatus === 400 && failureCode === "INVALID_QUERY" && /cursor/i.test(message),
    bringsQuestions: context.view === "conversation" || context.view === "decisions",
    failure: context.failure ?? 1,
    key: `outline:${context.issue ?? ""}:${context.view ?? "legacy"}`,
    message,
    placesRows: true,
    retry: context.retry,
    retrying: false,
    speaks: true,
  };
}

/** Checks the requested echo before accepting any row. No retry changes the requested scope.
 * Objects and all their server-owned members are retained by reference. */
export function decodeOutlineResponse(
  body: unknown,
  context: OutlineReadContext,
  status = 200
): OutlineReadResult {
  if (status < 200 || status >= 300) return failedOutlineRead(context, body, status);
  if (
    context.view !== undefined &&
    (body === null || typeof body !== "object" || !("view" in body) || body.view !== context.view)
  ) {
    return failedOutlineRead(
      context,
      {
        code: "OUTLINE_VIEW_MISMATCH",
        error: `Could not load ${context.view}: the response did not echo that view.`,
      },
      status
    );
  }
  const decoded = treeSchema.safeParse(body);
  if (!decoded.success || (context.issue !== undefined && decoded.data.issue !== context.issue)) {
    return failedOutlineRead(
      context,
      {
        code: "OUTLINE_RESPONSE_INVALID",
        error: "Could not read the outline response.",
      },
      status
    );
  }
  // Validation succeeded; return the original objects rather than Zod's projected copies.
  const read = body as CanonicalTreeRead;
  return { kind: "loaded", read, nextCursor: read.next_cursor ?? read.cursor ?? null };
}

export interface OutlinePlacement {
  readonly placementKey: string;
  /** Fold and focus keys use nodeId, never placementKey or a document-local block id. */
  readonly nodeId: string;
  readonly parentId: string | null;
  readonly node: OutlineNode;
}

export interface OutlineSource {
  readonly pages: readonly CanonicalTreeRead[];
  readonly nodes: ReadonlyMap<string, OutlineNode>;
  readonly placements: readonly OutlinePlacement[];
  readonly childrenByParent: ReadonlyMap<string | null, readonly OutlinePlacement[]>;
  readonly memo: OutlineNode | undefined;
  readonly noRowNodes: ReadonlyMap<string, OutlineNode>;
  /** Each decision that restates a person's answer (R19.3), by its id, to the answered ask its
   *  `from_ask` names: an address of the decision lands on that ask, whose row names it. */
  readonly restated: ReadonlyMap<string, string>;
  readonly resultsByTarget: ReadonlyMap<string, readonly OutlineNode[]>;
  readonly documents: ReadonlyMap<string, OutlineNode>;
  readonly documentNodes: readonly Readonly<Record<string, unknown>>[];
  readonly tuples: readonly OutlineTuple[];
  readonly counts: CanonicalTreeRead["counts"];
  readonly nextCursor: string | null;
  readonly nextCommentsBefore: string | null;
}

function addToMap<K, V>(map: Map<K, V[]>, key: K, value: V): void {
  const values = map.get(key);
  if (values === undefined) map.set(key, [value]);
  else values.push(value);
}

/** Projects only the two serves exceptions. Neither text nor a part_of tuple can replace a
 * returned parent. Pages stay available whole for adapters that consume non-row data. */
export function projectOutline(
  pages: readonly CanonicalTreeRead[],
  view?: OutlineView
): OutlineSource {
  const nodes = new Map<string, OutlineNode>();
  const tuples: OutlineTuple[] = [];
  const tupleKeys = new Set<string>();
  const documentNodes = new Map<string, Readonly<Record<string, unknown>>>();
  for (const page of pages) {
    for (const item of page.nodes) {
      const previous = nodes.get(item.id);
      // Later context must not demote a node already selected by this walk.
      if (previous === undefined || item.role !== "context") nodes.set(item.id, item);
    }
    for (const tuple of page.tuples) {
      const key = JSON.stringify([
        tuple.kind,
        tuple.from.kind,
        tuple.from.id,
        tuple.to.kind,
        tuple.to.id,
      ]);
      if (!tupleKeys.has(key)) {
        tupleKeys.add(key);
        tuples.push(tuple);
      }
    }
    for (const document of page.document_nodes) {
      documentNodes.set(String(document.artifact_id), document);
    }
  }
  const issue = pages[0]?.issue;
  const serves = new Map<string, string[]>();
  const shaped = new Map<string, string[]>();
  const fromAsk = new Map<string, string>();
  const noRowNodes = new Map<string, OutlineNode>();
  const restated = new Map<string, string>();
  const resultsByTarget = new Map<string, OutlineNode[]>();
  const documents = new Map<string, OutlineNode>();
  let memo: OutlineNode | undefined;
  for (const tuple of tuples) {
    if (tuple.kind === "serves") addToMap(serves, tuple.from.id, tuple.to.id);
    if (tuple.kind === "shaped") addToMap(shaped, tuple.from.id, tuple.to.id);
    if (tuple.kind === "from_ask") fromAsk.set(tuple.from.id, tuple.to.id);
    if (tuple.kind === "anchored_to") {
      const anchored = nodes.get(tuple.from.id);
      if (anchored?.kind === "comment") noRowNodes.set(anchored.id, anchored);
    }
  }
  const nodesByParent = new Map<string, OutlineNode[]>();
  for (const item of nodes.values()) {
    const kind = item.kind === "block" ? item.supertag : item.kind;
    if (item.parent !== null) addToMap(nodesByParent, item.parent.id, item);
    if (item.memo === true) memo = item;
    const askId = fromAsk.get(item.id);
    const ask = askId === undefined ? undefined : nodes.get(askId);
    const restates =
      kind === "decision" &&
      ask !== undefined &&
      ask.ask !== null &&
      typeof ask.ask === "object" &&
      "answer_state" in ask.ask &&
      ask.ask.answer_state === "answered" &&
      (shaped.get(item.id) ?? []).every((id) => (shaped.get(ask.id) ?? []).includes(id));
    if (restates) restated.set(item.id, ask.id);
    if (Object.hasOwn(NO_ROW_KINDS, kind) || item.memo === true || item.id === issue || restates) {
      noRowNodes.set(item.id, item);
    }
    if (item.kind === "artifact" || item.kind === "document") documents.set(item.id, item);
    if ((kind === "result" || kind === "check_result") && item.parent !== null) {
      addToMap(resultsByTarget, item.parent.id, item);
    }
  }
  // Lenses and replies on a memo or a margin thread belong to that surface, not the outline.
  const surfaceNodes = new Set(
    [...noRowNodes.values()]
      .filter((item) => item.memo === true || item.kind === "memo" || item.kind === "comment")
      .map((item) => item.id)
  );
  // Set iteration includes descendants added during the walk, including out-of-order pages.
  for (const id of surfaceNodes) {
    for (const child of nodesByParent.get(id) ?? []) {
      surfaceNodes.add(child.id);
      noRowNodes.set(child.id, child);
    }
  }
  const placements: OutlinePlacement[] = [];
  const childrenByParent = new Map<string | null, OutlinePlacement[]>();
  for (const item of nodes.values()) {
    if (noRowNodes.has(item.id)) continue;
    const kind = item.kind === "block" ? item.supertag : item.kind;
    if (
      view === "conversation" &&
      (kind === "result" ||
        (item.kind === "block" &&
          item.parent?.id === issue &&
          !["check", "plan_task"].includes(kind)))
    )
      continue;
    let parents: (string | null)[] = [item.parent?.id ?? null];
    if (kind === "check" || kind === "plan_task") {
      const served = (serves.get(item.id) ?? []).filter((id) => {
        const target = nodes.get(id);
        return target?.supertag === "requirement" || target?.supertag === "criterion";
      });
      const ownStatements = served.filter((id) => {
        const target = nodes.get(id);
        return target?.issue === undefined || target.issue === issue;
      });
      parents =
        kind === "check" &&
        item.issue !== undefined &&
        item.issue !== issue &&
        ownStatements.length > 0
          ? ownStatements
          : [...parents, ...served];
    }
    for (const parentId of new Set(parents)) {
      const placement = {
        placementKey: JSON.stringify([parentId, item.id]),
        nodeId: item.id,
        parentId,
        node: item,
      };
      placements.push(placement);
      addToMap(childrenByParent, parentId, placement);
    }
  }
  const last = pages.at(-1);
  return {
    pages,
    nodes,
    placements,
    childrenByParent,
    memo,
    noRowNodes,
    restated,
    resultsByTarget,
    documents,
    documentNodes: [...documentNodes.values()],
    tuples,
    counts: pages.find((page) => page.counts !== undefined)?.counts,
    nextCursor: last?.next_cursor ?? last?.cursor ?? null,
    nextCommentsBefore: last?.comments_before ?? null,
  };
}

export interface OutlineCount {
  readonly value: number;
  readonly provisional: boolean;
  readonly label: "more may follow" | undefined;
}

/** A loaded prefix is not a filter total. `remaining` is deliberately not an input. */
export function loadedOutlineCount(
  value: number,
  nextCursor: string | null,
  nextCommentsBefore: string | null = null
): OutlineCount {
  const provisional = nextCursor !== null || nextCommentsBefore !== null;
  return { value, provisional, label: provisional ? "more may follow" : undefined };
}

export function filterOutlineCount(source: OutlineSource, view: FilterView): number | undefined {
  return source.counts?.[view] ?? undefined;
}

export function nextChildrenWindow(loaded: number, shown = 0) {
  const visible = Math.min(
    loaded,
    shown === 0 ? CHILDREN_INITIAL_WINDOW : shown + CHILDREN_INITIAL_WINDOW
  );
  return { shown: visible, remaining: Math.max(0, loaded - visible) };
}

export function nextCommentWindow(loaded: number, shown = 0) {
  const visible = Math.min(loaded, shown + COMMENT_PAGE_SIZE);
  return { shown: visible, remaining: Math.max(0, loaded - visible) };
}

export function viewNeedsOutlineRead(view: OutlineHost): view is OutlineView {
  return view !== "dashboard" && view !== "threads" && view !== "documents";
}

export interface OutlinePageRequest {
  readonly issue: string;
  readonly view: OutlineView;
  readonly cursor: string | null;
  /** null selects the newest comment window in the same canonical read. */
  readonly commentsBefore: string | null;
  readonly frame: boolean;
  readonly version: number | undefined;
  readonly generation: number;
}

/** Literal arrays give the eventual shared client and every consumer one cache identity. */
export function outlinePageKey(request: OutlinePageRequest) {
  return [
    "issue",
    request.issue,
    "tree",
    request.view,
    request.version ?? null,
    request.commentsBefore,
    request.cursor,
    request.frame,
  ] as const;
}

interface RestoreExtent {
  readonly loadedNodes: number;
  readonly commentWindows: number;
  readonly focusedNodeId: string | undefined;
}

export interface OutlineReadState {
  readonly issue: string;
  readonly view: OutlineView;
  readonly version: number | undefined;
  readonly generation: number;
  readonly pages: readonly CanonicalTreeRead[];
  readonly source: OutlineSource | undefined;
  readonly focusedNodeId: string | undefined;
  readonly request: OutlinePageRequest | undefined;
  readonly commentsBefore: string | null;
  readonly seekingNodeId: string | undefined;
  readonly failure: OutlineReadFailure | undefined;
  readonly failedRequest: OutlinePageRequest | undefined;
  /** Rebuilt pages stay separate until they restore the held extent and focus. */
  readonly rebuilding: readonly CanonicalTreeRead[] | undefined;
  readonly restore: RestoreExtent | undefined;
}

function pageRequest(
  state: Pick<OutlineReadState, "issue" | "view" | "version" | "generation">,
  cursor: string | null,
  commentsBefore: string | null
): OutlinePageRequest {
  return {
    issue: state.issue,
    view: state.view,
    version: state.version,
    generation: state.generation,
    cursor,
    commentsBefore,
    frame: cursor === null && FILTER_VIEWS.includes(state.view as FilterView),
  };
}

/** One first-page request also selects the newest comment window. No separate decisions,
 * Contents or per-node read is scheduled. Hosts without an outline have no state or request. */
export function openOutline(
  issue: string,
  view: OutlineHost,
  version?: number
): OutlineReadState | undefined {
  if (!viewNeedsOutlineRead(view)) return undefined;
  const state = {
    issue,
    view,
    version,
    generation: 0,
    pages: [],
    source: undefined,
    focusedNodeId: undefined,
    failure: undefined,
    failedRequest: undefined,
    rebuilding: undefined,
    restore: undefined,
    commentsBefore: null,
    seekingNodeId: undefined,
  };
  return { ...state, request: pageRequest(state, null, null) };
}

export type OutlinePageReason =
  | "press"
  | "address"
  | "chip"
  | "key"
  | "write"
  | "older-comments"
  | "retry"
  | "continuation";

/** An outstanding request consumes repeated input. Later reads require a reader event or a
 * named unloaded node, rather than an effect that eagerly drains the server's walk. */
export function requestOutlinePage(
  state: OutlineReadState,
  reason: OutlinePageReason,
  focusedNodeId = state.focusedNodeId
): OutlineReadState {
  if (state.request !== undefined) return state;
  const seeking = ["address", "chip", "key", "write"].includes(reason);
  if (seeking && focusedNodeId !== undefined && state.source?.nodes.has(focusedNodeId)) {
    return { ...state, focusedNodeId };
  }
  const last = (state.rebuilding ?? state.pages).at(-1);
  let cursor = last?.next_cursor ?? last?.cursor ?? null;
  let commentsBefore = state.commentsBefore;
  if (reason === "retry" && state.failure?.restart) return invalidateOutline(state, focusedNodeId);
  if (reason === "retry" && state.failedRequest !== undefined) {
    cursor = state.failedRequest.cursor;
    commentsBefore = state.failedRequest.commentsBefore;
  } else if (reason === "continuation") {
    if (state.failure?.continuation === undefined) return state;
    cursor = state.failure.continuation;
  } else if (reason === "older-comments" || (seeking && cursor === null)) {
    if (cursor !== null || last?.comments_before === null || last === undefined) return state;
    commentsBefore = last.comments_before;
  } else if (last !== undefined && cursor === null && reason !== "retry") return state;
  return {
    ...state,
    focusedNodeId,
    commentsBefore,
    seekingNodeId: seeking ? focusedNodeId : state.seekingNodeId,
    failure: undefined,
    failedRequest: undefined,
    request: pageRequest(state, cursor, commentsBefore),
  };
}

/** A write discards revision-bound cursors, not drawn rows. Old in-flight answers cannot enter
 * the new generation, and the focused node keeps the same stored identity. */
export function invalidateOutline(
  state: OutlineReadState,
  focusedNodeId = state.focusedNodeId
): OutlineReadState {
  const restore = state.restore ?? {
    loadedNodes: state.source?.nodes.size ?? 0,
    commentWindows: Math.max(
      1,
      state.pages.filter(
        (_, index) =>
          index === 0 ||
          (state.pages[index - 1]?.next_cursor ?? state.pages[index - 1]?.cursor ?? null) === null
      ).length
    ),
    focusedNodeId,
  };
  const next = {
    ...state,
    generation: state.generation + 1,
    focusedNodeId,
    commentsBefore: null,
    seekingNodeId: undefined,
    failedRequest: undefined,
    rebuilding: [],
    restore: { ...restore, focusedNodeId },
    failure: undefined,
  };
  return { ...next, request: pageRequest(next, null, null) };
}

/** Accepts only the outstanding request. A failure retains every page and row; a stale cursor
 * starts at page one, while a 413 keeps its explicit continuation available to a press. */
export function receiveOutlinePage(
  state: OutlineReadState,
  request: OutlinePageRequest,
  result: OutlineReadResult
): OutlineReadState {
  if (request !== state.request) return state;
  const idle = {
    ...state,
    request: undefined,
    failedRequest: undefined,
    commentsBefore: request.commentsBefore,
  };
  if (result.kind === "failed") {
    if (result.restart) return { ...invalidateOutline(idle), failure: result };
    return { ...idle, failure: result, failedRequest: request };
  }
  const pages = [...(state.rebuilding ?? state.pages), result.read];
  const source = projectOutline(pages, state.view);
  if (state.restore !== undefined) {
    const windows = pages.filter(
      (_page, index) =>
        index === 0 || (pages[index - 1]?.next_cursor ?? pages[index - 1]?.cursor ?? null) === null
    ).length;
    const needsExtent = source.nodes.size < state.restore.loadedNodes;
    const needsFocus =
      state.restore.focusedNodeId !== undefined && !source.nodes.has(state.restore.focusedNodeId);
    const needsWindows = windows < state.restore.commentWindows;
    const cursor = source.nextCursor;
    if (cursor !== null && (needsExtent || needsFocus || needsWindows)) {
      return {
        ...idle,
        rebuilding: pages,
        failure: undefined,
        request: pageRequest(state, cursor, request.commentsBefore),
      };
    }
    if (
      cursor === null &&
      source.nextCommentsBefore !== null &&
      (needsExtent || needsWindows || needsFocus)
    ) {
      return {
        ...idle,
        rebuilding: pages,
        failure: undefined,
        request: pageRequest(state, null, source.nextCommentsBefore),
      };
    }
  }
  const seekingNodeId =
    state.seekingNodeId !== undefined && !source.nodes.has(state.seekingNodeId)
      ? state.seekingNodeId
      : undefined;
  const next = {
    ...idle,
    pages,
    source,
    seekingNodeId,
    failure: undefined,
    rebuilding: undefined,
    restore: undefined,
  };
  if (seekingNodeId !== undefined) {
    if (source.nextCursor !== null) {
      return { ...next, request: pageRequest(state, source.nextCursor, request.commentsBefore) };
    }
    if (source.nextCommentsBefore !== null) {
      return { ...next, request: pageRequest(state, null, source.nextCommentsBefore) };
    }
  }
  return next;
}
