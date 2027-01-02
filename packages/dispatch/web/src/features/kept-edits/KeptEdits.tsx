import { Button } from "@legion/design/ui";
import { editText } from "@legion/proof-editor/pending-rows";
import type { DocumentConnection } from "@legion/proof-editor/transport";
import {
  notifyManager,
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { pressThroughReads } from "../../api/read-bound";
import { backgroundRead, readingAs, sameRead } from "../../api/read-purpose";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick, useHeldThroughAnswer } from "../../components/held-press";
import { exactTimeLabel } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { useReadAgainOnFocus } from "../../hooks/useReadAgainOnFocus";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  pressClearance,
  pressClearanceAbove,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { refusalNotice, SCHEMA_REFUSAL_DELAYS_MS } from "../doc/connection";
import { DispatchBusy } from "../doc/DispatchBusy";
import { DocumentRuntime } from "../doc/runtime";
import { compiledBlockSchema, compiledSchemaCreatable } from "../doc/schema";
import { UnsavedInput } from "../doc/UnsavedInput";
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

function useSignedInLogin(reads = true): string | undefined {
  return useQuery({ ...whoAmIQuery(), enabled: reads }).data?.login;
}

interface KeptDocument {
  readonly artifactId: string;
  readonly rows: readonly KeptRow[];
  readonly answer: DocumentAnswer;
  readonly name: string | undefined;
}

interface KeptRows {
  readonly rows: readonly KeptRow[];
  readonly storageFailed: boolean;
}

async function nameFromDispatch(artifactId: string): Promise<string | null> {
  try {
    return (await api.getArtifact(artifactId)).name;
  } catch {
    return null;
  }
}

function useKeptDocuments() {
  const login = useSignedInLogin();
  return useQuery({
    enabled: login !== undefined,
    queryFn: async (): Promise<{ documents: KeptDocument[]; storageFailed: boolean }> => {
      const same = sameRead();
      const { listKeptForInbox } = await loadKeptStore(login);
      const held = await listKeptForInbox(login);
      const documents = await Promise.all(
        held.documents.map(async ({ artifactId, rows }): Promise<KeptDocument | undefined> => {
          const answer = await same(() => readDocumentAnswer(artifactId));
          if (keptGroups(rows, answer, false).length === 0) {
            return undefined;
          }
          const name =
            recordedDocument(rows)?.name ??
            (answer.kind === "live"
              ? ((await same(() => nameFromDispatch(artifactId))) ?? undefined)
              : undefined);
          return { answer, artifactId, name, rows };
        })
      );
      return {
        documents: documents.filter((document) => document !== undefined),
        storageFailed: held.storageFailed,
      };
    },
    queryKey: ["kept-edits", "documents", login],
    staleTime: 0,
  });
}

