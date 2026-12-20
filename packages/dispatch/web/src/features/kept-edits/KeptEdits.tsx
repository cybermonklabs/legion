import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { copyText } from "../../lib/clipboard";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { exactTimeLabel } from "../refs/Timestamp";
import {
  type DocumentAddressOwner,
  type DocumentAnswer,
  documentShownAt,
  entryText,
  KEPT_EDITS_LINE,
  KEPT_EDITS_PATH,
  KEPT_HEADINGS,
  type KeptEntry,
  type KeptRow,
  keptEditsPath,
  keptGroups,
  loadKeptStore,
  loadKeptTransport,
  readDocumentAnswer,
  recordedName,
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

/** What the panel and the list say where IndexedDB opened and then refused to read the rows: the
 *  rows they draw are this tab's alone (`readKeptRows`, `listKeptDocuments`). */
const UNREAD_ALERT =
  "This browser could not read the unsent edits it saved, so some may not be shown here.";

/** The line the panel and the list draw where the read of the kept rows was refused. */
function UnreadAlert(): ReactNode {
  return (
    <p className={dangerText} role="alert">
      {UNREAD_ALERT}
    </p>
  );
}

/**
 * The documents whose kept rows the page cannot send, for the signed-in login: each document id
 * the store holds rows of, read by id, and listed where it is gone or deleted, or holds rows
 * stamped below its count of deletes or rows that park. Rows that wait only because their
 * document is read-only are left out: the document's read-only notice alone reaches them.
 * `unread` says the store refused the read, so the documents are those of this tab's rows alone.
 */
function useKeptDocuments(): {
  documents: readonly KeptDocument[];
  loaded: boolean;
  unread: boolean;
} {
  const login = useSignedInLogin();
  const query = useQuery({
    enabled: login !== undefined,
    queryFn: async (): Promise<{ documents: KeptDocument[]; unread: boolean }> => {
      const { listKeptDocuments } = await loadKeptStore();
      const held = await listKeptDocuments(login);
      const documents = await Promise.all(
        held.documents.map(async ({ artifactId, rows }): Promise<KeptDocument | undefined> => {
          const answer = await readDocumentAnswer(artifactId);
          if (keptGroups(rows, answer, false).length === 0) {
            return undefined;
          }
          const name =
            recordedName(rows) ??
            (answer.kind === "live"
              ? ((await nameFromDispatch(artifactId)) ?? undefined)
              : undefined);
          return { answer, artifactId, name, rows };
        })
      );
      return {
        documents: documents.filter((document) => document !== undefined),
        unread: held.unread,
      };
    },
    queryKey: ["kept-edits", "documents", login],
    staleTime: 0,
  });
  return {
    documents: query.data?.documents ?? [],
    loaded: query.isSuccess,
    unread: query.data?.unread === true,
  };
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

/** One entry: when its edits were saved, their text as text whose place is unknown, and the two
 *  things a person may do with it, copy it or discard it. Discard removes this entry's rows and
 *  no other row; where the browser's store refuses it, the entry says so and stays. */
function KeptEditEntry({ entry }: { readonly entry: KeptEntry }): ReactNode {
  const queryClient = useQueryClient();
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const text = entryText(entry);
  return (
    <li className="space-y-1" data-testid="kept-edit">
      <p className={`text-xs ${textSecondaryOnSurface}`}>Edits saved {savedRange(entry)}</p>
      {text === undefined ? (
        <p className={textSecondaryOnSurface}>
          This entry holds no text to copy: a deletion, a formatting change, or content of another
          kind, an image among them.
        </p>
      ) : (
        <p className={`whitespace-pre-wrap break-words ${textPrimaryOnSurface}`}>
          Position unknown: “{text}”
        </p>
      )}
      {refusal === undefined ? null : (
        <p className={dangerText} role="alert">
          {refusal}
        </p>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        {text === undefined ? null : (
          <button
            className={secondaryButtonCompact}
            onClick={() => void copyText(text)}
            type="button"
          >
            Copy text
          </button>
        )}
        <button
          className={secondaryButtonCompact}
          onClick={() =>
            void (async () => {
              setRefusal(undefined);
              try {
                const { discardPendingEdits } = await loadKeptStore();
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

/**
 * The rows of document `artifactId` this page keeps and cannot send, for the signed-in login,
 * under a heading for each state they wait in (`keptGroups`), each client's run of rows one
 * entry. `answer` is what the host's own read of the document answered, where it has one; the
 * panel reads the document by id itself otherwise. `login` is the signed-in login where the host
 * holds it, as the document's editor does; the panel reads the sign-in otherwise.
 * `waitingReadOnly` adds the rows that wait only because the document is read-only. Where the
 * store refused to read the rows, it says so above the rows this tab keeps, or alone where there
 * are none. Nothing where it shows no row and the read was not refused.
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
  const signedIn = useSignedInLogin(hostLogin === undefined);
  const login = hostLogin ?? signedIn;
  const rows = useQuery({
    enabled: login !== undefined,
    queryFn: async () => (await loadKeptStore()).readKeptRows(artifactId, login),
    queryKey: ["kept-edits", "rows", artifactId, login],
    staleTime: 0,
  });
  const kept = rows.data?.rows;
  const unread = rows.data?.unread === true;
  const shows = (kept?.length ?? 0) > 0;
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
  const recorded = kept === undefined ? undefined : recordedName(kept);
  // Rows of v36.7.0's form name no document: one that still exists is named as Dispatch names it.
  const dispatchName = useQuery({
    enabled: recorded === undefined && documentAnswer?.kind === "live",
    queryFn: () => nameFromDispatch(artifactId),
    queryKey: ["kept-edits", "name", artifactId],
  });
  // The text of an entry is read from its rows' Yjs updates, which a render must not redo: the
  // groups and their entries are made again only when the rows, the answer or the transport
  // change.
  // The answer is compared by what it says, not by its object: a host draws the panel with a new
  // `{ kind: "removed" }` on every render of its own.
  const answerKind = documentAnswer?.kind;
  const answerDeleteCount =
    documentAnswer?.kind === "live" ? documentAnswer.deleteCount : undefined;
  const grouped = useMemo(() => {
    const transportModule = transport.data;
    if (transportModule === undefined || kept === undefined || answerKind === undefined) {
      return [];
    }
    const said: DocumentAnswer =
      answerKind === "live"
        ? { deleteCount: answerDeleteCount, kind: "live" }
        : { kind: answerKind };
    return keptGroups(kept, said, waitingReadOnly).map(({ reason, rows: group }) => ({
      entries: transportModule.keptEntries(group),
      reason,
    }));
  }, [transport.data, kept, answerKind, answerDeleteCount, waitingReadOnly]);
  if (grouped.length === 0 && !unread) {
    return null;
  }
  const name = recorded ?? dispatchName.data ?? "A removed document";
  return (
    <section aria-label="Unsent edits" className="space-y-4 text-sm" data-testid="kept-edits">
      {unread ? <UnreadAlert /> : null}
      {grouped.length === 0 ? null : <p className={textSecondaryOnSurface}>{name}</p>}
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
              <KeptEditEntry entry={entry} key={entry.keys.map((key) => key.join(":")).join(" ")} />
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
 * address (`documentShownAt`), the panel of the rows it keeps of that document, which the panel
 * reads by id; and the Inbox's line, while any document's kept rows wait (`KeptEditsLine`).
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
      {shown === undefined ? null : <KeptEditsPanel artifactId={shown} />}
      <KeptEditsLine />
    </>
  );
}

/** The list of documents whose kept rows the page cannot send, each a link to its panel. Where
 *  the store refused to read the rows, it says so above the documents of this tab's rows, or alone
 *  where there are none. */
function KeptDocumentsList(): ReactNode {
  const { documents, loaded, unread } = useKeptDocuments();
  if (!loaded) {
    return <p className={textMutedOnCanvas}>Loading unsent edits…</p>;
  }
  if (documents.length === 0) {
    return unread ? (
      <UnreadAlert />
    ) : (
      <p className={textMutedOnCanvas}>No unsent edits are kept in this browser.</p>
    );
  }
  return (
    <>
      {unread ? <UnreadAlert /> : null}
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
    </>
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
