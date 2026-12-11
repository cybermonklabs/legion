/**
 * The one-node editor's states and the scoped write path it edits through (R7).
 *
 * A node is edited where its view draws it, and the editor holds that node's text alone: it reads
 * the node through `NodeEditorTransport.readNode`, saves it through `saveNode` against the
 * revision it read, and takes another client's change through `subscribeRemote`. Nothing here
 * reads or writes a neighbouring node or a whole document, and nothing falls back to the
 * document editor: a node whose owner keeps its body as a document (D5), or whose scoped write
 * path is not there yet, stays read-only (`canEditNodeInPlace`).
 *
 * Two machines run side by side. The view (`NodeEditorState.mode`) is what the row draws:
 *
 * - `reading`: the row draws its words. Entry opens the editor (`openEditor`).
 * - `opening`: the node read is out; the row still draws its words.
 * - `open-refused`: the read refused or failed (`node-edit/open-refused`); the row keeps its
 *   words and says why, and no editor exists.
 * - `editing`: the editor holds the node's text as the read answered it
 *   (`node-edit/read-completes`).
 *
 * The session (`EditSession.phase`) is how the reader's words stand against the stored node:
 *
 * - `ready`: the words are the stored ones.
 * - `local-dirty`: the reader changed them and no save is out.
 * - `saving`: a save is out (`node-edit/local-to-pending`); words typed meanwhile wait for its
 *   answer and go in the next save.
 * - `saved`: the save's acknowledgment named the revision the node now has
 *   (`node-edit/acknowledged-save`).
 * - `save-refused`: the save was refused (`node-edit/save-refused`); the words stay, and the
 *   reader's next edit saves again.
 * - `revision-conflict`: the node changed since the revision the save was made against
 *   (`node-edit/revision-conflict`); the words stay until the reader merges them with the latest
 *   read (`beginRecovery`).
 * - `recovering`: that read is out.
 *
 * Undo is the reader's own (`node-edit/two-client-and-undo`): it reverts the reader's last edit
 * and keeps every change another client made since. Escape returns to `reading` and the focus
 * to the row (`node-edit/escape-to-row`); a session whose words are not stored yet is kept, so
 * the next entry goes on with it rather than losing it.
 *
 * Every transition is a pure function of the state; `NodeEditor.tsx` runs the reads and writes
 * the states ask for.
 */

import type { NodeDispositionContext } from "../outline/node-kind-tables";

/** How the node's owner keeps its body: as nodes, which this editor edits, or as a document. */
export type OwnerMode = NodeDispositionContext["ownerMode"];

/** The node's text and the revision the server holds it at. */
export interface NodeText {
  readonly content: string;
  readonly revision: string;
}

/** What the node read answers: the node's text and revision, or the server's reason it refused. */
export type NodeReadAnswer =
  | { readonly kind: "read"; readonly content: string; readonly revision: string }
  | { readonly kind: "refused"; readonly reason: string };

/** What a node save answers: the revision the server stored the text at, a refusal with its
 *  reason, or a refusal because the node changed since the revision the save was made against. */
export type NodeSaveAnswer =
  | { readonly kind: "saved"; readonly revision: string }
  | { readonly kind: "refused"; readonly reason: string }
  | { readonly kind: "conflict"; readonly reason: string };

/**
 * The node write path, scoped to one node: each call names the node and carries that node's text
 * alone. The host writes it over the server's node routes, through the page's write store, and
 * refreshes what the row draws from its own read once a save lands. A promise that rejects reads
 * as a refusal, its error's message the reason.
 */
export interface NodeEditorTransport {
  readNode(nodeId: string): Promise<NodeReadAnswer>;
  /** Stores `write.content` as the node's text if the node still has `write.revision`. */
  saveNode(nodeId: string, write: NodeText): Promise<NodeSaveAnswer>;
  /** Calls `onRemote` with the node's text and revision after each change another client
   *  makes, never after this reader's own save, until the returned function is called. */
  subscribeRemote?(nodeId: string, onRemote: (change: NodeText) => void): () => void;
}

/** Why a node stays read-only. */
export type ReadOnlyReason =
  | "document-mode"
  | "transport-unavailable"
  | "read-only"
  | "protected"
  | "closed";

