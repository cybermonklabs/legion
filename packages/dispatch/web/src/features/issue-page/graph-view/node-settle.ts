import { useCallback, useRef, useState } from "react";

import {
  ApiError,
  api,
  busyRetryAfterMs,
  type WriteBounds,
  type WriteRequest,
  writeRequest,
} from "../../../api/client";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import type { OutlineNode } from "../outline/outline-source";

/** The page's words for the settle of a proposed node (R18.10, R18.11). */
export const SETTLE_WORDS = Object.freeze({
  /** The act a focused proposed row has, which `f` presses. */
  act: "Settle",
  /** What the row reads while the write is out. */
  settling: "Settling…",
});

/** What a refused settle says: one sentence each (R18.13). */
export type SettleRefusalKind = "not_permitted" | "not_proposed" | "gone" | "failed";

export const SETTLE_REFUSAL_SENTENCES: Readonly<Record<SettleRefusalKind, string>> = Object.freeze({
  failed: "Could not settle this.",
  gone: "This is no longer here.",
  not_permitted: "You may not settle this.",
  not_proposed: "This is no longer proposed.",
});

/**
 * The settle route's own refusal codes (the server's `node_state.go`), each to the sentence the
 * row says:
 *
 * - `SETTLE_NOT_PERMITTED` (403): the caller is neither a person nor the proposal's author.
 * - `NODE_NOT_PROPOSED` (409): the node is at another state, settled by someone else among them.
 * - `NODE_GONE` (409): the store holds the node gone.
 * - `ASK_HOLDS_STATE` (409): the address names a document's ask block, whose state its ask node
 *   holds. Graph draws no row for such a block and settles the ask node, so the page never sends
 *   this write; an answer that carries the code says the write did not settle.
 *
 * A 404 says the node is not here for this reader, whatever its code, and every other answer -
 * a server failure, a stopped send - says the write did not settle.
 */
export const SETTLE_REFUSAL_CODES: Readonly<Record<string, SettleRefusalKind>> = Object.freeze({
  ASK_HOLDS_STATE: "failed",
  NODE_GONE: "gone",
  NODE_NOT_PROPOSED: "not_proposed",
  SETTLE_NOT_PERMITTED: "not_permitted",
});

export interface SettleRefusal {
  readonly kind: SettleRefusalKind;
  /** The code the answer carried, where it carried one. */
  readonly code: string | undefined;
  readonly status: number | undefined;
  readonly sentence: string;
}

/** The refusal a failed settle is, read off the answer's own status and code. */
export function settleRefusal(error: unknown): SettleRefusal {
  const held = typeof error === "object" && error !== null ? error : {};
  const rawCode: unknown = Reflect.get(held, "code");
  const rawStatus: unknown = Reflect.get(held, "status");
  const code = typeof rawCode === "string" ? rawCode : undefined;
  const status = typeof rawStatus === "number" ? rawStatus : undefined;
  const kind: SettleRefusalKind =
    code !== undefined && Object.hasOwn(SETTLE_REFUSAL_CODES, code)
      ? (SETTLE_REFUSAL_CODES[code] ?? "failed")
      : status === 404
        ? "gone"
        : "failed";
  return { code, kind, sentence: SETTLE_REFUSAL_SENTENCES[kind], status };
}

/**
 * A node's store address, which the settle route takes as one path segment: a block's own node
 * id, which names its owner before its `#` (`CORE-1/spec#r1`, `lens/<uuid>#<block id>`), and
 * `<kind>/<id>` for every other node (`ask/<uuid>`, `lens/<uuid>`, `constraint/<uuid>`).
 */
export function nodeStoreAddress(node: Pick<OutlineNode, "id" | "kind">): string {
  return node.id.includes("#") ? node.id : `${node.kind}/${node.id}`;
}

/** The settle write as it goes out: its method and its path, with no body. */
export type SettleRequest = WriteRequest<unknown>;

/** `POST /api/v1/issues/{key}/nodes/{id}/settle` for the node `address` names, the address
 *  percent-encoded whole as its one path segment. */
export function settleRequest(issueKey: string, address: string): SettleRequest {
  return writeRequest("post", "/api/v1/issues/{key}/nodes/{id}/settle", {
    id: address,
    key: issueKey,
  });
}

/** What sends a settle: the page's one write path, or a stand-in a test hands. */
export type SettleTransport = (request: SettleRequest, bounds: WriteBounds) => Promise<unknown>;

const sendSettle: SettleTransport = (request, bounds) => api.send(request, bounds);

/** A server failure the settle was answered with. The write store makes a write again after a
 *  5xx, which it reads as no verdict; a settle's refusal is one sentence for any answer that is
 *  none of the route's own (R18.13), so this ends the write at once, as an error that is no
 *  answer of Dispatch's does, and the row says the write did not settle. */
export class SettleFailedError extends Error {
  readonly code: string | undefined;
  readonly status: number;

  constructor(answer: ApiError) {
    super(answer.message);
    this.name = "SettleFailedError";
    this.code = answer.code;
    this.status = answer.status;
  }
}

/** The one write that settles a proposed node, under the bounds the write store gives it. A 5xx
 *  answer that names no wait rejects with `SettleFailedError`; an answer that asks the page to
 *  come back (`busyRetryAfterMs`) and every other refusal reject as they are. */
