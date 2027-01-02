import { type InfiniteData, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useRef, useState } from "react";

import { ApiError, api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type AssembledTree, checksServingOnly, isRemoved, type TreeRow } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  type ConversationNode,
  type ConversationPage,
  hasChecksOf,
  type NodeOperation,
  type NodeOperationResult,
  type NodeOperationsAnswer,
  nodeAddress,
  nodeChangedOf,
  type StateOperation,
  sendNodeOperations,
} from "./conversation-wire";
import { refusalWords } from "./refused-by-closing";
import { refusedOutright } from "./tree-line-store";
import {
  type FrozenEdit,
  type LineKind,
  type LineWords,
  type StoredNode,
  sameWords,
  storedAddress,
  storedFrom,
  storedRowId,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export const NODE_OPERATION_INPUT = "NODE_OPERATION_INPUT";

const UNDO_OP: Partial<Record<UndoStep["kind"], StateOperation>> = {
  accept: "unsettle",
  reopen: "settle",
};

export type ActKind = "accept" | "delete" | "move" | "reject" | "reopen" | "undo";

export interface NodePlace {
  readonly under: string;
  readonly after?: string;
}

export interface UndoStep {
  readonly kind: Exclude<ActKind, "delete" | "undo"> | "create" | "text";
  readonly rows: readonly string[];
  readonly addresses: readonly string[];
  readonly text?: string;
  readonly wrote?: string;
  readonly opening?: Opening;
  readonly created?: StoredNode & { readonly line: string };
  readonly place?: NodePlace;
  readonly request?: WriteRequest;
  readonly remakes?: LineKind;
  readonly shown?: readonly (LineWords | undefined)[];
}

interface Press {
  readonly act: ActKind;
  readonly ops: readonly NodeOperation[];
  readonly request?: WriteRequest;
  readonly rows: readonly string[];
  readonly step?: UndoStep;
  readonly undone?: UndoStep;
  readonly landed?: string;
}

interface OwnRow {
  readonly again: Promise<WriteRequest | undefined>;
  readonly gone: WriteRequest;
}

type PressAnswer = { readonly nodes: NodeOperationsAnswer } | { readonly made: unknown };

export interface Opening {
  readonly from: string;
}

export function openingBefore({ over }: FrozenEdit): Opening {
  return { from: over[0]?.text ?? "" };
}

export interface NodeActs {
  readonly notes: ReadonlyMap<string, string>;
  readonly pending: ReadonlyMap<string, readonly ActKind[]>;
  readonly undoSteps: readonly UndoStep[];
  accept(row: TreeRow): void;
  busy(row: string): boolean;
  drop(row: TreeRow, own?: OwnRow): void;
  edited(stored: StoredNode, edit: FrozenEdit, of: readonly Opening[], answer: unknown): void;
  move(row: TreeRow, address: string, to: NodePlace, back: NodePlace): void;
  reject(row: TreeRow): void;
  reopen(row: TreeRow): void;
  say(row: string, words: string | undefined): void;
  remember(step: UndoStep): void;
  undo(): void;
}

export type NodePatch = (node: ConversationNode) => ConversationNode;

export function patchRead(
  client: QueryClient,
  issueKey: string,
  patches: ReadonlyMap<string, NodePatch>
): void {
  const queryKey = conversationTreeKey(issueKey);
  const updatedAt = client.getQueryState(queryKey)?.dataUpdatedAt;
  client.setQueryData<InfiniteData<ConversationPage, string | null>>(
    queryKey,
    (data) =>
      data === undefined
        ? data
        : {
            ...data,
            pages: data.pages.map((page) => ({
              ...page,
              nodes: page.nodes.map((node) => patches.get(nodeAddress(node))?.(node) ?? node),
            })),
          },
    { updatedAt }
  );
}

function applyAnswer(
  client: QueryClient,
  issueKey: string,
  results: readonly NodeOperationResult[],
  texts: ReadonlyMap<string, string>
): void {
  patchRead(
    client,
    issueKey,
    new Map(
      results.map((result) => {
        const text = texts.get(result.address);
        const patch: NodePatch = (node) =>
          Number(node.revision) > Number(result.revision)
            ? node
            : {
                ...node,
                revision: result.revision,
                state:
                  result.state === "gone"
                    ? isRemoved(node.state)
                      ? node.state
                      : "rejected"
                    : result.state,
                ...(text === undefined ? {} : { text, text_tree: undefined }),
              };
        return [result.address, patch];
      })
    )
  );
}

function resultsOf(answer: unknown): readonly NodeOperationResult[] {
  const nodes = typeof answer === "object" && answer !== null ? Reflect.get(answer, "nodes") : [];
  return Array.isArray(nodes) ? (nodes as NodeOperationResult[]) : [];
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
  login,
  treeNow,
  forget,
  onTakeAway,
  onTakeAwayRefused,
  onUndone,
  unsavedWords,
  writeBack,
}: {
  readonly issueKey: string;
  readonly login: string | undefined;
  readonly treeNow: RefObject<AssembledTree>;
  readonly forget: (line: string) => void;
  readonly onTakeAway?: (rows: readonly string[]) => void;
  readonly onTakeAwayRefused?: (rows: readonly string[]) => void;
  readonly onUndone?: (row: string) => void;
  readonly unsavedWords?: (row: string) => LineWords | undefined;
  readonly writeBack?: (row: string, text: string) => boolean;
}): NodeActs {
  const client = useQueryClient();
  const [notes, setNotes] = useState<ReadonlyMap<string, string>>(() => new Map());
  const out = useRef<NodeActs["pending"]>(new Map());
  const [pending, setPending] = useState(out.current);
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
  const busy = useCallback((row: string) => out.current.has(row), []);
  const hold = useCallback((rows: readonly string[], act: ActKind) => {
    const after = new Map(out.current);
    for (const row of rows) after.set(row, [...(after.get(row) ?? []), act]);
    out.current = after;
    setPending(after);
  }, []);
  const release = useCallback((rows: readonly string[], act: ActKind) => {
    const after = new Map(out.current);
    for (const row of rows) {
      const acts = after.get(row) ?? [];
      const ended = acts.indexOf(act);
      const left = acts.filter((_, at) => at !== ended);
      if (left.length === 0) after.delete(row);
      else after.set(row, left);
    }
    out.current = after;
    setPending(after);
  }, []);
  const readAgain = useCallback(
    () => client.invalidateQueries({ queryKey: conversationTreeKey(issueKey) }),
    [client, issueKey]
  );

  const write = useKeyedWrite<PressAnswer, Press>({
    inline: true,
    issue: issueKey,
    label: (press: Press) => TREE_WORDS.writeLabel[press.act],
    method: "POST",
    write: (press: Press, bounds): Promise<PressAnswer> =>
      press.request === undefined
        ? sendNodeOperations(issueKey, press.ops, bounds).then((nodes) => ({ nodes }))
        : api.send(press.request, bounds).then((made) => ({ made })),
    onSuccess: (written: PressAnswer | null, press: Press) => {
      release(press.rows, press.act);
      if (written !== null && "nodes" in written) {
        applyAnswer(client, issueKey, written.nodes.nodes, textsOf(press.ops));
      }
      note(press.rows, press.landed);
      const step = press.step;
      if (step !== undefined) setUndoSteps((before) => [step, ...before]);
      const undone = press.undone;
      if (undone !== undefined) {
        const remade =
          undone.remakes === undefined || written === null || !("made" in written)
            ? undefined
            : storedFrom(undone.remakes, written.made);
        const back = undone.remakes === undefined ? undone.rows[0] : remade && storedRowId(remade);
        if (back !== undefined) onUndone?.(back);
      }
      void readAgain();
    },
    onError: (error, press: Press) => {
      release(press.rows, press.act);
      if (refusedOutright(error) && !endedWithoutVerdict(error)) onTakeAwayRefused?.(press.rows);
      const acted = press.rows.slice(0, 1);
      const code = refusalCode(error);
      if (nodeChangedOf(error) !== undefined) {
        note(acted, press.act === "undo" ? TREE_WORDS.notes.undoChanged : TREE_WORDS.notes.changed);
      } else if (hasChecksOf(error) !== undefined) {
        note(acted, TREE_WORDS.notes.hasChecks);
      } else if (press.act === "move" && code === NODE_OPERATION_INPUT) {
        note(acted, TREE_WORDS.notes.replyStays);
      } else if (endedWithoutVerdict(error)) {
        note(acted, TREE_WORDS.notes.unknown);
      } else {
        note(acted, refusalWords(error, TREE_WORDS.notes.refused));
      }
      void readAgain();
    },
  });
  const { mutate } = write;

  const stamp = useCallback(
    (step: UndoStep): UndoStep => ({ ...step, shown: step.rows.map((row) => unsavedWords?.(row)) }),
    [unsavedWords]
  );

  const send = useCallback(
    (press: Press) => {
      if (press.act !== "accept" && press.act !== "reopen") onTakeAway?.(press.rows);
      hold(press.rows, press.act);
      mutate(press.step === undefined ? press : { ...press, step: stamp(press.step) });
    },
    [hold, mutate, onTakeAway, stamp]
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
      if (row.address === undefined || busy(row.id)) return;
      const ops = [withRevision({ node: row.address, op: "settle" })];
      send({
        act: "accept",
        ops,
        rows: [row.id],
        step: { addresses: [row.address], kind: "accept", rows: [row.id] },
      });
    },
    [busy, send, withRevision]
  );

  const reopen = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined || busy(row.id)) return;
      send({
        act: "reopen",
        ops: [withRevision({ node: row.address, op: "unsettle" })],
        rows: [row.id],
        step: { addresses: [row.address], kind: "reopen", rows: [row.id] },
      });
    },
    [busy, send, withRevision]
  );

  const placeOps = useCallback(
    (address: string, place: NodePlace): NodeOperation[] => {
      return [
        withRevision({
          node: address,
          op: "move",
          under: place.under,
          ...(place.after === undefined ? {} : { after: place.after }),
        }),
      ];
    },
    [withRevision]
  );

  const move = useCallback(
    (row: TreeRow, address: string, to: NodePlace, back: NodePlace) => {
      if (busy(row.id)) return;
      send({
        act: "move",
        ops: placeOps(address, to),
        rows: [row.id],
        step: { addresses: [address], kind: "move", place: back, rows: [row.id] },
      });
    },
    [busy, placeOps, send]
  );

  const drop = useCallback(
    (row: TreeRow, own?: OwnRow) => {
      if (busy(row.id)) return;
      if (own === undefined) {
        if (row.address === undefined) return;
        send({
          act: "delete",
          landed: TREE_WORDS.reports.deleted,
          ops: [withRevision({ node: row.address, op: "delete" })],
          rows: [row.id],
          step: { addresses: [row.address], kind: "reject", rows: [row.id] },
        });
        return;
      }
      const step = stamp({ addresses: [], kind: "reject", rows: [row.id] });
      onTakeAway?.([row.id]);
      hold([row.id], "delete");
      void own.again.then((again) =>
        mutate({
          act: "delete",
          ...(again === undefined ? {} : { landed: TREE_WORDS.reports.deleted }),
          ops: [],
          request: own.gone,
          rows: [row.id],
          step: {
            ...step,
            ...(again === undefined
              ? {}
              : { remakes: row.node.kind === "ask" ? "question" : "post", request: again }),
          },
        })
      );
    },
    [busy, hold, mutate, onTakeAway, send, stamp, withRevision]
  );

  const reject = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined || busy(row.id)) return;
      const current = treeNow.current;
      const rows = [
        row.id,
        ...(row.kind === "requirement" ? checksServingOnly(current, row.id) : []),
      ];
      const addresses = rows.flatMap((id) => {
        const address = current.rows.get(id)?.address;
        return address === undefined ? [] : [address];
      });
      const rejected: NodePatch = (node) => ({ ...node, state: "rejected" });
      patchRead(client, issueKey, new Map(addresses.map((address) => [address, rejected])));
      send({
        act: "reject",
        ops: addresses.map((address) => withRevision({ node: address, op: "delete" })),
        rows,
        step: { addresses, kind: "reject", rows },
      });
    },
    [busy, client, issueKey, send, treeNow, withRevision]
  );

  const edited = useCallback(
    (stored: StoredNode, edit: FrozenEdit, of: readonly Opening[], answer: unknown) => {
      const rows = [storedRowId(stored)];
      const address = nodeAddress(stored);
      const text = edit.text.trim();
      const results = resultsOf(answer);
      if (results.length > 0) applyAnswer(client, issueKey, results, new Map([[address, text]]));
      else {
        const replaced = new Set([...edit.over.map((words) => words.text.trim()), text]);
        const written: NodePatch = (node) =>
          replaced.has(node.text.trim()) ? { ...node, text, text_tree: undefined } : node;
        patchRead(client, issueKey, new Map([[address, written]]));
      }
      note(rows, undefined);
      const addresses = [storedAddress(issueKey, stored)];
      setUndoSteps((before) =>
        of.reduce<readonly UndoStep[]>((steps, opening, at) => {
          const wrote = (of[at + 1]?.from ?? text).trim();
          const others = steps.filter((each) => each.opening !== opening);
          if (opening.from.trim() === wrote) return others;
          const step = {
            addresses,
            kind: "text",
            opening,
            rows,
            text: opening.from,
            wrote,
          } as const;
          return [stamp(step), ...others];
        }, before)
      );
    },
    [client, issueKey, note, stamp]
  );

  const remember = useCallback(
    (step: UndoStep) => {
      setUndoSteps((before) => [stamp(step), ...before]);
    },
    [stamp]
  );

  const takeBack = useCallback(
    (rows: readonly string[], created: StoredNode) => {
      const id = encodeURIComponent(created.id);
      const request: WriteRequest =
        created.kind === "comment"
          ? deleteCommentRequest(created.id)
          : {
              body: { kind: "retracted", reason: TREE_WORDS.takenBack },
              method: "POST",
              path: `/api/v1/asks/${id}/resolve`,
            };
      onTakeAway?.(rows);
      hold(rows, "undo");
      api
        .send(request, { key: crypto.randomUUID(), login })
        .then(
          () => note(rows, undefined),
          (error: unknown) => {
            if (refusedOutright(error)) onTakeAwayRefused?.(rows);
            note(rows, refusalWords(error, TREE_WORDS.notes.refused));
          }
        )
        .finally(() => {
          release(rows, "undo");
          void readAgain();
        });
    },
    [hold, login, note, onTakeAway, onTakeAwayRefused, readAgain, release]
  );

  const undo = useCallback(() => {
    const [step, ...rest] = undoSteps;
    if (step === undefined) return;
    const showsOther = step.rows.some((row, at) => {
      const words = unsavedWords?.(row);
      const then = step.shown?.[at];
      return words !== undefined && (then === undefined || !sameWords(words, then));
    });
    if (showsOther) return;
    setUndoSteps(rest);
    const created = step.created;
    if (step.kind === "create" && created !== undefined) {
      forget(created.line);
      if (created.kind === "comment" || created.kind === "ask") {
        takeBack(step.rows, created);
        return;
      }
      send({
        act: "undo",
        ops: step.addresses.map((address) => withRevision({ node: address, op: "delete" })),
        rows: step.rows,
      });
      return;
    }
    if (step.kind === "text") {
      const [row] = step.rows;
      const stands = row === undefined ? undefined : treeNow.current.rows.get(row)?.text.trim();
      const isOurs = row !== undefined && stands === step.wrote;
      if (!isOurs || writeBack?.(row, step.text ?? "") !== true) {
        note(step.rows, TREE_WORDS.notes.undoChanged);
      }
      return;
    }
    if (step.kind === "move" && step.place !== undefined) {
      const address = step.addresses[0];
      if (address === undefined) return;
      send({ act: "undo", ops: placeOps(address, step.place), rows: step.rows, undone: step });
      return;
    }
    if (step.request !== undefined) {
      send({ act: "undo", ops: [], request: step.request, rows: step.rows, undone: step });
      return;
    }
    if (step.addresses.length === 0) {
      note(step.rows, TREE_WORDS.notes.keptDeleted);
      return;
    }
    const ops: NodeOperation[] = step.addresses.map((address) =>
      withRevision({ node: address, op: UNDO_OP[step.kind] ?? "restore" })
    );
    send({ act: "undo", ops, rows: step.rows, undone: step });
  }, [
    forget,
    note,
    placeOps,
    send,
    takeBack,
    treeNow,
    undoSteps,
    unsavedWords,
    withRevision,
    writeBack,
  ]);

  const say = useCallback((row: string, words: string | undefined) => note([row], words), [note]);

  return {
    accept,
    busy,
    drop,
    edited,
    move,
    notes,
    pending,
    reject,
    remember,
    reopen,
    say,
    undo,
    undoSteps,
  };
}