export interface NodeEditGateInput {
  readonly ownerMode: OwnerMode;
  readonly transport: NodeEditorTransport | undefined;
  /** The reader may not edit this node. */
  readonly readOnly?: boolean;
  /** The node is a protected block. */
  readonly protectedContent?: boolean;
  /** The node's issue is closed. */
  readonly isClosed?: boolean;
}

export type NodeEditGate =
  | { readonly editable: true; readonly transport: NodeEditorTransport }
  | { readonly editable: false; readonly reason: ReadOnlyReason };

/**
 * Whether the node is edited in place, and through which transport. A document-mode owner keeps
 * its body read-only (D5), and so does a node with no scoped write path: neither opens the
 * document editor in its place, nor an editor that keeps words it cannot store.
 */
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

/** A replacement of the text from `from` to `to` by `insert`, in UTF-16 offsets. */
export interface TextEdit {
  readonly from: number;
  readonly to: number;
  readonly insert: string;
}

export function applyTextEdit(text: string, edit: TextEdit): string {
  if (edit.from < 0 || edit.to < edit.from || edit.to > text.length) {
    throw new RangeError(
      `Edit ${edit.from}-${edit.to} lies outside a text of length ${text.length}.`
    );
  }
  return text.slice(0, edit.from) + edit.insert + text.slice(edit.to);
}

/**
 * The one edit that turns `before` into `after`, or null where they are equal. `caret`, the
 * caret's offset in `after`, places a change among repeated characters: the change ends at the
 * caret, as typing and deleting leave it.
 */
export function diffText(before: string, after: string, caret?: number): TextEdit | null {
  if (before === after) return null;
  const shorter = Math.min(before.length, after.length);
  const grown = Math.max(0, after.length - before.length);
  const limit = caret === undefined ? shorter : Math.min(shorter, Math.max(0, caret - grown));
  let prefix = 0;
  while (prefix < limit && before.charCodeAt(prefix) === after.charCodeAt(prefix)) prefix += 1;
  let suffix = 0;
  while (
    suffix < shorter - prefix &&
    before.charCodeAt(before.length - 1 - suffix) === after.charCodeAt(after.length - 1 - suffix)
  ) {
    suffix += 1;
  }
  return {
    from: prefix,
    to: before.length - suffix,
    insert: after.slice(prefix, after.length - suffix),
  };
}

/**
 * Where `position` stands after `edit`. A position at the edge of the replaced stretch, or inside
 * it, goes before the inserted text when `assoc` is -1 and after it when `assoc` is 1.
 */
export function mapPosition(position: number, edit: TextEdit, assoc: -1 | 1): number {
  if (position < edit.from || (position === edit.from && assoc < 0)) return position;
  if (position > edit.to || (position === edit.to && assoc > 0)) {
    return position + edit.insert.length - (edit.to - edit.from);
  }
  return assoc < 0 ? edit.from : edit.from + edit.insert.length;
}

/**
 * `edit`, made against the same text as `over`, moved to apply after `over`. Two insertions at
 * one place keep `edit`'s text before `over`'s on side "before" and after it on side "after"; a
 * replacement never takes in text `over` inserted at either of its edges.
 */
export function transformEdit(edit: TextEdit, over: TextEdit, side: "before" | "after"): TextEdit {
  const insertion = edit.from === edit.to;
  const from = mapPosition(edit.from, over, insertion && side === "before" ? -1 : 1);
  const to = insertion ? from : Math.max(from, mapPosition(edit.to, over, -1));
  return { from, to, insert: edit.insert };
}

/** What one undo puts back: the stretch from `from` to `to` of the current text, which the
 *  reader's edits wrote, replaced by `restore`, the text those edits replaced. */
export interface UndoEntry {
  readonly from: number;
  readonly to: number;
  readonly restore: string;
}

/** The most undo steps a session keeps; an older step is let go. */
export const UNDO_DEPTH = 100;

function mapEntry(entry: UndoEntry, edit: TextEdit): UndoEntry {
  const from = mapPosition(entry.from, edit, 1);
  const to = Math.max(from, mapPosition(entry.to, edit, -1));
  return { from, to, restore: entry.restore };
}

/** Whether `edit` changes text strictly inside `entry`'s stretch, which mapping cannot follow
 *  exactly; an edit at either edge maps exactly. */
function cuts(entry: UndoEntry, edit: TextEdit): boolean {
  if (edit.from === edit.to) return entry.from < edit.from && edit.from < entry.to;
  if (entry.from === entry.to) return edit.from < entry.from && entry.from < edit.to;
  return Math.max(entry.from, edit.from) < Math.min(entry.to, edit.to);
}

