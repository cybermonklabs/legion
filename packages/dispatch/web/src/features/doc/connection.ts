import type {
  ConnectionCallbacks,
  ConnectionStatus,
  DocumentConnection,
  PendingState,
} from "@legion/proof-editor/transport";

import { reconnectDelayMs } from "../../api/live-socket";
import { readColorToken } from "../../theme/color-tokens";
import { importWhenOnline } from "../shell/DeploymentResilience";

const PRESENCE_COLOR_TOKENS = [
  "--color-presence-1",
  "--color-presence-2",
  "--color-presence-3",
  "--color-presence-4",
  "--color-presence-5",
  "--color-presence-6",
] as const;

/** What the page shows of a document's connection: the transport's status, or that the document
 *  could not load. */
export type ConnectionState = ConnectionStatus | "failed";
function savedEdits(count: number): string {
  return count === 1 ? "1 edit" : `${count} edits`;
}

/** What the page shows of this browser's unsent edits: the pending store's report, and `refused`,
 *  how many of the person's edits the server's last refusal of an update cost. The connection that
 *  refusal closed is gone, so the page keeps that count. */
export type ShownPending = PendingState & { refused?: number };

/** The notice of a refusal that dropped `pending.refused` edits: the refused edit, then each later
 *  edit that built on it; none when no refusal dropped an edit. */
function refusedNotice(pending: ShownPending): string | undefined {
  const refused = pending.refused ?? 0;
  if (refused === 0) {
    return undefined;
  }
  const refusal = "Your last edit was not saved: it holds content this document does not take.";
  const later = refused - 1;
  if (later === 0) {
    return refusal;
  }
  return later === 1
    ? `${refusal} 1 later edit that builds on it was not saved.`
    : `${refusal} ${later} later edits that build on it were not saved.`;
}

/** Whether the document is connected and the edits this browser keeps for it wait on nothing but
 *  the room's acknowledgement: kept (`stored`), sendable, and not given up for a rebuild. The
 *  notice says so of them only once that wait is late (`pendingNotice`'s
 *  `acknowledgementLate`), which its host times, `SEND_DEADLINE_MS`, from when the oldest edit
 *  still unacknowledged was recorded (`PendingState.oldestAt`, `ConnectionDot`). */
export function awaitsAcknowledgement(
  connection: ConnectionState,
  pending: PendingState | undefined
): boolean {
  return (
    connection === "connected" &&
    pending?.stored === true &&
    pending.count > 0 &&
    !pending.readOnly &&
    pending.rebuiltAt === undefined
  );
}

/** The notice that can outlast later refusals of this page's edits, when one applies: a rebuild's
 *  stands until the document is opened again, a read-only admission's for as long as the
 *  admission, and a browser that cannot open IndexedDB for one connection rarely can for the
 *  next. */
function standingNotice(pending: ShownPending): string | undefined {
  if (pending.rebuiltAt !== undefined) {
    return `Edits saved in this browser at ${new Date(pending.rebuiltAt).toLocaleString()} could not be applied: the document was rebuilt since.`;
  }
  if (pending.readOnly) {
    return pending.count > 0
      ? `${savedEdits(pending.count)} saved in this browser can't be sent: this document is read-only.`
      : undefined;
  }
  return pending.stored ? undefined : "Edits typed now will not survive a reload.";
}

export function pendingNotice(
  connection: ConnectionState,
  pending: ShownPending | undefined,
  acknowledgementLate = false
): string | undefined {
  if (pending === undefined) {
    return undefined;
  }
  const refusal = refusedNotice(pending);
  const standing = standingNotice(pending);
  if (standing !== undefined) {
    return refusal === undefined ? standing : `${standing} ${refusal}`;
  }
  if (
    (pending.count > 0 && (connection === "offline" || connection === "connecting")) ||
    (awaitsAcknowledgement(connection, pending) && acknowledgementLate)
  ) {
    return `${savedEdits(pending.count)} saved in this browser, not confirmed by Dispatch yet.`;
  }
  return refusal;
}

