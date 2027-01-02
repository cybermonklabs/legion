import { ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";

import { ApiError, api, isInvalidQuery } from "../../api/client";
import { sameRead } from "../../api/read-purpose";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { isRemoved } from "./assemble";
import type { ConversationNode, ConversationPage } from "./conversation-wire";
import { CURSOR_RESTARTS, StalePlaceError } from "./useConversationTree";

export const EARLIER_COMMENTS = "earlier-comments";
export const CHILD_ISSUES = "child-issues";

const POSTS: ReadonlySet<string> = new Set(["ask", "comment", "message"]);
const STATEMENTS: ReadonlySet<string> = new Set(["check", "requirement"]);

export interface GraphQuery {
  readonly branch?: string;
  readonly comments_before?: string;
  readonly cursor?: string;
  readonly kind?: "issue";
}

export interface GraphPage {
  readonly asked: GraphQuery;
  readonly place: string;
  readonly read: ConversationPage;
}

export interface GraphPages {
  readonly absent: string | null;
  readonly pageParams: readonly string[];
  readonly pages: readonly GraphPage[];
}

export interface GraphPlace {
  readonly asks: GraphQuery;
  readonly left: number | undefined;
}

export type ReadPage = (asked: GraphQuery) => Promise<ConversationPage>;

export function graphNodesOf(
  issueKey: string,
  pages: readonly GraphPage[]
): readonly ConversationNode[] {
  return pages.flatMap(({ read }) =>
    read.nodes.filter((node) => node.kind !== "issue" || node.id !== issueKey)
  );
}

function following(query: GraphQuery, cursor: string | null): GraphQuery | undefined {
  return cursor === null ? undefined : { ...query, cursor };
}

function nextInPlace({ asked, place, read }: GraphPage): GraphQuery | undefined {
  const next = following(asked, read.cursor);
  if (next !== undefined || place !== EARLIER_COMMENTS) return next;
  return read.comments_before === null ? undefined : { comments_before: read.comments_before };
}

function isStatement({ kind }: ConversationNode): boolean {
  return STATEMENTS.has(kind);
}

function isLivePost({ kind, state }: ConversationNode): boolean {
  return POSTS.has(kind) && !isRemoved(state);
}

function countedBy({ read }: GraphPage, node: ConversationNode): boolean {
  return isStatement(node) ? read.nodes.some(isStatement) : true;
}

function isOfAnEarlierWindow(
  issueKey: string,
  first: GraphPage | undefined,
  { kind, made_at: made }: ConversationNode
): boolean {
  if (kind !== "comment" || first === undefined || first.read.comments_before === null)
    return false;
  const oldest = first.read.nodes.find(
    (node) => node.kind === "comment" && node.parent?.id === issueKey
  )?.made_at;
  if (made === null || oldest == null || !isTimestamp(made) || !isTimestamp(oldest)) return true;
  return compareTimestamps(made, oldest) < 0;
}

export function placesLeft(
  issueKey: string,
  pages: readonly GraphPage[],
  drawnToo: readonly ConversationNode[] = []
): ReadonlyMap<string, GraphPlace> {
  const places = new Map<string, GraphPlace>();
  const nodes = new Map<string, ConversationNode>();
  const pageOf = new Map<string, GraphPage>();
  for (const page of pages) {
    for (const node of graphNodesOf(issueKey, [page])) {
      if (nodes.has(node.id)) continue;
      nodes.set(node.id, node);
      pageOf.set(node.id, page);
    }
  }
  const only = new Map(
    drawnToo.flatMap((node) =>
      !nodes.has(node.id) && (isStatement(node) || isLivePost(node))
        ? [[node.id, node] as const]
        : []
    )
  );
  const loaded = new Map<string, number>();
  for (const node of [...nodes.values(), ...only.values()]) {
    const parent = node.parent?.id ?? "";
    const page = pageOf.get(parent);
    if (page !== undefined && countedBy(page, node)) {
      loaded.set(parent, (loaded.get(parent) ?? 0) + 1);
    }
  }
  const leftUnder = (id: string): number | undefined => {
    const node = nodes.get(id);
    return node === undefined ? undefined : node.child_count - (loaded.get(id) ?? 0);
  };
  const leftAtRoot = (page: GraphPage): number | undefined => {
    const { remaining } = page.read;
    if (remaining == null) return undefined;
    const drawn = [...only.values()].filter(
      (node) =>
        (node.parent?.id ?? issueKey) === issueKey &&
        countedBy(page, node) &&
        !isOfAnEarlierWindow(issueKey, pages[0], node)
    );
    return remaining - drawn.length;
  };
  const set = (place: string, asks: GraphQuery | undefined, left: number | undefined) => {
    if (asks === undefined || (left !== undefined && left <= 0)) places.delete(place);
    else places.set(place, { asks, left });
  };
  for (const node of nodes.values()) {
    if (node.kind === "issue" || node.children_cursor === undefined) continue;
    set(node.id, { branch: node.id, cursor: node.children_cursor }, leftUnder(node.id));
  }
  pages.forEach((page, at) => {
    const { place, read } = page;
    if (at === 0 && read.comments_before !== null) {
      set(EARLIER_COMMENTS, { comments_before: read.comments_before }, undefined);
    }
    const left =
      place === EARLIER_COMMENTS
        ? undefined
        : place === issueKey
          ? leftAtRoot(page)
          : (leftUnder(place) ?? read.remaining ?? undefined);
    set(place, nextInPlace(page), left);
  });
  return places;
}

function nextToSearch(issueKey: string, target: string, pages: readonly GraphPage[]) {
  const places = placesLeft(issueKey, pages);
  if (ISSUE_KEY_PATTERN.test(target)) return places.has(CHILD_ISSUES) ? CHILD_ISSUES : undefined;
  if (places.has(issueKey)) return issueKey;
  return [...places.keys()].find((place) => place !== CHILD_ISSUES);
}

async function inGraph(target: string, read: ReadPage): Promise<boolean> {
  if (ISSUE_KEY_PATTERN.test(target)) return true;
  try {
    await read({ branch: target });
    return true;
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return false;
    throw error;
  }
}

interface GraphAsk {
  readonly issueKey: string;
  readonly kept: GraphPages | undefined;
  readonly presses: string[];
  readonly read: ReadPage;
  readonly target: string | null;
}

async function readOnce({ issueKey, kept, presses, read, target }: GraphAsk): Promise<GraphPages> {
  const pages = [...(kept?.pages ?? [])];
  const open = async (place: string): Promise<void> => {
    for (;;) {
      const asked = placesLeft(issueKey, pages).get(place)?.asks;
      if (asked === undefined) return;
      const page = { asked, place, read: await read(asked) };
      pages.push(page);
      if (place !== EARLIER_COMMENTS || page.read.cursor === null) return;
    }
  };
  if (kept === undefined) {
    const firsts: readonly (readonly [string, GraphQuery])[] = [
      [issueKey, {}],
      [CHILD_ISSUES, { kind: "issue" }],
    ];
    pages.push(
      ...(await Promise.all(
        firsts.map(async ([place, asked]) => ({ asked, place, read: await read(asked) }))
      ))
    );
  }
  for (let at = kept?.pageParams.length ?? 0; at < presses.length; at += 1) {
    await open(presses[at] ?? "");
  }
  const holds = () => graphNodesOf(issueKey, pages).some((node) => node.id === target);
  let absent: string | null = null;
  if (target !== null && !holds()) {
    if (await inGraph(target, read)) {
      for (
        let place = nextToSearch(issueKey, target, pages);
        place !== undefined && !holds();
        place = nextToSearch(issueKey, target, pages)
      ) {
        presses.push(place);
        await open(place);
      }
    }
    if (!holds()) absent = target;
  }
  return { absent, pageParams: [...presses], pages };
}

export async function readGraph(ask: GraphAsk): Promise<GraphPages> {
  const same = sameRead();
  const read: ReadPage = (asked) => same(() => ask.read(asked));
  let { kept } = ask;
  for (let restarts = 0; ; restarts += 1) {
    try {
      return await readOnce({ ...ask, kept, read });
    } catch (error) {
      if (!isInvalidQuery(error)) throw error;
      if (restarts >= CURSOR_RESTARTS) throw new StalePlaceError(error.status, error.body);
      kept = undefined;
    }
  }
}

export function readGraphPage(issueKey: string, signal: AbortSignal): ReadPage {
  return (asked) =>
    api.get(
      "/api/v2/issues/{key}/tree",
      { key: issueKey },
      { ...asked },
      { signal }
    ) as Promise<ConversationPage>;
}