export function KeptEditsLine(): ReactNode {
  const { data } = useKeptDocuments();
  if (data === undefined || data.documents.length === 0) {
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

function StorageFailed(): ReactNode {
  return (
    <p className={dangerText} role="status">
      This browser's storage cannot be read now, so edits stored there may be missing from this
      list.
    </p>
  );
}

function readFailure({
  data,
  isError,
  isFetching,
  refetch,
}: UseQueryResult<{ readonly storageFailed: boolean }>): ReactNode {
  if (isError) {
    return (
      <QueryError
        message="Could not load the unsent edits."
        onRetry={() => void refetch()}
        retrying={isFetching}
      />
    );
  }
  return data?.storageFailed ? <StorageFailed /> : null;
}

function savedRange(entry: KeptEntry): string {
  const from = exactTimeLabel(new Date(entry.from));
  return entry.to === entry.from ? from : `${from}–${exactTimeLabel(new Date(entry.to))}`;
}

function KeptEditEntry({
  entry,
  login,
  onApply,
  onDiscarded,
}: {
  readonly entry: KeptEntry;
  readonly login: string | undefined;
  readonly onApply: ((press: WritePress) => Promise<void>) | undefined;
  readonly onDiscarded: () => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const [applying, setApplying] = useState(false);
  const applyHeld = useHeldThroughAnswer(applying);
  const [discarding, setDiscarding] = useState(false);
  const discardHeld = useHeldThroughAnswer(discarding);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const { copy, status } = useCopyFeedback();
  const { insertedText, insertsText } = entry.summary;
  const copySaid =
    typeof status === "object"
      ? "This text could not be copied: select it above and copy it yourself."
      : status === "copied"
        ? "Copied"
        : "";
  const discard = async (press: WritePress) => {
    try {
      const { discardPendingEdits } = await loadKeptStore(login);
      await discardPendingEdits(entry.keys);
      onDiscarded();
      await pressThroughReads(queryClient, press, () =>
        invalidateWaitingForPaused(queryClient, ["kept-edits"])
      );
    } catch (error) {
      setRefusal(
        `These edits are still here: the browser refused to discard them. ${
          error instanceof Error ? error.message : String(error)
        }`
      );
    } finally {
      notifyManager.schedule(() => setDiscarding(false));
    }
  };
  return (
    <li className="space-y-1" data-testid="kept-edit">
      <p className={`text-xs ${textSecondaryOnSurface}`}>
        {entry.tabOnly
          ? "This edit is not saved. Only this tab holds it, and closing or reloading the tab loses it."
          : `Edits saved ${savedRange(entry)}`}
      </p>
      <p className={textSecondaryOnSurface} data-testid="kept-edit-changes">
        {entryChanges(entry)}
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
      <div
        className={`flex flex-wrap items-center justify-end gap-2 pr-1 ${pressClearance} ${pressClearanceAbove}`}
      >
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
            <Button onClick={() => copy(insertedText)} variant="secondary-compact">
              Copy text
            </Button>
          </>
        ) : null}
        {onApply === undefined ? null : (
          <Button
            onClick={(event) => {
              armHeldClick(event);
              setApplying(true);
              setRefusal(undefined);
              void onApply(pressOfWrite()).catch((error: unknown) => {
                console.error("Could not apply kept edits to the document", error);
                setApplying(false);
                setRefusal("These edits could not be applied.");
              });
            }}
            pending={applyHeld}
            variant="secondary-compact"
          >
            Apply to this document
          </Button>
        )}
        <Button
          onClick={(event) => {
            armHeldClick(event);
            setDiscarding(true);
            setRefusal(undefined);
            void discard(pressOfWrite());
          }}
          pending={discardHeld}
          variant="secondary-compact"
        >
          {discardHeld ? "Discarding…" : "Discard"}
        </Button>
      </div>
    </li>
  );
}

const APPLICABLE: Readonly<Record<KeptReason, boolean>> = {
  "before-delete": true,
  deleted: false,
  parked: true,
  "read-only": false,
  removed: false,
  unread: false,
};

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
  busy: boolean;
  current: DocumentConnection["doc"] | undefined;
  forgetRefusal: () => void;
  refused: string | undefined;
  unopened: boolean;
} {
  const runtime = useContext(DocumentRuntime);
  const queryClient = useQueryClient();
  const [current, setCurrent] = useState<DocumentConnection["doc"]>();
  const [sending, setSending] = useState(false);
  const [opened, setOpened] = useState(0);
  const [unopened, setUnopened] = useState(false);
  const [refused, setRefused] = useState<{
    artifactId: string;
    kept: number;
    notice: string;
  }>();
  const [busy, setBusy] = useState(false);
  const writerDocument = useRef(document);
  writerDocument.current = document;
  const refusals = useRef(0);
  const opens = login !== undefined && (wanted || sending);
  const openToSend = useCallback(() => {
    setSending(true);
    setOpened((count) => count + 1);
  }, []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `opened` is the trigger, not a read: each new count opens the document again
  useEffect(() => {
    if (!opens) {
      return;
    }
    let stopped = false;
    let connection: DocumentConnection | undefined;
    let writable = false;
    let synced = false;
    let kept: number | undefined;
    let reopening: number | undefined;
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
          onBusy(refused) {
            if (!stopped) setBusy(refused);
          },
          onDeletedSinceOpened() {
            if (stopped) return;
            writable = false;
            show();
            void readingAs(backgroundRead(), () =>
              queryClient.invalidateQueries({ queryKey: ["kept-edits"] })
            );
          },
          onOutsideSchema() {
            if (stopped) return;
            writable = false;
            show();
            const delay = SCHEMA_REFUSAL_DELAYS_MS[refusals.current];
            if (delay === undefined) {
              setUnopened(true);
              return;
            }
            refusals.current += 1;
            reopening = window.setTimeout(() => {
              setOpened((count) => count + 1);
              void readingAs(backgroundRead(), () =>
                queryClient.invalidateQueries({ queryKey: ["kept-edits"] })
              );
            }, delay);
          },
          onUpdateRefused(outcome) {
            if (stopped) return;
            writable = false;
            show();
            void outcome.then((refusal) => {
              const notice = refusalNotice(refusal);
              if (notice !== undefined) {
                setRefused({ artifactId, kept: refusal.kept, notice });
              }
              if (stopped) return;
              if (refusal.changed) openToSend();
              void queryClient.invalidateQueries({ queryKey: ["kept-edits"] });
            });
          },
          onPending(state) {
            if (stopped) return;
            if (state.count === 0) {
              setSending(false);
              if (state.kept === 0) {
                setRefused((current) =>
                  current !== undefined && current.kept > 0 ? undefined : current
                );
              }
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
            refusals.current = 0;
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
        console.error("Could not open the document to apply kept edits to it", error);
        setUnopened(true);
      });
    return () => {
      stopped = true;
      window.clearTimeout(reopening);
      connection?.destroy();
      setCurrent(undefined);
      setBusy(false);
    };
  }, [artifactId, deleteCount, login, opened, opens, openToSend, queryClient, runtime]);
  return {
    applied: () => {
      setRefused(undefined);
      openToSend();
    },
    busy,
    current,
    forgetRefusal: () => setRefused(undefined),
    refused: refused?.artifactId === artifactId ? refused.notice : undefined,
    unopened,
  };
}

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
  const rowsKey = ["kept-edits", "rows", artifactId, login];
  const kept = useQuery({
    enabled: login !== undefined,
    queryFn: async (): Promise<KeptRows> =>
      (await loadKeptStore(login)).listKeptRows(artifactId, login),
    queryKey: rowsKey,
    staleTime: 0,
  });
  const rows = kept.data?.rows;
  const shows = (rows?.length ?? 0) > 0;
  const transport = useQuery({
    enabled: shows,
    queryFn: loadKeptTransport,
    queryKey: ["kept-edits", "transport"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const answerKey = ["kept-edits", "answer", artifactId, login];
  const read = useQuery({
    enabled: answer === undefined && shows,
    queryFn: () => readDocumentAnswer(artifactId),
    queryKey: answerKey,
    staleTime: 0,
  });
  useReadAgainOnFocus({
    failedRead: ({ data }) => (data as DocumentAnswer | undefined)?.kind === "unknown",
    queryKey: answerKey,
    watches: answer === undefined && shows,
  });
  const documentAnswer = answer ?? read.data;
  const recorded = rows === undefined ? undefined : recordedDocument(rows);
  const answerKind = documentAnswer?.kind;
  const answerDeleteCount =
    documentAnswer?.kind === "live" ? documentAnswer.deleteCount : undefined;
  const groups = useMemo(() => {
    if (rows === undefined || answerKind === undefined) {
      return [];
    }
    const said: DocumentAnswer =
      answerKind === "live"
        ? { deleteCount: answerDeleteCount, kind: "live" }
        : { kind: answerKind };
    return keptGroups(rows, said, waitingReadOnly);
  }, [rows, answerKind, answerDeleteCount, waitingReadOnly]);
  const dispatchName = useQuery({
    enabled: groups.length > 0 && recorded === undefined && documentAnswer?.kind === "live",
    queryFn: () => nameFromDispatch(artifactId),
    queryKey: ["kept-edits", "name", artifactId],
  });
  const { applied, busy, current, forgetRefusal, refused, unopened } = useCurrentDocument({
    artifactId,
    deleteCount: answerDeleteCount,
    document: recorded,
    login,
    wanted: groups.some(({ reason }) => APPLICABLE[reason]),
  });
  const [documentRevision, setDocumentRevision] = useState(0);
  useEffect(() => {
    const transportModule = transport.data;
    if (current === undefined || transportModule === undefined) return;
    return transportModule.watchDocument(current, () => setDocumentRevision((count) => count + 1));
  }, [current, transport.data]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `documentRevision` is the trigger: the live document changes in place, and each change it reports reads the entries against it again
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
  const failure = readFailure(kept);
  const refusal =
    refused === undefined ? null : (
      <p className={dangerText} role="status">
        {refused}
      </p>
    );
  if (grouped.length === 0) {
    return (
      <>
        {refusal}
        {busy ? <DispatchBusy /> : null}
        {failure}
      </>
    );
  }
  const apply = async (entry: KeptEntry, press: WritePress): Promise<void> => {
    const { applyKeptRows } = await loadKeptStore(login);
    await applyKeptRows(entry.keys, { deleteCount: answerDeleteCount, login });
    applied();
    await pressThroughReads(queryClient, press, () =>
      queryClient.invalidateQueries({ queryKey: ["kept-edits"] })
    );
  };
  const takeOut = (entry: KeptEntry): void => {
    const gone = new Set(entry.keys.map(editText));
    queryClient.setQueryData<KeptRows>(
      rowsKey,
      (current) =>
        current && { ...current, rows: current.rows.filter((row) => !gone.has(editText(row.key))) }
    );
  };
  const name = recorded?.name ?? dispatchName.data ?? "A removed document";
  return (
    <section aria-label="Unsent edits" className="space-y-4 text-sm" data-testid="kept-edits">
      <p className={textSecondaryOnSurface}>{name}</p>
      {refusal}
      {busy ? <DispatchBusy /> : null}
      {failure}
      {unopened ? (
        <p className={dangerText} role="status">
          This document could not be opened, so these edits cannot be applied to it now. Copy the
          text you need; Apply to this document returns once the document opens.
        </p>
      ) : null}
      {grouped.map(({ reason, entries }) => (
        <div className="space-y-2" key={reason}>
          <h2 className={`text-sm font-semibold ${textPrimaryOnSurface}`}>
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
                onApply={entry.applies ? (press) => apply(entry, press) : undefined}
                onDiscarded={() => {
                  forgetRefusal();
                  takeOut(entry);
                }}
              />
            ))}
          </ul>
        </div>
      ))}
    </section>
  );
}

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

function KeptDocumentsList(): ReactNode {
  const kept = useKeptDocuments();
  if (kept.isPending) {
    return <p className={textMutedOnCanvas}>Loading unsent edits…</p>;
  }
  const failure = readFailure(kept);
  const documents = kept.data?.documents ?? [];
  if (documents.length === 0) {
    return (
      failure ?? <p className={textMutedOnCanvas}>No unsent edits are kept in this browser.</p>
    );
  }
  return (
    <>
      {failure}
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

export function KeptEditsView({
  artifactId,
  waitingReadOnly,
}: {
  readonly artifactId: string | undefined;
  readonly waitingReadOnly: boolean;
}): ReactNode {
  return (
    <section className="space-y-4">
      <h1 className="text-xl font-semibold">{KEPT_EDITS_LINE}</h1>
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
