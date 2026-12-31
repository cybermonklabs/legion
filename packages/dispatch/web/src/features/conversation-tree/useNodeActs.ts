import { type InfiniteData, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useRef, useState } from "react";

import { ApiError, api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  type AssembledTree,
  branchHoldsRequirement,
  checksServingOnly,
  isRemoved,
  rowIdOf,
  rowOfAddress,
  type TreeRow,
} from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  type ConversationNode,
  type ConversationPage,
  drawnMarkId,
  hasChecksOf,
  isStoredMark,
  type NodeOperation,
  type NodeOperationResult,
  type NodeOperationsAnswer,
  type NodeSuperseded,
  type NodeSupersession,
  nodeAddress,
  nodeChangedOf,
  type StateOperation,
  type SupersededAnswer,
  type SupersedeOperation,
  sendNodeOperations,
  supersessionAddress,
} from "./conversation-wire";
import {
  type FrozenEdit,
  type LineKind,
  type LineWords,
  refusalWords,
  type StoredNode,
  sameWords,
  storedAddress,
  storedFrom,
  storedRowId,
  underAddress,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export const NODE_OPERATION_INPUT = "NODE_OPERATION_INPUT";

const SUPERSESSION_EXISTS = "SUPERSESSION_EXISTS";

const UNDO_OP: Partial<Record<UndoStep["kind"], StateOperation>> = {
  accept: "unsettle",
  reopen: "settle",
  supersede: "delete",
};

export type ActKind = "accept" | "move" | "reject" | "reopen" | "supersede" | "undo";

export interface NodePlace {
  readonly under: string;
  readonly after?: string;
}

export interface UndoStep {
  readonly kind: Exclude<ActKind, "undo"> | "create" | "text";
  readonly rows: readonly string[];
  readonly addresses: readonly string[];
  readonly text?: string;
  readonly wrote?: string;
  readonly created?: StoredNode & { readonly line: string };
  readonly place?: NodePlace;
  readonly request?: WriteRequest;
  readonly remakes?: LineKind;
  readonly shown?: readonly (LineWords | undefined)[];
  readonly drawn?: string;
}

interface Press {
  readonly act: ActKind;
  readonly ops: readonly (NodeOperation | SupersedeOperation)[];
  readonly request?: WriteRequest;
  readonly rows: readonly string[];
  readonly step?: UndoStep;
  readonly undone?: UndoStep;
  readonly landed?: string;
  readonly drawn?: string;
}

type PressAnswer = { readonly nodes: NodeOperationsAnswer } | { readonly made: unknown };

export type EditStep = "first" | "next" | "none";

export interface NodeActs {
  readonly notes: ReadonlyMap<string, string>;
  readonly pending: ReadonlySet<string>;
  readonly undoSteps: readonly UndoStep[];
  accept(row: TreeRow): void;
  drop(row: TreeRow, gone: WriteRequest | undefined, again: WriteRequest | undefined): void;
  edited(stored: StoredNode, edit: FrozenEdit, step: EditStep, answer: unknown): void;
  move(row: TreeRow, address: string, to: NodePlace, back: NodePlace): void;
  reject(row: TreeRow): void;
  reopen(row: TreeRow): void;
  supersede(row: TreeRow): void;
  say(row: string, words: string | undefined): void;
  remember(step: UndoStep): void;
  undo(): void;
}

export type NodePatch = (node: ConversationNode) => ConversationNode;

function patchOf(patches: ReadonlyMap<string, NodePatch>): NodePatch {
  return (node) => patches.get(nodeAddress(node))?.(node) ?? node;
}

type MarkChange = Partial<Pick<NodeSupersession, "id" | "revision" | "state">>;

function withMark(
  node: ConversationNode,
  id: string,
  change: MarkChange | undefined
): ConversationNode {
  const { superseded, superseded_answers: answers, supersession } = node;
  const isAnswers = answers?.some((each) => each.supersession.id === id) === true;
  if (supersession?.id !== id && superseded?.by !== id && !isAnswers) return node;
  const changed = (mark: NodeSupersession) => change && { ...mark, ...change };
  return {
    ...node,
    superseded:
      superseded?.by === id
        ? change && { by: change.id ?? superseded.by, state: change.state ?? superseded.state }
        : superseded,
    superseded_answers: answers?.flatMap((each) => {
      if (each.supersession.id !== id) return [each];
      const mark = changed(each.supersession);
      return mark === undefined ? [] : [{ ...each, supersession: mark }];
    }),
    supersession: supersession?.id === id ? changed(supersession) : supersession,
  };
}

function drawnOn(row: TreeRow, mark: NodeSupersession): NodePatch {
  const { answer, id, kind } = row.node;
  return (node) => {
    if (node.kind !== kind || node.id !== id) return node;
    if (row.kind !== "answer" || answer === undefined) {
      return { ...node, superseded: { by: mark.id, state: mark.state }, supersession: mark };
    }
    const at = answer.at ?? mark.at;
    const drawn: SupersededAnswer = {
      at,
      by: answer.by ?? mark.by,
      first_at: answer.first_at ?? at,
      selected: [...answer.selected],
      supersession: mark,
      text: answer.text ?? null,
    };
    return {
      ...node,
      superseded_answers: [...(node.superseded_answers ?? []), drawn],
      supersession: mark,
    };
  };
}

function withoutMark(tree: AssembledTree, gone: string): NodePatch {
  const markOf = (start: string): NodeSuperseded | undefined => {
    const marks: NodeSupersession[] = [];
    const upward = new Set([start]);
    for (const id of upward) {
      const row = tree.rows.get(id);
      if (row === undefined) continue;
      if (row.mark !== undefined && row.mark.id !== gone) marks.push(row.mark);
      if (row.parent !== null) upward.add(row.parent);
      const answers = row.node.responds_to;
      const to = answers === undefined ? undefined : rowOfAddress(answers);
      if (to !== undefined) upward.add(to);
    }
    const mark = marks.find((each) => each.state === "settled") ?? marks[0];
    return mark && { by: mark.id, state: mark.state };
  };
  return (node) =>
    withMark(
      node.superseded?.by === gone
        ? { ...node, superseded: markOf(rowIdOf(node.kind, node.id)) }
        : node,
      gone,
      undefined
    );
}

function actsOn(row: TreeRow): string | undefined {
  if (row.mark === undefined) return row.address;
  return isStoredMark(row.mark) ? supersessionAddress(row.mark) : undefined;
}

export function patchRead(
  client: QueryClient,
  issueKey: string,
  patches: ReadonlyMap<string, NodePatch>
): void {
  patchNodes(client, issueKey, patchOf(patches));
}

function patchNodes(client: QueryClient, issueKey: string, patch: NodePatch): void {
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
              nodes: page.nodes.map(patch),
            })),
          },
    { updatedAt }
  );
}

