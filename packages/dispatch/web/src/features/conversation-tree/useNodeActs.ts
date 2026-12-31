import { type InfiniteData, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useMemo, useRef, useState } from "react";

import { ApiError, api, type WriteRequest } from "../../api/client";
import { readAfresh } from "../../api/query-client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type AssembledTree, checksServingOnly, isRemoved, type TreeRow } from "./assemble";
import {
  acceptedNode,
  type ConversationNode,
  type ConversationPage,
  conversationTreeKey,
  hasChecksOf,
  type NodeOperation,
  type NodeOperationResult,
  type NodeOperationsAnswer,
  nodeAddress,
  nodeChangedOf,
  type StateOperation,
  sendNodeOperations,
  withoutChange,
} from "./conversation-wire";
import {
  editRequest,
  type LineKind,
  refusalWords,
  type StoredNode,
  storedFrom,
  storedRowId,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export const NODE_OPERATION_INPUT = "NODE_OPERATION_INPUT";

const UNDO_OP: Partial<Record<UndoStep["kind"], StateOperation>> = {
  accept: "unsettle",
  reopen: "settle",
};

export type ActKind = "accept" | "move" | "reject" | "reopen" | "text" | "undo";

export interface NodePlace {
  readonly under: string;
  readonly after?: string;
}

export interface UndoStep {
  readonly kind: Exclude<ActKind, "undo"> | "create";
  readonly rows: readonly string[];
  readonly addresses: readonly string[];
  readonly text?: string;
  readonly created?: StoredNode & { readonly line: string };
  readonly place?: NodePlace;
  readonly change?: ConversationNode;
  readonly request?: WriteRequest;
  readonly remakes?: LineKind;
}

export interface EditSession {
  readonly row: string;
  readonly address: string;
  readonly stored?: StoredNode;
  readonly original: string;
  revision: string | undefined;
  saved: boolean;
  sent: string;
  out: boolean;
  next: string | undefined;
  refusedWhileOpen: boolean;
}

export interface UnsavedWords {
  readonly note: string;
  readonly text: string;
}

interface Press {
  readonly act: ActKind;
  readonly ops: readonly NodeOperation[];
  readonly request?: WriteRequest;
  readonly rows: readonly string[];
  readonly step?: UndoStep;
  readonly undone?: UndoStep;
  readonly session?: EditSession;
  readonly landed?: string;
}

type PressAnswer = { readonly nodes: NodeOperationsAnswer } | { readonly made: unknown };

export interface NodeActs {
  readonly notes: ReadonlyMap<string, string>;
  readonly unsaved: ReadonlyMap<string, UnsavedWords>;
  readonly pending: ReadonlySet<string>;
  readonly undoSteps: readonly UndoStep[];
  accept(row: TreeRow): void;
  drop(row: TreeRow, gone: WriteRequest | undefined, again: WriteRequest | undefined): void;
  move(row: TreeRow, address: string, to: NodePlace, back: NodePlace): void;
  reject(row: TreeRow): void;
  reopen(row: TreeRow): void;
  say(row: string, words: string | undefined): void;
  save(session: EditSession, text: string): void;
  remember(step: UndoStep): void;
  undo(): void;
}

type NodePatch = (node: ConversationNode) => ConversationNode;

function patchRead(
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
        const patch: NodePatch = (node) => ({
          ...node,
          revision: result.revision,
          state:
            result.state === "gone"
              ? isRemoved(node.state)
                ? node.state
                : "rejected"
              : result.state,
          ...(text === undefined ? {} : { text, text_tree: undefined }),
        });
        return [result.address, patch];
      })
    )
  );
}

function without<T>(before: ReadonlyMap<string, T>, key: string): ReadonlyMap<string, T> {
  const after = new Map(before);
  after.delete(key);
  return after;
}

export function nodeNow(
  client: QueryClient,
  issueKey: string,
  address: string
): ConversationNode | undefined {
  const read = client.getQueryData<InfiniteData<ConversationPage>>(conversationTreeKey(issueKey));
  return read?.pages.flatMap((page) => page.nodes).find((node) => nodeAddress(node) === address);
}

