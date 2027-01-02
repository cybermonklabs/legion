import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useRef, useState } from "react";

import { ApiError, api, type WriteRequest } from "../../api/client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type AssembledTree, checksServingOnly, type TreeRow } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  hasChecksOf,
  type NodeOperation,
  nodeAddress,
  nodeChangedOf,
  type StateOperation,
} from "./conversation-wire";
import { refusalWords } from "./refused-by-closing";
import { type MadeRow, takeBackRequest, takeBackRows, withStep } from "./take-back";
import {
  type FrozenEdit,
  type LineWords,
  type StoredNode,
  sameWords,
  storedAddress,
  storedFrom,
  storedRowId,
} from "./tree-lines";
import type {
  NodeActs,
  NodeMove,
  NodePlace,
  Opening,
  Press,
  PressAnswer,
  UndoStep,
} from "./tree-node-acts";
import { useNodeTurns } from "./tree-node-turns";
import type { MoveOperation } from "./tree-placing";
import { applyAnswer, type NodePatch, patchRead, resultsOf, textsOf } from "./tree-read-patch";
import { refusedOutright } from "./tree-refusals";
import { TREE_WORDS } from "./tree-words";

export const NODE_OPERATION_INPUT = "NODE_OPERATION_INPUT";

const UNDO_OP: Partial<Record<UndoStep["kind"], StateOperation>> = {
  accept: "unsettle",
  reopen: "settle",
};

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
  onPlace,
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
  readonly onPlace?: (op: MoveOperation, held: boolean) => void;
  readonly unsavedWords?: (row: string) => LineWords | undefined;
  readonly writeBack?: (row: string, text: string) => boolean;
}): NodeActs {
  const client = useQueryClient();
  const [notes, setNotes] = useState<ReadonlyMap<string, string>>(() => new Map());
  const [pending, setPending] = useState<ReadonlySet<string>>(() => new Set());
  const [undoSteps, setUndoSteps] = useState<readonly UndoStep[]>([]);
  const groups = useRef(new Map<string, Set<string>>());
  const [waiting, setWaiting] = useState<string | undefined>(undefined);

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
  const placed = useRef(onPlace);
  placed.current = onPlace;
  const placeAll = useCallback((ops: readonly NodeOperation[], held: boolean) => {
    for (const op of ops) if (op.op === "move") placed.current?.(op, held);
  }, []);
  const { sendInTurn, turnEnded } = useNodeTurns(issueKey);
  const settleRows = useCallback((group: string | undefined, rows: readonly string[]) => {
    const open = group === undefined ? undefined : groups.current.get(group);
    if (group === undefined || open === undefined) return;
    for (const row of rows) open.delete(row);
    if (open.size > 0) return;
    groups.current.delete(group);
    setUndoSteps((before) => before.filter((each) => each.open !== true || each.group !== group));
  }, []);

  const write = useKeyedWrite<PressAnswer, Press>({
    inline: true,
    issue: issueKey,
    label: (press: Press) => TREE_WORDS.writeLabel[press.act],
    method: "POST",
    write: (press: Press, bounds): Promise<PressAnswer> =>
      press.request === undefined
        ? sendInTurn(press.ops, bounds).then((nodes) => ({ nodes }))
        : api.send(press.request, bounds).then((made) => ({ made })),
    onSuccess: (written: PressAnswer | null, press: Press) => {
      hold(press.rows, false);
      if (written !== null && "nodes" in written) {
        applyAnswer(client, issueKey, written.nodes.nodes, textsOf(press.ops));
      }
      note(press.rows, press.landed);
      const step = press.step;
      if (step !== undefined) setUndoSteps((before) => withStep(before, step));
      settleRows(step?.group, press.rows);
      const undone = press.undone;
      if (undone !== undefined) {
        const remade =
          undone.remakes === undefined || written === null || !("made" in written)
            ? undefined
            : storedFrom(undone.remakes, written.made);
        const back = undone.remakes === undefined ? undone.rows[0] : remade && storedRowId(remade);
        if (back !== undefined) onUndone?.(back);
      }
      void readAgain().then(() => placeAll(press.ops, false));
    },
    onError: (error, press: Press) => {
      hold(press.rows, false);
      if (refusedOutright(error) && !endedWithoutVerdict(error)) onTakeAwayRefused?.(press.rows);
      settleRows(press.step?.group, press.rows);
      turnEnded(press.ops);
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
      if (!endedWithoutVerdict(error)) placeAll(press.ops, false);
      void readAgain().then(() => placeAll(press.ops, false));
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
      hold(press.rows, true);
      placeAll(press.ops, true);
      mutate(press.step === undefined ? press : { ...press, step: stamp(press.step) });
    },
    [hold, mutate, onTakeAway, placeAll, stamp]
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

  const reopen = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined) return;
      send({
        act: "reopen",
        ops: [withRevision({ node: row.address, op: "unsettle" })],
        rows: [row.id],
        step: { addresses: [row.address], kind: "reopen", rows: [row.id] },
      });
    },
    [send, withRevision]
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
    (rows: readonly string[], moves: readonly NodeMove[]) => {
      send({
        act: "move",
        ops: moves.flatMap(({ address, to }) => placeOps(address, to)),
        rows,
        step: {
          addresses: moves.map(({ address }) => address),
          kind: "move",
          places: moves.map(({ back }) => back),
          rows,
        },
      });
    },
    [placeOps, send]
  );

  const dropNodes = useCallback(
    (rows: readonly TreeRow[], group?: string) => {
      const held = rows.flatMap((row) =>
        row.address === undefined ? [] : [{ address: row.address, id: row.id }]
      );
      settleRows(
        group,
        rows.filter((row) => row.address === undefined).map((row) => row.id)
      );
      if (held.length === 0) return;
      const addresses = held.map(({ address }) => address);
      const ids = held.map(({ id }) => id);
      send({
        act: "reject",
        landed: TREE_WORDS.reports.deleted,
        ops: addresses.map((address) => withRevision({ node: address, op: "delete" })),
        rows: ids,
        step: { addresses, kind: "reject", rows: ids, ...(group === undefined ? {} : { group }) },
      });
    },
    [send, settleRows, withRevision]
  );

  const drop = useCallback(
    (
      row: TreeRow,
      gone: WriteRequest | undefined,
      again: WriteRequest | undefined,
      group?: string
    ) => {
      if (gone === undefined) {
        dropNodes([row], group);
        return;
      }
      send({
        act: "reject",
        ...(again === undefined ? {} : { landed: TREE_WORDS.reports.deleted }),
        ops: [],
        request: gone,
        rows: [row.id],
        step: {
          addresses: [],
          kind: "reject",
          rows: [row.id],
          ...(group === undefined ? {} : { group }),
          ...(again === undefined
            ? {}
            : { remakes: row.node.kind === "ask" ? "question" : "post", request: again }),
        },
      });
    },
    [dropNodes, send]
  );

  const reject = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined) return;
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
    [client, issueKey, send, treeNow, withRevision]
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
          return withStep(others, stamp(step));
        }, before)
      );
    },
    [client, issueKey, note, stamp]
  );

  const remember = useCallback(
    (step: UndoStep) => {
      setUndoSteps((before) => withStep(before, stamp(step)));
    },
    [stamp]
  );

  const takeBack = useCallback(
    (rows: readonly string[], created: StoredNode) => {
      onTakeAway?.(rows);
      hold(rows, true);
      api
        .send(takeBackRequest(issueKey, created), { key: crypto.randomUUID(), login })
        .then(
          () => note(rows, undefined),
          (error: unknown) => {
            if (refusedOutright(error)) onTakeAwayRefused?.(rows);
            note(rows, refusalWords(error, TREE_WORDS.notes.refused));
          }
        )
        .finally(() => {
          hold(rows, false);
          void readAgain();
        });
    },
    [hold, issueKey, login, note, onTakeAway, onTakeAwayRefused, readAgain]
  );

  const takenBack = useRef(new Set<string>());
  const takingBack = useRef<Promise<unknown>>(Promise.resolve());
  const takeBackAll = useCallback(
    (made: readonly MadeRow[]) => {
      if (made.length === 0) return;
      const rows = made.map(storedRowId);
      const taken = {
        client,
        gone: takenBack.current,
        issueKey,
        login,
        onKept: (row: string) => note([row], TREE_WORDS.notes.undoChanged),
        onRefused: (row: string, error: unknown) => {
          if (refusedOutright(error)) onTakeAwayRefused?.([row]);
          note([row], refusalWords(error, TREE_WORDS.notes.refused));
        },
        onSend: (row: string) => onTakeAway?.([row]),
        onTaken: (line: string, row: string) => {
          forget(line);
          note([row], undefined);
        },
      };
      hold(rows, true);
      takingBack.current = takingBack.current
        .then(() => readAgain())
        .then(() => takeBackRows(made, taken))
        .catch(() => undefined)
        .finally(() => {
          hold(rows, false);
          void readAgain();
        });
    },
    [client, forget, hold, issueKey, login, note, onTakeAway, onTakeAwayRefused, readAgain]
  );

  const undoOne = useCallback(
    (step: UndoStep) => {
      if (step.back !== undefined) {
        const done = step.back();
        if (done !== true) note(done === false ? step.rows : done, TREE_WORDS.notes.undoChanged);
        return;
      }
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
      const { places } = step;
      if (step.kind === "move" && places !== undefined) {
        const ops = step.addresses.flatMap((address, at) => {
          const place = places[at];
          return place === undefined ? [] : placeOps(address, place);
        });
        if (ops.length > 0) send({ act: "undo", ops, rows: step.rows, undone: step });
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
    },
    [forget, note, placeOps, send, takeBack, treeNow, withRevision, writeBack]
  );

  const undoGroup = useCallback(
    (steps: readonly UndoStep[], taken: readonly UndoStep[]) => {
      const showsOther = taken.some((each) =>
        each.rows.some((row, at) => {
          const words = unsavedWords?.(row);
          const then = each.shown?.[at];
          return words !== undefined && (then === undefined || !sameWords(words, then));
        })
      );
      if (taken.length === 0 || showsOther) return;
      setUndoSteps(steps.filter((each) => !taken.includes(each)));
      for (const each of taken) undoOne(each);
    },
    [undoOne, unsavedWords]
  );

  const undo = useCallback(() => {
    const [step] = undoSteps;
    if (step === undefined) return;
    if (step.open === true) {
      setWaiting(step.group);
      return;
    }
    undoGroup(
      undoSteps,
      step.group === undefined ? [step] : undoSteps.filter((each) => each.group === step.group)
    );
  }, [undoGroup, undoSteps]);

  useEffect(() => {
    if (waiting === undefined) return;
    if (undoSteps.some((each) => each.open === true && each.group === waiting)) return;
    setWaiting(undefined);
    undoGroup(
      undoSteps,
      undoSteps.filter((each) => each.group === waiting)
    );
  }, [undoGroup, undoSteps, waiting]);

  const openGroup = useCallback((rows: readonly string[]) => {
    const group = crypto.randomUUID();
    groups.current.set(group, new Set(rows));
    setUndoSteps((before) => [
      { addresses: [], group, kind: "reject", open: true, rows },
      ...before,
    ]);
    return group;
  }, []);

  const say = useCallback((row: string, words: string | undefined) => note([row], words), [note]);

  return {
    accept,
    drop,
    dropNodes,
    edited,
    move,
    notes,
    openGroup,
    pending,
    reject,
    remember,
    reopen,
    say,
    takeBackAll,
    undo,
    undoSteps,
  };
}