/**
 * The undo steps after the reader's `edit` of `before`. An edit that touches the last step's
 * stretch joins that step, so a run of typing or deleting undoes as one; any other edit is a step
 * of its own. A step the edit cuts into, and every step under it, is let go, since no undo could
 * put it back exactly.
 */
function recordLocalEdit(
  undo: readonly UndoEntry[],
  edit: TextEdit,
  before: string
): readonly UndoEntry[] {
  const top = undo.at(-1);
  const below = undo.slice(0, -1);
  let kept = 0;
  below.forEach((entry, at) => {
    if (cuts(entry, edit)) kept = at + 1;
  });
  const steps = below.slice(kept).map((entry) => mapEntry(entry, edit));
  if (top !== undefined && edit.from <= top.to && edit.to >= top.from) {
    const from = Math.min(top.from, edit.from);
    const reach = Math.max(top.to, edit.to);
    steps.push({
      from,
      to: reach + edit.insert.length - (edit.to - edit.from),
      restore: before.slice(from, top.from) + top.restore + before.slice(top.to, reach),
    });
  } else {
    if (top !== undefined) steps.push(mapEntry(top, edit));
    steps.push({
      from: edit.from,
      to: edit.from + edit.insert.length,
      restore: before.slice(edit.from, edit.to),
    });
  }
  return steps.slice(-UNDO_DEPTH);
}

export type SavePhase =
  | "ready"
  | "local-dirty"
  | "saving"
  | "saved"
  | "save-refused"
  | "revision-conflict"
  | "recovering";

/** The reader's words for one node against the node as stored. */
export interface EditSession {
  readonly phase: SavePhase;
  /** What the editor holds. */
  readonly text: string;
  /** The text and revision the server holds, as far as this reader knows. */
  readonly persisted: NodeText;
  /** The save that is out: the text sent and the revision it was sent against. */
  readonly pending: NodeText | null;
  readonly undo: readonly UndoEntry[];
  /** The server's reason for the last refusal or conflict. */
  readonly reason: string | null;
}

/** Where the caret goes as the editor opens: an offset in the node's text, or its end. */
export type CaretRequest = number | "end";

export type NodeEditorState =
  | {
      readonly mode: "reading";
      /** A session whose words are not stored yet, kept for the next entry. */
      readonly session: EditSession | null;
      /** The reader asked to edit a node that stays read-only. */
      readonly notice: boolean;
    }
  | { readonly mode: "opening"; readonly read: number; readonly caret: CaretRequest }
  | { readonly mode: "open-refused"; readonly reason: string }
  | { readonly mode: "editing"; readonly session: EditSession; readonly caret: CaretRequest };

export const INITIAL_NODE_EDITOR_STATE: NodeEditorState = {
  mode: "reading",
  session: null,
  notice: false,
};

/** The session the state holds, open or kept. */
export function sessionOf(state: NodeEditorState): EditSession | null {
  return state.mode === "editing" || state.mode === "reading" ? state.session : null;
}

/** `state` holding `session`; a closed editor lets a session go once its words are stored and
 *  no save is out. */
function withSession(state: NodeEditorState, session: EditSession): NodeEditorState {
  if (state.mode === "editing") return { ...state, session };
  if (state.mode !== "reading") return state;
  const stored = session.pending === null && session.text === session.persisted.content;
  return { ...state, session: stored ? null : session };
}

/** The phase after the editor's text changed by the reader's hand (an edit or an undo). */
function afterOwnChange(
  session: EditSession,
  text: string,
  undo: readonly UndoEntry[]
): EditSession {
  if (session.pending !== null) return { ...session, text, undo, phase: "saving" };
  if (session.phase === "revision-conflict" || session.phase === "recovering") {
    return { ...session, text, undo };
  }
  if (text === session.persisted.content) {
    return {
      ...session,
      text,
      undo,
      phase: session.phase === "saved" ? "saved" : "ready",
      reason: null,
    };
  }
  return { ...session, text, undo, phase: "local-dirty", reason: null };
}

/** The reader's words moved onto `latest`: the change another client made since the stored text
 *  this reader knew is applied to the editor's text, and the reader's own changes stay. */
