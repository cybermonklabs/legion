import { type RefObject, useEffect, useRef, useState } from "react";

import type { NodeSaveAnswer } from "../node-editor/node-editor-state";
import type { OutlineHost } from "../outline/outline-source";
import {
  answerFromError,
  buildGraphNodeMenu,
  type CreateAnswer,
  confirmingDelete,
  countAnswered,
  type DeleteAnswer,
  type DeleteWrite,
  type DraftSend,
  type DraftStep,
  type DraftWhere,
  type DryRunAnswer,
  deleteAdmitted,
  deleteAnswered,
  deleteCancelled,
  deleteConfirmed,
  deletePicked,
  draftCancelled,
  draftCreated,
  draftOpened,
  draftRetried,
  draftSaved,
  draftTyped,
  droppedCounts,
  entryEnabled,
  type GraphEditState,
  type GraphEditTransport,
  type GraphNodeFacts,
  IDLE_MOVES,
  INITIAL_GRAPH_EDIT_STATE,
  type MoveAnswer,
  type MoveDirection,
  type MoveWrite,
  moveAnswered,
  movePressLine,
  moveRequested,
  moveRetried,
  type NoAnswer,
  type RetypeAnswer,
  type RetypeKind,
  type RetypeWrite,
  retypeOptions,
  type StructuralRefusal,
  type StructuralRetry,
  structuralRefusal,
  withEntry,
  withMember,
} from "./graph-editing-model";

export interface GraphEditingOptions {
  /** Structural acts run in Graph alone, including when the caret is in a node editor. */
  readonly view: OutlineHost;
  readonly reader: string | undefined;
  /** No transport means read-only, never a document-editor fallback. The host implements this
   *  with the supported node operations through the page's persistent write store. */
  readonly transport: GraphEditTransport | undefined;
  /** Re-read every loaded page after each accepted write, or a 412/404/NODE_GONE answer.
   *  The host retains its paging extent and reads approval changes from their events. */
  readonly onReread: () => void;
  /** Remove only the nodes the server holds gone, keeping comments, messages and child issues
   *  where the read puts them; focus the nearest surviving row. */
  readonly onGone: (nodeId: string) => void;
  /** Focus this stored identity once the refreshed row is drawn. */
  readonly onFocusNode: (nodeId: string) => void;
  /** Unfold the new parent after an accepted indent. */
  readonly onUnfold: (nodeId: string) => void;
}

export interface GraphEditingActions {
  openMenu(facts: GraphNodeFacts, placementKey: string): void;
  closeMenu(): void;
  retryCount(facts: GraphNodeFacts): void;
  pickDelete(facts: GraphNodeFacts): void;
  confirmDelete(nodeId: string): void;
  cancelDelete(nodeId: string): void;
  move(facts: GraphNodeFacts, direction: MoveDirection): void;
  retype(facts: GraphNodeFacts, kind: RetypeKind): void;
  openDraft(facts: GraphNodeFacts, where: DraftWhere): void;
  typeDraft(text: string): void;
  retryDraft(): void;
  cancelDraft(): void;
  retry(nodeId: string): void;
}

export interface GraphEditing extends GraphEditingActions {
  readonly ready: boolean;
  readonly state: GraphEditState;
}

/**
 * Mount once for a Graph, not once per placement: one node can have several rows, and its queue
 * must survive a changed placement key. The ref is updated before React redraws, so rapid keys
 * cannot start concurrent moves or duplicate a confirm. A queued move starts only after the
 * preceding answer returns its new placement version.
 */
export function useGraphEditing(options: GraphEditingOptions): GraphEditing {
  const [state, setState] = useState<GraphEditState>(INITIAL_GRAPH_EDIT_STATE);
  const held = useRef(state);
  const latest = useRef(options);
  const mounted = useRef(true);
  latest.current = options;
  const [actions] = useState(() => editingActions(held, latest, mounted, setState));
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  return { ...actions, ready: options.view === "graph" && options.transport !== undefined, state };
}

