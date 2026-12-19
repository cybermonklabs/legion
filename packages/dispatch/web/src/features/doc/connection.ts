import type {
  ConnectionCallbacks,
  ConnectionStatus,
  DocumentConnection,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";

import { reconnectDelayMs } from "../../api/live-socket";
import { readColorToken } from "../../theme/color-tokens";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { countDocumentWork } from "./document-counters";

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

/** Pending reports are read at the header, so typing need not redraw the document or toolbar. Each
 *  report is the pending store's, with the counts of the server's last refusal of an update
 *  (`ShownPending`), which outlive the connection that refusal closed. */
export interface PendingReports {
  read(): ShownPending | undefined;
  subscribe(listener: () => void): () => void;
}

export function createPendingReports(): PendingReports & {
  report(pending: PendingState | undefined): void;
  refused(edits: Pick<RefusalOutcome, "dropped" | "kept"> | undefined): void;
} {
  let pending: PendingState | undefined;
  let refusal: Pick<RefusalOutcome, "dropped" | "kept"> | undefined;
  let shown: ShownPending | undefined;
  const listeners = new Set<() => void>();
  const publish = () => {
    shown =
      pending === undefined || refusal === undefined
        ? pending
        : { ...pending, refused: refusal.dropped, refusedKept: refusal.kept };
    for (const listener of listeners) listener();
  };
  return {
    read: () => shown,
    subscribe: (listener: () => void) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    report: (next: PendingState | undefined) => {
      pending = next;
      publish();
    },
    refused: (edits: Pick<RefusalOutcome, "dropped" | "kept"> | undefined) => {
      refusal = edits;
      publish();
    },
  };
}

function savedEdits(count: number): string {
  return count === 1 ? "1 edit" : `${count} edits`;
}

/** What the page shows of this browser's unsent edits: the pending store's report, `refused`, how
 *  many of the person's edits the server's last refusal of an update cost, and `refusedKept`, how
 *  many of those the store keeps, all of them where it is absent. The connection that refusal
 *  closed is gone, so the page keeps both counts. */
export type ShownPending = PendingState & { refused?: number; refusedKept?: number };

/** Which of a refusal's `refused` edits the store keeps, `kept` of them, said of the edits the
 *  notice names: undefined where it keeps none. */
function keptWords(refused: number, kept: number): string | undefined {
  if (kept === 0) {
    return undefined;
  }
  if (kept < refused) {
    return `${kept} of them ${kept === 1 ? "is" : "are"} kept in this browser.`;
  }
  if (refused === 1) {
    return "It is kept in this browser.";
  }
  return refused === 2 ? "Both are kept in this browser." : "All are kept in this browser.";
}

/** The notice of a refusal that cost `pending.refused` edits: the refused edit, then each later
 *  edit that built on it, then which of them this browser keeps as rows the page cannot send,
 *  which the kept edits' link shows (`KeptEditsLink`); none when no refusal cost an edit. */
function refusedNotice(pending: ShownPending): string | undefined {
  const refused = pending.refused ?? 0;
  if (refused === 0) {
    return undefined;
  }
  const later = refused - 1;
  const words = [
    "Your last edit was not saved: it holds content this document does not take.",
    later === 0
      ? undefined
      : later === 1
        ? "1 later edit that builds on it was not saved either."
        : `${later} later edits that build on it were not saved either.`,
    keptWords(refused, Math.min(pending.refusedKept ?? refused, refused)),
  ];
  return words.filter((sentence) => sentence !== undefined).join(" ");
}

/** Whether the document is connected and the edits this browser keeps for it wait on nothing but
 *  the room's acknowledgement: kept (`stored`), sendable, and some held. A row the page keeps but
 *  cannot send, one that parks or one stamped below the document's count of deletes, is no such
 *  edit, and `PendingState.count` leaves it out. The notice says so of them only once that wait
 *  is late (`pendingNotice`'s `acknowledgementLate`), which its host times, `SEND_DEADLINE_MS`,
 *  from when the oldest edit still unacknowledged was recorded (`PendingState.oldestAt`,
 *  `ConnectionDot`). */
export function awaitsAcknowledgement(
  connection: ConnectionState,
  pending: PendingState | undefined
): boolean {
  return (
    connection === "connected" && pending?.stored === true && pending.count > 0 && !pending.readOnly
  );
}

/** The notice that can outlast later refusals of this page's edits, when one applies: a read-only
 *  admission's stands for as long as the admission, and a browser that cannot open IndexedDB for
 *  one connection rarely can for the next. */
function standingNotice(pending: ShownPending): string | undefined {
  if (pending.readOnly) {
    return pending.count > 0
      ? `${savedEdits(pending.count)} saved in this browser can't be sent: this document is read-only.`
      : undefined;
  }
  return pending.stored ? undefined : "Edits typed now will not survive a reload.";
}

/** The notice of the edits this browser holds for the document that the page can send, and of a
 *  refusal that cost the person edits. The rows it keeps and cannot send are reached by their own
 *  link (`KeptEditsLink`). */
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

// Hocuspocus and Yjs load with the first document that connects, not with the issue route: the
// same lazy boundary `createEditor` puts around the editor itself. The connect they resolve to is
// synchronous, so a host has one place to react to the connection.
export async function loadDocumentTransport(): Promise<ConnectDocument> {
  const { createDocumentConnection } = await importWhenOnline(
    () => import("@legion/proof-editor/transport")
  );
  return (artifactId, callbacks) =>
    createDocumentConnection({
      artifactId,
      callbacks,
      countConstruction: countDocumentWork,
      reconnectDelayMs,
      url: wsUrl(artifactId),
    });
}
