import { graphNodeKey } from "@legion/contracts/dispatch-api-graph";
import type {
  ReferenceDirectionV2,
  ReferenceSummaryRowV2,
  ReferenceSummaryV2,
} from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { memo, type ReactNode, useCallback, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { apiErrorMessage } from "../../api/client";
import { issueArtifactsQuery } from "../../api/queries";
import {
  FIRST_MENTIONS,
  issueMentionsQuery,
  issueReferenceSummaryQuery,
  REFERENCE_ROWS,
  type ReferenceDirection,
} from "../../api/reference-reads";
import type { Artifact, ArtifactWithTrees } from "../../api/types";
import { ListMoved, WALKS } from "../../api/whole-list";
import type { BarActionProps, BarActionRefusal } from "../../components/BarAction";
import { textGlyph } from "../../components/bar-look";
import { barActionOrMoreIn } from "../../components/control-names";
import { useReadPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { ControlRow } from "../../components/list/ControlRow";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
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
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import {
  documentRoute,
  isAgentArtifact,
  parseNodeReference,
  referenceHref,
} from "../refs/routes";
import { EMPTY_CUT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { ArtifactDropZone, ArtifactUploadStaging, useArtifactUpload } from "./ArtifactUpload";
import {
  CLOSED_ISSUE_DOCUMENT_REFUSAL,
  DocumentForm,
  NEW_DOCUMENT_LABEL,
  useNewDocument,
} from "./CreateDocument";
import {
  ARTIFACTS_NOT_LOADED,
  CLOSED_ISSUE_DELETE_REFUSAL,
  RemoveDocument,
  removalIsOffered,
} from "./DocumentWayBack";
import { formatArtifactBytes } from "./file-words";
import { artifactVersionUrl } from "./version-address";

function kindIcon(kind: Artifact["kind"]): ReactNode {
  const common = {
    "aria-hidden": true,
    className: "size-5 shrink-0",
    fill: "none",
    viewBox: "0 0 24 24",
  };
  if (kind === "doc") {
    return (
      <svg {...common} stroke="currentColor">
        <title>Document artifact</title>
        <path
          d="M7 3h7l3 3v15H7z"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth="1.75"
        />
        <path d="M14 3v4h4M10 12h4M10 16h4" strokeLinecap="round" strokeWidth="1.75" />
      </svg>
    );
  }
  if (kind === "image") {
    return (
      <svg {...common} stroke="currentColor">
        <title>Image artifact</title>
        <rect height="16" rx="2" width="18" x="3" y="4" strokeWidth="1.75" />
        <circle cx="9" cy="10" r="1.25" strokeWidth="1.75" />
        <path
          d="m5 18 5-5 3 3 2-2 4 4"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth="1.75"
        />
      </svg>
    );
  }
  return (
    <svg {...common} stroke="currentColor">
      <title>File artifact</title>
      <path d="M7 3h7l3 3v15H7z" strokeLinecap="round" strokeLinejoin="round" strokeWidth="1.75" />
      <path d="M14 3v4h4" strokeLinecap="round" strokeLinejoin="round" strokeWidth="1.75" />
    </svg>
  );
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
  onOpenChange,
}: {
  children: ReactNode;
  count: number;
  label: "References" | "Referenced by";
  onOpenChange: (open: boolean) => void;
}): ReactNode {
  return (
    <details
      className={`rounded-lg border p-3 ${borderDefault}`}
      onToggle={(event) => onOpenChange(event.currentTarget.open)}
    >
      <summary
        className={`min-h-11 cursor-pointer text-sm font-semibold ${textSecondaryOnSurface}`}
      >
        {label} ({count})
      </summary>
      {children}
    </details>
  );
}

function nameSource(node: ReferenceSummaryRowV2["node"]): TextSource | undefined {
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
  near,
  row,
}: {
  near: "via" | "to";
  row: ReferenceSummaryRowV2;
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
        {row.also_references === true ? " · also references this issue" : null}
      </p>
    </li>
  );
}

const References = memo(function References({
  issueKey,
  summary,
}: {
  issueKey: string;
  summary: ReferenceSummaryV2;
}): ReactNode {
  const lists = (
    [
      ["out", summary.links],
      ["in", summary.linked_from],
    ] as const
  ).filter(([, held]) => referenceCount(held) > 0);
  return lists.length === 0 ? null : (
    <div className="space-y-3" key={issueKey}>
      {lists.map(([direction, held]) => (
        <ReferenceList direction={direction} held={held} issueKey={issueKey} key={direction} />
      ))}
    </div>
  );
});

function referenceCount({ deliberate, mentions }: ReferenceDirectionV2): number {
  return (deliberate?.length ?? 0) + mentions.total;
}

function ReferenceList({
  direction,
  held,
  issueKey,
}: {
  readonly direction: ReferenceDirection;
  readonly held: ReferenceDirectionV2;
  readonly issueKey: string;
}): ReactNode {
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [limit, setLimit] = useState(REFERENCE_ROWS);
  const query = issueMentionsQuery(issueKey, direction);
  const mentions = useInfiniteQuery({
    ...query,
    enabled: ({ state }) => open && state.data !== undefined,
  });
  const pages = mentions.data?.pages;
  const rows = useMemo(() => {
    const byKey = new Map<string, ReferenceSummaryRowV2>();
    for (const row of [
      ...(held.deliberate ?? []),
      ...(pages ?? [held.mentions]).flatMap((page) => page.items ?? []),
    ]) {
      byKey.set(graphNodeKey(row.node), row);
    }
    return [...byKey.values()];
  }, [held, pages]);
  const count = referenceCount({
    deliberate: held.deliberate,
    mentions: pages?.at(-1) ?? held.mentions,
  });
  const hasLater =
    pages === undefined
      ? (held.mentions.items?.length ?? 0) < held.mentions.total
      : mentions.hasNextPage;
  const readNext = async () => {
    if (pages === undefined) {
      client.setQueryData(query.queryKey, {
        pageParams: [FIRST_MENTIONS],
        pages: [held.mentions],
      });
    }
    let answer = await mentions.fetchNextPage();
    for (let walk = 1; walk < WALKS && answer.error instanceof ListMoved; walk += 1) {
      await mentions.refetch();
      answer = await mentions.fetchNextPage();
    }
  };
  const more = useReadPress(mentions.isFetching, async () => {
    const wanted = limit + REFERENCE_ROWS;
    setLimit(wanted);
    if (hasLater && wanted > rows.length) await readNext();
  });
  const label = direction === "out" ? "References" : "Referenced by";
  return (
    <ReferencesDisclosure count={count} label={label} onOpenChange={setOpen}>
      {open ? (
        <section aria-label={label} className="mt-3 space-y-2">
          <ul className="space-y-2">
            {rows.slice(0, limit).map((row) => (
              <ReferenceLinkRow
                key={graphNodeKey(row.node)}
                near={direction === "out" ? "via" : "to"}
                row={row}
              />
            ))}
          </ul>
          {mentions.isError && rows.length <= limit ? (
            <QueryError
              error={mentions.error}
              message={`Only ${rows.length} of ${count} references are shown: ${
                mentions.error instanceof ListMoved
                  ? "the list changed while it was read"
                  : apiErrorMessage(mentions.error, "the read failed")
              }`}
              onRetry={mentions.isFetchNextPageError ? readNext : mentions.refetch}
              retrying={mentions.isFetching}
            />
          ) : hasLater || rows.length > limit ? (
            <Button
              onClick={more.onClick}
              pending={mentions.isFetching}
              type="button"
              variant="ghost"
            >
              Show more references
            </Button>
          ) : null}
        </section>
      ) : null}
    </ReferencesDisclosure>
  );
}

function ArtifactRow({
  artifact,
  firstScreen,
  isClosed,
  issueKey,
}: {
  artifact: ArtifactWithTrees;
  firstScreen: boolean;
  isClosed: boolean;
  issueKey: string;
}): ReactNode {
  const latestVersion = (artifact.versions ?? []).at(-1);
  const versionCount = artifact.version_count ?? artifact.versions?.length ?? 0;

  return (
    <li
      className={`flex flex-wrap items-center gap-x-3 gap-y-2 border-b py-3 last:border-b-0 ${borderDefault}`}
      data-testid={`artifact-${artifact.slug}`}
    >
      <div className="flex min-w-32 flex-1 items-center gap-3">
        <span className={`shrink-0 ${textSecondaryOnSurface}`}>{kindIcon(artifact.kind)}</span>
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
        </div>
      </div>
      <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 empty:hidden">
        {artifact.primary ? (
          <span
            className={`shrink-0 rounded-full px-2 py-1 text-xs font-semibold ${badgePrimary.bg} ${badgePrimary.text}`}
          >
            Primary
          </span>
        ) : null}
        <ApprovalChip artifact={artifact} />
      </div>
      <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
        <CopyRefButton route={documentRoute(artifact)} />
        {latestVersion === undefined ? null : (
          <a
            className={`shrink-0 text-sm font-medium underline ${linkText} ${linkHoverText}`}
            download=""
            href={artifactVersionUrl(artifact.id, latestVersion.number, { download: true })}
          >
            Download version {latestVersion.number}
          </a>
        )}
        {}
        {removalIsOffered(artifact) ? (
          <RemoveDocument
            artifact={artifact}
            refusal={isClosed ? CLOSED_ISSUE_DELETE_REFUSAL : null}
          />
        ) : null}
      </div>
    </li>
  );
}

const UPLOAD_GLYPH = textGlyph("↑");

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
  const references = useQuery(issueReferenceSummaryQuery(issueKey));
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
    documents: orderedArtifacts,
    owner: { issue: issueKey ?? "" },
    refusal,
  });
  const uploadAction = useCallback(() => barActionOrMoreIn(tab.current, UPLOAD_LABEL), []);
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
  if (artifacts.isPending) {
    return <p className={`pt-3 text-sm ${textMutedOnSurface}`}>Loading artifacts…</p>;
  }
  if (artifacts.data === undefined) {
    return <p className={`pt-3 text-sm ${dangerText}`}>{ARTIFACTS_NOT_LOADED}</p>;
  }

  const actions: BarActionProps[] = [
    newDocument.action,
    ...(upload.pendingFile === null
      ? [{ icon: UPLOAD_GLYPH, label: UPLOAD_LABEL, onPress: upload.openPicker, refusal }]
      : []),
  ];

  return (
    <div className="space-y-3 pt-3" ref={tab}>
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
        <References issueKey={issueKey} summary={references.data} />
      )}
      {artifacts.isError ? (
        <QueryError
          message={ARTIFACTS_NOT_LOADED}
          onRetry={() => artifacts.refetch()}
          retrying={artifacts.isFetching}
        />
      ) : null}
      <ArtifactDropZone upload={upload}>
        {visibleArtifacts.length === 0 ? (
          <p
            className={`text-sm ${textMutedOnSurface}`}
            {...{ elementtiming: "issue-panel-empty" }}
          >
            {orderedArtifacts.length === 0
              ? "No artifacts yet."
              : "No artifacts match this filter."}
          </p>
        ) : (
          <ul className={`rounded-lg border px-3 ${borderDefault}`}>
            {visibleArtifacts.map((artifact, index) => (
              <ArtifactRow
                artifact={artifact}
                firstScreen={index === 0}
                isClosed={isClosed}
                issueKey={issueKey}
                key={artifact.id}
              />
            ))}
          </ul>
        )}
      </ArtifactDropZone>
    </div>
  );
}
