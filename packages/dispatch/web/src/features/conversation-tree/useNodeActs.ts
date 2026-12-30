import { type InfiniteData, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useState } from "react";

import { ApiError, api, type WriteRequest } from "../../api/client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type AssembledTree, checksServingOnly, isRemoved, type TreeRow } from "./assemble";
import {
  type ConversationNode,
  type ConversationPage,
  conversationTreeKey,
  NODE_CHANGED,
  type NodeOperation,
  type NodeOperationResult,
  type NodeOperationsAnswer,
  nodeAddress,
  type StateOperation,
  sendNodeOperations,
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

export const REQUIREMENT_HAS_CHECKS = "REQUIREMENT_HAS_CHECKS";
export const NODE_OPERATION_INPUT = "NODE_OPERATION_INPUT";

const UNDO_OP: Partial<Record<UndoStep["kind"], StateOperation>> = {
  accept: "unsettle",
  reopen: "settle",
};

export type ActKind = "accept" | "move" | "reject" | "reopen" | "text" | "undo";

/** Where a row stands: under this node, after this one of its children, and, for a check, the
 *  requirements it serves there. */
export interface NodePlace {
  readonly under: string;
  readonly after?: string;
  readonly serves?: readonly string[];
}

export interface UndoStep {
  readonly kind: Exclude<ActKind, "undo"> | "create";
  readonly rows: readonly string[];
  readonly addresses: readonly string[];
  readonly text?: string;
  readonly created?: StoredNode & { readonly line: string };
  /** Where the row stood before a move, so Ctrl+Z puts it back. */
  readonly place?: NodePlace;
  /** The write that takes this act back where node-operations cannot: a post's or a question's
   *  own route. */
  readonly request?: WriteRequest;
  /** The kind of row that write makes again: Dispatch has no undelete for a post or a question, so
   *  Ctrl+Z writes a new one, and the row it comes back as is the new one's. */
  readonly remakes?: LineKind;
}

export interface EditSession {
  readonly row: string;
  readonly address: string;
  /** A post or a question the reader wrote: its words go through its own route, not a node op. */
  readonly stored?: StoredNode;
  readonly original: string;
  revision: string | undefined;
  saved: boolean;
  sent: string;
  refused: string | undefined;
}

interface Press {
  readonly act: ActKind;
  readonly ops: readonly NodeOperation[];
  readonly request?: WriteRequest;
  readonly rows: readonly string[];
  readonly step?: UndoStep;
  /** The step this press takes back, so the row it brings back is selected. */
  readonly undone?: UndoStep;
  readonly session?: EditSession;
}

/** What a press's write answered: node-operations' results, or what a post's or a question's own
 *  route answered. */
type PressAnswer = { readonly nodes: NodeOperationsAnswer } | { readonly made: unknown };

export interface NodeActs {
  readonly notes: ReadonlyMap<string, string>;
  readonly pending: ReadonlySet<string>;
  readonly undoSteps: readonly UndoStep[];
  accept(row: TreeRow): void;
  /** Takes the row away: a proposal through node-operations, a post or a question through its own
   *  route, with the write that puts it back where it stood. */
  drop(row: TreeRow, gone: WriteRequest | undefined, again: WriteRequest | undefined): void;
  /** Moves the row's node to its new place, with the place it came from for Ctrl+Z. */
  move(row: TreeRow, address: string, to: NodePlace, back: NodePlace): void;
  reject(row: TreeRow): void;
  /** Puts an accepted proposal back to wait for the person, with Ctrl+Z to accept it again. */
  reopen(row: TreeRow): void;
  /** What a key or a menu item could not do, said on the row the reader is on. */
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
  client.setQueryData<InfiniteData<ConversationPage, string | null>>(
    conversationTreeKey(issueKey),
    (data) =>
      data === undefined
        ? data
        : {
            ...data,
            pages: data.pages.map((page) => ({
              ...page,
              nodes: page.nodes.map((node) => patches.get(nodeAddress(node))?.(node) ?? node),
            })),
          }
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
  forget,
  onTextRefused,
  onUndone,
}: {
  readonly issueKey: string;
  readonly treeNow: RefObject<AssembledTree>;
  readonly forget: (line: string) => void;
  /** A refused edit keeps the writer's words: the row opens its field again on them. */
  readonly onTextRefused?: (session: EditSession, text: string) => void;
  /** Ctrl+Z brought this row back: the reader is on it again, as before the act. */
  readonly onUndone?: (row: string) => void;
}): NodeActs {
  const client = useQueryClient();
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
          press.session.refused = undefined;
        }
      }
      note(press.rows, undefined);
      const step = press.step;
      if (step !== undefined && press.session?.saved !== true) {
        setUndoSteps((before) => [step, ...before]);
      }
      if (press.session !== undefined) press.session.saved = true;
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
      const refusedText = press.ops.find((op) => op.op === "text")?.text;
      if (press.act === "text" && press.session !== undefined && refusedText !== undefined) {
        onTextRefused?.(press.session, refusedText);
      }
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
      } else if (press.act === "move" && code === NODE_OPERATION_INPUT) {
        /** The server refuses to move a reply, which the read does not mark: it says so, and the
            row keeps its place. */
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
      const moved: NodeOperation = withRevision({
        node: address,
        op: "move",
        under: place.under,
        ...(place.after === undefined ? {} : { after: place.after }),
      });
      return place.serves === undefined
        ? [moved]
        : [moved, { node: address, op: "set", serves: place.serves }];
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
          ops: [withRevision({ node: row.address, op: "delete" })],
          rows: [row.id],
          step: { addresses: [row.address], kind: "reject", rows: [row.id] },
        });
        return;
      }
      send({
        act: "reject",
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

  const save = useCallback(
    (session: EditSession, text: string) => {
      const own = session.stored;
      if (own !== undefined) {
        const request = editRequest(own, text);
        const back = editRequest(own, session.original);
        if (request === undefined) return;
        session.sent = text;
        send({
          act: "text",
          ops: [],
          request,
          rows: [session.row],
          session,
          step: {
            addresses: [session.address],
            kind: "text",
            ...(back === undefined ? {} : { request: back }),
            rows: [session.row],
            text: session.original,
          },
        });
        return;
      }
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
        .send(request, { key: crypto.randomUUID() })
        .then(
          () => note(rows, undefined),
          (error: unknown) => note(rows, refusalWords(error, TREE_WORDS.notes.refused))
        )
        .finally(() => {
          hold(rows, false);
          void readAgain();
        });
    },
    [hold, note, readAgain]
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
    const ops: NodeOperation[] = step.addresses.map((address) =>
      step.kind === "text"
        ? withRevision({ node: address, op: "text", text: step.text ?? "" })
        : withRevision({ node: address, op: UNDO_OP[step.kind] ?? "restore" })
    );
    send({ act: "undo", ops, rows: step.rows, undone: step });
  }, [forget, placeOps, send, takeBack, undoSteps, withRevision]);

  const say = useCallback((row: string, words: string | undefined) => note([row], words), [note]);

  return {
    accept,
    drop,
    move,
    notes,
    pending,
    reject,
    remember,
    reopen,
    save,
    say,
    undo,
    undoSteps,
  };
}