function rebase(session: EditSession, latest: NodeText): Pick<EditSession, "text" | "undo"> {
  const remote = diffText(session.persisted.content, latest.content);
  if (remote === null) return { text: session.text, undo: session.undo };
  const own = diffText(session.persisted.content, session.text);
  const edit = own === null ? remote : transformEdit(remote, own, "before");
  return {
    text: applyTextEdit(session.text, edit),
    undo: session.undo.map((entry) => mapEntry(entry, edit)),
  };
}

/** Entry: a kept session goes on as it was; otherwise the node is read (`read` names that read,
 *  so an answer to an earlier one is ignored). */
export function openEditor(
  state: NodeEditorState,
  { read, caret }: { readonly read: number; readonly caret: CaretRequest }
): NodeEditorState {
  if (state.mode === "reading" && state.session !== null) {
    return { mode: "editing", session: state.session, caret };
  }
  if (state.mode === "reading" || state.mode === "open-refused") {
    return { mode: "opening", read, caret };
  }
  return state;
}

/** The node read answered: the editor holds the node's text as read, against the read's
 *  revision, or the row says why it stays read-only. */
export function completeRead(
  state: NodeEditorState,
  read: number,
  answer: NodeReadAnswer
): NodeEditorState {
  if (state.mode !== "opening" || state.read !== read) return state;
  if (answer.kind === "refused") return { mode: "open-refused", reason: answer.reason };
  const persisted = { content: answer.content, revision: answer.revision };
  return {
    mode: "editing",
    caret: state.caret,
    session: {
      phase: "ready",
      text: answer.content,
      persisted,
      pending: null,
      undo: [],
      reason: null,
    },
  };
}

/** Entry on a node that stays read-only: the row says why, and nothing opens. */
export function refuseEntry(state: NodeEditorState): NodeEditorState {
  return { mode: "reading", session: sessionOf(state), notice: true };
}

/** The reader's edit of the editor's text. */
export function applyLocalEdit(state: NodeEditorState, edit: TextEdit): NodeEditorState {
  if (state.mode !== "editing") return state;
  const { session } = state;
  const text = applyTextEdit(session.text, edit);
  if (text === session.text) return state;
  return withSession(
    state,
    afterOwnChange(session, text, recordLocalEdit(session.undo, edit, session.text))
  );
}

/** Undoes the reader's last edit, keeping every change another client made since. */
export function undoLocalEdit(state: NodeEditorState): NodeEditorState {
  if (state.mode !== "editing") return state;
  const { session } = state;
  const top = session.undo.at(-1);
  if (top === undefined) return state;
  const edit = { from: top.from, to: top.to, insert: top.restore };
  const undo = session.undo.slice(0, -1).map((entry) => mapEntry(entry, edit));
  return withSession(state, afterOwnChange(session, applyTextEdit(session.text, edit), undo));
}

/** Another client's change, as the node's text and revision after it. A revision this reader
 *  already holds changes nothing. */
export function applyRemoteEdit(state: NodeEditorState, change: NodeText): NodeEditorState {
  const session = sessionOf(state);
  if (session === null || change.revision === session.persisted.revision) return state;
  const moved = rebase(session, change);
  const next = { ...session, ...moved, persisted: change };
  if (
    session.pending !== null ||
    session.phase === "save-refused" ||
    session.phase === "revision-conflict" ||
    session.phase === "recovering"
  ) {
    return withSession(state, next);
  }
  const phase: SavePhase =
    moved.text !== change.content ? "local-dirty" : session.phase === "saved" ? "saved" : "ready";
  return withSession(state, { ...next, phase });
}

/** Starts the save the session needs, if it needs one and none is out: the editor's text against
 *  the revision this reader knows the node has. */
export function beginSave(
  state: NodeEditorState
): { readonly state: NodeEditorState; readonly write: NodeText } | null {
  const session = sessionOf(state);
  if (session === null || session.phase !== "local-dirty" || session.pending !== null) return null;
  const write = { content: session.text, revision: session.persisted.revision };
  return { state: withSession(state, { ...session, phase: "saving", pending: write }), write };
}

/** The answer to `write`, the save that was out. */
export function completeSave(
  state: NodeEditorState,
  write: NodeText,
  answer: NodeSaveAnswer
): NodeEditorState {
  const session = sessionOf(state);
  if (session === null || session.pending !== write) return state;
  if (answer.kind === "saved") {
    return withSession(state, {
      ...session,
      persisted: { content: write.content, revision: answer.revision },
      pending: null,
      phase: session.text === write.content ? "saved" : "local-dirty",
      reason: null,
    });
  }
  return withSession(state, {
    ...session,
    pending: null,
    phase: answer.kind === "conflict" ? "revision-conflict" : "save-refused",
    reason: answer.reason,
  });
}