function textsOf(ops: readonly NodeOperation[]): ReadonlyMap<string, string> {
  const texts = new Map<string, string>();
  for (const op of ops) if (op.op === "text") texts.set(op.node, op.text);
  return texts;
}

function refusalCode(error: unknown): string | undefined {
  return error instanceof ApiError ? error.code : undefined;
}

function textPress(session: EditSession, text: string): Press | undefined {
  const step: UndoStep = {
    addresses: [session.address],
    kind: "text",
    rows: [session.row],
    text: session.original,
  };
  const own = session.stored;
  if (own === undefined) {
    const op: NodeOperation = {
      node: session.address,
      op: "text",
      text,
      ...(session.revision === undefined ? {} : { revision: session.revision }),
    };
    return { act: "text", ops: [op], rows: [session.row], session, step };
  }
  const request = editRequest(own, text);
  if (request === undefined) return undefined;
  const back = editRequest(own, session.original);
  return {
    act: "text",
    ops: [],
    request,
    rows: [session.row],
    session,
    step: back === undefined ? step : { ...step, request: back },
  };
}

export function useNodeActs({
  issueKey,
  login,
  treeNow,
  forget,
  isOpen,
  onUndone,
}: {
  readonly issueKey: string;
  readonly login: string | undefined;
  readonly treeNow: RefObject<AssembledTree>;
  readonly forget: (line: string) => void;
  readonly isOpen: (row: string) => boolean;
  readonly onUndone?: (row: string) => void;
}): NodeActs {
  const client = useQueryClient();
  const [notes, setNotes] = useState<ReadonlyMap<string, string>>(() => new Map());
  const [pending, setPending] = useState<ReadonlySet<string>>(() => new Set());
  const [undoSteps, setUndoSteps] = useState<readonly UndoStep[]>([]);
  const [unsaved, setUnsaved] = useState<ReadonlyMap<string, UnsavedWords>>(() => new Map());
  const saveNow = useRef<NodeActs["save"]>(() => undefined);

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
  const letGo = useCallback((row: string) => {
    setUnsaved((before) => (before.has(row) ? without(before, row) : before));
  }, []);
  const reword = useCallback((row: string, text: string) => {
    setUnsaved((before) => {
      const held = before.get(row);
      return held === undefined ? before : new Map(before).set(row, { ...held, text });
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

  const endIfStored = useCallback(
    async ({ address, row, stored }: EditSession, held: UnsavedWords) => {
      if (!(await readAfresh(client, conversationTreeKey(issueKey)))) return;
      const node = nodeNow(client, issueKey, stored === undefined ? address : nodeAddress(stored));
      if (node?.text.trim() !== held.text.trim()) return;
      setUnsaved((before) => (before.get(row) === held ? without(before, row) : before));
    },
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
      hold(press.rows, false);
      if (written !== null && "nodes" in written) {
        const answer = written.nodes;
        applyAnswer(client, issueKey, answer.nodes, textsOf(press.ops));
        const byAddress = new Map(answer.nodes.map((result) => [result.address, result]));
        if (press.session !== undefined) {
          const result = byAddress.get(press.session.address);
          if (result !== undefined) press.session.revision = result.revision;
        }
      }
      note(press.rows, press.landed);
      const step = press.step;
      if (step !== undefined && press.session?.saved !== true) {
        setUndoSteps((before) => [step, ...before]);
      }
      const session = press.session;
      if (session !== undefined) {
        const { next, stored } = session;
        if (stored !== undefined) {
          const text = session.sent;
          patchRead(
            client,
            issueKey,
            new Map([[nodeAddress(stored), (node) => ({ ...node, text, text_tree: undefined })]])
          );
        }
        letGo(session.row);
        session.saved = true;
        session.out = false;
        session.next = undefined;
        if (next !== undefined) saveNow.current(session, next);
      }
      if (press.act === "reject") for (const row of press.rows) letGo(row);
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
      const acted = press.rows.slice(0, 1);
      const code = refusalCode(error);
      const changed = nodeChangedOf(error);
      const session = press.session;
      if (session !== undefined) {
        const text = session.next ?? session.sent;
        session.sent = text;
        session.out = false;
        session.next = undefined;
        if (changed !== undefined) {
          session.revision = changed.current_revision;
          session.refusedWhileOpen = isOpen(session.row);
        }
        const isUnanswered = endedWithoutVerdict(error);
        const said =
          changed !== undefined
            ? TREE_WORDS.notes.textChanged
            : TREE_WORDS.notes.textUnsaved(
                isUnanswered
                  ? TREE_WORDS.notes.noAnswer
                  : refusalWords(error, TREE_WORDS.notes.refused)
              );
        const held = { note: said, text };
        setUnsaved((before) => new Map(before).set(session.row, held));
        note(acted, undefined);
        if (isUnanswered) {
          void endIfStored(session, held);
          return;
        }
      } else if (changed !== undefined) {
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

  const decide = useCallback(
    (act: "accept" | "reject", row: TreeRow, address: string, decided: NodePatch) => {
      patchRead(client, issueKey, new Map([[address, decided]]));
      send({
        act,
        ops: [withRevision({ node: address, op: act === "accept" ? "settle" : "delete" })],
        rows: [row.id],
        step: { addresses: [address], change: row.node, kind: act, rows: [row.id] },
      });
    },
    [client, issueKey, send, withRevision]
  );

  const accept = useCallback(
    (row: TreeRow) => {
      if (row.address === undefined) return;
      if (row.node.accepted !== undefined) {
        decide("accept", row, row.address, withoutChange);
        return;
      }
      const ops = [withRevision({ node: row.address, op: "settle" })];
      send({
        act: "accept",
        ops,
        rows: [row.id],
        step: { addresses: [row.address], kind: "accept", rows: [row.id] },
      });
    },
    [decide, send, withRevision]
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
      if (row.address === undefined) return;
      if (row.node.accepted !== undefined) {
        decide("reject", row, row.address, acceptedNode);
        return;
      }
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
    [client, decide, issueKey, send, treeNow, withRevision]
  );

  const save = useCallback(
    (session: EditSession, text: string) => {
      const isEmpty = text.trim() === "";
      if (session.out) {
        session.next = isEmpty || text === session.sent ? undefined : text;
        return;
      }
      const waits = session.refusedWhileOpen;
      session.refusedWhileOpen = false;
      if (isEmpty) {
        letGo(session.row);
        return;
      }
      if (!waits && text === session.sent) return;
      const press = waits ? undefined : textPress(session, text);
      session.sent = text;
      reword(session.row, text);
      if (press === undefined) return;
      session.out = true;
      send(press);
    },
    [letGo, reword, send]
  );
  saveNow.current = save;

  const remember = useCallback((step: UndoStep) => {
    setUndoSteps((before) => [step, ...before]);
  }, []);

  const takeBack = useCallback(
    (rows: readonly string[], created: StoredNode) => {
      const id = encodeURIComponent(created.id);
      const request: WriteRequest =
        created.kind === "comment"
          ? { body: {}, method: "DELETE", path: `/api/v2/comments/${id}` }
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
    const { change } = step;
    if (change !== undefined) {
      const ops = step.addresses.map((address) => withRevision({ node: address, op: "restore" }));
      patchRead(client, issueKey, new Map([[nodeAddress(change), () => change]]));
      send({ act: "undo", ops, rows: step.rows, undone: step });
      return;
    }
    const ops: NodeOperation[] = step.addresses.map((address) =>
      step.kind === "text"
        ? withRevision({ node: address, op: "text", text: step.text ?? "" })
        : withRevision({ node: address, op: UNDO_OP[step.kind] ?? "restore" })
    );
    send({ act: "undo", ops, rows: step.rows, undone: step });
  }, [client, forget, issueKey, note, placeOps, send, takeBack, undoSteps, withRevision]);

  const say = useCallback((row: string, words: string | undefined) => note([row], words), [note]);

  const said = useMemo(() => {
    const words = new Map(notes);
    for (const [row, held] of unsaved) words.set(row, held.note);
    return words;
  }, [notes, unsaved]);

  return {
    accept,
    drop,
    move,
    notes: said,
    pending,
    reject,
    remember,
    reopen,
    save,
    say,
    undo,
    undoSteps,
    unsaved,
  };
}
