import type { DocumentJSON } from "@legion/proof-editor";

import type { NodeDispositionContext } from "../outline/node-kind-tables";

export type OwnerMode = NodeDispositionContext["ownerMode"];

/** Strings are Markdown (ordinary text is valid Markdown). Trees retain marks and atoms.
 * The host adapts this value to its native node route; this module defines no HTTP route. */
export type NodeContent = string | DocumentJSON;

export interface NodeText {
  readonly content: NodeContent;
  /** Opaque server precondition. Never parse, trim, or replace it on Retry. */
  readonly revision: string;
}

export type NodeReadAnswer =
  | ({ readonly kind: "read" } & NodeText)
  | { readonly kind: "refused"; readonly reason: string };

export type NodeSaveAnswer =
  | { readonly kind: "saved"; readonly revision: string }
  | { readonly kind: "refused"; readonly reason: string }
  | { readonly kind: "conflict"; readonly reason: string };

/** One node's native read, conditional write, and remote snapshots. A rejected promise is a
 * refusal, not an acknowledgment. The host refreshes the row after an acknowledged write. */
export interface NodeEditorTransport {
  readNode(nodeId: string): Promise<NodeReadAnswer>;
  saveNode(nodeId: string, write: NodeText): Promise<NodeSaveAnswer>;
  /** Remote snapshots exclude this reader's own writes. */
  subscribeRemote?(nodeId: string, onRemote: (change: NodeText) => void): () => void;
}

export type ReadOnlyReason =
  | "document-mode"
  | "transport-unavailable"
  | "read-only"
  | "protected"
  | "closed";

export interface NodeEditGateInput {
  readonly ownerMode: OwnerMode;
  readonly transport: NodeEditorTransport | undefined;
  readonly readOnly?: boolean;
  readonly protectedContent?: boolean;
  readonly isClosed?: boolean;
}

export type NodeEditGate =
  | { readonly editable: true; readonly transport: NodeEditorTransport }
  | { readonly editable: false; readonly reason: ReadOnlyReason };

export function canEditNodeInPlace({
  ownerMode,
  transport,
  readOnly = false,
  protectedContent = false,
  isClosed = false,
}: NodeEditGateInput): NodeEditGate {
  if (ownerMode !== "node") return { editable: false, reason: "document-mode" };
  if (transport === undefined) return { editable: false, reason: "transport-unavailable" };
  if (readOnly) return { editable: false, reason: "read-only" };
  if (protectedContent) return { editable: false, reason: "protected" };
  if (isClosed) return { editable: false, reason: "closed" };
  return { editable: true, transport };
}

export type SavePhase =
  | "ready"
  | "local-dirty"
  | "saving"
  | "saved"
  | "save-refused"
  | "revision-conflict"
  | "recovering";

/** ProseMirror owns selection and undo. The session keeps lossless document snapshots so
 * closing a view, changing tabs, or a failed write cannot erase a draft. */
export interface EditSession {
  readonly phase: SavePhase;
  readonly content: NodeContent;
  readonly document: DocumentJSON | null;
  readonly persisted: NodeText;
  readonly persistedDocument: DocumentJSON | null;
  readonly pending: (NodeText & { readonly document: DocumentJSON | null }) | null;
  /** A refusal keeps the precondition of that attempt, even if a remote snapshot arrives. */
  readonly retryRevision: string | null;
  readonly reason: string | null;
}

export type CaretRequest = number | "end";

export type NodeEditorState =
  | { readonly mode: "reading"; readonly session: EditSession | null; readonly notice: boolean }
  | { readonly mode: "opening"; readonly read: number; readonly caret: CaretRequest }
  | { readonly mode: "open-refused"; readonly reason: string; readonly session: EditSession | null }
  | { readonly mode: "editing"; readonly session: EditSession; readonly caret: CaretRequest };

export const INITIAL_NODE_EDITOR_STATE: NodeEditorState = {
  mode: "reading",
  session: null,
  notice: false,
};

export function sessionOf(state: NodeEditorState): EditSession | null {
  return state.mode === "opening" ? null : state.session;
}

export function sameContent(left: NodeContent, right: NodeContent): boolean {
  return left === right || JSON.stringify(left) === JSON.stringify(right);
}

export function hasDraft(session: EditSession | null): boolean {
  return (
    session !== null &&
    (session.pending !== null || !sameContent(session.content, session.persisted.content))
  );
}

export function withSession(state: NodeEditorState, session: EditSession): NodeEditorState {
  if (state.mode === "opening") return state;
  if (state.mode === "reading" && !hasDraft(session)) return { ...state, session: null };
  return { ...state, session };
}

export function openEditor(
  state: NodeEditorState,
  { read, caret }: { readonly read: number; readonly caret: CaretRequest }
): NodeEditorState {
  if (state.mode === "editing" || state.mode === "opening") return state;
  const session = sessionOf(state);
  return session === null
    ? { mode: "opening", read, caret }
    : { mode: "editing", session, caret };
}

export function completeRead(
  state: NodeEditorState,
  read: number,
  answer: NodeReadAnswer
): NodeEditorState {
  if (state.mode !== "opening" || state.read !== read) return state;
  if (answer.kind === "refused") {
    return { mode: "open-refused", reason: answer.reason, session: null };
  }
  const persisted = { content: answer.content, revision: answer.revision };
  return {
    mode: "editing",
    caret: state.caret,
    session: {
      phase: "ready",
      content: answer.content,
      document: null,
      persisted,
      persistedDocument: null,
      pending: null,
      retryRevision: null,
      reason: null,
    },
  };
}

