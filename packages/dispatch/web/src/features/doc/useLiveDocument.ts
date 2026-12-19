import type { ConnectionCallbacks, DocumentConnection } from "@legion/proof-editor/transport";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import {
  isArtifactDeleted,
  isDocumentNewerContent,
  isDocumentRemoved,
  isDocumentSchemaError,
  isDocumentUnloadable,
} from "../../api/client";
import { type ConnectionState, createPendingReports } from "./connection";
import { liveTextQueryOptions } from "./document-queries";
import type { EditorConstruction, EditorHandle, EditorOptions } from "./editor";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema, compiledSchemaCreatable } from "./schema";

type Phase =
  | "admitting"
  | "blocked"
  | "newer"
  | "connecting"
  | "building"
  | "built"
  | "refused"
  | "failed";

/** Why an admission left the live editor closed, from its own `/text` read: a tree outside the
 *  Proof schema the page offers to repair from markdown, a stored history that cannot load the page
 *  offers to rebuild, content this build of Dispatch cannot read yet, which the page reads again on
 *  its own, a document that is gone or deleted, whose saved edits the page shows, or any other
 *  failure. */
export interface AdmissionBlock {
  readonly kind: "repair" | "rebuild" | "newer" | "removed" | "deleted" | "failed";
  readonly message: string;
}

function admissionBlock(error: unknown): AdmissionBlock {
  const message = error instanceof Error ? error.message : String(error);
  if (isDocumentSchemaError(error)) return { kind: "repair", message };
  if (isDocumentUnloadable(error)) return { kind: "rebuild", message };
  if (isDocumentNewerContent(error)) return { kind: "newer", message };
  if (isDocumentRemoved(error)) return { kind: "removed", message };
  if (isArtifactDeleted(error)) return { kind: "deleted", message };
  return { kind: "failed", message };
}

const SCHEMA_REFUSAL_DELAYS_MS = [0, 1_000, 2_000, 4_000, 8_000] as const;
const NEWER_CONTENT_RELOAD_MS = 60_000;

/** How long after a document view starts loading, its admission's `/text` read and transport
 *  import included, the page's reads wait for its first sync before they stop waiting for its first
 *  wave of link titles (`ReadTogether`). A socket that connects and never syncs, or an admission that
 *  never ends, would otherwise hold the margin's reads, which Dispatch answers over HTTP, for good. A
 *  document that has synced by then holds them until its first wave mounts, however long its editor
 *  takes to build. */
export const FIRST_SYNC_WAIT_MS = 2_500;

type EditorAccess = NonNullable<EditorOptions["access"]>;
export type LiveEditorOptions = Omit<
  EditorOptions,
  "access" | "blockSchema" | "onConstructed" | "ydoc"
>;

interface UseLiveDocumentOptions {
  artifactId: string;
  root: RefObject<HTMLElement | null>;
  access(schemaReadOnly: boolean): EditorAccess;
  /** A change of builder identity reopens the editor. */
  editorOptions(connection: DocumentConnection): LiveEditorOptions;
  /** The document and the signed-in login each row this page saves names, so the row's login
   *  alone restores and counts it and the row can be named once the document is gone. */
  writer: ConnectionCallbacks["writer"];
  /** Whether the page still needs the served text while the room draws the current body: an ask
   *  card waits for its served ask (`servedAskOfBlock`). */
  textNeeded: boolean;
  onConstructed?(editor: Pick<EditorHandle, "view">): void;
  onBuilt?(editor: EditorHandle, connection: DocumentConnection): (() => void) | undefined;
  onTorndown?(): void;
}

