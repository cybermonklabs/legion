import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import {
  type ComponentType,
  type ReactNode,
  useCallback,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { api } from "../../../api/client";
import { artifactAtAddress } from "../../../api/issue-cache";
import type { Artifact } from "../../../api/types";
import type { BarActionProps, BarActionRefusal } from "../../../components/BarAction";
import { textGlyph } from "../../../components/bar-look";
import { ControlRow } from "../../../components/ControlRow";
import { barActionOrMoreIn } from "../../../components/control-names";
import { QueryError } from "../../../components/QueryError";
import {
  addressPath,
  copyAddress,
  useCappedAddressParam,
  usePageAddress,
} from "../../../lib/page-address";
import { borderDefault, linkText, textMutedOnSurface } from "../../../theme/shell-classes";
import { artifactVersionUrl, formatArtifactBytes } from "../../artifacts/ArtifactHeader";
import {
  ArtifactDropZone,
  ArtifactUploadStaging,
  useArtifactUpload,
} from "../../artifacts/ArtifactUpload";
import {
  CLOSED_ISSUE_DOCUMENT_REFUSAL,
  NEW_DOCUMENT_LABEL,
  useNewDocument,
} from "../../artifacts/CreateDocument";
import { DeletedDocumentRoute } from "../../artifacts/DeletedDocument";
import { RemoveDocument, removalIsOffered } from "../../artifacts/DocumentWayBack";
import { ApprovalChip } from "../../doc/ApprovalChip";
import { AgentName } from "../../refs/AgentName";
import { CopyRefButton } from "../../refs/CopyRefButton";
import { buildIssuePath } from "../../refs/page-routes";
import { documentRoute } from "../../refs/routes";
import { Timestamp } from "../../refs/Timestamp";
import { bringOnScreen } from "../identity-block";
import { DOCUMENTS_WORDS, FILE_WORDS, STATE_LINES } from "../page-words";
import { ShowNext } from "../threads/ShowNext";
import {
  type ConvertedQueryView,
  DOCUMENTS_PAGE_SIZE,
  documentsPage,
  type Folder,
  type FolderArtifact,
  type FolderEntry,
  folderControlsWritable,
  folderEntryId,
  nextDocumentsOffset,
} from "./documents-model";
import { FolderDialog, type FolderDialogState } from "./FolderDialog";
import {
  defaultFolderApi,
  type FolderApi,
  folderQueryKeys,
  readFolderCollection,
} from "./folder-api";
import { OpenedResource } from "./OpenedResource";
import { type DocumentsEventSource, useDocumentsFolders } from "./useDocumentsFolders";

export interface DocumentsRowsProps {
  readonly entries: readonly FolderEntry[];
  readonly renderEntry: (entry: FolderEntry) => ReactNode;
}

/** Integration point for the shared queued-draw hook. This view supplies no queue of its own. */
export type DocumentsRowsRenderer = ComponentType<DocumentsRowsProps>;

function DocumentsRows({ entries, renderEntry }: DocumentsRowsProps): ReactNode {
  return <>{entries.map(renderEntry)}</>;
}

export interface DocumentsViewBodyProps {
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly ownerMode: "document" | "node";
  readonly nodeModeWritable?: boolean;
  readonly folderApi?: FolderApi;
  readonly subscribe?: DocumentsEventSource;
  /** Explicit canonical classifications; actual artifacts are never classified by filename. */
  readonly queryViews?: readonly ConvertedQueryView[];
  readonly openedSlug?: string;
  readonly version?: number;
  readonly askId?: string;
  readonly commentId?: string;
  readonly onBack: () => void;
  readonly onVersionChange: (version: number | null) => void;
  readonly Rows?: DocumentsRowsRenderer;
}

interface CollectionProps {
  readonly api: FolderApi;
  readonly issueKey: string;
  readonly folderId: string | null;
  readonly documents: ReadonlyMap<string, Artifact>;
  readonly excluded: ReadonlySet<string>;
  readonly filterQuery: string;
  readonly documentHref: (artifact: FolderArtifact, comments?: boolean) => string;
  readonly onDialog: (dialog: FolderDialogState) => void;
  readonly pending: boolean;
  readonly writable: boolean;
  readonly Rows: DocumentsRowsRenderer;
}

/** Identity/preview, recorded facts/state, then actions; each group wraps as a whole. */
function DocumentRow({
  artifact,
  collection,
}: {
  readonly artifact: FolderArtifact;
  readonly collection: CollectionProps;
}): ReactNode {
  const document = collection.documents.get(artifact.id);
  const href = collection.documentHref(artifact);
  const latest = artifact.latest_version;
  return (
    <li
      className={`flex min-w-0 flex-wrap items-center gap-3 border-b py-3 ${borderDefault}`}
      data-artifact-id={artifact.id}
      data-document-id={artifact.id}
      data-document-row=""
      data-folder-id={collection.folderId ?? ""}
    >
      <div className="flex min-w-0 flex-1 items-center gap-3">
        {artifact.kind === "image" && latest !== null ? (
          <img
            alt={`${artifact.name} version ${latest}`}
            className="size-10 shrink-0 object-cover"
            loading="lazy"
            src={artifactVersionUrl(artifact.id, latest)}
          />
        ) : null}
        <div className="min-w-0 flex-1 break-words">
          <Link className={`font-medium underline ${linkText}`} to={href}>
            {artifact.name}
          </Link>
          <p className={`text-xs ${textMutedOnSurface}`}>
            {artifact.kind === "doc" || artifact.kind === "file" || artifact.kind === "image"
              ? FILE_WORDS[artifact.kind]
              : artifact.kind}{" "}
            · {artifact.version_count}{" "}
            {artifact.version_count === 1 ? DOCUMENTS_WORDS.version : DOCUMENTS_WORDS.versions}
            {latest === null ? "" : ` · ${DOCUMENTS_WORDS.current_version} ${latest}`}
            {artifact.latest_version_size === null
              ? ""
              : ` · ${formatArtifactBytes(artifact.latest_version_size)}`}
            {` · ${DOCUMENTS_WORDS.updated} `}
            <Timestamp at={artifact.latest_version_at ?? artifact.created_at} />
          </p>
          <p className={`text-xs ${textMutedOnSurface}`}>
            {DOCUMENTS_WORDS.created} <Timestamp at={artifact.created_at} /> {DOCUMENTS_WORDS.by}{" "}
            <AgentName actor={artifact.created_by} />
          </p>
          {artifact.primary ? <span className="text-xs">{DOCUMENTS_WORDS.primary}</span> : null}
          {document === undefined ? null : <ApprovalChip artifact={document} />}
        </div>
      </div>
      <div className="flex min-w-0 flex-wrap items-center gap-3 text-sm">
        <CopyRefButton route={documentRoute(artifact)} />
        {latest === null ? null : (
          <a
            className={`underline ${linkText}`}
            download=""
            href={artifactVersionUrl(artifact.id, latest, { download: true })}
          >
            {DOCUMENTS_WORDS.download_version} {latest}
          </a>
        )}
        <Link className={`underline ${linkText}`} to={collection.documentHref(artifact, true)}>
          {DOCUMENTS_WORDS.comments}
        </Link>
        <button
          disabled={!collection.writable || collection.pending}
          onClick={() =>
            collection.onDialog({
              artifact,
              kind: "place-document",
              previousFolderId: collection.folderId,
            })
          }
          type="button"
        >
          {DOCUMENTS_WORDS.move}
        </button>
        {document !== undefined && removalIsOffered(document) ? (
          <RemoveDocument artifact={document} />
        ) : null}
      </div>
    </li>
  );
}

/** Folder name/disclosure, then mutation controls; nested sibling pages stand below the row. */
function FolderRow({
  folder,
  collection,
}: {
  readonly folder: Folder;
  readonly collection: CollectionProps;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  return (
    <li className="min-w-0">
      <div
        className={`flex min-w-0 flex-wrap items-center gap-3 border-b py-3 ${borderDefault}`}
        data-folder-id={folder.id}
        data-folder-row=""
        data-parent-id={folder.parent_id ?? ""}
        data-pending={collection.pending || undefined}
      >
        <button
          aria-expanded={expanded}
          className="min-h-11 min-w-0 flex-1 break-words text-left font-medium"
          onClick={() => setExpanded((current) => !current)}
          type="button"
        >
          <span aria-hidden="true">{expanded ? "▾ " : "▸ "}</span>
          {folder.name}
        </button>
        <div className="flex flex-wrap gap-3 text-sm">
          <button
            disabled={!collection.writable || collection.pending}
            onClick={() => collection.onDialog({ folder, kind: "rename" })}
            type="button"
          >
            {DOCUMENTS_WORDS.rename}
          </button>
          <button
            disabled={!collection.writable || collection.pending}
            onClick={() => collection.onDialog({ folder, kind: "move-folder" })}
            type="button"
          >
            {DOCUMENTS_WORDS.move}
          </button>
          <button
            disabled={!collection.writable || collection.pending}
            onClick={() => collection.onDialog({ folder, kind: "delete" })}
            type="button"
          >
            {DOCUMENTS_WORDS.delete}
          </button>
          <button
            disabled={!collection.writable || collection.pending}
            onClick={() => collection.onDialog({ kind: "create", parentId: folder.id })}
            type="button"
          >
            {DOCUMENTS_WORDS.create_subfolder}
          </button>
        </div>
      </div>
      {expanded ? (
        <div className="min-w-0 border-l pl-3">
          <SiblingCollection {...collection} folderId={folder.id} />
        </div>
      ) : null}
    </li>
  );
}

/** One server-ordered mixed collection: twenty folders/documents together per press. */
function SiblingCollection(props: CollectionProps): ReactNode {
  const { api, excluded, filterQuery, folderId, issueKey, pending, Rows } = props;
  const searching = filterQuery !== "";
  const read = useInfiniteQuery({
    enabled: !searching,
    getNextPageParam: nextDocumentsOffset<FolderEntry>,
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      api.listEntries(
        issueKey,
        folderId,
        { limit: DOCUMENTS_PAGE_SIZE, offset: pageParam },
        signal
      ),
    queryKey: folderQueryKeys.siblings(issueKey, folderId),
  });
  // The route has no q parameter. A requested filter reads the complete sibling collection,
  // then pages its matches; filtering just twenty loaded rows would hide later matches.
  const search = useQuery({
    enabled: searching,
    queryFn: ({ signal }) =>
      readFolderCollection((page) => api.listEntries(issueKey, folderId, page, signal)),
    queryKey: [...folderQueryKeys.siblings(issueKey, folderId), "filter"],
  });
  const [searchPage, setSearchPage] = useState({ query: "", shown: DOCUMENTS_PAGE_SIZE });
  const held = useRef(read.data);
  const heldSearch = useRef(search.data);
  if (!pending) {
    held.current = read.data;
    heldSearch.current = search.data;
  }
  const data = pending ? held.current : read.data;
  const searchData = pending ? heldSearch.current : search.data;
  const collection = searching
    ? (searchData ?? [])
    : (data?.pages.flatMap((page) => page.items ?? []) ?? []);
  const matching = collection.filter(
    (entry) =>
      entry.kind === "folder" ||
      (!excluded.has(entry.artifact.id) &&
        (!searching ||
          entry.artifact.name.toLocaleLowerCase().includes(filterQuery) ||
          entry.artifact.kind.toLocaleLowerCase().includes(filterQuery)))
  );
  const shown = searchPage.query === filterQuery ? searchPage.shown : DOCUMENTS_PAGE_SIZE;
  const filteredPage = searching ? documentsPage(matching, shown) : undefined;
  const entries = filteredPage?.entries ?? matching;
  const loaded = data?.pages.reduce((count, page) => count + (page.items?.length ?? 0), 0) ?? 0;
  const remaining = filteredPage?.remaining ?? Math.max(0, (data?.pages[0]?.total ?? 0) - loaded);
  const status = searching ? search : read;
  const ready = searching ? searchData !== undefined : data !== undefined;
  return (
    <div className="min-w-0 space-y-3" data-folder-collection={folderId ?? ""}>
      {status.isPending ? <p role="status">{STATE_LINES.canonical_collection_loading}</p> : null}
      {status.isError ? (
        <QueryError
          error={status.error}
          message={STATE_LINES.canonical_collection_failed}
          onRetry={() => void status.refetch()}
          retrying={status.isFetching}
        />
      ) : null}
      {ready && entries.length === 0 && remaining === 0 ? (
        <p>
          {searching
            ? STATE_LINES.canonical_documents_no_match
            : folderId === null
              ? STATE_LINES.canonical_documents_empty
              : STATE_LINES.canonical_folder_empty}
        </p>
      ) : null}
      <ul aria-label={folderId === null ? DOCUMENTS_WORDS.collection : DOCUMENTS_WORDS.contents}>
        <Rows
          entries={entries}
          renderEntry={(entry) =>
            entry.kind === "folder" ? (
              <FolderRow collection={props} folder={entry.folder} key={folderEntryId(entry)} />
            ) : (
              <DocumentRow
                artifact={entry.artifact}
                collection={props}
                key={folderEntryId(entry)}
              />
            )
          }
        />
      </ul>
      <ShowNext
        busy={status.isFetching || pending}
        left={remaining}
        onShow={() => {
          if (searching) setSearchPage({ query: filterQuery, shown: shown + DOCUMENTS_PAGE_SIZE });
          else void read.fetchNextPage();
        }}
      />
    </div>
  );
}

/** Actual resources only. Artifact reads, upload/create and the full document editor are shared. */
export function DocumentsViewBody({
  askId,
  commentId,
  folderApi = defaultFolderApi,
  isClosed,
  issueKey,
  nodeModeWritable = false,
  onBack,
  onVersionChange,
  openedSlug,
  ownerMode,
  queryViews = [],
  Rows = DocumentsRows,
  subscribe,
  version,
}: DocumentsViewBodyProps): ReactNode {
  const tab = useRef<HTMLDivElement>(null);
  const lastOpened = useRef<HTMLAnchorElement | null>(null);
  const wasOpen = useRef(false);
  useLayoutEffect(() => {
    const returning = wasOpen.current && openedSlug === undefined;
    wasOpen.current = openedSlug !== undefined;
    if (returning && lastOpened.current?.isConnected) {
      lastOpened.current.focus({ preventScroll: true });
      bringOnScreen(lastOpened.current);
    }
  }, [openedSlug]);
  const closedId = useId();
  const [dialog, setDialog] = useState<FolderDialogState>();
  const address = usePageAddress();
  const [filter, setFilter] = useCappedAddressParam("q");
  const listFilter = useRef(filter);
  if (openedSlug === undefined) listFilter.current = filter;
  const shownFilter = openedSlug === undefined ? filter : listFilter.current;
  const documentHref = useCallback(
    (artifact: FolderArtifact, comments = false) => {
      const query = copyAddress(address.search);
      for (const key of ["v", "ask", "comment", "mark", "comments"]) query.delete(key);
      if (comments) query.set("comments", "1");
      return addressPath(
        buildIssuePath({ key: issueKey, kind: "artifact", slug: artifact.slug }),
        query
      );
    },
    [address.search, issueKey]
  );
  const documents = useQuery({
    queryFn: () => api.listArtifacts(issueKey),
    queryKey: ["artifacts", issueKey],
  });
  const folders = useQuery({
    queryFn: ({ signal }) =>
      readFolderCollection((page) => folderApi.listFolders(issueKey, page, signal)),
    queryKey: folderQueryKeys.folders(issueKey),
  });
  const writable = folderControlsWritable(ownerMode, nodeModeWritable, isClosed);
  const folderWrites = useDocumentsFolders({ api: folderApi, issueKey, subscribe, writable });
  const refusal: BarActionRefusal | undefined = isClosed
    ? { id: closedId, words: CLOSED_ISSUE_DOCUMENT_REFUSAL }
    : undefined;
  const upload = useArtifactUpload({ issue: issueKey }, { refusal: refusal?.words ?? null });
  const opener = useCallback(() => barActionOrMoreIn(tab.current, NEW_DOCUMENT_LABEL), []);
  const uploadAction = useCallback(() => barActionOrMoreIn(tab.current, "Upload"), []);
  const create = useNewDocument({
    documents: documents.data ?? [],
    opener,
    owner: { issue: issueKey },
    refusal,
  });
  const byId = useMemo(
    () => new Map((documents.data ?? []).map((document) => [document.id, document])),
    [documents.data]
  );
  const excluded = useMemo(
    () =>
      new Set(
        queryViews.flatMap((view) => (view.artifactId === undefined ? [] : [view.artifactId]))
      ),
    [queryViews]
  );
  const opened = documents.data?.find(
    (document) => document.slug === openedSlug && !excluded.has(document.id)
  );
  const actions: BarActionProps[] = [
    create.action,
    ...(upload.pendingFile === null
      ? [{ icon: textGlyph("↑"), label: "Upload", onPress: upload.openPicker, refusal }]
      : []),
  ];
  return (
    <div
      className="min-w-0 space-y-4"
      data-documents-view=""
      data-view="documents"
      data-folder-state={
        folderWrites.state.phase === "idle" ? undefined : `folder/${folderWrites.state.phase}`
      }
      data-live-event={folderWrites.live ? "folder/live-event" : undefined}
      ref={tab}
    >
      <div
        hidden={openedSlug !== undefined}
        onClickCapture={(event) => {
          if (!(event.target instanceof Element)) return;
          const anchor = event.target.closest<HTMLAnchorElement>("[data-document-row] a");
          if (anchor !== null && !anchor.hasAttribute("download")) lastOpened.current = anchor;
        }}
      >
        <ControlRow
          actions={actions}
          search={{
            label: DOCUMENTS_WORDS.filter,
            onChange: setFilter,
            placeholder: DOCUMENTS_WORDS.filter,
            value: shownFilter,
          }}
        />
        {create.form}
        <ArtifactUploadStaging handBack={uploadAction} upload={upload} />
        {refusal === undefined ? null : <p id={refusal.id}>{refusal.words}</p>}
        <button
          className="min-h-11 text-sm font-medium"
          disabled={!writable || folderWrites.pending || folders.isPending || folders.isError}
          onClick={() => setDialog({ kind: "create", parentId: null })}
          type="button"
        >
          {DOCUMENTS_WORDS.create_folder}
        </button>
        {ownerMode === "node" && !nodeModeWritable ? (
          <p role="status">{STATE_LINES.canonical_folders_readonly}</p>
        ) : null}
        {documents.isPending ? (
          <p role="status">{STATE_LINES.canonical_documents_loading}</p>
        ) : null}
        {documents.isError ? (
          <QueryError
            error={documents.error}
            message={STATE_LINES.canonical_documents_failed}
            onRetry={() => void documents.refetch()}
            retrying={documents.isFetching}
          />
        ) : null}
        {folders.isError ? (
          <QueryError
            error={folders.error}
            message={STATE_LINES.canonical_folders_failed}
            onRetry={() => void folders.refetch()}
            retrying={folders.isFetching}
          />
        ) : null}
        {queryViews.length === 0 ? null : (
          <nav aria-label={DOCUMENTS_WORDS.query_views} className="space-y-2">
            <h3 className="text-sm font-semibold">{DOCUMENTS_WORDS.query_views}</h3>
            {queryViews.map((view) => (
              <Link className={`block underline ${linkText}`} key={view.href} to={view.href}>
                {view.name} · {DOCUMENTS_WORDS.query_view}
              </Link>
            ))}
          </nav>
        )}
        {folderWrites.state.phase === "write-refused" ? (
          <p className="whitespace-pre-wrap" role="alert">
            {folderWrites.state.operation.kind === "place-document"
              ? `${folderWrites.state.operation.artifact.name}: `
              : ""}
            {folderWrites.state.reason}
          </p>
        ) : null}
        {folderWrites.readNotice === undefined ? null : (
          <p role="alert">{folderWrites.readNotice}</p>
        )}
        <ArtifactDropZone upload={upload}>
          <SiblingCollection
            api={folderApi}
            documentHref={documentHref}
            documents={byId}
            excluded={excluded}
            filterQuery={shownFilter.trim().toLocaleLowerCase()}
            folderId={null}
            issueKey={issueKey}
            onDialog={setDialog}
            pending={folderWrites.pending}
            Rows={Rows}
            writable={writable && folders.data !== undefined && !folders.isError}
          />
        </ArtifactDropZone>
        {dialog === undefined || !writable ? null : (
          <FolderDialog
            api={folderApi}
            dialog={dialog}
            folders={folders.data ?? []}
            issueKey={issueKey}
            key={
              dialog.kind === "create"
                ? `create:${dialog.parentId}`
                : dialog.kind === "place-document"
                  ? dialog.artifact.id
                  : dialog.folder.id
            }
            onClose={() => setDialog(undefined)}
            onWrite={folderWrites.write}
            pending={folderWrites.pending}
          />
        )}
      </div>
      {openedSlug === undefined ? null : opened === undefined ? (
        <section>
          {documents.isError ? (
            <QueryError
              error={documents.error}
              message={STATE_LINES.canonical_document_failed}
              onRetry={() => void documents.refetch()}
              retrying={documents.isFetching}
            />
          ) : documents.isPending ? (
            <p role="status">{STATE_LINES.canonical_document_loading}</p>
          ) : artifactAtAddress(documents.data, openedSlug) === undefined ? (
            <DeletedDocumentRoute
              missing={<p>{STATE_LINES.canonical_document_missing}</p>}
              owner={{ issue: issueKey }}
              slug={openedSlug}
            />
          ) : (
            // A live document named by its name, or a converted query view's, opens nowhere in
            // this view, and the deleted-inclusive route would wait for it to open.
            <p>{STATE_LINES.canonical_document_missing}</p>
          )}
          <button onClick={onBack} type="button">
            {DOCUMENTS_WORDS.back}
          </button>
        </section>
      ) : (
        <OpenedResource
          artifact={opened}
          askId={askId}
          commentId={commentId}
          isClosed={isClosed}
          issueKey={issueKey}
          key={opened.id}
          onBack={onBack}
          onVersionChange={onVersionChange}
          version={version}
        />
      )}
    </div>
  );
}
