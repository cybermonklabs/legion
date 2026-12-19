import type { DocumentConnection } from "@legion/proof-editor/transport";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { DocumentRuntime } from "../doc/runtime";
import { compiledBlockSchema, compiledSchemaCreatable } from "../doc/schema";
import { UnsavedInput } from "../doc/UnsavedInput";
import { exactTimeLabel } from "../refs/Timestamp";
import {
  type DocumentAddressOwner,
  type DocumentAnswer,
  documentShownAt,
  entryChanges,
  KEPT_EDITS_LINE,
  KEPT_EDITS_PATH,
  KEPT_HEADINGS,
  type KeptEntry,
  type KeptReason,
  type KeptRow,
  keptEditsPath,
  keptGroups,
  keptInputSettled,
  loadKeptStore,
  loadKeptTransport,
  type RowDocument,
  readDocumentAnswer,
  recordedDocument,
} from "./kept-rows";

/** The signed-in login, whose rows alone, with the rows of no login, this view shows; read only
 *  where `reads`, so a host that holds the login asks for no sign-in read. */
function useSignedInLogin(reads = true): string | undefined {
  return useQuery({ ...whoAmIQuery(), enabled: reads }).data?.login;
}

/** One document of the list: its id, the rows of it that show to the signed-in login, what its
 *  read answered, and its name, from its rows or from Dispatch where it still exists. */
interface KeptDocument {
  readonly artifactId: string;
  readonly rows: readonly KeptRow[];
  readonly answer: DocumentAnswer;
  readonly name: string | undefined;
}

/** The name Dispatch gives a document that still exists, for rows that name none, or null where
 *  Dispatch will not name it: a query function that answers undefined fails its query
 *  (TanStack Query 5). */
async function nameFromDispatch(artifactId: string): Promise<string | null> {
  try {
    return (await api.getArtifact(artifactId)).name;
  } catch {
    return null;
  }
}

/**
 * The documents whose kept rows the page cannot send, for the signed-in login: each document id
 * the store holds rows of, read by id, and listed where it is gone or deleted, or holds rows
 * stamped below its count of deletes or rows that park. Rows that wait only because their
 * document is read-only are left out: the document's read-only notice alone reaches them.
 */
function useKeptDocuments(): { documents: readonly KeptDocument[]; loaded: boolean } {
  const login = useSignedInLogin();
  const query = useQuery({
    enabled: login !== undefined,
    queryFn: async (): Promise<KeptDocument[]> => {
      const { listKeptDocuments } = await loadKeptStore(login);
      const held = await listKeptDocuments(login);
      const documents = await Promise.all(
        held.map(async ({ artifactId, rows }): Promise<KeptDocument | undefined> => {
          const answer = await readDocumentAnswer(artifactId);
          if (keptGroups(rows, answer, false).length === 0) {
            return undefined;
          }
          const name =
            recordedDocument(rows)?.name ??
            (answer.kind === "live"
              ? ((await nameFromDispatch(artifactId)) ?? undefined)
              : undefined);
          return { answer, artifactId, name, rows };
        })
      );
      return documents.filter((document) => document !== undefined);
    },
    queryKey: ["kept-edits", "documents", login],
    staleTime: 0,
  });
  return { documents: query.data ?? [], loaded: query.isSuccess };
}

/** The Inbox's line to the list of documents whose kept rows the page cannot send, shown while
 *  that list is not empty: on the Inbox, and beside a document address's not-found text. */
export function KeptEditsLine(): ReactNode {
  const { documents } = useKeptDocuments();
  if (documents.length === 0) {
    return null;
  }
  return (
    <Link
      className={`inline-flex min-h-11 items-center text-sm font-medium underline ${linkText} ${linkHoverText}`}
      data-testid="kept-edits-line"
      to={KEPT_EDITS_PATH}
    >
      {KEPT_EDITS_LINE}
    </Link>
  );
}

/** When an entry's edits were saved: one time, or the range from its first to its last. */
function savedRange(entry: KeptEntry): string {
  const from = exactTimeLabel(new Date(entry.from));
  return entry.to === entry.from ? from : `${from}–${exactTimeLabel(new Date(entry.to))}`;
}