export function useLiveDocument(options: UseLiveDocumentOptions) {
  const { access, artifactId, root, editorOptions, textNeeded } = options;
  const { createEditor, loadTransport } = useContext(DocumentRuntime);
  const queryClient = useQueryClient();
  const textQueryOptions = useMemo(() => liveTextQueryOptions(artifactId), [artifactId]);
  const latest = useRef(options);
  latest.current = options;
  const [phase, setPhase] = useState<Phase>("admitting");
  const [connection, setConnection] = useState<ConnectionState>("connecting");
  const [pending] = useState(createPendingReports);
  const [admission, setAdmission] = useState<AdmissionBlock>();
  const [loadError, setLoadError] = useState<string>();
  const [schemaReadOnly, setSchemaReadOnly] = useState(false);
  const [editor, setEditor] = useState<EditorHandle>();
  // Whether the page's reads have stopped waiting for this load's first sync: its connection went
  // offline before it, or `FIRST_SYNC_WAIT_MS` passed without it. Its editor may then never come,
  // so the page's reads stop waiting for this document's first wave (`ReadTogether`), and the
  // provider's reconnect tries, which report `connecting` again, do not hold them again.
  const [syncGivenUp, setSyncGivenUp] = useState(false);
  /** The editor is built and its room connected, so the room draws the current text. */
  const editorConnected = editor !== undefined && connection === "connected";
  /** The room draws the current text and nothing on the page waits for the served text, so the
   *  text read's observers need no refresh (`event-refresh.ts`). */
  const roomSuppliesText = editorConnected && !textNeeded;
  const liveTextQuery = useQuery({
    ...textQueryOptions,
    meta: { roomSuppliesText },
    refetchOnWindowFocus: roomSuppliesText ? false : undefined,
    // The admission observer exists to see a repaired document while blocked, not to publish
    // the dataUpdatedAt of reads other views needed while this editor was already running.
    notifyOnChangeProps: phase === "blocked" ? ["dataUpdatedAt", "isSuccess"] : [],
  });
  const schemaReadOnlyRef = useRef(false);
  const construction = useRef<EditorConstruction | undefined>(undefined);
  const connectionRef = useRef<DocumentConnection | undefined>(undefined);
  /** The live connection whose update the server refused, from that refusal until the teardown
   *  after its drop: its editor takes no edit and it is not admitted again. */
  const refusedConnection = useRef<DocumentConnection | undefined>(undefined);
  const readmitBlocked = useRef<(() => void) | undefined>(undefined);
  const readmit = useCallback(() => {
    if (readmitBlocked.current !== undefined) {
      readmitBlocked.current();
      return;
    }
    const live = connectionRef.current;
    if (live !== undefined && live !== refusedConnection.current) live.readmit();
  }, []);
  /** What the live editor of `socket` lets the reader do: nothing but read while the server has
   *  refused an update of that connection (`refusedConnection`), else the host's access rule. */
  const accessOf = useCallback(
    (socket: DocumentConnection | undefined, readOnly: boolean): EditorAccess =>
      socket !== undefined && socket === refusedConnection.current
        ? "read"
        : latest.current.access(readOnly),
    []
  );

  useEffect(() => {
    const parent = root.current;
    if (parent === null) return;

    let mounted = true;
    let failed = false;
    let closeConnection: (() => void) | undefined;
    // Sockets the server refused in a row, since this editor last synced or a repair re-admitted it.
    let refusals = 0;
    // Refusals of an update that changed nothing in the store, in a row since this effect began: a
    // sync does not end the run, since each admission restores the same rows and is refused again.
    let updateRefusals = 0;
    let newerReads = 0;
    let retryTimer: number | undefined;
    let status: ConnectionState = "connecting";
    const reportConnection = (next: ConnectionState) => {
      if (status === next) return;
      status = next;
      setConnection(next);
    };
    setPhase("admitting");
    setConnection("connecting");
    pending.report(undefined);
    pending.refused(undefined);
    setAdmission(undefined);
    setLoadError(undefined);
    setSyncGivenUp(false);
    schemaReadOnlyRef.current = false;
    setSchemaReadOnly(false);
    // The connection whose first sync the page's reads wait for, and whether that wait is over.
    let currentSync: { synced: boolean } | undefined;
    let syncWaitOver = false;
    const syncWait = window.setTimeout(() => {
      syncWaitOver = true;
      if (mounted && currentSync?.synced !== true) setSyncGivenUp(true);
    }, FIRST_SYNC_WAIT_MS);

    const reportLoadFailure = (error: unknown) => {
      if (!mounted) return;
      failed = true;
      setPhase("failed");
      reportConnection("failed");
      setLoadError(error instanceof Error ? error.message : String(error));
    };
    // A refusal the next admission would meet again: the page reads the text again after the
    // refusal schedule's `attempt`th wait, and past the schedule's end stops and says `failure`.
    const backOff = (attempt: number, failure: string) => {
      const delay = SCHEMA_REFUSAL_DELAYS_MS[attempt];
      if (delay === undefined) {
        reportLoadFailure(failure);
        return;
      }
      setPhase("refused");
      reportConnection("connecting");
      retryTimer = window.setTimeout(() => {
        setPhase("admitting");
        admit();
      }, delay);
    };

    // Only admission's own fresh read gates a new socket. Refetches leave a live editor and its
    // unsent edits alone, even if the read fails while the editor is offline. The read's answer
    // carries the document's count of deletes, which the connection it opens sends with every
    // socket, so the server closes a socket whose page read the document before a delete
    // (`DOCUMENT_DELETED_CLOSE_CODE`).
    const admit = () => {
      let deleteCount: number | undefined;
      const textRead = queryClient.fetchQuery({ ...textQueryOptions, staleTime: 0 }).then(
        (text) => {
          // A server of the build before the count answers none, and the socket sends none.
          deleteCount = typeof text.delete_count === "number" ? text.delete_count : undefined;
          return undefined;
        },
        // An answer that the document is gone or deleted blocks the admission like any other
        // failure, and deletes no saved row: the block shows the rows the browser kept of it.
        (error: unknown) => admissionBlock(error)
      );
      void Promise.all([textRead, loadTransport()])
        .then(([block, connect]) => {
          if (!mounted) return;
          if (block?.kind === "newer") {
            // Replacing content this build cannot read would delete it. Read again on the
            // refusal schedule and then once a minute while a build that can read it rolls out.
            setPhase("newer");
            reportConnection("connecting");
            setAdmission((previous) =>
              previous?.kind === block.kind && previous.message === block.message ? previous : block
            );
            const delay = SCHEMA_REFUSAL_DELAYS_MS[newerReads] ?? NEWER_CONTENT_RELOAD_MS;
            newerReads += 1;
            retryTimer = window.setTimeout(admit, delay);
            return;
          }
          if (block !== undefined) {
            setPhase("blocked");
            reportConnection("failed");
            setAdmission(block);
            readmitBlocked.current = () => {
              readmitBlocked.current = undefined;
              refusals = 0;
              setPhase("admitting");
              setAdmission(undefined);
              reportConnection("connecting");
              admit();
            };
            return;
          }
          newerReads = 0;
          setAdmission(undefined);
          setPhase("connecting");

          let active = true;
          let handle: EditorHandle | undefined;
          let disposeBindings: (() => void) | undefined;
          const sync = { synced: false };
          currentSync = sync;
          if (syncWaitOver) setSyncGivenUp(true);
          // What a socket the server closed in place of any sync leaves to do: the server closes
          // one for a document outside the Proof schema (`onOutsideSchema`), and one whose page
          // read the document before a delete that has committed since (`onDeletedSinceOpened`).
          // The editor and its connection go, and the admission reads the text again on the
          // refusal schedule. The run of refusals ends when a socket syncs (`onSynced`), so a
          // server that keeps closing the sockets of either kind is given up on after the same
          // five tries.
          const readAfterRefusal = () => {
            if (!active || failed) return;
            closeConnection?.();
            backOff(
              refusals,
              "the server keeps refusing its connection; reload the page to try again"
            );
            refusals += 1;
          };
          const socket = connect(artifactId, {
            deleteCount,
            schemaCreatable: compiledSchemaCreatable,
            schemaVersion: compiledBlockSchema.version,
            onAdmission: (readOnly) => {
              if (!active) return;
              schemaReadOnlyRef.current = readOnly;
              setSchemaReadOnly(readOnly);
              construction.current?.setAccess(accessOf(socket, readOnly));
            },
            onOutsideSchema: readAfterRefusal,
            // The document was deleted after this connection's read of it, or this connection
            // joined a room that did not hold the document the read answered. The editor and its
            // connection go, and the read that follows answers the count the next connection
            // sends; that connection keeps every row this browser kept at a lower count and sends
            // none of them. A read that finds the document deleted or gone shows the rows the
            // browser kept of it (`admit`).
            onDeletedSinceOpened: readAfterRefusal,
            onUpdateRefused: (outcome) => {
              if (!active || failed) return;
              refusedConnection.current = socket;
              // Each edit typed from now on would follow the refused one, so the editor takes
              // none while the pending store keeps apart what the server refused.
              construction.current?.setAccess("read");
              void outcome.then(({ changed, dropped, kept }) => {
                if (!active || failed) return;
                closeConnection?.();
                if (changed) {
                  // The refused content is out of what the store sends, so a fresh read and a new
                  // document cannot meet the same refusal: no back-off.
                  if (dropped > 0) pending.refused({ dropped, kept });
                  setPhase("admitting");
                  reportConnection("connecting");
                  admit();
                  return;
                }
                // A refusal that changed nothing - no message named the update, or the store
                // failed - meets the same refusal at the next admission, so it backs off as a
                // refused socket does, and stops.
                backOff(
                  updateRefusals,
                  "the server keeps refusing this page's edits; reload the page to try again"
                );
                updateRefusals += 1;
              });
            },
            onStatus: (next) => {
              if (active && !failed) reportConnection(next);
              if (active && next === "offline" && !sync.synced) setSyncGivenUp(true);
            },
            onPending: (state) => {
              if (!active) return;
              pending.report(state);
            },
            writer: latest.current.writer,
            onSynced: () => {
              if (!active || failed || refusedConnection.current === socket) return;
              sync.synced = true;
              refusals = 0;
              // Publish the new phase after the provider callback returns, before the build
              // promise can settle.
              queueMicrotask(() => {
                if (active) setPhase("building");
              });
              void createEditor(parent, {
                ...editorOptions(socket),
                access: accessOf(socket, schemaReadOnlyRef.current),
                blockSchema: compiledBlockSchema,
                onConstructed: (built) => {
                  if (!active) {
                    void built.destroy();
                    return;
                  }
                  construction.current = built;
                  // A close, an admission or a refusal since the chunk started loading applies
                  // from the first batch, before the editor can take a keystroke.
                  built.setAccess(accessOf(socket, schemaReadOnlyRef.current));
                  latest.current.onConstructed?.({ view: built.view });
                },
                ydoc: socket.doc,
              })
                .then((built) => {
                  if (!active) {
                    built.destroy();
                    return;
                  }
                  handle = built;
                  // An empty document has no first batch to reveal its root.
                  handle.reveal();
                  setEditor(handle);
                  setPhase("built");
                  disposeBindings = latest.current.onBuilt?.(handle, socket);
                })
                .catch((error: unknown) => {
                  if (active) reportLoadFailure(error);
                });
            },
          });
          connectionRef.current = socket;
          closeConnection = () => {
            active = false;
            closeConnection = undefined;
            if (currentSync === sync) currentSync = undefined;
            if (mounted && syncWaitOver) setSyncGivenUp(true);
            disposeBindings?.();
            const built = construction.current;
            // The construction is the editor, bound or still building.
            if (built !== undefined) void built.destroy();
            else handle?.destroy();
            socket.destroy();
            construction.current = undefined;
            if (connectionRef.current === socket) connectionRef.current = undefined;
            if (refusedConnection.current === socket) refusedConnection.current = undefined;
            setEditor(undefined);
            if (built !== undefined || handle !== undefined) latest.current.onTorndown?.();
          };
        })
        .catch(reportLoadFailure);
    };
    admit();

    return () => {
      mounted = false;
      window.clearTimeout(retryTimer);
      window.clearTimeout(syncWait);
      readmitBlocked.current = undefined;
      closeConnection?.();
    };
  }, [
    accessOf,
    artifactId,
    createEditor,
    editorOptions,
    loadTransport,
    pending,
    queryClient,
    root,
    textQueryOptions,
  ]);

  // Repair and rebuild refetch the text. Only a blocked admission needs to try again on success.
  const textReadAt = liveTextQuery.isSuccess ? liveTextQuery.dataUpdatedAt : undefined;
  useEffect(() => {
    if (textReadAt !== undefined) readmitBlocked.current?.();
  }, [textReadAt]);

  useEffect(() => {
    // The host's access rule changed, independently of the provider's last admission; a refused
    // connection's editor stays read-only.
    const live = connectionRef.current;
    construction.current?.setAccess(
      live !== undefined && live === refusedConnection.current
        ? "read"
        : access(schemaReadOnlyRef.current)
    );
  }, [access]);

  /** An admission the page explains in place of the editor: the repair and rebuild offers, the
   *  newer-content note, and a document that is gone or deleted. A plain failure shows as the
   *  load error instead. */
  const hidesEditor = admission !== undefined && admission.kind !== "failed";
  const shownLoadError = admission?.kind === "failed" ? admission.message : loadError;

  return {
    phase,
    connection,
    pending,
    admission,
    hidesEditor,
    loadError,
    shownLoadError,
    schemaReadOnly,
    syncGivenUp,
    editor,
    editorConnected,
    roomSuppliesText,
    readmit,
  };
}