/** The reader merges their words with the latest stored text after a revision conflict: the
 *  node is read again. */
export function beginRecovery(state: NodeEditorState): NodeEditorState {
  if (state.mode !== "editing" || state.session.phase !== "revision-conflict") return state;
  return withSession(state, { ...state.session, phase: "recovering", reason: null });
}

/** The read the merge asked for answered: the reader's words move onto the latest text and
 *  revision, to be saved against it, or the conflict stands with the read's reason. */
export function completeRecovery(state: NodeEditorState, answer: NodeReadAnswer): NodeEditorState {
  const session = sessionOf(state);
  if (session === null || session.phase !== "recovering") return state;
  if (answer.kind === "refused") {
    return withSession(state, { ...session, phase: "revision-conflict", reason: answer.reason });
  }
  const latest = { content: answer.content, revision: answer.revision };
  const moved = rebase(session, latest);
  return withSession(state, {
    ...session,
    ...moved,
    persisted: latest,
    phase: moved.text === latest.content ? "ready" : "local-dirty",
    reason: null,
  });
}

/** Back to reading. A session whose words are not stored yet, or whose save is still out, is
 *  kept for the next entry. */
export function closeEditor(state: NodeEditorState): NodeEditorState {
  const reading: NodeEditorState = { mode: "reading", session: null, notice: false };
  const session = sessionOf(state);
  return session === null ? reading : withSession(reading, session);
}

/** The words the editor's own lines say. The read-only lines name why the node stays read-only
 *  and where its text is edited, if anywhere. */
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
  read_only: Object.freeze({
    "document-mode": "Read-only here: edit this text in Documents",
    "transport-unavailable": "Read-only: editing here comes with the write path",
    "read-only": "Read-only: you cannot edit this",
    protected: "Protected: this text cannot be edited",
    closed: "Read-only: the issue is closed",
  } as const satisfies Readonly<Record<ReadOnlyReason, string>>),
} as const);

/** The state the editor's root names (`data-node-edit-state`). */
export type NodeEditPhase = "read-only" | "reading" | "opening" | "open-refused" | SavePhase;

/** What the editor's status line says, and whether it offers the merge. */
export interface NodeEditorStatus {
  readonly phase: NodeEditPhase;
  /** The editor's own words; "" for none. */
  readonly words: string;
  /** The server's reason, drawn after the words. */
  readonly reason: string | null;
  readonly failed: boolean;
  readonly merge: boolean;
}

const SAVE_WORDS: Readonly<Record<SavePhase, string>> = {
  ready: "",
  "local-dirty": NODE_EDITOR_WORDS.saving,
  saving: NODE_EDITOR_WORDS.saving,
  saved: NODE_EDITOR_WORDS.saved,
  "save-refused": NODE_EDITOR_WORDS.save_refused,
  "revision-conflict": NODE_EDITOR_WORDS.conflict,
  recovering: NODE_EDITOR_WORDS.merging,
};

export function nodeEditorStatus(state: NodeEditorState, gate: NodeEditGate): NodeEditorStatus {
  if (!gate.editable) {
    const asked = state.mode === "reading" && state.notice;
    return {
      phase: "read-only",
      words: asked ? NODE_EDITOR_WORDS.read_only[gate.reason] : "",
      reason: null,
      failed: false,
      merge: false,
    };
  }
  if (state.mode === "opening") {
    return {
      phase: "opening",
      words: NODE_EDITOR_WORDS.loading,
      reason: null,
      failed: false,
      merge: false,
    };
  }
  if (state.mode === "open-refused") {
    return {
      phase: "open-refused",
      words: NODE_EDITOR_WORDS.open_refused,
      reason: state.reason,
      failed: true,
      merge: false,
    };
  }
  const { session } = state;
  if (session === null)
    return { phase: "reading", words: "", reason: null, failed: false, merge: false };
  const failed = session.phase === "save-refused" || session.phase === "revision-conflict";
  return {
    phase: state.mode === "editing" ? session.phase : "reading",
    words: SAVE_WORDS[session.phase],
    reason: failed ? session.reason : null,
    failed,
    merge: state.mode === "editing" && session.phase === "revision-conflict",
  };
}
