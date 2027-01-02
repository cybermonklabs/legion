import type {
  Artifact,
  ArtifactWithTrees,
  IssueReferencesAnswer,
  ReferenceLink,
} from "@legion/contracts";
import { graphNodeKey, issueReferenceSections } from "@legion/contracts/dispatch-api-graph";
import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";
import { Sign } from "@legion/design/forms";
import { Button, DisclosureButton } from "@legion/design/ui";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useCallback, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { apiErrorMessage } from "../../api/client";
import { foldersQuery, issueArtifactsQuery } from "../../api/queries";
import {
  issueReferenceCountsQuery,
  issueReferencesPageQuery,
  type ReferenceCountsRead,
  type ReferenceDirection,
  type ReferenceDisclosureItem,
} from "../../api/reference-reads";
import type { BarActionProps, BarActionRefusal, MoreRowProps } from "../../components/BarAction";
import { textGlyph } from "../../components/bar-look";
import { barActionOrMoreIn } from "../../components/control-names";
import { useReadPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { ControlRow } from "../../components/list/ControlRow";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { useCappedAddressParam, usePageAddress } from "../../lib/page-address";
import { compareTimestamps } from "../../lib/timestamps";
import { badgePrimary } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { useReadAgainFocus } from "../doc/read-again-focus";
import { AgentName } from "../refs/AgentName";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { buildIssuePath, buildProjectPath, parseIssuePath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import {
  buildDispatchReference,
  buildReferencePath,
  documentRoute,
  isAgentArtifact,
  parseNodeReference,
  referenceHref,
} from "../refs/routes";
import { EMPTY_CUT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { ArtifactDropZone, ArtifactUploadStaging, useArtifactUpload } from "./ArtifactUpload";
import { artifactSign } from "./artifact-signs";
import {
  CLOSED_ISSUE_DOCUMENT_REFUSAL,
  DocumentForm,
  loadedTitleCheck,
  NEW_DOCUMENT_LABEL,
  useNewDocument,
} from "./CreateDocument";
import {
  ARTIFACTS_NOT_LOADED,
  CLOSED_ISSUE_DELETE_REFUSAL,
  RemovalNotice,
  removalIsOffered,
  useRemoveDocument,
} from "./DocumentWayBack";
import { type DocumentRowParts, FolderTree, ROW_ATTRIBUTE, RowLead, RowMenu } from "./FolderTree";
import { formatArtifactBytes } from "./file-words";
import { FOLDER_WORDS } from "./folder-words";
import { useNewFolder } from "./folder-writes";
import { TitleForm } from "./TitleForm";
import { artifactVersionUrl, saveDownload } from "./version-address";

const ARTIFACT_WORDS = {
  document: "Document artifact",
  file: "File artifact",
  image: "Image artifact",
} as const;

function ArtifactKindIcon({ kind }: { kind: Artifact["kind"] }): ReactNode {
  const sign = artifactSign(kind);
  return (
    <span
      aria-hidden="true"
      className={`shrink-0 ${textSecondaryOnSurface}`}
      title={ARTIFACT_WORDS[sign]}
    >
      <Sign className="size-5" sign={sign} />
    </span>
  );
}

function artifactPath(artifact: Artifact): string {
  if (isAgentArtifact(artifact)) {
    return buildReferencePath(documentRoute(artifact));
  }
  return artifact.issue_key === null
    ? buildProjectPath({
        kind: "document",
        project: artifact.project,
        slug: artifact.slug,
      })
    : buildIssuePath({
        key: artifact.issue_key,
        kind: "artifact",
        slug: artifact.slug,
      });
}

function ArtifactOwner({
  artifact,
}: {
  artifact: Pick<Artifact, "issue_key" | "project" | "session_id">;
}): ReactNode {
  if (artifact.issue_key !== null) return artifact.issue_key;
  if (!isAgentArtifact(artifact)) return artifact.project;
  return (
    <>
      agent <AgentName inline sessionId={artifact.session_id} storedTitle={undefined} />
    </>
  );
}

function ReferencesDisclosure({
  children,
  count,
  label,
}: {
  children: ReactNode;
  count: number;
  label: "References" | "Referenced by";
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <div className={`rounded-lg border p-3 ${borderDefault}`}>
      <div className={`grid grid-cols-1 text-sm font-semibold ${textSecondaryOnSurface}`}>
        <DisclosureButton onClick={() => setOpen(!open)} open={open} size="page">
          {`${label} (${count})`}
        </DisclosureButton>
      </div>
      {open ? children : null}
    </div>
  );
}

function nameSource(node: ReferenceLink["node"]): TextSource | undefined {
  return node.kind === "comment" || node.kind === "ask" || node.kind === "message"
    ? textSourceOf(
        node.kind,
        node.id,
        node.issue_key,
        node.question_document,
        node.made_by?.length === 1 ? node.made_by[0]?.kind : undefined
      )
    : undefined;
}

function NodeName({
  children,
  deleted,
  edited,
  href,
}: {
  children: ReactNode;
  deleted: PostDeletion | null;
  edited: string | null | undefined;
  href: string | undefined;
}): ReactNode {
  const drawn =
    deleted === null ? (
      <>
        {children}
        <EditedMark at={edited} className={`font-normal ${textMutedOnSurface}`} />
      </>
    ) : (
      <DeletedBody deleted={deleted} />
    );
  return href === undefined ? (
    <span className="font-medium">{drawn}</span>
  ) : (
    <Link className={`font-medium underline ${linkText} ${linkHoverText}`} to={href}>
      {drawn}
    </Link>
  );
}

function ReferenceLinkRow({
  alsoReferences,
  near,
  row,
}: {
  alsoReferences: boolean;
  near: "via" | "to";
  row: ReferenceLink;
}): ReactNode {
  const { node } = row;
  const route = node.ref === undefined ? undefined : parseNodeReference(node.ref);
  const href = route === undefined ? undefined : referenceHref(route);
  const source = nameSource(node);
  const deleted = postDeletion(node);
  return (
    <li className={`rounded-lg border p-3 text-sm ${borderDefault}`}>
      {source === undefined || deleted !== null ? (
        <NodeName deleted={deleted} edited={node.edited_at} href={href}>
          {row.name}
        </NodeName>
      ) : (
        <PlainText
          taskComments={EMPTY_CUT}
          markdown={row.name}
          source={source}
          surface="artifacts-reference-name"
          tree={row.name_tree}
        >
          {(name) => (
            <NodeName deleted={null} edited={node.edited_at} href={href}>
              {name ?? ""}
            </NodeName>
          )}
        </PlainText>
      )}
      <p className={textMutedOnSurface}>
        {node.kind === "artifact" ? (
          <>
            {}
            <ArtifactOwner
              artifact={{
                issue_key: node.issue_key ?? null,
                project: node.project ?? "",
                session_id: node.parent?.kind === "session" ? node.parent.id : null,
              }}
            />{" "}
            ·{" "}
          </>
        ) : null}
        {node.kind} · {near} {row.via.kind}
        {alsoReferences ? " · also references this issue" : null}
      </p>
    </li>
  );
}

function MemberReferences({
  references,
}: {
  references: Pick<IssueReferencesAnswer, "members" | "truncated">;
}): ReactNode {
  const members = references.members ?? [];
  if (members.length === 0) {
    return null;
  }
  return (
    <ReferencesDisclosure count={members.length} label="References">
      <section aria-label="References" className="mt-3 space-y-2">
        <ul className="space-y-2">
          {members.map(({ artifact, depth, via }) => (
            <li className={`rounded-lg border p-3 text-sm ${borderDefault}`} key={artifact.id}>
              <Link
                className={`font-medium underline ${linkText} ${linkHoverText}`}
                to={artifactPath(artifact)}
              >
                {artifact.name}
              </Link>
              <p className={textMutedOnSurface}>
                <ArtifactOwner artifact={artifact} /> · via {via.kind} · depth {depth}
              </p>
            </li>
          ))}
        </ul>
        {references.truncated ? (
          <p className={`text-sm ${textMutedOnSurface}`}>more references beyond 8 hops</p>
        ) : null}
      </section>
    </ReferencesDisclosure>
  );
}

const References = memo(function References({
  issueKey,
  references,
}: {
  issueKey: string;
  references: IssueReferencesAnswer | ReferenceCountsRead;
}): ReactNode {
  if ("references_count" in references) {
    if (references.references_count === 0 && references.referenced_by_count === 0) return null;
    return (
      <div className="space-y-3" key={issueKey}>
        {references.references_count > 0 ? (
          <ReferencesDisclosure count={references.references_count} label="References">
            <PagedReferences direction="out" issueKey={issueKey} />
          </ReferencesDisclosure>
        ) : null}
        {references.referenced_by_count > 0 ? (
          <ReferencesDisclosure count={references.referenced_by_count} label="Referenced by">
            <PagedReferences direction="in" issueKey={issueKey} />
          </ReferencesDisclosure>
        ) : null}
      </div>
    );
  }
  if (references.links === undefined) {
    return <MemberReferences references={references} />;
  }
  const sections = issueReferenceSections(references);
  if (sections.references.length === 0 && sections.referencedBy.length === 0) {
    return null;
  }

  return (
    <div className="space-y-3">
      {sections.references.length === 0 ? null : (
        <ReferencesDisclosure count={sections.references.length} label="References">
          <section aria-label="References" className="mt-3">
            <ul className="space-y-2">
              {sections.references.map(({ alsoReferences, row }) => (
                <ReferenceLinkRow
                  alsoReferences={alsoReferences}
                  key={graphNodeKey(row.node)}
                  near="via"
                  row={row}
                />
              ))}
            </ul>
          </section>
        </ReferencesDisclosure>
      )}
      {sections.referencedBy.length === 0 ? null : (
        <ReferencesDisclosure count={sections.referencedBy.length} label="Referenced by">
          <section aria-label="Referenced by" className="mt-3">
            <ul className="space-y-2">
              {sections.referencedBy.map((row) => (
                <ReferenceLinkRow
                  alsoReferences={false}
                  key={graphNodeKey(row.node)}
                  near="to"
                  row={row}
                />
              ))}
            </ul>
          </section>
        </ReferencesDisclosure>
      )}
    </div>
  );
});

function PagedReferences({
  direction,
  issueKey,
}: {
  readonly direction: ReferenceDirection;
  readonly issueKey: string;
}): ReactNode {
  const page = useInfiniteQuery(issueReferencesPageQuery(issueKey, direction));
  const morePress = useReadPress(page.isFetching, () => page.fetchNextPage());
  const label = direction === "out" ? "References" : "Referenced by";
  const rows = useMemo(() => {
    const byKey = new Map<string, ReferenceDisclosureItem>();
    for (const answer of page.data?.pages ?? []) {
      for (const row of answer.items ?? []) byKey.set(graphNodeKey(row.row.node), row);
    }
    return [...byKey.values()];
  }, [page.data]);
  return (
    <section aria-label={label} className="mt-3 space-y-2">
      {rows.length > 0 ? (
        <ul className="space-y-2">
          {rows.map(({ row, also_references }) => (
            <ReferenceLinkRow
              alsoReferences={also_references}
              key={graphNodeKey(row.node)}
              near={direction === "out" ? "via" : "to"}
              row={row}
            />
          ))}
        </ul>
      ) : page.isPending ? (
        <p className={textMutedOnSurface} role="status">
          Loading references…
        </p>
      ) : null}
      {page.isError ? (
        <QueryError
          error={page.error}
          message={`References unavailable: ${apiErrorMessage(page.error, "the read failed")}`}
          onRetry={() => (page.isFetchNextPageError ? page.fetchNextPage() : page.refetch())}
          retrying={page.isFetching}
        />
      ) : page.hasNextPage ? (
        <Button onClick={morePress.onClick} pending={page.isFetching} type="button" variant="ghost">
          Show more references
        </Button>
      ) : null}
    </section>
  );
}

function RemovableMenu({
  actions,
  artifact,
  isClosed,
}: {
  actions: readonly MoreRowProps[];
  artifact: ArtifactWithTrees;
  isClosed: boolean;
}): ReactNode {
  const removal = useRemoveDocument({
    artifact,
    refusal: isClosed ? CLOSED_ISSUE_DELETE_REFUSAL : null,
  });
  return (
    <>
      <RowMenu actions={[...actions, removal.action]} />
      <RemovalNotice removal={removal} />
      {removal.problem === undefined ? null : (
        <p className={`w-full text-sm ${dangerText}`} role="alert">
          {removal.problem}
        </p>
      )}
    </>
  );
}

function DocumentMenu({
  artifact,
  isClosed,
  move,
}: {
  artifact: ArtifactWithTrees;
  isClosed: boolean;
  move: MoreRowProps;
}): ReactNode {
  const { copy, reset, status } = useCopyFeedback();
  const latestVersion = (artifact.versions ?? []).at(-1);
  const reference = buildDispatchReference(documentRoute(artifact));
  const actions: MoreRowProps[] = [move];
  if (latestVersion !== undefined) {
    const href = artifactVersionUrl(artifact.id, latestVersion.number, { download: true });
    actions.push({
      href,
      label: `Download version ${latestVersion.number}`,
      onPress: () => saveDownload(href),
    });
  }
  actions.push({
    copied: status,
    label: "Copy reference",
    name: `Copy reference ${reference}`,
    onPress: () => {
      reset();
      copy(reference);
    },
    stays: true,
  });
  return removalIsOffered(artifact) ? (
    <RemovableMenu actions={actions} artifact={artifact} isClosed={isClosed} />
  ) : (
    <RowMenu actions={actions} />
  );
}

function ArtifactRow({
  artifact,
  firstScreen,
  isClosed,
  issueKey,
  move,
  place,
}: {
  artifact: ArtifactWithTrees;
  isClosed: boolean;
  issueKey: string;
} & DocumentRowParts): ReactNode {
  const latestVersion = (artifact.versions ?? []).at(-1);
  const versionCount = artifact.version_count ?? artifact.versions?.length ?? 0;

  return (
    <li
      className={`flex flex-wrap items-center gap-x-3 gap-y-2 border-b py-3 last:border-b-0 ${borderDefault}`}
      data-testid={`artifact-${artifact.slug}`}
      {...{ [ROW_ATTRIBUTE]: artifact.id }}
    >
      <div className="flex min-w-0 flex-1 items-center gap-3">
        <RowLead id={artifact.id} kind="document" name={artifact.name} />
        <ArtifactKindIcon kind={artifact.kind} />
        {artifact.kind === "image" && latestVersion !== undefined ? (
          <img
            alt={`${artifact.name} version ${latestVersion.number}`}
            className={`h-10 w-10 shrink-0 rounded-md border object-cover ${borderDefault}`}
            loading="lazy"
            src={artifactVersionUrl(artifact.id, latestVersion.number)}
          />
        ) : null}
        <div className="min-w-0 flex-1">
          {}
          {}
          <Link
            className={`block max-w-full truncate font-medium underline ${linkText} ${linkHoverText}`}
            to={buildIssuePath({ key: issueKey, kind: "artifact", slug: artifact.slug })}
            {...{ elementtiming: firstScreen ? "issue-panel-content" : undefined }}
          >
            <TruncatedText
              elementTiming={firstScreen ? "issue-panel-content" : undefined}
              title={artifact.name}
            >
              {artifact.name}
            </TruncatedText>
          </Link>
          <p className={`text-xs ${textMutedOnSurface}`}>
            <span className="whitespace-nowrap">{artifact.kind}</span>
            {" · "}
            <span className="whitespace-nowrap">
              {versionCount} {versionCount === 1 ? "version" : "versions"}
            </span>
            {" · "}
            {latestVersion?.size === undefined ? null : (
              <>
                <span className="whitespace-nowrap">{formatArtifactBytes(latestVersion.size)}</span>
                {" · "}
              </>
            )}
            <span className="whitespace-nowrap">
              Updated <Timestamp at={latestVersion?.created_at ?? artifact.created_at} />
            </span>
          </p>
          {place === undefined ? null : (
            <p className={`text-xs [overflow-wrap:anywhere] ${textMutedOnSurface}`}>{place}</p>
          )}
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-2 empty:hidden">
        {artifact.primary ? (
          <span
            className={`shrink-0 rounded-full px-2 py-1 text-xs font-semibold ${badgePrimary.bg} ${badgePrimary.text}`}
          >
            Primary
          </span>
        ) : null}
        <ApprovalChip artifact={artifact} />
      </div>
      <DocumentMenu artifact={artifact} isClosed={isClosed} move={move} />
    </li>
  );
}

const UPLOAD_GLYPH = textGlyph("↑");

const NO_FOLDERS: readonly FolderV2[] = [];

const UPLOAD_LABEL = "Upload";

export function ArtifactsTab({ isClosed }: { readonly isClosed: boolean }): ReactNode {
  const { pathname } = usePageAddress();
  const issueKey = parseIssuePath(pathname)?.key;
  const [filter, setFilter] = useCappedAddressParam("q");
  const closedRefusalId = useId();
  const refusal: BarActionRefusal | undefined = isClosed
    ? { id: closedRefusalId, words: CLOSED_ISSUE_DOCUMENT_REFUSAL }
    : undefined;
  const upload = useArtifactUpload({ issue: issueKey ?? "" }, { refusal: refusal?.words ?? null });
  const tab = useRef<HTMLDivElement>(null);
  const artifacts = useQuery({
    ...issueArtifactsQuery(issueKey),
    enabled: issueKey !== undefined,
  });
  const references = useQuery(issueReferenceCountsQuery(issueKey));
  const focus = useReadAgainFocus({ holder: tab, readingAgain: references.isPending });
  const orderedArtifacts = useMemo(
    () =>
      [...(artifacts.data ?? [])].sort((left, right) => {
        if (left.primary !== right.primary) {
          return left.primary ? -1 : 1;
        }
        const leftUpdated = (left.versions ?? []).at(-1)?.created_at ?? left.created_at;
        const rightUpdated = (right.versions ?? []).at(-1)?.created_at ?? right.created_at;
        return compareTimestamps(rightUpdated, leftUpdated) || left.id.localeCompare(right.id);
      }),
    [artifacts.data]
  );
  const opener = useCallback(() => barActionOrMoreIn(tab.current, NEW_DOCUMENT_LABEL), []);
  const newDocument = useNewDocument({
    check: loadedTitleCheck(orderedArtifacts),
    owner: { issue: issueKey ?? "" },
    refusal,
  });
  const uploadAction = useCallback(() => barActionOrMoreIn(tab.current, UPLOAD_LABEL), []);
  const folders = useQuery({ ...foldersQuery(issueKey ?? ""), enabled: issueKey !== undefined });
  const folderOpener = useCallback(
    () => barActionOrMoreIn(tab.current, FOLDER_WORDS.newFolder),
    []
  );
  const newFolder = useNewFolder({ issueKey: issueKey ?? "", refusal });
  const filterQuery = filter.trim().toLocaleLowerCase();
  const visibleArtifacts =
    filterQuery === ""
      ? orderedArtifacts
      : orderedArtifacts.filter(
          (artifact) =>
            artifact.name.toLocaleLowerCase().includes(filterQuery) ||
            artifact.kind.toLocaleLowerCase().includes(filterQuery)
        );

  if (issueKey === undefined) {
    return (
      <p className={`pt-3 text-sm ${textMutedOnSurface}`}>Open an issue to view its artifacts.</p>
    );
  }
  if (artifacts.isPending || folders.isPending) {
    return <p className={`pt-3 text-sm ${textMutedOnSurface}`}>Loading artifacts…</p>;
  }
  if (artifacts.data === undefined) {
    return <p className={`pt-3 text-sm ${dangerText}`}>{ARTIFACTS_NOT_LOADED}</p>;
  }

  const folderList = folders.data ?? NO_FOLDERS;
  const empty =
    filterQuery === ""
      ? orderedArtifacts.length === 0 && folderList.length === 0
      : visibleArtifacts.length === 0 &&
        !folderList.some(({ name }) => name.toLocaleLowerCase().includes(filterQuery));
  const actions: BarActionProps[] = [
    newDocument.action,
    newFolder.action,
    ...(upload.pendingFile === null
      ? [{ icon: UPLOAD_GLYPH, label: UPLOAD_LABEL, onPress: upload.openPicker, refusal }]
      : []),
  ];

  return (
    <div {...focus} className="space-y-3 pt-3 outline-none" ref={tab} tabIndex={-1}>
      <ControlRow
        actions={actions}
        search={{
          label: "Filter artifacts",
          onChange: setFilter,
          placeholder: "Filter artifacts",
          value: filter,
        }}
      />
      {}
      <DocumentForm {...newDocument.form} opener={opener} />
      <TitleForm
        busyLabel={FOLDER_WORDS.creating}
        cancelOnEscape
        fieldLabel={FOLDER_WORDS.folderName}
        formLabel={FOLDER_WORDS.newFolder}
        onCancel={newFolder.form.onCancel}
        onTitleSubmit={newFolder.form.onSubmit}
        open={newFolder.form.open}
        opener={folderOpener}
        pending={newFolder.form.pending}
        problem={newFolder.form.problem}
        refusal={newFolder.form.refusal}
        refusalShownBy={newFolder.form.refusalShownBy}
        submitLabel={FOLDER_WORDS.create}
      />
      <ArtifactUploadStaging handBack={uploadAction} upload={upload} />
      {refusal === undefined ? null : (
        <p className={`text-xs ${textMutedOnSurface}`} id={refusal.id}>
          {refusal.words}
        </p>
      )}
      {}
      {references.isError ? (
        <QueryError
          error={references.error}
          message={`References unavailable: ${apiErrorMessage(references.error, "the read failed")}`}
          onRetry={() => references.refetch()}
          retrying={references.isFetching}
        />
      ) : references.data === undefined ? null : (
        <References issueKey={issueKey} references={references.data} />
      )}
      {artifacts.isError ? (
        <QueryError
          error={artifacts.error}
          message={ARTIFACTS_NOT_LOADED}
          onRetry={() => artifacts.refetch()}
          retrying={artifacts.isFetching}
        />
      ) : null}
      {folders.isError ? (
        <QueryError
          error={folders.error}
          message={FOLDER_WORDS.foldersNotLoaded}
          onRetry={() => folders.refetch()}
          retrying={folders.isFetching}
        />
      ) : null}
      <ArtifactDropZone upload={upload}>
        {empty ? (
          <p
            className={`text-sm ${textMutedOnSurface}`}
            {...{ elementtiming: "issue-panel-empty" }}
          >
            {orderedArtifacts.length === 0
              ? "No artifacts yet."
              : "No artifacts match this filter."}
          </p>
        ) : (
          <FolderTree
            documents={orderedArtifacts}
            filter={filterQuery}
            folders={folderList}
            issueKey={issueKey}
            refusal={refusal}
            row={(artifact, parts) => (
              <ArtifactRow
                {...parts}
                artifact={artifact}
                isClosed={isClosed}
                issueKey={issueKey}
                key={artifact.id}
              />
            )}
            visible={visibleArtifacts}
          />
        )}
      </ArtifactDropZone>
    </div>
  );
}