export async function settleNode(
  issueKey: string,
  address: string,
  bounds: WriteBounds,
  transport: SettleTransport = sendSettle
): Promise<unknown> {
  try {
    return await transport(settleRequest(issueKey, address), bounds);
  } catch (error) {
    if (error instanceof ApiError && error.status >= 500 && busyRetryAfterMs(error) === undefined) {
      throw new SettleFailedError(error);
    }
    throw error;
  }
}

/** Where one node's settle stands; a node with none is idle. `settled` holds from the write's
 *  answer until the read answers the node at another state: its mark comes from the read alone. */
export type NodeSettle =
  | { readonly phase: "settling" }
  | { readonly phase: "settled" }
  | { readonly phase: "refused"; readonly refusal: SettleRefusal };

export type SettlePhase = "idle" | NodeSettle["phase"];
export type SettleStates = ReadonlyMap<string, NodeSettle>;

const NO_SETTLES: SettleStates = new Map();

function withSettle(
  states: SettleStates,
  nodeId: string,
  next: NodeSettle | undefined
): SettleStates {
  const held = new Map(states);
  if (next === undefined) held.delete(nodeId);
  else held.set(nodeId, next);
  return held;
}

export function settlePhase(states: SettleStates, nodeId: string): SettlePhase {
  return states.get(nodeId)?.phase ?? "idle";
}

/** Whether a press settles the node now: never while its write is out or its answer waits for
 *  the read, so one press is one write. */
export function maySettle(states: SettleStates, nodeId: string): boolean {
  const phase = settlePhase(states, nodeId);
  return phase === "idle" || phase === "refused";
}

/** A press: idle or refused goes to settling; a node already settling or settled stays as it is,
 *  and the same map comes back. */
export function beginSettle(states: SettleStates, nodeId: string): SettleStates {
  return maySettle(states, nodeId) ? withSettle(states, nodeId, { phase: "settling" }) : states;
}

export function settleSucceeded(states: SettleStates, nodeId: string): SettleStates {
  return settlePhase(states, nodeId) === "settling"
    ? withSettle(states, nodeId, { phase: "settled" })
    : states;
}

export function settleRefused(states: SettleStates, nodeId: string, error: unknown): SettleStates {
  return settlePhase(states, nodeId) === "settling"
    ? withSettle(states, nodeId, { phase: "refused", refusal: settleRefusal(error) })
    : states;
}

/** The reader's next act: every refusal's sentence goes (R18.13). */
export function clearSettleRefusals(states: SettleStates): SettleStates {
  if (![...states.values()].some((held) => held.phase === "refused")) return states;
  return new Map([...states].filter(([, held]) => held.phase !== "refused"));
}

/** Lets go of each settled node the read no longer answers proposed, so a node proposed again
 *  later may be settled again. */
export function forgetSettled(
  states: SettleStates,
  proposed: (nodeId: string) => boolean
): SettleStates {
  const stale = [...states].filter(([id, held]) => held.phase === "settled" && !proposed(id));
  if (stale.length === 0) return states;
  const gone = new Set(stale.map(([id]) => id));
  return new Map([...states].filter(([id]) => !gone.has(id)));
}

export interface NodeSettles {
  readonly states: SettleStates;
  /** Settles `node`, once: a second press while its write is out sends nothing. */
  readonly settle: (node: Pick<OutlineNode, "id" | "kind">) => void;
  /** The reader acted: each refusal's sentence goes. */
  readonly acted: () => void;
  /** The read answered again: settled nodes it no longer answers proposed are let go. */
  readonly reconcile: (proposed: (nodeId: string) => boolean) => void;
}

/**
 * The settles of one drawn outline, each through the page's write store (`useKeyedWrite`): idle,
 * then settling while the write is out, then settled, which calls `onSettled` so the host reads
 * the outline, the coverage and the open view again (R18.12), or refused with the sentence of
 * its answer (R18.13). The row's Proposed mark is the read's and is never changed here.
 */
export function useNodeSettle({
  issueKey,
  onSettled,
  transport,
}: {
  readonly issueKey: string;
  readonly onSettled: (nodeId: string) => void;
  readonly transport?: SettleTransport;
}): NodeSettles {
  const [states, setStates] = useState<SettleStates>(NO_SETTLES);
  // The presses whose write is out, held outside the render so two presses in one turn send one.
  const out = useRef(new Set<string>());
  const settled = useRef(onSettled);
  settled.current = onSettled;
  const { mutateAsync } = useKeyedWrite<unknown, { readonly address: string }>({
    inline: true,
    label: () => SETTLE_WORDS.act,
    method: "POST",
    write: ({ address }, bounds) => settleNode(issueKey, address, bounds, transport),
  });
  const settle = useCallback(
    (node: Pick<OutlineNode, "id" | "kind">) => {
      if (out.current.has(node.id)) return;
      out.current.add(node.id);
      setStates((held) => beginSettle(held, node.id));
      mutateAsync({ address: nodeStoreAddress(node) })
        .then(
          () => {
            setStates((held) => settleSucceeded(held, node.id));
            settled.current(node.id);
          },
          (error: unknown) => setStates((held) => settleRefused(held, node.id, error))
        )
        .finally(() => out.current.delete(node.id));
    },
    [mutateAsync]
  );
  const acted = useCallback(() => setStates(clearSettleRefusals), []);
  const reconcile = useCallback(
    (proposed: (nodeId: string) => boolean) => setStates((held) => forgetSettled(held, proposed)),
    []
  );
  return { acted, reconcile, settle, states };
}