function editingActions(
  held: RefObject<GraphEditState>,
  latest: RefObject<GraphEditingOptions>,
  mounted: RefObject<boolean>,
  draw: (state: GraphEditState) => void
): GraphEditingActions {
  let countRun = 0;
  const commit = (state: GraphEditState): void => {
    held.current = state;
    if (mounted.current) draw(state);
  };
  const transportFor = (facts: GraphNodeFacts): GraphEditTransport | undefined => {
    if (latest.current.view !== "graph" || facts.ownerMode !== "node") return undefined;
    return latest.current.transport;
  };
  const refused = (
    nodeId: string,
    refusal: StructuralRefusal,
    retry: StructuralRetry | undefined,
    dropped = 0
  ): void => {
    const state = held.current;
    const notice = { dropped, kind: "refused" as const, refusal, retry };
    const gone = refusal.effect === "gone" ? nodeId : state.gone;
    let menu = state.menu;
    if (refusal.effect === "gone" && menu?.nodeId === nodeId) menu = undefined;
    commit({ ...state, gone, menu, notices: withEntry(state.notices, nodeId, notice) });
    if (refusal.effect === "gone") latest.current.onGone(nodeId);
    else latest.current.onFocusNode(nodeId);
    if (refusal.effect !== "keep") latest.current.onReread();
  };

  const sendMove = async (transport: GraphEditTransport, write: MoveWrite): Promise<void> => {
    let answer: MoveAnswer | NoAnswer;
    try {
      answer = await transport.moveNode(write);
    } catch (error) {
      answer = answerFromError(error);
    }
    if (!mounted.current) return;
    const state = held.current;
    const result = moveAnswered(state.moves.get(write.nodeId) ?? IDLE_MOVES, write, answer);
    if (!result.current) return;
    commit({ ...state, moves: withEntry(state.moves, write.nodeId, result.queue) });
    if (result.refusal !== undefined) {
      refused(write.nodeId, result.refusal, { act: "move", write }, result.dropped);
      return;
    }
    const parent = answer.kind === "moved" ? (answer.parentId ?? write.under) : undefined;
    if (write.direction === "indent" && parent !== undefined) latest.current.onUnfold(parent);
    latest.current.onReread();
    if (result.send !== undefined) void sendMove(transport, result.send);
  };

  const sendRetype = async (transport: GraphEditTransport, write: RetypeWrite): Promise<void> => {
    let answer: RetypeAnswer | NoAnswer;
    try {
      answer = await transport.retypeNode(write);
    } catch (error) {
      answer = answerFromError(error);
    }
    if (!mounted.current) return;
    const state = held.current;
    commit({ ...state, retyping: withMember(state.retyping, write.nodeId, false) });
    if (answer.kind !== "retyped") {
      refused(write.nodeId, structuralRefusal(answer), { act: "retype", write });
      return;
    }
    latest.current.onReread();
    latest.current.onFocusNode(write.nodeId);
  };

  const sendCount = async (
    transport: GraphEditTransport,
    nodeId: string,
    run: number
  ): Promise<void> => {
    let answer: DryRunAnswer | NoAnswer;
    try {
      answer = await transport.dryRunDelete(nodeId);
    } catch (error) {
      answer = answerFromError(error);
    }
    if (!mounted.current) return;
    const state = held.current;
    const next = countAnswered(state.removes.get(nodeId), run, answer);
    if (next === state.removes.get(nodeId)) return;
    commit({ ...state, removes: withEntry(state.removes, nodeId, next) });
    if (next?.phase === "count-refused" && next.refusal.effect !== "keep") {
      refused(nodeId, next.refusal, undefined);
    }
  };

  const sendDelete = async (transport: GraphEditTransport, write: DeleteWrite): Promise<void> => {
    let answer: DeleteAnswer | NoAnswer;
    try {
      answer = await transport.deleteNode(write);
    } catch (error) {
      answer = answerFromError(error);
    }
    if (!mounted.current) return;
    const state = held.current;
    const result = deleteAnswered(state.removes.get(write.nodeId), answer);
    if (!result.current) return;
    commit({
      ...state,
      gone: result.taken ? write.nodeId : state.gone,
      removes: withEntry(state.removes, write.nodeId, result.state),
    });
    if (result.taken) {
      latest.current.onGone(write.nodeId);
      latest.current.onReread();
    } else if (result.refusal !== undefined) {
      refused(write.nodeId, result.refusal, { act: "delete", write });
    }
  };

  const applyDraft = (result: DraftStep): void => {
    if (result.draft === held.current.draft && result.send === undefined) return;
    commit({ ...held.current, draft: result.draft });
    if (result.send !== undefined) void sendDraft(result.send);
  };
  const sendDraft = async (send: DraftSend): Promise<void> => {
    const transport = latest.current.transport;
    if (transport === undefined) return;
    if (send.kind === "create") {
      let answer: CreateAnswer | NoAnswer;
      try {
        answer = await transport.createNode(send.write);
      } catch (error) {
        answer = answerFromError(error);
      }
      if (!mounted.current) return;
      const result = draftCreated(held.current.draft, send.write, answer);
      if (!result.current) return;
      applyDraft(result);
      if (answer.kind === "created") {
        latest.current.onReread();
      } else if (
        result.draft.phase === "create-refused" &&
        result.draft.refusal.effect !== "keep"
      ) {
        latest.current.onReread();
      }
      return;
    }
    let answer: NodeSaveAnswer;
    try {
      answer = await transport.saveNode(send.nodeId, send.write);
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      answer = { kind: "refused", reason };
    }
    if (!mounted.current) return;
    const result = draftSaved(held.current.draft, send.write, answer);
    if (!result.current) return;
    applyDraft(result);
    if (answer.kind === "saved") latest.current.onReread();
  };

  return {
    openMenu(facts, placementKey) {
      if (latest.current.view !== "graph") return;
      if (buildGraphNodeMenu(facts, undefined).length === 0) return;
      const state = held.current;
      if (state.menu?.placementKey === placementKey || confirmingDelete(state) !== undefined) {
        return;
      }
      const menu = { nodeId: facts.nodeId, placementKey };
      let removes = droppedCounts(state.removes);
      const transport = transportFor(facts);
      const count = transport !== undefined && deleteAdmitted(facts);
      if (count) removes = withEntry(removes, facts.nodeId, { phase: "counting", run: ++countRun });
      commit({ ...state, menu, removes });
      if (count && transport !== undefined) void sendCount(transport, facts.nodeId, countRun);
    },
    closeMenu() {
      const state = held.current;
      if (state.menu !== undefined) {
        commit({ ...state, menu: undefined, removes: droppedCounts(state.removes) });
      }
    },
    retryCount(facts) {
      const state = held.current;
      const transport = transportFor(facts);
      const remove = state.removes.get(facts.nodeId);
      if (transport === undefined || !deleteAdmitted(facts) || remove?.phase === "counting") return;
      const run = ++countRun;
      const removes = withEntry(state.removes, facts.nodeId, { phase: "counting" as const, run });
      commit({ ...state, removes });
      void sendCount(transport, facts.nodeId, run);
    },
    pickDelete(facts) {
      if (transportFor(facts) === undefined || !deleteAdmitted(facts)) return;
      const state = held.current;
      if (confirmingDelete(state) !== undefined) return;
      const remove = state.removes.get(facts.nodeId);
      if (remove?.phase !== "counted") return;
      const removes = withEntry(droppedCounts(state.removes), facts.nodeId, deletePicked(remove));
      commit({ ...state, menu: undefined, removes });
    },
    confirmDelete(nodeId) {
      const transport = latest.current.transport;
      if (latest.current.view !== "graph" || transport === undefined) return;
      const state = held.current;
      const result = deleteConfirmed(nodeId, state.removes.get(nodeId));
      if (result === undefined) return;
      commit({ ...state, removes: withEntry(state.removes, nodeId, result.state) });
      void sendDelete(transport, result.write);
    },
    cancelDelete(nodeId) {
      const state = held.current;
      const remove = deleteCancelled(state.removes.get(nodeId));
      commit({ ...state, removes: withEntry(state.removes, nodeId, remove) });
    },
    move(facts, direction) {
      if (latest.current.view !== "graph" || facts.ownerMode !== "node") return;
      const state = held.current;
      const queue = state.moves.get(facts.nodeId) ?? IDLE_MOVES;
      const sentence = movePressLine(facts, direction, queue);
      if (sentence !== undefined) {
        const notice = { kind: "said" as const, sentence };
        commit({ ...state, notices: withEntry(state.notices, facts.nodeId, notice) });
        return;
      }
      const transport = transportFor(facts);
      if (transport === undefined) return;
      if (facts.placement === undefined) return;
      const under = direction === "indent" ? facts.position.previousId : undefined;
      const result = moveRequested(queue, facts.nodeId, direction, facts.placement, under);
      commit({
        ...state,
        moves: withEntry(state.moves, facts.nodeId, result.queue),
        notices: withEntry(state.notices, facts.nodeId, undefined),
      });
      if (result.send !== undefined) void sendMove(transport, result.send);
    },
    retype(facts, kind) {
      const transport = transportFor(facts);
      if (transport === undefined || !entryEnabled(facts, "retype")) return;
      const state = held.current;
      const option = retypeOptions(facts).find((one) => one.kind === kind);
      if (state.retyping.has(facts.nodeId) || option?.enabled !== true) return;
      commit({
        ...state,
        menu: undefined,
        notices: withEntry(state.notices, facts.nodeId, undefined),
        removes: droppedCounts(state.removes),
        retyping: withMember(state.retyping, facts.nodeId, true),
      });
      const write: RetypeWrite = { attribute: option.attribute, kind, nodeId: facts.nodeId };
      void sendRetype(transport, write);
    },
    openDraft(facts, where) {
      if (transportFor(facts) === undefined) return;
      if (!entryEnabled(facts, where === "below" ? "new-below" : "new-under")) return;
      const state = held.current;
      if (state.draft.phase !== "closed" && state.draft.phase !== "empty") return;
      commit({
        ...state,
        draft: draftOpened(facts, where),
        menu: undefined,
        removes: droppedCounts(state.removes),
      });
    },
    typeDraft(text) {
      if (latest.current.view !== "graph" || latest.current.transport === undefined) return;
      applyDraft(draftTyped(held.current.draft, text, latest.current.reader));
    },
    retryDraft() {
      if (latest.current.view !== "graph" || latest.current.transport === undefined) return;
      applyDraft(draftRetried(held.current.draft, latest.current.reader));
    },
    cancelDraft() {
      const result = draftCancelled(held.current.draft);
      commit({ ...held.current, draft: result.draft });
      if (result.created !== undefined) latest.current.onFocusNode(result.created);
    },
    retry(nodeId) {
      const transport = latest.current.transport;
      if (latest.current.view !== "graph" || transport === undefined) return;
      const state = held.current;
      const notice = state.notices.get(nodeId);
      if (notice?.kind !== "refused" || !notice.refusal.notMade) return;
      if (notice.retry === undefined) return;
      const { retry } = notice;
      const notices = withEntry(state.notices, nodeId, undefined);
      if (retry.act === "move") {
        const result = moveRetried(state.moves.get(nodeId) ?? IDLE_MOVES, retry.write);
        if (result.send === undefined) return;
        commit({ ...state, moves: withEntry(state.moves, nodeId, result.queue), notices });
        void sendMove(transport, result.send);
      } else if (retry.act === "retype") {
        if (state.retyping.has(nodeId)) return;
        commit({ ...state, notices, retyping: withMember(state.retyping, nodeId, true) });
        void sendRetype(transport, retry.write);
      } else if (confirmingDelete(state) === undefined) {
        const { expected_count: count, placement_seq: placement } = retry.write;
        const remove = { count, moved: false, phase: "confirming" as const, placement };
        commit({ ...state, notices, removes: withEntry(state.removes, nodeId, remove) });
      }
    },
  };
}