export function applyLocalContent(
  state: NodeEditorState,
  content: NodeContent,
  document: DocumentJSON
): NodeEditorState {
  const session = sessionOf(state);
  if (session === null || sameContent(document, session.document ?? session.content)) return state;
  let phase: SavePhase = "local-dirty";
  const conflicted = session.phase === "revision-conflict" || session.phase === "recovering";
  if (session.pending !== null) phase = "saving";
  else if (conflicted) phase = session.phase;
  else if (sameContent(content, session.persisted.content)) phase = "ready";
  return withSession(state, {
    ...session,
    content,
    document,
    phase,
    reason: conflicted ? session.reason : null,
  });
}

export function beginSave(
  state: NodeEditorState
): { readonly state: NodeEditorState; readonly write: NonNullable<EditSession["pending"]> } | null {
  const session = sessionOf(state);
  if (session === null || session.phase !== "local-dirty" || session.pending !== null) return null;
  const write = {
    content: session.content,
    revision: session.retryRevision ?? session.persisted.revision,
    document: session.document,
  };
  return { state: withSession(state, { ...session, phase: "saving", pending: write }), write };
}

export function completeSave(
  state: NodeEditorState,
  write: NonNullable<EditSession["pending"]>,
  answer: NodeSaveAnswer
): NodeEditorState {
  const session = sessionOf(state);
  if (session === null || session.pending !== write) return state;
  if (answer.kind !== "saved") {
    return withSession(state, {
      ...session,
      pending: null,
      retryRevision: write.revision,
      phase: answer.kind === "conflict" ? "revision-conflict" : "save-refused",
      reason: answer.reason,
    });
  }
  return withSession(state, {
    ...session,
    persisted: { content: write.content, revision: answer.revision },
    persistedDocument: write.document,
    pending: null,
    retryRevision: null,
    phase: sameContent(session.content, write.content) ? "saved" : "local-dirty",
    reason: null,
  });
}

/** Retry is the same conditional write, not permission to read a new precondition. */
export function retrySave(state: NodeEditorState): NodeEditorState {
  const session = sessionOf(state);
  if (session === null || !["save-refused", "revision-conflict"].includes(session.phase)) {
    return state;
  }
  return withSession(state, { ...session, phase: "local-dirty", reason: null });
}

export function closeEditor(state: NodeEditorState): NodeEditorState {
  const session = sessionOf(state);
  const kept = hasDraft(session) ? session : null;
  if (state.mode === "reading" && state.session === kept && !state.notice) return state;
  return { mode: "reading", session: kept, notice: false };
}

export const NODE_EDITOR_WORDS = Object.freeze({
  box: "Edit text",
  loading: "Loading…",
  saving: "Saving…",
  saved: "Saved",
  merging: "Merging…",
  open_refused: "Cannot open:",
  save_refused: "Not stored:",
  conflict: "Changed elsewhere:",
  merge: "Merge with latest",
  retry: "Retry",
  keep_editing: "Keep editing",
  discard: "Discard",
  overlapping: "This text changed in the same place. Your words are kept.",
  discard_pending: "Wait for the save to finish before discarding these changes.",
  read_only: Object.freeze({
    "document-mode": "Read-only here: edit this text in Documents",
    "transport-unavailable": "Read-only: editing here is not available yet",
    "read-only": "Read-only: you cannot edit this",
    protected: "Protected: this text cannot be edited",
    closed: "Read-only: the issue is closed",
  } as const satisfies Readonly<Record<ReadOnlyReason, string>>),
} as const);

export type NodeEditPhase = "read-only" | "reading" | "opening" | "open-refused" | SavePhase;

const SAVE_WORDS: Readonly<Record<SavePhase, string>> = {
  ready: "",
  "local-dirty": NODE_EDITOR_WORDS.saving,
  saving: NODE_EDITOR_WORDS.saving,
  saved: NODE_EDITOR_WORDS.saved,
  "save-refused": NODE_EDITOR_WORDS.save_refused,
  "revision-conflict": NODE_EDITOR_WORDS.conflict,
  recovering: NODE_EDITOR_WORDS.merging,
};

export function nodeEditorStatus(state: NodeEditorState, gate: NodeEditGate) {
  if (!gate.editable) {
    return {
      phase: "read-only",
      words:
        state.mode === "reading" && state.notice ? NODE_EDITOR_WORDS.read_only[gate.reason] : "",
      reason: null,
      failed: false,
    } as const;
  }
  if (state.mode === "opening") {
    return {
      phase: "opening",
      words: NODE_EDITOR_WORDS.loading,
      reason: null,
      failed: false,
    } as const;
  }
  if (state.mode === "open-refused") {
    return {
      phase: "open-refused",
      words: NODE_EDITOR_WORDS.open_refused,
      reason: state.reason,
      failed: true,
    } as const;
  }
  const { session } = state;
  const failed = session?.phase === "save-refused" || session?.phase === "revision-conflict";
  return {
    phase: state.mode === "editing" ? state.session.phase : "reading",
    words: session === null ? "" : SAVE_WORDS[session.phase],
    reason: failed ? session?.reason ?? null : null,
    failed,
  } as const;
}