/** The connection's name, followed by the pending-edit notice when there is one. */
export function connectionLabel(
  connection: ConnectionState,
  notice: string | undefined = undefined
): string {
  let label: string;
  switch (connection) {
    case "connecting":
      label = "Connecting to the document…";
      break;
    case "failed":
      label = "The document could not load";
      break;
    default:
      label = connection;
  }
  return notice === undefined ? label : `${label} · ${notice}`;
}

export type ConnectDocument = (
  artifactId: string,
  callbacks: ConnectionCallbacks
) => DocumentConnection;

export function colorForLogin(login: string): string {
  let hash = 0;
  for (const character of login) {
    hash = (hash * 31 + character.charCodeAt(0)) | 0;
  }
  return readColorToken(
    PRESENCE_COLOR_TOKENS[Math.abs(hash) % PRESENCE_COLOR_TOKENS.length] ?? PRESENCE_COLOR_TOKENS[0]
  );
}

export function wsUrl(artifactId: string): string {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${protocol}//${window.location.host}/ws/doc/${encodeURIComponent(artifactId)}`;
}

/**
 * Deletes the edits this browser keeps of the document `artifactId`, every tab's
 * (`deletePendingEdits`), once the page has learned from the server that the document is gone or
 * deleted: every row where `through` is undefined, and otherwise the rows written at a count of
 * the document's deletes that is `through` or lower, the count this page last read. A deleted
 * document's room refuses every update it is sent, so no row reaches the document while it stays
 * deleted, and the document's restore brings it back as it stood at the delete. The first
 * writable admission after that is a new editor with a client id of its own, to which every row
 * an earlier editor left is another client's, and the pending sync applies each such row to the
 * document and sends it, so the room would store the keystrokes it refused while the document was
 * deleted as a person's edits. A row at a higher count was written by a tab that read the
 * document after a restore this page has not heard of, and that tab keeps it. The module loads
 * behind the same boundary as the transport's (`loadDocumentTransport`).
 */
export async function dropPendingEdits(artifactId: string, through?: number): Promise<void> {
  try {
    const { deletePendingEdits } = await importWhenOnline(
      () => import("@legion/proof-editor/transport")
    );
    await deletePendingEdits(artifactId, through);
  } catch (error) {
    console.error("Could not delete pending browser edits for a removed document", error);
  }
}

/**
 * The count of each document's deletes that this tab's editor last read with the document's text
 * (`ArtifactText.delete_count`), by artifact id, which the editor records as its admission read
 * answers (`ProofDocument`). It is what a read that finds the document deleted drops the kept
 * edits through: the editor's own admission read, in any later mount, and the document's deleted
 * page (`DeletedDocument`), which no read it learns the delete from tells a count.
 */
const readDeleteCounts = new Map<string, number>();

/** Records `count` as the count of the document `artifactId`'s deletes this tab last read. */
export function recordDeleteCount(artifactId: string, count: number): void {
  readDeleteCounts.set(artifactId, count);
}

/** The count of the document `artifactId`'s deletes this tab last read, or undefined: none read. */
export function lastReadDeleteCount(artifactId: string): number | undefined {
  return readDeleteCounts.get(artifactId);
}

// Hocuspocus and Yjs load with the first document that connects, not with the issue route: the
// same lazy boundary `createEditor` puts around the editor itself. The connect they resolve to is
// synchronous, so a host has one place to react to the connection.
export async function loadDocumentTransport(): Promise<ConnectDocument> {
  const { createDocumentConnection } = await importWhenOnline(
    () => import("@legion/proof-editor/transport")
  );
  return (artifactId, callbacks) =>
    createDocumentConnection({ artifactId, callbacks, reconnectDelayMs, url: wsUrl(artifactId) });
}
