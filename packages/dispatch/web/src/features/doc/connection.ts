import type {
  ConnectionCallbacks,
  ConnectionStatus,
  DocumentConnection,
  PendingState,
} from "@legion/proof-editor/transport";

import { reconnectDelayMs } from "../../api/live-socket";
import { webSocketParameters } from "../../api/request-context";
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

export function pendingNotice(
  connection: ConnectionState,
  pending: PendingState | undefined,
  acknowledgementLate = false
): string | undefined {
  if (pending === undefined) {
    return undefined;
  }
  if (pending.rebuiltAt !== undefined) {
    return `Edits saved in this browser at ${new Date(pending.rebuiltAt).toLocaleString()} could not be applied: the document was rebuilt since.`;
  }
  if (pending.readOnly) {
    return pending.count > 0
      ? `${savedEdits(pending.count)} saved in this browser can't be sent: this document is read-only.`
      : undefined;
  }
  if (!pending.stored) {
    return "Edits typed now will not survive a reload.";
  }
  if (
    (pending.count > 0 && (connection === "offline" || connection === "connecting")) ||
    (awaitsAcknowledgement(connection, pending) && acknowledgementLate)
  ) {
    return `${savedEdits(pending.count)} saved in this browser, not confirmed by Dispatch yet.`;
  }
  return undefined;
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
  // The socket's address names the page's build, its browser and its tab
  // (`webSocketParameters`), as the live socket's address does, since a browser sets no header on
  // a websocket; the provider sends them on each socket it opens, a reconnect's included.
  return (artifactId, callbacks) =>
    createDocumentConnection({
      artifactId,
      callbacks,
      parameters: webSocketParameters(),
      reconnectDelayMs,
      url: wsUrl(artifactId),
    });
}
