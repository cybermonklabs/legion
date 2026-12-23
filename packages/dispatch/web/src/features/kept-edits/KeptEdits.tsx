import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { exactTimeLabel } from "../../components/list/age";
import { copyText } from "../../lib/clipboard";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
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

function useSignedInLogin(reads = true): string | undefined {
  return useQuery({ ...whoAmIQuery(), enabled: reads }).data?.login;
}

interface KeptDocument {
  readonly artifactId: string;
  readonly rows: readonly KeptRow[];
  readonly answer: DocumentAnswer;
  readonly name: string | undefined;
}

async function nameFromDispatch(artifactId: string): Promise<string | null> {
  try {
    return (await api.getArtifact(artifactId)).name;
  } catch {
    return null;
  }
}

function useKeptDocuments(): { documents: readonly KeptDocument[]; loaded: boolean } {
  const login = useSignedInLogin();
  const query = useQuery({
    enabled: login !== undefined,
    queryFn: async (): Promise<KeptDocument[]> => {
      const { listKeptDocuments } = await loadKeptStore();
      const held = await listKeptDocuments(login);
      const documents = await Promise.all(
        held.map(async ({ artifactId, rows }): Promise<KeptDocument | undefined> => {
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
      return documents.filter((document) => document !== undefined);
    },
    queryKey: ["kept-edits", "documents", login],
    staleTime: 0,
  });
  return { documents: query.data ?? [], loaded: query.isSuccess };
}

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

function savedRange(entry: KeptEntry): string {
  const from = exactTimeLabel(new Date(entry.from));
  return entry.to === entry.from ? from : `${from}–${exactTimeLabel(new Date(entry.to))}`;
}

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
    queryKey: ["kept-edits", "answer", artifactId, login],
    staleTime: 0,
  });
  const documentAnswer = answer ?? read.data;
  const recorded = rows.data === undefined ? undefined : recordedName(rows.data);
  const dispatchName = useQuery({
    enabled: recorded === undefined && documentAnswer?.kind === "live",
    queryFn: () => nameFromDispatch(artifactId),
    queryKey: ["kept-edits", "name", artifactId],
  });
  const answerKind = documentAnswer?.kind;
  const answerDeleteCount =
    documentAnswer?.kind === "live" ? documentAnswer.deleteCount : undefined;
  const grouped = useMemo(() => {
    const transportModule = transport.data;
    if (transportModule === undefined || rows.data === undefined || answerKind === undefined) {
      return [];
    }
    const said: DocumentAnswer =
      answerKind === "live"
        ? { deleteCount: answerDeleteCount, kind: "live" }
        : { kind: answerKind };
    return keptGroups(rows.data, said, waitingReadOnly).map(({ reason, rows: group }) => ({
      entries: transportModule.keptEntries(group),
      reason,
    }));
  }, [transport.data, rows.data, answerKind, answerDeleteCount, waitingReadOnly]);
  if (transport.data === undefined || rows.data === undefined || documentAnswer === undefined) {
    return null;
  }
  if (grouped.length === 0) {
    return null;
  }
  const name = recorded ?? dispatchName.data ?? "A removed document";
  return (
    <section aria-label="Unsent edits" className="space-y-4 text-sm" data-testid="kept-edits">
      <p className={textSecondaryOnSurface}>{name}</p>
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
      {shown === undefined ? null : <KeptEditsPanel artifactId={shown} />}
      <KeptEditsLine />
    </>
  );
}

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
