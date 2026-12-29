import { type InfiniteData, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useState } from "react";

import { ApiError, apiErrorMessage } from "../../api/client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  type AssembledTree,
  checksServingOnly,
  type KeptRow,
  keptRowOf,
  type TreeRow,
} from "./assemble";
import {
  type ConversationPage,
  conversationTreeKey,
  NODE_CHANGED,
  type NodeOperation,
  type NodeOperationResult,
  type NodeOperationsAnswer,
  nodeAddress,
  sendNodeOperations,
} from "./conversation-wire";
import { TREE_WORDS } from "./tree-words";

export const REQUIREMENT_HAS_CHECKS = "REQUIREMENT_HAS_CHECKS";

export type ActKind = "accept" | "reject" | "text" | "undo";

export interface UndoStep {
  readonly kind: Exclude<ActKind, "undo">;
  readonly rows: readonly string[];
  readonly addresses: readonly string[];
  readonly text?: string;
}

export interface EditSession {
  readonly row: string;
  readonly address: string;
  readonly original: string;
  revision: string | undefined;
  saved: boolean;
  sent: string;
  refused: string | undefined;
}

interface Press {
  readonly act: ActKind;
  readonly ops: readonly NodeOperation[];
  readonly rows: readonly string[];
  readonly step?: UndoStep;
  readonly session?: EditSession;
}

export interface NodeActs {
  readonly kept: ReadonlyMap<string, KeptRow>;
  readonly notes: ReadonlyMap<string, string>;
  readonly pending: ReadonlySet<string>;
  readonly undoSteps: readonly UndoStep[];
  accept(row: TreeRow): void;
  reject(row: TreeRow): void;
  save(session: EditSession, text: string): void;
  undo(): void;
  forgetKept(ids: readonly string[]): void;
}

function applyAnswer(
  client: QueryClient,
  issueKey: string,
  results: readonly NodeOperationResult[],
  texts: ReadonlyMap<string, string>
): void {
  const byAddress = new Map(results.map((result) => [result.address, result]));
  client.setQueryData<InfiniteData<ConversationPage, string | null>>(
    conversationTreeKey(issueKey),
    (data) =>
      data === undefined
        ? data
        : {
            ...data,
            pages: data.pages.map((page) => ({
              ...page,
              nodes: page.nodes.map((node) => {
                const address = nodeAddress(node);
                const result = byAddress.get(address);
                if (result === undefined) return node;
                const text = texts.get(address);
                return {
                  ...node,
                  revision: result.revision,
                  state: result.state,
                  ...(text === undefined ? {} : { text, text_tree: undefined }),
                };
              }),
            })),
          }
  );
}

function textsOf(ops: readonly NodeOperation[]): ReadonlyMap<string, string> {
  const texts = new Map<string, string>();
  for (const op of ops) if (op.op === "text") texts.set(op.node, op.text);
  return texts;
}

function refusalCode(error: unknown): string | undefined {
  return error instanceof ApiError ? error.code : undefined;
}