/** One entry: when its edits were saved, what they change, their text as text whose place is
 *  unknown, and what a person may do with it: copy that text, where the entry inserted text;
 *  apply it to the document, where `onApply` is given; or discard it. Discard removes this entry's
 *  rows and no other row; where the browser's store refuses a Discard or an Apply, the entry says
 *  so and stays. A copy the browser refuses says so too, and leaves the text on the page to select
 *  by hand: this panel asks a person to copy text no store holds before they discard it, so a
 *  press that copied nothing must not read as one that did. Apply, whose press starts a write, is
 *  held while that write is out (`components/held-press.ts`), never disabled, which would drop the
 *  reader'"'"'s focus to the page'"'"'s body. */
function KeptEditEntry({
  entry,
  login,
  onApply,
}: {
  readonly entry: KeptEntry;
  readonly login: string | undefined;
  readonly onApply: (() => Promise<void>) | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const [applying, setApplying] = useState(false);
  const applyHeld = useHeldThroughAnswer(applying);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const { copy, status } = useCopyFeedback();
  const { insertedText, insertsText } = entry.summary;
  const copySaid =
    typeof status === "object"
      ? "This text could not be copied: select it above and copy it yourself."
      : status === "copied"
        ? "Copied"
        : "";
  return (
    <li className="space-y-1" data-testid="kept-edit">
      <p className={`text-xs ${textSecondaryOnSurface}`}>Edits saved {savedRange(entry)}</p>
      <p className={textSecondaryOnSurface} data-testid="kept-edit-changes">
        {entryChanges(entry.summary)}
      </p>
      {insertsText ? (
        <p className={`whitespace-pre-wrap break-words ${textPrimaryOnSurface}`}>
          Position unknown: “{insertedText}”
        </p>
      ) : null}
      {refusal === undefined ? null : (
        <p className={dangerText} role="alert">
          {refusal}
        </p>
      )}
      <div className="flex flex-wrap items-center justify-end gap-2">
        {insertsText ? (
          <>
            <p
              className={`text-xs ${
                typeof status === "object" ? dangerText : textSecondaryOnSurface
              }`}
              role="status"
            >
              {copySaid}
            </p>
            <button
              className={secondaryButtonCompact}
              onClick={() => copy(insertedText)}
              type="button"
            >
              Copy text
            </button>
          </>
        ) : null}
        {onApply === undefined ? null : (
          <button
            className={secondaryButtonCompact}
            {...heldPress(applyHeld, () => {
              setApplying(true);
              setRefusal(undefined);
              void onApply().catch((error: unknown) => {
                console.error("Could not apply kept edits to the document", error);
                setApplying(false);
                setRefusal("These edits could not be applied.");
              });
            })}
            type="button"
          >
            Apply to this document
          </button>
        )}
        <button
          className={secondaryButtonCompact}
          onClick={() =>
            void (async () => {
              setRefusal(undefined);
              try {
                const { discardPendingEdits } = await loadKeptStore(login);
                await discardPendingEdits(entry.keys);
              } catch (error) {
                setRefusal(
                  `These edits are still here: the browser refused to discard them. ${
                    error instanceof Error ? error.message : String(error)
                  }`
                );
                return;
              }
              // Every query of this view sits under `kept-edits`, so each reads again.
              await queryClient.invalidateQueries({ queryKey: ["kept-edits"] });
            })()
          }
          type="button"
        >
          Discard
        </button>
      </div>
    </li>
  );
}

/** Whether Apply to this document may save the rows of each state again at the document's count
 *  of deletes: rows stamped below it, and rows that park, of a live document. */
const APPLICABLE: Readonly<Record<KeptReason, boolean>> = {
  "before-delete": true,
  deleted: false,
  parked: true,
  "read-only": false,
  removed: false,
  unread: false,
};

/**
 * The live document `artifactId` as this page holds it at count `deleteCount` of its deletes,
 * through a document connection of its own, open while `wanted` and while rows Apply saved again
 * wait to be sent: undefined until the connection's socket is admitted writable and its first sync
 * completes, and again once the server closes it. Its admission restores and sends the rows this
 * page can send at that count, as the document's page does (`restoreRows`), so it opens only once
 * the page's move of the input a page kept as it went is in the store (`keptInputSettled`), as
 * every document's admission does. `applied` opens it afresh, so that a new admission restores the
 * rows Apply saved again, and holds it open until none waits to be sent. A restore that parks a
 * row reads the panel's rows again.
 */
function useCurrentDocument({
  artifactId,
  deleteCount,
  document,
  login,
  wanted,
}: {
  readonly artifactId: string;
  readonly deleteCount: number | undefined;
  readonly document: RowDocument | undefined;
  readonly login: string | undefined;
  readonly wanted: boolean;
}): {
  applied: () => void;
  current: DocumentConnection["doc"] | undefined;
  unopened: boolean;
} {
  const runtime = useContext(DocumentRuntime);
  const queryClient = useQueryClient();
  const [current, setCurrent] = useState<DocumentConnection["doc"]>();
  const [sending, setSending] = useState(false);
  const [opened, setOpened] = useState(0);
  const [unopened, setUnopened] = useState(false);
  // The rows' document is what each row the connection writes names, read as it stands when the
  // connection opens: a new read of the rows opens no new connection.
  const writerDocument = useRef(document);
  writerDocument.current = document;
  const opens = login !== undefined && (wanted || sending);
  // `opened` is no read of the effect's: each Apply raises it, to open the connection afresh.
  useEffect(() => {
    if (!opens) {
      return;
    }
    // A connection this effect has stopped reports nothing more: a report it had in flight holds
    // the rows as they were before an Apply.
    let stopped = false;
    let connection: DocumentConnection | undefined;
    let writable = false;
    let synced = false;
    let kept: number | undefined;
    const show = () => {
      setCurrent(writable && synced ? connection?.doc : undefined);
    };
    setUnopened(false);
    void Promise.all([runtime.loadTransport(), keptInputSettled(login)])
      .then(([connect]) => {
        if (stopped) {
          return;
        }
        connection = connect(artifactId, {
          deleteCount,
          onAdmission(readOnly) {
            if (stopped) return;
            writable = !readOnly;
            show();
          },
          onDeletedSinceOpened() {
            if (stopped) return;
            writable = false;
            show();
            void queryClient.invalidateQueries({ queryKey: ["kept-edits"] });
          },
          onOutsideSchema() {
            if (stopped) return;
            writable = false;
            show();
          },
          // The server refused an update this connection sent, which Apply's rows can carry: the
          // connection takes no more edits, and once the store has parked the refused rows the
          // panel reads them again, as kept rows that park.
          onUpdateRefused(outcome) {
            if (stopped) return;
            writable = false;
            show();
            void outcome.then(() => {
              if (!stopped) void queryClient.invalidateQueries({ queryKey: ["kept-edits"] });
            });
          },
          onPending(state) {
            if (stopped) return;
            if (state.count === 0) {
              setSending(false);
            }
            if (kept !== undefined && state.kept !== kept) {
              void queryClient.invalidateQueries({ queryKey: ["kept-edits", "rows", artifactId] });
            }
            kept = state.kept;
          },
          onStatus() {},
          onSynced() {
            if (stopped) return;
            synced = true;
            show();
          },
          schemaCreatable: compiledSchemaCreatable,
          schemaVersion: compiledBlockSchema.version,
          writer: { document: writerDocument.current, login },
        });
      })
      .catch((error: unknown) => {
        if (stopped) {
          return;
        }
        // The document stays unopened - the transport's chunk did not download, or the connection
        // refused to start - so no entry offers Apply. The rows are the person's: they stay, with
        // their text to copy and Discard, and the panel says what failed.
        console.error("Could not open the document to apply kept edits to it", error);
        setUnopened(true);
      });
    return () => {
      stopped = true;
      connection?.destroy();
      setCurrent(undefined);
    };
  }, [artifactId, deleteCount, login, opened, opens, queryClient, runtime]);
  return {
    applied: () => {
      setSending(true);
      setOpened((count) => count + 1);
    },
    current,
    unopened,
  };
}

/**
 * The rows of document `artifactId` this page keeps and cannot send, for the signed-in login,
 * under a heading for each state they wait in (`keptGroups`), each client's run of rows one
 * entry. `answer` is what the host's own read of the document answered, where it has one; the
 * panel reads the document by id itself otherwise. `login` is the signed-in login where the host
 * holds it, as the document's editor does; the panel reads the sign-in otherwise.
 * `waitingReadOnly` adds the rows that wait only because the document is read-only. Nothing
 * where it shows no row. Where the document is live and holds rows stamped below its count or
 * rows that park, the panel holds the document as it is now (`useCurrentDocument`), and offers
 * Apply to this document for each such entry whose rows apply to it without parking.
 */
export function KeptEditsPanel({
  answer,
  artifactId,
  login: hostLogin,
  waitingReadOnly = false,
}: {
  readonly answer?: DocumentAnswer;
  readonly artifactId: string;
  readonly login?: string;
  readonly waitingReadOnly?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const signedIn = useSignedInLogin(hostLogin === undefined);
  const login = hostLogin ?? signedIn;
  const rows = useQuery({
    enabled: login !== undefined,
    queryFn: async () => (await loadKeptStore(login)).readKeptRows(artifactId, login),
    queryKey: ["kept-edits", "rows", artifactId, login],
    staleTime: 0,
  });
  const shows = (rows.data?.length ?? 0) > 0;
  const transport = useQuery({
    enabled: shows,
    queryFn: loadKeptTransport,
    queryKey: ["kept-edits", "transport"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const read = useQuery({
    enabled: answer === undefined && shows,
    queryFn: () => readDocumentAnswer(artifactId),
    // By the login too: the answer is that person's own read, and another login's read of the
    // same document can answer otherwise (a project they may not read).
    queryKey: ["kept-edits", "answer", artifactId, login],
    staleTime: 0,
  });
  const documentAnswer = answer ?? read.data;
  const recorded = rows.data === undefined ? undefined : recordedDocument(rows.data);
  // Rows of v36.7.0's form name no document: one that still exists is named as Dispatch names it.
  const dispatchName = useQuery({
    enabled: recorded === undefined && documentAnswer?.kind === "live",
    queryFn: () => nameFromDispatch(artifactId),
    queryKey: ["kept-edits", "name", artifactId],
  });
  // The text of an entry is read from its rows' Yjs updates, which a render must not redo: the
  // groups and their entries are made again only when the rows, the answer, the transport or the
  // current document change, the last also as other people's edits reach it (`watchDocument`).
  // The answer is compared by what it says, not by its object: a host draws the panel with a new
  // `{ kind: "removed" }` on every render of its own.
  const answerKind = documentAnswer?.kind;
  const answerDeleteCount =
    documentAnswer?.kind === "live" ? documentAnswer.deleteCount : undefined;
  const groups = useMemo(() => {
    if (rows.data === undefined || answerKind === undefined) {
      return [];
    }
    const said: DocumentAnswer =
      answerKind === "live"
        ? { deleteCount: answerDeleteCount, kind: "live" }
        : { kind: answerKind };
    return keptGroups(rows.data, said, waitingReadOnly);
  }, [rows.data, answerKind, answerDeleteCount, waitingReadOnly]);
  const { applied, current, unopened } = useCurrentDocument({
    artifactId,
    deleteCount: answerDeleteCount,
    document: recorded,
    login,
    wanted: groups.some(({ reason }) => APPLICABLE[reason]),
  });
  // Each settled change of the current document reads the entries again: one that remote edits
  // brought to hold an entry's edits then says so.
  const [documentRevision, setDocumentRevision] = useState(0);
  useEffect(() => {
    const transportModule = transport.data;
    if (current === undefined || transportModule === undefined) return;
    return transportModule.watchDocument(current, () => setDocumentRevision((count) => count + 1));
  }, [current, transport.data]);
  // `documentRevision` is no read of the memo's: each settled change raises it, to read again.
  const grouped = useMemo(() => {
    const transportModule = transport.data;
    if (transportModule === undefined) {
      return [];
    }
    return groups.map(({ reason, rows: group }) => ({
      entries: transportModule.keptEntries(group, APPLICABLE[reason] ? current : undefined),
      reason,
    }));
  }, [transport.data, groups, current, documentRevision]);
  if (grouped.length === 0) {
    return null;
  }
  const apply = async (entry: KeptEntry): Promise<void> => {
    const { applyKeptRows } = await loadKeptStore(login);
    await applyKeptRows(entry.keys, { deleteCount: answerDeleteCount, login });
    applied();
    await queryClient.invalidateQueries({ queryKey: ["kept-edits"] });
  };
  const name = recorded?.name ?? dispatchName.data ?? "A removed document";
  return (
    <section aria-label="Unsent edits" className="space-y-4 text-sm" data-testid="kept-edits">
      <p className={textSecondaryOnSurface}>{name}</p>
      {unopened ? (
        <p className={dangerText} role="status">
          This document could not be opened, so these edits cannot be applied to it now. Copy the
          text you need; Apply to this document returns once the document opens.
        </p>
      ) : null}
      {grouped.map(({ reason, entries }) => (
        <div className="space-y-2" key={reason}>
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>
            {KEPT_HEADINGS[reason]}
          </h2>
          {reason === "removed" || reason === "deleted" ? (
            <p className={textSecondaryOnSurface}>
              Edits saved in this browser were never stored in Dispatch.
            </p>
          ) : null}
          <ul className="space-y-3">
            {entries.map((entry) => (
              <KeptEditEntry
                entry={entry}
                key={entry.keys.map((key) => key.join(":")).join(" ")}
                login={login}
                onApply={entry.applies ? () => apply(entry) : undefined}
              />
            ))}
          </ul>
        </div>
      ))}
    </section>
  );
}

/** The link a document's page shows by its connection while the page keeps rows of it that it
 *  cannot send, to the document's panel under the Inbox. */
export function KeptEditsLink({ artifactId }: { readonly artifactId: string }): ReactNode {
  return (
    <Link
      className={`text-xs underline ${linkText} ${linkHoverText}`}
      data-testid="kept-edits-link"
      to={keptEditsPath(artifactId)}
    >
      {KEPT_EDITS_LINE}
    </Link>
  );
}

/**
 * What a document address's not-found branch adds: where this tab had a document open at the
 * address (`documentShownAt`), the input of that document no store holds (`UnsavedInput`) and the
 * panel of the rows it keeps of that document, which the panel reads by id; and the Inbox's line,
 * while any document's kept rows wait (`KeptEditsLine`).
 */
export function KeptEditsNotFound({
  owner,
  slug,
}: {
  readonly owner: DocumentAddressOwner;
  readonly slug: string;
}): ReactNode {
  const shown = documentShownAt(owner, slug);
  return (
    <>
      {shown === undefined ? null : (
        <>
          <UnsavedInput artifactId={shown} />
          <KeptEditsPanel artifactId={shown} />
        </>
      )}
      <KeptEditsLine />
    </>
  );
}

/** The list of documents whose kept rows the page cannot send, each a link to its panel. */
function KeptDocumentsList(): ReactNode {
  const { documents, loaded } = useKeptDocuments();
  if (!loaded) {
    return <p className={textMutedOnCanvas}>Loading unsent edits…</p>;
  }
  if (documents.length === 0) {
    return <p className={textMutedOnCanvas}>No unsent edits are kept in this browser.</p>;
  }
  return (
    <ul className="space-y-2">
      {documents.map((document) => (
        <li key={document.artifactId}>
          <Link
            className={`inline-flex min-h-11 items-center underline ${linkText} ${linkHoverText}`}
            to={keptEditsPath(document.artifactId)}
          >
            {document.name ?? "A removed document"}
          </Link>
        </li>
      ))}
    </ul>
  );
}

/** The page under the Inbox at `KEPT_EDITS_PATH`: the list, or one document's panel. */
export function KeptEditsView({
  artifactId,
  waitingReadOnly,
}: {
  readonly artifactId: string | undefined;
  readonly waitingReadOnly: boolean;
}): ReactNode {
  return (
    <section className="space-y-4">
      <h1 className="text-[22px] font-semibold tracking-tight">{KEPT_EDITS_LINE}</h1>
      {artifactId === undefined ? (
        <KeptDocumentsList />
      ) : (
        <>
          <Link
            className={`inline-flex min-h-11 items-center text-sm underline ${linkText} ${linkHoverText}`}
            to={KEPT_EDITS_PATH}
          >
            All unsent edits
          </Link>
          <KeptEditsPanel artifactId={artifactId} waitingReadOnly={waitingReadOnly} />
        </>
      )}
    </section>
  );
}
