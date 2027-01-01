import { useCallback, useMemo, useState } from "react";

import type { WriteBounds } from "../../api/client";
import {
  type NodeOperation,
  type NodeOperationsAnswer,
  sendNodeOperations,
} from "./conversation-wire";

type Ops = readonly NodeOperation[];

/** The node operations of a tree, one batch at a time. */
export interface NodeTurns {
  /** One try of the batch `ops`: the batch's first try waits for the batch before it to end. */
  readonly send: (
    ops: Ops,
    send: (ops: Ops) => Promise<NodeOperationsAnswer>
  ) => Promise<NodeOperationsAnswer>;
  /** The batch `ops` ended: it landed, or no try of it will follow. */
  readonly ended: (ops: Ops) => void;
}

/** The revision to send for `op`: the one its node has after the answers so far, where that is
 *  later than the one the press read. */
function newer(op: NodeOperation, answered: string | undefined): NodeOperation {
  if (op.revision === undefined || answered === undefined) return op;
  return Number(answered) > Number(op.revision) ? { ...op, revision: answered } : op;
}

/** Node operations sent one batch at a time, in the order of the presses. A second press on a row
 *  is drawn before the first is answered, and reads the row's revision from before it; so each
 *  batch waits until the one before it has landed or has ended for good (a failed try that is tried
 *  again has not ended), and sends the revision the answers gave each node, not an old one the
 *  server would refuse. Every try of a batch sends the same operations. */
export function nodeTurns(): NodeTurns {
  let last: Promise<void> = Promise.resolve();
  const answered = new Map<string, string>();
  const batches = new WeakMap<Ops, { readonly fresh: Promise<Ops>; readonly end: () => void }>();
  const batchOf = (ops: Ops) => {
    const known = batches.get(ops);
    if (known !== undefined) return known;
    const before = last;
    const { promise, resolve } = Promise.withResolvers<void>();
    last = promise;
    const batch = {
      end: () => resolve(),
      fresh: before.then(() => ops.map((op) => newer(op, answered.get(op.node)))),
    };
    batches.set(ops, batch);
    return batch;
  };
  return {
    ended: (ops) => batches.get(ops)?.end(),
    send: (ops, send) => {
      const batch = batchOf(ops);
      return batch.fresh.then(send).then((answer) => {
        for (const node of answer.nodes) answered.set(node.address, node.revision);
        batch.end();
        return answer;
      });
    },
  };
}

/** Sends the node operations of the issue `issueKey` in turn, as nodeTurns says. */
export function useNodeTurns(issueKey: string): {
  readonly sendInTurn: (ops: Ops, bounds: WriteBounds) => Promise<NodeOperationsAnswer>;
  readonly turnEnded: (ops: Ops) => void;
} {
  const [turns] = useState(nodeTurns);
  const sendInTurn = useCallback(
    (ops: Ops, bounds: WriteBounds) =>
      turns.send(ops, (fresh) => sendNodeOperations(issueKey, fresh, bounds)),
    [issueKey, turns]
  );
  return useMemo(() => ({ sendInTurn, turnEnded: turns.ended }), [sendInTurn, turns]);
}
