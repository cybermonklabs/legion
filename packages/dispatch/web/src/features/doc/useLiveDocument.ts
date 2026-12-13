import type { DocumentConnection, PendingState } from "@legion/proof-editor/transport";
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
  isArtifactNotFound,
  isDocumentNewerContent,
  isDocumentSchemaError,
  isDocumentUnloadable,
} from "../../api/client";
import {
  awaitsAcknowledgement,
  type ConnectionState,
  dropPendingEdits,
  lastReadDeleteCount,
  pendingNotice,
  recordDeleteCount,
} from "./connection";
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

export interface AdmissionBlock {
  readonly kind: "repair" | "rebuild" | "newer" | "failed";
  readonly message: string;
}

function admissionBlock(error: unknown): AdmissionBlock {
  const message = error instanceof Error ? error.message : String(error);
  if (isDocumentSchemaError(error)) return { kind: "repair", message };
  if (isDocumentUnloadable(error)) return { kind: "rebuild", message };
  if (isDocumentNewerContent(error)) return { kind: "newer", message };
  return { kind: "failed", message };
}

const SCHEMA_REFUSAL_DELAYS_MS = [0, 1_000, 2_000, 4_000, 8_000] as const;
const NEWER_CONTENT_RELOAD_MS = 60_000;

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
  onConstructed?(editor: Pick<EditorHandle, "view">): void;
  onBuilt?(editor: EditorHandle, connection: DocumentConnection): (() => void) | undefined;
  onTorndown?(): void;
  onPending?(artifactId: string, pending: PendingState): void;
}