const SUPERSESSION_ADDRESS = /^dispatch:\/\/supersession\/([^/?#\s]+)$/u;

function applyAnswer(
  client: QueryClient,
  issueKey: string,
  results: readonly NodeOperationResult[],
  texts: ReadonlyMap<string, string>
): void {
  const nodes = patchOf(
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
  const marks = results.flatMap(({ address, revision, state }) => {
    const id = SUPERSESSION_ADDRESS.exec(address)?.[1];
    if (id === undefined || state === "live") return [];
    return [{ change: state === "gone" ? undefined : { revision, state }, id }];
  });
  patchNodes(client, issueKey, (node) =>
    marks.reduce((held, { change, id }) => withMark(held, id, change), nodes(node))
  );
}

function resultsOf(answer: unknown): readonly NodeOperationResult[] {
  const nodes = typeof answer === "object" && answer !== null ? Reflect.get(answer, "nodes") : [];
  return Array.isArray(nodes) ? (nodes as NodeOperationResult[]) : [];
}

function textsOf(ops: Press["ops"]): ReadonlyMap<string, string> {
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
  onUndone,
  onMarkRefused,
  unsavedWords,
  writeBack,
}: {
  readonly issueKey: string;
  readonly login: string | undefined;
  readonly treeNow: RefObject<AssembledTree>;
  readonly forget: (line: string) => void;
  readonly onUndone?: (row: string) => void;
  readonly onMarkRefused?: (row: string) => void;
  readonly unsavedWords?: (row: string) => LineWords | undefined;
  readonly writeBack?: (row: string, text: string) => boolean;
}): NodeActs {
  const client = useQueryClient();
  const [notes, setNotes] = useState<ReadonlyMap<string, string>>(() => new Map());
  const [pending, setPending] = useState<ReadonlySet<string>>(() => new Set());
  const [undoSteps, setUndoSteps] = useState<readonly UndoStep[]>([]);
  const takenBack = useRef(new Set<string>());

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
  const dropStep = useCallback((drawn: string) => {
    setUndoSteps((before) => before.filter((step) => step.drawn !== drawn));
  }, []);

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
      hold(press.rows, false);
      const results = written !== null && "nodes" in written ? written.nodes.nodes : undefined;
      if (press.drawn !== undefined) markStored(press.drawn, results?.[0], press.rows);
      else if (results !== undefined) {
        applyAnswer(client, issueKey, results, textsOf(press.ops));
      }
      note(press.rows, press.landed);
      const { step } = press;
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
      hold(press.rows, false);
      const { drawn } = press;
      if (drawn !== undefined) {
        patchNodes(client, issueKey, (node) => withMark(node, drawn, undefined));
        dropStep(drawn);
        if (takenBack.current.delete(drawn)) {
          void readAgain();
          return;
        }
        const [head] = press.rows;
        if (head !== undefined) onMarkRefused?.(head);
      }
      const acted = press.rows.slice(0, 1);
      const code = refusalCode(error);
      if (nodeChangedOf(error) !== undefined) {
        note(acted, press.act === "undo" ? TREE_WORDS.notes.undoChanged : TREE_WORDS.notes.changed);
      } else if (hasChecksOf(error) !== undefined) {
        note(acted, TREE_WORDS.notes.hasChecks);
      } else if (code === SUPERSESSION_EXISTS) {
        note(acted, TREE_WORDS.notes.changed);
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
      hold(press.rows, true);
      mutate(press.step === undefined ? press : { ...press, step: stamp(press.step) });
    },
    [hold, mutate, stamp]
  );

  const markStored = (
    drawn: string,
    made: NodeOperationResult | undefined,
    rows: readonly string[]
  ): void => {
    if (takenBack.current.delete(drawn)) {
      if (made === undefined) return;
      send({
        act: "undo",
        ops: [{ node: made.address, op: "delete", revision: made.revision }],
        rows,
      });
      return;
    }
    const id = made === undefined ? undefined : SUPERSESSION_ADDRESS.exec(made.address)?.[1];
    if (made === undefined || id === undefined) {
      dropStep(drawn);
      return;
    }
    patchNodes(client, issueKey, (node) => withMark(node, drawn, { id, revision: made.revision }));
    setUndoSteps((before) =>
      before.map((step) =>
        step.drawn === drawn ? { ...step, addresses: [made.address], drawn: undefined } : step
      )
    );
  };

  const revisionOf = useCallback(
    (address: string): string | undefined => {
      const current = treeNow.current;
      const id = current.byAddress.get(address);
      const row = id === undefined ? undefined : current.rows.get(id);
      return row?.address === address ? row.node.revision : row?.mark?.revision;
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
      const address = actsOn(row);
      if (address === undefined) return;
      send({
        act: "accept",
        ops: [withRevision({ node: address, op: "settle" })],
        rows: [row.id],
        step: { addresses: [address], kind: "accept", rows: [row.id] },
      });
    },
    [send, withRevision]
  );

  const supersede = useCallback(
    (row: TreeRow) => {
      const tree = treeNow.current;
      const under = underAddress(issueKey, row.id, tree);
      if (under === undefined || login === undefined) return;
      const of = row.kind === "answer" ? { of: "answer" as const } : {};
      const mark: NodeSupersession = {
        at: new Date().toISOString(),
        by: { id: login, kind: "user" },
        id: drawnMarkId(),
        revision: "",
        state: branchHoldsRequirement(tree, row.id) ? "proposed" : "settled",
        ...of,
      };
      patchNodes(client, issueKey, drawnOn(row, mark));
      const step = { addresses: [], drawn: mark.id, kind: "supersede" as const, rows: [row.id] };
      setUndoSteps((before) => [stamp(step), ...before]);
      send({
        act: "supersede",
        drawn: mark.id,
        ops: [{ kind: "supersession", op: "create", under, ...of }],
        rows: [row.id],
      });
    },
    [client, issueKey, login, send, stamp, treeNow]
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
    (row: TreeRow, address: string, to: NodePlace, back: NodePlace) => {
      send({
        act: "move",
        ops: placeOps(address, to),
        rows: [row.id],
        step: { addresses: [address], kind: "move", place: back, rows: [row.id] },
      });
    },
    [placeOps, send]
  );

  const drop = useCallback(
    (row: TreeRow, gone: WriteRequest | undefined, again: WriteRequest | undefined) => {
      if (gone === undefined) {
        if (row.address === undefined) return;
        send({
          act: "reject",
          landed: TREE_WORDS.reports.deleted,
          ops: [withRevision({ node: row.address, op: "delete" })],
          rows: [row.id],
          step: { addresses: [row.address], kind: "reject", rows: [row.id] },
        });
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
          ...(again === undefined
            ? {}
            : { remakes: row.node.kind === "ask" ? "question" : "post", request: again }),
        },
      });
    },
    [send, withRevision]
  );

  const reject = useCallback(
    (row: TreeRow) => {
      const own = actsOn(row);
      if (own === undefined) return;
      const { mark } = row;
      const current = treeNow.current;
      const rows = [
        row.id,
        ...(row.kind === "requirement" ? checksServingOnly(current, row.id) : []),
      ];
      const addresses = rows.flatMap((id) => {
        const address = id === row.id ? own : current.rows.get(id)?.address;
        return address === undefined ? [] : [address];
      });
      const rejected: NodePatch = (node) => ({ ...node, state: "rejected" });
      patchNodes(
        client,
        issueKey,
        mark === undefined
          ? patchOf(new Map(addresses.map((address) => [address, rejected])))
          : withoutMark(current, mark.id)
      );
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
    (stored: StoredNode, edit: FrozenEdit, step: EditStep, answer: unknown) => {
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
      if (step === "none") return;
      const was = edit.over[0]?.text ?? "";
      const isSame = was.trim() === text;
      setUndoSteps((before) => {
        const held =
          step === "first"
            ? undefined
            : before.find((each) => each.kind === "text" && each.rows[0] === rows[0]);
        if (held !== undefined && held.wrote === was.trim()) {
          const isBack = (held.text ?? "").trim() === text;
          return before.flatMap((each) => {
            if (each !== held) return [each];
            return isBack ? [] : [stamp({ ...held, wrote: text })];
          });
        }
        if (isSame) return before;
        const addresses = [storedAddress(issueKey, stored)];
        return [stamp({ addresses, kind: "text", rows, text: was, wrote: text }), ...before];
      });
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
      hold(rows, true);
      api
        .send(request, { key: crypto.randomUUID(), login })
        .then(
          () => note(rows, undefined),
          (error: unknown) => note(rows, refusalWords(error, TREE_WORDS.notes.refused))
        )
        .finally(() => {
          hold(rows, false);
          void readAgain();
        });
    },
    [hold, login, note, readAgain]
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
    const { drawn } = step;
    if (drawn !== undefined) {
      takenBack.current.add(drawn);
      patchNodes(client, issueKey, (node) => withMark(node, drawn, undefined));
      const [head] = step.rows;
      if (head !== undefined) onUndone?.(head);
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
    client,
    forget,
    issueKey,
    note,
    onUndone,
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
    drop,
    edited,
    move,
    notes,
    pending,
    reject,
    remember,
    reopen,
    say,
    supersede,
    undo,
    undoSteps,
  };
}
