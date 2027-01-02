import { useCallback, useMemo, useState } from "react";

import type { WriteBounds } from "../../api/client";
import {
  type NodeOperation,
  type NodeOperationsAnswer,
  sendNodeOperations,
} from "./conversation-wire";

type Ops = readonly NodeOperation[];

export interface NodeTurns {
  readonly send: (
    ops: Ops,
    send: (ops: Ops) => Promise<NodeOperationsAnswer>
  ) => Promise<NodeOperationsAnswer>;
  readonly ended: (ops: Ops) => void;
}

function newer(op: NodeOperation, answered: string | undefined): NodeOperation {
  if (op.revision === undefined || answered === undefined) return op;
  return Number(answered) > Number(op.revision) ? { ...op, revision: answered } : op;
}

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
