import type { CreationHoldShown } from "@legion/contracts/dispatch-api-limits";
import type {
  ConnectionCallbacks,
  ConnectionStatus,
  DocumentConnection,
  PendingState,
} from "@legion/proof-editor/transport";

import { reconnectDelayMs } from "../../api/live-socket";
import { readColorToken } from "../../theme/color-tokens";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { heldEditWords } from "./creation-hold-words";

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

/** What the page shows of this browser's unsent edits: the pending store's report, `refused`, how
 *  many of the person's edits the server's last refusal of an update cost, `refusedKept`, how many
 *  of those are kept, all of them where it is absent, `refusedKeptInTab`, how many of the kept
 *  ones only this tab's memory keeps, which a reload loses, none where it is absent, and
 *  `refusedHeld`, what held creation where that refusal was the creation hold's. The connection
 *  that refusal closed is gone, so the page keeps them. */
export type ShownPending = PendingState & {
  refused?: number;
  refusedHeld?: CreationHoldShown;
  refusedKept?: number;
  refusedKeptInTab?: number;
};

/** Which of a refusal's `refused` edits are kept, `kept` of them, `inTab` of those only in this
 *  tab's memory, said of the edits the notice names. */
function keptWords(refused: number, kept: number, inTab: number): string {
  if (kept === 0) {
    if (refused === 1) {
      return "It could not be kept in this browser.";
    }
    return refused === 2
      ? "Neither could be kept in this browser."
      : "None could be kept in this browser.";
  }
  if (inTab > 0 && inTab < kept) {
    const inBrowser = kept - inTab;
    return `${inBrowser} of them ${inBrowser === 1 ? "is" : "are"} kept in this browser and ${inTab} in this tab.`;
  }
  const place = inTab === 0 ? "this browser" : "this tab";
  if (kept < refused) {
    return `${kept} of them ${kept === 1 ? "is" : "are"} kept in ${place}.`;
  }
  if (refused === 1) {
    return `It is kept in ${place}.`;
  }
  return refused === 2 ? `Both are kept in ${place}.` : `All are kept in ${place}.`;
}

/** The notice of a refusal that cost `pending.refused` edits: the refused edit - for a refusal
 *  because creation was held, what lists wait for and that the person makes the list again once it
 *  changes, else that the document does not take its content - then each later edit that built on
 *  it, then which of them this browser or this tab keeps as rows the page cannot send, which the
 *  kept edits' link shows (`KeptEditsLink`), or that it could keep none of them; none when no
 *  refusal cost an edit. */
function refusedNotice(pending: ShownPending): string | undefined {
  const refused = pending.refused ?? 0;
  if (refused === 0) {
    return undefined;
  }
  const later = refused - 1;
  const kept = Math.min(pending.refusedKept ?? refused, refused);
  const held = pending.refusedHeld;
  const words = [
    held === undefined || held.state === "allowed"
      ? "Your last edit was not saved: it holds content this document does not take."
      : heldEditWords(held),
    later === 0
      ? undefined
      : later === 1
        ? "1 later edit that builds on it was not saved either."
        : `${later} later edits that build on it were not saved either.`,
    keptWords(refused, kept, Math.min(pending.refusedKeptInTab ?? 0, kept)),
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
    createDocumentConnection({ artifactId, callbacks, reconnectDelayMs, url: wsUrl(artifactId) });
}