export function useLiveDocument(options: UseLiveDocumentOptions) {
  const { access, artifactId, root, editorOptions } = options;
  const { createEditor, loadTransport } = useContext(DocumentRuntime);
  const queryClient = useQueryClient();
  const textQueryOptions = useMemo(() => liveTextQueryOptions(artifactId), [artifactId]);
  const latest = useRef(options);
  latest.current = options;
  const [phase, setPhase] = useState<Phase>("admitting");
  const [connection, setConnection] = useState<ConnectionState>("connecting");
  const [pending, setPending] = useState<PendingState>();
  const [admission, setAdmission] = useState<AdmissionBlock>();
  const [loadError, setLoadError] = useState<string>();
  const [schemaReadOnly, setSchemaReadOnly] = useState(false);
  const [editor, setEditor] = useState<EditorHandle>();
  /** The editor is built and its room connected, so the room draws the current text. */
  const editorConnected = editor !== undefined && connection === "connected";
  const liveTextQuery = useQuery({
    ...textQueryOptions,
    meta: { roomSuppliesText: editorConnected },
    refetchOnWindowFocus: editorConnected ? false : undefined,
    // The admission observer exists to see a repaired document while blocked, not to publish
    // the dataUpdatedAt of reads other views needed while this editor was already running.
    notifyOnChangeProps: phase === "blocked" ? ["dataUpdatedAt", "isSuccess"] : [],
  });
  const schemaReadOnlyRef = useRef(false);
  const construction = useRef<EditorConstruction | undefined>(undefined);
  const connectionRef = useRef<DocumentConnection | undefined>(undefined);
  const readmitBlocked = useRef<(() => void) | undefined>(undefined);
  const readmit = useCallback(() => {
    if (readmitBlocked.current !== undefined) readmitBlocked.current();
    else connectionRef.current?.readmit();
  }, []);

  useEffect(() => {
    const parent = root.current;
    if (parent === null) return;

    let mounted = true;
    let failed = false;
    let closeConnection: (() => void) | undefined;
    let refusals = 0;
    let newerReads = 0;
    let retryTimer: number | undefined;
    let status: ConnectionState = "connecting";
    let pendingReport: PendingState | undefined;
    let lastNotice: string | undefined;
    let lastAwaitingCount = 0;
    let lastOldestAt: number | undefined;
    // While connected edits await acknowledgement, the header times their wait from `oldestAt`
    // and names their count once it is late (`ConnectionDot`).
    const publishPendingNotice = () => {
      const pending = pendingReport;
      const notice = pendingNotice(status, pending);
      const awaiting = pending !== undefined && awaitsAcknowledgement(status, pending);
      const count = awaiting ? pending.count : 0;
      const oldestAt = awaiting ? pending.oldestAt : undefined;
      if (notice === lastNotice && count === lastAwaitingCount && oldestAt === lastOldestAt) return;
      lastNotice = notice;
      lastAwaitingCount = count;
      lastOldestAt = oldestAt;
      setPending(pending);
    };
    const reportConnection = (next: ConnectionState) => {
      if (status === next) return;
      status = next;
      setConnection(next);
      publishPendingNotice();
    };
    setPhase("admitting");
    setConnection("connecting");
    setPending(undefined);
    setAdmission(undefined);
    setLoadError(undefined);
    schemaReadOnlyRef.current = false;
    setSchemaReadOnly(false);

    const reportLoadFailure = (error: unknown) => {
      if (!mounted) return;
      failed = true;
      setPhase("failed");
      reportConnection("failed");
      setLoadError(error instanceof Error ? error.message : String(error));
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
          // The tab's record of it, which a read that finds the document deleted drops the saved
          // edits by: this editor's admission read, in this mount or a later one, and the
          // document's deleted page.
          if (deleteCount !== undefined) recordDeleteCount(artifactId, deleteCount);
          return undefined;
        },
        async (error: unknown) => {
          // The server's answer that the document is gone, or deleted: either way no room takes
          // what this browser kept of it, and a restore would bring the document back for the
          // first editor after it to send those rows (`dropPendingEdits`). A deleted document
          // drops the rows written at the count of its deletes this tab last read, in this mount
          // of the editor or an earlier one (`lastReadDeleteCount`), or lower, or every row where
          // the tab has read none: a row at a higher count was written by a tab that read the
          // document after a restore this tab has not heard of, and that tab keeps it.
          if (isArtifactNotFound(error)) {
            await dropPendingEdits(artifactId);
          } else if (isArtifactDeleted(error)) {
            await dropPendingEdits(artifactId, lastReadDeleteCount(artifactId));
          }
          return admissionBlock(error);
        }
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
            const delay = SCHEMA_REFUSAL_DELAYS_MS[refusals];
            refusals += 1;
            if (delay === undefined) {
              reportLoadFailure(
                "the server keeps refusing its connection; reload the page to try again"
              );
              return;
            }
            setPhase("refused");
            reportConnection("connecting");
            retryTimer = window.setTimeout(() => {
              setPhase("admitting");
              admit();
            }, delay);
          };
          const socket = connect(artifactId, {
            deleteCount,
            schemaCreatable: compiledSchemaCreatable,
            schemaVersion: compiledBlockSchema.version,
            onAdmission: (readOnly) => {
              if (!active) return;
              schemaReadOnlyRef.current = readOnly;
              setSchemaReadOnly(readOnly);
              construction.current?.setAccess(latest.current.access(readOnly));
            },
            onOutsideSchema: readAfterRefusal,
            // The document was deleted after this connection's read of it, or this connection
            // joined a room that did not hold the document the read answered. The read that
            // follows answers the count the next connection sends, which sweeps the edits this
            // browser kept at a lower one before it restores any (`deleteStalePendingEdits`):
            // what was typed while the document was deleted goes, and what a tab opened after
            // the restore kept, at the count it answers, stays. A read that finds the document
            // deleted or gone drops the edits of it (`admit`).
            onDeletedSinceOpened: readAfterRefusal,
            onStatus: (next) => {
              if (active && !failed) reportConnection(next);
            },
            onPending: (state) => {
              if (!active) return;
              // The waiter needs every report; React needs only what the header draws of one.
              pendingReport = state;
              publishPendingNotice();
              latest.current.onPending?.(artifactId, state);
            },
            onSynced: () => {
              if (!active || failed) return;
              refusals = 0;
              // Publish the new phase after the provider callback returns, before the build
              // promise can settle.
              queueMicrotask(() => {
                if (active) setPhase("building");
              });
              void createEditor(parent, {
                ...editorOptions(socket),
                access: latest.current.access(schemaReadOnlyRef.current),
                blockSchema: compiledBlockSchema,
                onConstructed: (built) => {
                  if (!active) {
                    void built.destroy();
                    return;
                  }
                  construction.current = built;
                  // A close or an admission since the chunk started loading applies from the
                  // first batch, before the editor can take a keystroke.
                  built.setAccess(latest.current.access(schemaReadOnlyRef.current));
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
            disposeBindings?.();
            const built = construction.current;
            // The construction is the editor, bound or still building.
            if (built !== undefined) void built.destroy();
            else handle?.destroy();
            socket.destroy();
            construction.current = undefined;
            connectionRef.current = undefined;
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
      readmitBlocked.current = undefined;
      closeConnection?.();
    };
  }, [artifactId, createEditor, editorOptions, loadTransport, queryClient, root, textQueryOptions]);

  // Repair and rebuild refetch the text. Only a blocked admission needs to try again on success.
  const textReadAt = liveTextQuery.isSuccess ? liveTextQuery.dataUpdatedAt : undefined;
  useEffect(() => {
    if (textReadAt !== undefined) readmitBlocked.current?.();
  }, [textReadAt]);

  useEffect(() => {
    // The host's access rule changed, independently of the provider's last admission.
    construction.current?.setAccess(access(schemaReadOnlyRef.current));
  }, [access]);

  return {
    phase,
    connection,
    pending,
    admission,
    loadError,
    schemaReadOnly,
    editor,
    editorConnected,
    readmit,
  };
}
