import {
  applyLocalContent,
  beginSave,
  type CaretRequest,
  closeEditor,
  completeRead,
  completeSave,
  INITIAL_NODE_EDITOR_STATE,
  NODE_EDITOR_WORDS,
  type NodeEditorState,
  type NodeEditorTransport,
  type NodeText,
  openEditor,
  retrySave,
  sessionOf,
  withSession,
} from "./node-editor-state";
import type { RichNodeEditor, RichSnapshot } from "./rich-node-editor";

export interface NodeEditorSession {
  getSnapshot(): NodeEditorState;
  subscribe(listener: () => void): () => void;
  enter(caret: CaretRequest): void;
  refuseEntry(): void;
  attach(editor: RichNodeEditor): void;
  detach(editor: RichNodeEditor): void;
  change(snapshot: RichSnapshot): void;
  save(): void;
  retry(): void;
  recover(): void;
  remote(change: NodeText): void;
  close(): void;
  discard(): void;
  setEditable(editable: boolean): void;
  failEditor(error: unknown): void;
}

// Transport identity is the host boundary. A draft survives view unmounts and navigation, but
// cannot appear in a different host's session, or in another node, even with the same revision.
const sessions = new WeakMap<NodeEditorTransport, Map<string, NodeEditorSession>>();

export function nodeEditorSession(nodeId: string, transport: NodeEditorTransport | undefined) {
  if (transport === undefined) return createSession(nodeId, transport);
  let nodes = sessions.get(transport);
  if (nodes === undefined) {
    nodes = new Map();
    sessions.set(transport, nodes);
  }
  let session = nodes.get(nodeId);
  if (session === undefined) {
    session = createSession(nodeId, transport);
    nodes.set(nodeId, session);
  }
  return session;
}

function reasonOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function createSession(
  nodeId: string,
  transport: NodeEditorTransport | undefined
): NodeEditorSession {
  let state: NodeEditorState = INITIAL_NODE_EDITOR_STATE;
  let reads = 0;
  let editable = false;
  let editor: RichNodeEditor | null = null;
  const listeners = new Set<() => void>();
  const waiting: NodeText[] = [];
  const commit = (next: NodeEditorState): void => {
    if (next === state) return;
    state = next;
    for (const listener of listeners) listener();
  };
  const save = (): void => {
    if (!editable || transport === undefined || editor?.view.composing) return;
    const begun = beginSave(state);
    if (begun === null) return;
    commit(begun.state);
    const { write } = begun;
    void transport.saveNode(nodeId, { content: write.content, revision: write.revision }).then(
      (answer) => {
        commit(completeSave(state, write, answer));
        save();
      },
      (error: unknown) => {
        commit(completeSave(state, write, { kind: "refused", reason: reasonOf(error) }));
      }
    );
  };
  const remote = (change: NodeText): void => {
    const session = sessionOf(state);
    if (session === null || change.revision === session.persisted.revision) return;
    if (editor === null || editor.view.composing) {
      waiting.push(change);
      return;
    }
    try {
      const merged = editor.merge(
        session.persistedDocument ?? session.persisted.content,
        change.content
      );
      if (merged === null) {
        commit(
          withSession(state, {
            ...session,
            phase: "revision-conflict",
            reason: NODE_EDITOR_WORDS.overlapping,
          })
        );
        return;
      }
      const isStored = merged.stored;
      let phase = session.phase;
      if (session.pending !== null) phase = "saving";
      else if (phase !== "save-refused" && phase !== "revision-conflict") {
        phase = isStored ? "ready" : "local-dirty";
      }
      commit(
        withSession(state, {
          ...session,
          content: isStored ? change.content : merged.content,
          document: merged.document,
          persisted: change,
          persistedDocument: merged.persistedDocument,
          phase,
        })
      );
      save();
    } catch (error) {
      commit(
        withSession(state, {
          ...session,
          phase: "revision-conflict",
          reason: reasonOf(error),
        })
      );
    }
  };
  return {
    getSnapshot: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    enter(caret) {
      if (!editable || transport === undefined) return;
      if (state.mode === "opening" || state.mode === "editing") return;
      reads += 1;
      const read = reads;
      const next = openEditor(state, { read, caret });
      commit(next);
      if (next.mode !== "opening") return;
      void transport.readNode(nodeId).then(
        (answer) => commit(completeRead(state, read, answer)),
        (error: unknown) =>
          commit(completeRead(state, read, { kind: "refused", reason: reasonOf(error) }))
      );
    },
    refuseEntry() {
      commit({ mode: "reading", session: sessionOf(state), notice: true });
    },
    attach(next) {
      editor = next;
      const session = sessionOf(state);
      if (session !== null) {
        const snapshot = next.snapshot();
        commit(
          withSession(state, {
            ...session,
            document: snapshot.document,
            persistedDocument:
              session.persistedDocument ?? next.parse(session.persisted.content).toJSON(),
          })
        );
      }
      for (const change of waiting.splice(0)) remote(change);
    },
    detach(previous) {
      if (editor === previous) editor = null;
    },
    change(snapshot) {
      commit(applyLocalContent(state, snapshot.content, snapshot.document));
      save();
    },
    save() {
      for (const change of waiting.splice(0)) remote(change);
      save();
    },
    retry() {
      commit(retrySave(state));
      save();
    },
    recover() {
      const session = sessionOf(state);
      if (!editable || transport === undefined || session?.phase !== "revision-conflict") return;
      commit(withSession(state, { ...session, phase: "recovering", reason: null }));
      void transport.readNode(nodeId).then(
        (answer) => {
          const current = sessionOf(state);
          if (current?.phase !== "recovering") return;
          if (answer.kind === "refused") {
            commit(
              withSession(state, { ...current, phase: "revision-conflict", reason: answer.reason })
            );
            return;
          }
          // This is a separate, explicit merge action. Retry itself never reaches this read.
          commit(
            withSession(state, {
              ...current,
              phase: "local-dirty",
              reason: null,
              retryRevision: null,
            })
          );
          remote(answer);
          save();
        },
        (error: unknown) => {
          const current = sessionOf(state);
          if (current?.phase === "recovering") {
            commit(
              withSession(state, {
                ...current,
                phase: "revision-conflict",
                reason: reasonOf(error),
              })
            );
          }
        }
      );
    },
    remote,
    close() {
      commit(closeEditor(state));
      if (sessionOf(state) === null) waiting.length = 0;
    },
    discard() {
      const session = sessionOf(state);
      if (session === null || session.pending !== null) return;
      // The view is rebuilt on next entry, so Discard cannot leave an undo of the discarded draft.
      editor?.setEditable(false);
      commit(INITIAL_NODE_EDITOR_STATE);
      waiting.length = 0;
    },
    setEditable(next) {
      editable = next;
      if (!next) {
        commit(closeEditor(state));
        if (sessionOf(state) === null) waiting.length = 0;
      } else {
        save();
      }
    },
    failEditor(error) {
      commit({ mode: "open-refused", session: sessionOf(state), reason: reasonOf(error) });
    },
  };
}