export function useNodeActs({
  issueKey,
  treeNow,
}: {
  readonly issueKey: string;
  readonly treeNow: RefObject<AssembledTree>;
}): NodeActs {
  const client = useQueryClient();
  const [kept, setKept] = useState<ReadonlyMap<string, KeptRow>>(() => new Map());
  const [notes, setNotes] = useState<ReadonlyMap<string, string>>(() => new Map());
  const [pending, setPending] = useState<ReadonlySet<string>>(() => new Set());
  const [undoSteps, setUndoSteps] = useState<readonly UndoStep[]>([]);

  const note = useCallback((rows: readonly string[], words: string | undefined) => {
    setNotes((before) => {
      const after = new Map(before);
      for (const row of rows) {
        if (words === undefined) after.delete(row);
        else after.set(row, words);
      }
      return after;
    });
  }, []);
  const hold = useCallback((rows: readonly string[], held: boolean) => {
    setPending((before) => {
      const after = new Set(before);
      for (const row of rows) {
        if (held) after.add(row);
        else after.delete(row);
      }
      return after;
    });
  }, []);
  const readAgain = useCallback(
    () => client.invalidateQueries({ queryKey: conversationTreeKey(issueKey) }),
    [client, issueKey]
  );

  const write = useKeyedWrite({
    inline: true,
    issue: issueKey,
    label: (press: Press) => TREE_WORDS.writeLabel[press.act],
    method: "POST",
    write: (press: Press, bounds) => sendNodeOperations(issueKey, press.ops, bounds),
    onSuccess: (answer: NodeOperationsAnswer | null, press: Press) => {
      hold(press.rows, false);
      if (answer !== null) {
        applyAnswer(client, issueKey, answer.nodes, textsOf(press.ops));
        const byAddress = new Map(answer.nodes.map((result) => [result.address, result]));
        setKept((before) => {
          let after: Map<string, KeptRow> | undefined;
          for (const [id, row] of before) {
            const result = byAddress.get(nodeAddress(row.node));
            if (result === undefined) continue;
            after ??= new Map(before);
            after.set(id, {
              ...row,
              node: { ...row.node, revision: result.revision, state: result.state },
            });
          }
          return after ?? before;
        });
        if (press.session !== undefined) {
          const result = byAddress.get(press.session.address);
          if (result !== undefined) press.session.revision = result.revision;
          press.session.refused = undefined;
        }
      } else if (press.act === "reject") {
        setKept((before) => {
          const after = new Map(before);
          for (const id of press.rows) {
            const row = after.get(id);
            if (row !== undefined) after.set(id, { ...row, node: { ...row.node, state: "gone" } });
          }
          return after;
        });
      }
      note(press.rows, undefined);
      const step = press.step;
      if (step !== undefined && press.session?.saved !== true) {
        setUndoSteps((before) => [step, ...before]);
      }
      if (press.session !== undefined) press.session.saved = true;
      void readAgain();
    },
    onError: (error, press: Press) => {
      hold(press.rows, false);
      if (press.act === "reject") {
        setKept((before) => {
          const after = new Map(before);
          for (const row of press.rows) after.delete(row);
          return after;
        });
      }
      const acted = press.rows.slice(0, 1);
      const code = refusalCode(error);
      if (code === NODE_CHANGED) {
        const current = error instanceof ApiError ? error.body.current_revision : undefined;
        if (press.session !== undefined) {
          press.session.revision = typeof current === "string" ? current : undefined;
          press.session.refused = press.ops.find((op) => op.op === "text")?.text;
        }
        note(
          acted,
          press.act === "undo"
            ? TREE_WORDS.notes.undoChanged
            : press.act === "text"
              ? TREE_WORDS.notes.textChanged
              : TREE_WORDS.notes.changed
        );
      } else if (code === REQUIREMENT_HAS_CHECKS) {
        note(acted, TREE_WORDS.notes.hasChecks);
      } else if (endedWithoutVerdict(error)) {
        note(acted, TREE_WORDS.notes.unknown);
      } else {
        note(acted, apiErrorMessage(error, TREE_WORDS.notes.refused));
      }
      void readAgain();
    },
  });
  const { mutate } = write;

  const send = useCallback(
    (press: Press) => {
      hold(press.rows, true);
      mutate(press);
    },
    [hold, mutate]
  );

  const revisionOf = useCallback(
    (address: string): string | undefined => {
      const current = treeNow.current;
      const id = current.byAddress.get(address);
      return id === undefined ? undefined : current.rows.get(id)?.node.revision;
    },
    [treeNow]
  );

  const withRevision = useCallback(
    (op: NodeOperation): NodeOperation => {
      const revision = revisionOf(op.node);
      return revision === undefined ? op : { ...op, revision };
    },
    [revisionOf]
  );

  const accept = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined) return;
      const ops = [withRevision({ node: row.address, op: "settle" })];
      send({
        act: "accept",
        ops,
        rows: [row.id],
        step: { addresses: [row.address], kind: "accept", rows: [row.id] },
      });
    },
    [send, withRevision]
  );

  const reject = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined) return;
      const current = treeNow.current;
      const rows = [
        row.id,
        ...(row.kind === "requirement" ? checksServingOnly(current, row.id) : []),
      ];
      const addresses: string[] = [];
      const copies = new Map<string, KeptRow>();
      for (const id of rows) {
        const address = current.rows.get(id)?.address;
        const copy = keptRowOf(current, id);
        if (address === undefined || copy === undefined) continue;
        addresses.push(address);
        copies.set(id, { ...copy, node: { ...copy.node, state: "gone" } });
      }
      setKept((before) => new Map([...before, ...copies]));
      send({
        act: "reject",
        ops: addresses.map((address) => withRevision({ node: address, op: "delete" })),
        rows,
        step: { addresses, kind: "reject", rows },
      });
    },
    [send, treeNow, withRevision]
  );

  const save = useCallback(
    (session: EditSession, text: string) => {
      const op: NodeOperation = {
        node: session.address,
        op: "text",
        text,
        ...(session.revision === undefined ? {} : { revision: session.revision }),
      };
      session.sent = text;
      send({
        act: "text",
        ops: [op],
        rows: [session.row],
        session,
        step: {
          addresses: [session.address],
          kind: "text",
          rows: [session.row],
          text: session.original,
        },
      });
    },
    [send]
  );

  const undo = useCallback(() => {
    const [step, ...rest] = undoSteps;
    if (step === undefined) return;
    setUndoSteps(rest);
    const ops: NodeOperation[] = step.addresses.map((address) =>
      step.kind === "text"
        ? withRevision({ node: address, op: "text", text: step.text ?? "" })
        : withRevision({ node: address, op: step.kind === "accept" ? "unsettle" : "restore" })
    );
    send({ act: "undo", ops, rows: step.rows });
  }, [send, undoSteps, withRevision]);

  const forgetKept = useCallback((ids: readonly string[]) => {
    if (ids.length === 0) return;
    setKept((before) => {
      const after = new Map(before);
      for (const id of ids) after.delete(id);
      return after;
    });
  }, []);

  return { accept, forgetKept, kept, notes, pending, reject, save, undo, undoSteps };
}
