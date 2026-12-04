import type { HocuspocusProvider } from "@hocuspocus/provider";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import { DOCUMENT_DELETED_CLOSE_CODE } from "@legion/contracts/dispatch-api-limits";
import type { Awareness } from "y-protocols/awareness";
import type { Doc } from "yjs";

import { reconnectDelayMs } from "../../api/live-socket";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { PendingState, PendingSync } from "./pending-sync";

const presenceColors = ["#0284c7", "#7c3aed", "#c2410c", "#047857", "#be123c", "#4338ca"] as const;

export type ConnectionState = "connecting" | "connected" | "offline" | "failed";
function savedEdits(count: number): string {
  return count === 1 ? "1 edit" : `${count} edits`;
}

export function pendingNotice(
  connection: ConnectionState,
  pending: PendingState | undefined
): string | undefined {
  if (pending === undefined) {
    return undefined;
  }
  if (pending.rebuiltAt !== undefined) {
    return `Edits saved in this browser at ${new Date(pending.rebuiltAt).toLocaleString()} could not be applied: the document was rebuilt since.`;
  }
  if (pending.readOnly && pending.count > 0) {
    return `${savedEdits(pending.count)} saved in this browser can't be sent: this document is read-only.`;
  }
  if (connection === "offline" || connection === "connecting") {
    if (!pending.stored) {
      return "Edits typed now will not survive a reload.";
    }
    if (pending.count > 0) {
      return `${savedEdits(pending.count)} saved in this browser, not sent yet.`;
    }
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

export interface DocumentConnection {
  readonly awareness: Awareness;
  readonly doc: Doc;
  destroy(): void;
  /**
   * Has the server decide a read-only admission again: the server decides a socket's admission
   * once, as it connects, so this closes a socket admitted read-only, the provider reconnects as
   * it does after any close the server makes, and the new socket's admission reaches
   * `onAdmission` and the pending sync. A socket admitted writable keeps its admission. A socket
   * the server has not answered yet may be one the provider opened after the server's own close,
   * which the server admits as it decides now, so its answer decides: a read-only one closes it,
   * unreported. Closing that socket regardless would cost a second reconnect, and its draw.
   */
  readmit(): void;
}

export interface ConnectionCallbacks {
  /** V, the schema version of the editor this connection serves: its manifest's `version`. */
  schemaVersion: number;
  /** R, the highest `since` among the elements that editor may create (`schemaCreatable`). */
  schemaCreatable: number;
  /**
   * How many times the document had been deleted when the admission's read of its text answered
   * (`ArtifactText.delete_count`), sent with every socket this connection opens, so the server
   * refuses a socket whose count is below the document's: the document was deleted after this
   * page read it, and what the page holds of it, or kept of it in IndexedDB, is not the
   * document's to store. `undefined` when that answer carried none, a server of the build
   * before; the socket then sends none and the server admits it as before.
   */
  deleteCount: number | undefined;
  onAdmission(readOnly: boolean): void;
  /**
   * Fires when the server refuses the socket because the stored document is outside the Proof
   * schema. The connection has stopped reconnecting; a fresh read decides what comes next.
   */
  onOutsideSchema(): void;
  /**
   * Fires when the server closes the socket with `DOCUMENT_DELETED_CLOSE_CODE`: the document was
   * deleted after this connection's read of it, or the socket joined a room that did not hold the
   * document that read answered. The connection has stopped reconnecting, since the provider would
   * send the same count, and the same copy of the document, again; the host drops the connection
   * and its copy and reads the document again, which opens a new connection with the count of that
   * read. That connection's sweep drops the edits the browser kept at a lower count
   * (`deleteStalePendingEdits`), and no other.
   */
  onDeletedSinceOpened(): void;
  onStatus(state: ConnectionState): void;
  /** Reports browser-held edits as IndexedDB changes or this admission's restore completes. */
  onPending(state: PendingState): void;
  /** Fires once, when the server's first sync completes after admission. */
  onSynced(): void;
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
  return presenceColors[Math.abs(hash) % presenceColors.length] ?? presenceColors[0];
}

export function isSchemaReadOnly(scope: string | undefined): boolean {
  return scope === "readonly";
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
 * an earlier editor left is another client's, and `pending-sync.ts` applies each such row to the
 * document and sends it, so the room would store the keystrokes it refused while the document was
 * deleted as a person's edits. A row at a higher count was written by a tab that read the
 * document after a restore this page has not heard of, and that tab keeps it. The module loads
 * behind the same boundary as the transport's, which imports it too.
 */
export async function dropPendingEdits(artifactId: string, through?: number): Promise<void> {
  try {
    const { deletePendingEdits } = await importWhenOnline(() => import("./pending-edits"));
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
  const [
    { HocuspocusProvider, HocuspocusProviderWebsocket },
    { Doc },
    { deleteStalePendingEdits, openPendingEdits },
    { startPendingSync },
  ] = await importWhenOnline(() =>
    Promise.all([
      import("@hocuspocus/provider"),
      import("yjs"),
      import("./pending-edits"),
      import("./pending-sync"),
    ])
  );
  return (artifactId, callbacks) => {
    const doc = new Doc();
    let destroyed = false;
    // Whether any admission has been handed to the pending sync: the first one's restore ends in
    // the host's `onSynced`.
    let announced = false;
    let provider: HocuspocusProvider;
    // `connect: false` below means this class cannot instantiate a socket until `sync` is assigned
    // after the provider exists; the explicit `websocket.connect()` is deliberately last.
    let sync: PendingSync | undefined;
    // The socket the server last answered (its Authenticated frame), and whether it admitted that
    // socket read-only.
    let admitted: { readOnly: boolean; socket: WebSocket } | undefined;
    // The socket a readmit found unanswered: a read-only answer closes it (`readmit`). It may name
    // a socket that closed before it answered; no later socket can equal that one, so each later
    // socket is judged by its own admission, as if no readmit had found it.
    let readmitOnAnswer: WebSocket | undefined;
    const WebSocketPolyfill = class extends globalThis.WebSocket {
      constructor(url: string, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener("open", () => {
          // The provider waits `initialDelay` before the first try of every `connect()`, and
          // calls `connect()` again whenever a socket the server had answered closes: the
          // server's close (a restart or roll closes every tab's socket at the same moment) and
          // the provider's own silent-socket check alike. So the page's first connect waits
          // nothing, and once a socket has opened, the reconnect after it waits a fresh draw of
          // the spread. The provider refuses a fractional delay. Tries that fail inside one
          // `connect()` keep the provider's own jittered backoff.
          websocket.setConfiguration({ initialDelay: Math.floor(reconnectDelayMs(0)) });
          sync?.socketOpened();
        });
      }

      override send(data: Parameters<WebSocket["send"]>[0]): void {
        super.send(data);
        if (data instanceof Uint8Array) {
          sync?.frameWritten(data);
        }
      }
    };
    // The server decides admission from these when it accepts the socket. A server that predates
    // `schema_creatable` ignores that parameter, and one that predates `delete_count` ignores
    // that one. The count is left out, not sent as a word, when the read that opened this
    // connection answered none: the server then admits the socket as it did before the parameter.
    const websocket = new HocuspocusProviderWebsocket({
      WebSocketPolyfill,
      connect: false,
      parameters: {
        schema_creatable: callbacks.schemaCreatable,
        schema_version: callbacks.schemaVersion,
        ...(callbacks.deleteCount === undefined ? {} : { delete_count: callbacks.deleteCount }),
      },
      url: wsUrl(artifactId),
    });
    // Every admission's restore waits for its own socket's authentication and SyncStep2 alike,
    // whichever comes last; Dispatch's server queues its SyncStep2 before it reads the socket's
    // token, so the authentication does. A writable admission restores the rows other tabs stored,
    // judging each against this document; before the reconnect's sync applies, the document lacks
    // what the server took meanwhile, so a row that builds on it would look as if it were typed
    // against a rebuilt history and be dropped. The provider reports each once per socket: `synced`
    // only as `isSynced` changes, which a close resets, and `authenticated` once per Authenticated
    // frame, which the server sends once in answer to the one token each socket sends. So this
    // hands the pending sync one admission per socket, and `synced()` takes a repeated one as a
    // no-op all the same.
    const notifyAdmitted = () => {
      if (!provider.isSynced || !provider.isAuthenticated) {
        return;
      }
      const restoring = sync?.synced().catch((error: unknown) => {
        console.error("Could not restore this document's pending browser edits", error);
      });
      if (announced) {
        return;
      }
      announced = true;
      void restoring?.then(() => {
        if (!destroyed) {
          callbacks.onSynced();
        }
      });
    };
    provider = new HocuspocusProvider({
      document: doc,
      name: artifactId,
      onAuthenticated: () => {
        const readOnly = isSchemaReadOnly(provider.authorizedScope);
        const socket = websocket.webSocket;
        if (socket !== null && socket === readmitOnAnswer) {
          readmitOnAnswer = undefined;
          if (readOnly) {
            // A read-only answer on a socket the readmit found unanswered: the provider
            // reconnects, and the next socket's admission is the one the host is told of.
            socket.close();
            return;
          }
        }
        if (socket !== null) {
          admitted = { readOnly, socket };
        }
        // Whether the admission is read-only decides from here on whether the editor takes typing
        // and whether the pending sync stores a local update as a person's edit.
        sync?.authenticated(readOnly);
        callbacks.onAdmission(readOnly);
        notifyAdmitted();
      },
      onClose: ({ event }) => {
        // Hocuspocus answers every other close by reconnecting. These two are the server's
        // decisions, so the provider stops here and the host reads the document again: the
        // stored document is outside the Proof schema (`DOCUMENT_SCHEMA_CLOSE_CODE`), or it was
        // deleted after this connection's read of it (`DOCUMENT_DELETED_CLOSE_CODE`), whose
        // count a reconnect would send again.
        if (event.code === DOCUMENT_SCHEMA_CLOSE_CODE) {
          provider.disconnect();
          callbacks.onOutsideSchema();
        } else if (event.code === DOCUMENT_DELETED_CLOSE_CODE) {
          provider.disconnect();
          callbacks.onDeletedSinceOpened();
        }
      },
      onMessage: ({ event }) => {
        if (event.data instanceof ArrayBuffer) {
          void sync?.frameReceived(new Uint8Array(event.data));
        }
      },
      onStatus: ({ status }) => callbacks.onStatus(status === "disconnected" ? "offline" : status),
      // The provider sets `isSynced` before it reports a change: `true` once the socket's
      // SyncStep2 has been applied, `false` as the socket closes, before `onClose` above runs.
      onSynced: notifyAdmitted,
      // Each document owns its socket. A transport's destroy closes this provider and then the
      // websocket itself, so its connection checker and reconnect attempt cannot outlive it.
      preserveConnection: false,
      // The server decides admission again from the token when the provider authenticates, and
      // that answer replaces the first. A server that predates `schema_creatable` compares the
      // whole token with its own schema version, so the token stays the version alone: any other
      // token would make every socket of that server read-only.
      token: String(callbacks.schemaVersion),
      websocketProvider: websocket,
    });
    const awareness = provider.awareness;
    if (awareness === null) {
      provider.destroy();
      websocket.destroy();
      doc.destroy();
      throw new Error("Dispatch document provider did not create awareness.");
    }
    sync = startPendingSync({
      doc,
      onChange: callbacks.onPending,
      remoteOrigin: provider,
      // The rows the browser kept of this document at a lower count of deletes than the read that
      // opened this connection answered are dropped before the store opens, so no row is restored
      // first: a tab that closed before the server's `DOCUMENT_DELETED_CLOSE_CODE` reached it
      // left what its person typed while the document was deleted, and the restore that brought
      // the document back would let this load send it. A drop that fails leaves no store, and
      // the sync then restores nothing.
      store: deleteStalePendingEdits(artifactId, callbacks.deleteCount).then(() =>
        openPendingEdits(artifactId, doc.clientID, callbacks.deleteCount)
      ),
    });
    void websocket.connect();
    return {
      awareness,
      destroy() {
        if (destroyed) {
          return;
        }
        destroyed = true;
        sync?.destroy();
        provider.destroy();
        websocket.destroy();
        doc.destroy();
      },
      doc,
      readmit() {
        const socket = websocket.webSocket;
        // With no socket, the provider's next one connects after this call.
        if (destroyed || socket === null) {
          return;
        }
        if (admitted === undefined || admitted.socket !== socket) {
          readmitOnAnswer = socket;
          return;
        }
        if (admitted.readOnly) {
          socket.close();
        }
      },
    };
  };
}
