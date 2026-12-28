import { Button } from "@legion/design/ui";
import {
  type InfiniteData,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import type { Ref, RefObject } from "react";
import { type ReactNode, useId, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { Link } from "react-router-dom";

import type { DisplayTree, GraphEdge, GraphReferences } from "../../api/types";
import { armHeldClick, heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { ListMoreControl, type ListMoreValue, ShowMore } from "../../components/ShowMore";
import { usePressAndFocus } from "../../hooks/usePressAndFocus";
import { pageRowAct } from "../../theme/classes";
import {
  borderDefault,
  linkHoverText,
  linkText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { blockFragment } from "./block-reference";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody, EditedMark } from "./PostMarks";
import { postDeletion } from "./post-marks";
import { referencesQuery, standsFailed, useNewIssuePageFreshness } from "./reference-target";
import { referenceTriggerProps } from "./reference-trigger";
import {
  blockItem,
  citesFromIssueConversation,
  edgesBySource,
  referencedByRowKey,
} from "./referenced-by-keys";
import { drawsEdge, NODE_LABELS } from "./referenced-by-kinds";
import {
  heldReferencedByRows,
  heldReferencedBySources,
  REFERENCED_BY_PAGE_ROWS,
  type ReferencedByPage,
  readUpTo,
  referencedByCountQuery,
  referencedByPagesQuery,
  type SourceSize,
  stopsShort,
  useListedCount,
  useReadUpToWindow,
} from "./referenced-by-pages";
import type { DispatchReferenceRoute } from "./routes";
import { parseNodeReference, referenceHref } from "./routes";
import { EMPTY_CUT } from "./task-comments";
import { excerptSource, type TextSource } from "./text-references";

const STRUCTURAL_LABELS: Partial<Record<GraphEdge["kind"], string>> = {
  anchored_to: "Anchored item",
  answers: "Answer",
  attached_to: "Attached document",
  blocked_by: "Blocked issue",
  child_of: "Child issue",
  followed_by: "Follower",
  needs: "needed by",
  owned_by: "Owned item",
  replies_to: "Reply",
  serves: "served by",
};

function listedEdges<E extends GraphEdge>(
  edges: readonly E[] | null | undefined,
  reference: string,
  page: boolean
): E[] | undefined {
  const drawn = edges?.filter(drawsEdge);
  const route = page ? parseNodeReference(reference) : undefined;
  const issueKey = route !== undefined && "key" in route ? route.key : undefined;
  if (issueKey === undefined) {
    return drawn;
  }
  return drawn?.filter((edge) => !citesFromIssueConversation(edge, issueKey));
}

const LIST_TOKENS = {
  app: {
    excerpt: textSecondaryOnSurface,
    heading: textSecondaryOnSurface,
    line: textMutedOnSurface,
    link: `${linkText} ${linkHoverText}`,
    row: borderDefault,
  },
  page: {
    excerpt: pageMutedText,
    heading: pageMutedText,
    line: pageQuietText,
    link: `${pageInkText} ${pageRowAct}`,
    row: pageLineBorder,
  },
} as const;

const CLAMP_LINES = 3;
const CLAMP_CHARACTERS = 240;

function edgeLabel(edge: GraphEdge): string {
  return STRUCTURAL_LABELS[edge.kind] ?? NODE_LABELS[blockItem(edge.node)?.kind ?? edge.node.kind];
}

function sourceLabel(edge: GraphEdge): string {
  const source = edge.node.issue_key ?? edge.node.project ?? edge.node.id;
  return `${edgeLabel(edge)} · ${source}`;
}

interface SourcePath {
  readonly href: string;
  readonly route: DispatchReferenceRoute;
}

function referencePath(reference: string | undefined, block?: string): SourcePath | undefined {
  const route = reference === undefined ? undefined : parseNodeReference(reference);
  const href = route === undefined ? undefined : referenceHref(route);
  if (route === undefined || href === undefined) {
    return undefined;
  }
  return {
    href: `${href}${
      ("block" in route && route.block !== undefined) || block === undefined
        ? ""
        : blockFragment(block)
    }`,
    route,
  };
}

type ReadEdge = NonNullable<GraphReferences["edges"]>[number];

interface SourceGroup {
  readonly edges: ReadEdge[];
  readonly key: string;
  readonly label: string;
  readonly labelRows: boolean;
  readonly nodes: number;
  readonly path: SourcePath | undefined;
}

export function groupBySource(
  edges: readonly ReadEdge[],
  sizeOf?: (key: string) => SourceSize | undefined
): SourceGroup[] {
  return [...edgesBySource(edges)].map(([key, { edges: grouped, nodes: held }]) => {
    const [first] = grouped as [ReadEdge, ...ReadEdge[]];
    const size = sizeOf?.(key);
    const nodes = size?.nodes ?? held.size;
    return {
      edges: grouped,
      key,
      label: sourceLabel(first),
      labelRows: (size?.rows ?? 0) > 1 || grouped.length > 1,
      nodes,
      path:
        nodes === 1 ? referencePath(first.node.ref, first.excerpt?.block_id) : referencePath(key),
    };
  });
}

const BODY_NODE_KINDS: readonly string[] = ["ask", "block", "comment", "message"];

function excerptIsBody(edge: GraphEdge): boolean {
  return edge.excerpt?.block_id !== undefined || BODY_NODE_KINDS.includes(edge.node.kind);
}

function excerptIsWholeText(edge: GraphEdge): boolean {
  const { kind, parent } = edge.node;
  if (kind === "artifact") return (edge.excerpt?.block_id ?? "") === "";
  if (kind !== "block") return true;
  return parent?.kind !== "artifact" && parent?.kind !== "comment" && parent?.kind !== "message";
}

function Excerpt({
  rendered,
  source,
  text,
  tokens,
  tree,
  whole = false,
  wholeText,
}: {
  rendered: boolean;
  source: TextSource | undefined;
  text: string;
  tokens: { readonly excerpt: string; readonly link: string };
  tree: DisplayTree | undefined;
  whole?: boolean;
  wholeText: boolean;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  if (whole) {
    return rendered ? (
      <div className={`mt-1 text-sm [overflow-wrap:anywhere] ${tokens.excerpt}`} data-node-words="">
        <MarkdownBody
          markdown={text}
          source={source}
          surface="referenced-by-excerpt"
          taskComments={EMPTY_CUT}
          tree={tree}
          wholeText={wholeText}
        />
      </div>
    ) : (
      <p className={`mt-1 whitespace-pre-wrap text-sm [overflow-wrap:anywhere] ${tokens.excerpt}`}>
        {text}
      </p>
    );
  }
  const clampable = text.split("\n").length > CLAMP_LINES || text.length > CLAMP_CHARACTERS;
  const clamped = clampable && !expanded;

  return (
    <>
      {rendered ? (
        clamped ? (
          <div className={`mt-1 text-sm ${tokens.excerpt}`}>
            <MarkdownPreview
              lines={3}
              markdown={text}
              source={source}
              surface="referenced-by-excerpt"
              taskComments={EMPTY_CUT}
              tree={tree}
              wholeText={wholeText}
            />
          </div>
        ) : (
          <div className={`mt-1 text-sm ${tokens.excerpt}`}>
            <MarkdownBody
              markdown={text}
              source={source}
              surface="referenced-by-excerpt"
              taskComments={EMPTY_CUT}
              tree={tree}
              wholeText={wholeText}
            />
          </div>
        )
      ) : (
        <p
          className={`mt-1 whitespace-pre-wrap text-sm ${clamped ? "line-clamp-3" : ""} ${tokens.excerpt}`}
        >
          {text}
        </p>
      )}
      {clampable ? (
        <button
          aria-expanded={expanded}
          className={`min-h-11 text-xs font-medium ${tokens.link}`}
          onClick={() => setExpanded((open) => !open)}
          type="button"
        >
          {expanded ? "Show less" : "Show more"}
        </button>
      ) : null}
    </>
  );
}

export function ReferencedByToggle({
  controls,
  count,
  expanded,
  onToggle,
}: {
  controls: string;
  count?: number;
  expanded: boolean;
  onToggle: () => void;
}): ReactNode {
  if (count === 0) {
    return (
      <span
        className={`inline-flex min-h-11 shrink-0 items-center px-2 py-1 text-sm ${textMutedOnSurface}`}
      >
        Referenced by (0)
      </span>
    );
  }

  return (
    <button
      aria-controls={controls}
      aria-expanded={expanded}
      className={`flex min-h-11 shrink-0 items-center gap-2 rounded-lg px-2 py-1 text-sm font-medium ${linkText} ${linkHoverText}`}
      onClick={onToggle}
      type="button"
    >
      {count === undefined ? "Referenced by" : `Referenced by (${count})`}
    </button>
  );
}

type RowAt = (index: number) => Element | null | undefined;

interface ReferencedByProps {
  className?: string;
  page?: boolean;
  pages?: {
    readonly drawn: number;
    readonly more: (
      count: number,
      options: {
        readonly entry: RowAt;
        readonly next?: () => Promise<boolean>;
        readonly counted?: boolean;
        readonly retryTarget?: () => Element | null | undefined;
      }
    ) => ListMoreValue | null;
    readonly reveal?: (count: number) => void;
  };
  reference: string;
  retried?: RefObject<boolean>;
  retryRef?: Ref<HTMLButtonElement>;
  toggle?: { id: string };
}

export function ReferencedBy(props: ReferencedByProps): ReactNode {
  if (parseNodeReference(props.reference)?.kind !== "issue") return <WholeList {...props} />;
  return props.page ? <CountedPages {...props} /> : <PagedList {...props} count={undefined} />;
}

function WholeList({ page = false, pages, reference, ...drawing }: ReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const query = useQuery({ ...referencesQuery(reference), ...freshness });
  const edges = listedEdges(query.data?.edges, reference, page);
  const paged = page ? pages : undefined;
  return (
    <ListDrawing
      {...drawing}
      count={edges?.length}
      drawn={paged?.drawn}
      edges={edges}
      empty={edges?.length === 0}
      failedLast={query.isError}
      page={page}
      read={query}
      under={(rowCount, rowAt) => ({
        kind: "details",
        more: paged?.more(rowCount, { entry: rowAt }) ?? null,
      })}
    />
  );
}

function CountedPages(props: ReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  useQuery({ ...referencedByCountQuery(props.reference, "details"), ...freshness });
  const count = useListedCount(props.reference);
  return <PagedList {...props} count={count} />;
}

function PagedList({
  count,
  page = false,
  pages,
  reference,
  ...drawing
}: ReferencedByProps & { count: number | undefined }): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const queryClient = useQueryClient();
  const surface = page ? "details" : "header";
  const pagesRead = referencedByPagesQuery(reference, surface);
  const query = useInfiniteQuery({ ...pagesRead, ...freshness });
  const edges = heldReferencedByRows(query.data);
  const sources = heldReferencedBySources(query.data);
  const held = edges?.length ?? 0;
  const more = query.hasNextPage;
  const paged = page ? pages : undefined;
  const [ownDrawn, setOwnDrawn] = useState(REFERENCED_BY_PAGE_ROWS);
  const drawn = paged?.drawn ?? ownDrawn;
  const shown = Math.min(drawn, held);
  const wanted = drawn + REFERENCED_BY_PAGE_ROWS;
  const { busy, press } = usePressAndFocus();
  const nextRetry = useRef<HTMLButtonElement>(null);
  const [failedAt, setFailedAt] = useState<number>();
  const [readAgainPages, setReadAgainPages] = useState<InfiniteData<ReferencedByPage>>();

  const nextPage = async () => {
    const answer = await query.fetchNextPage({ cancelRefetch: false });
    if (!answer.isFetchNextPageError) return answer;
    flushSync(() => setFailedAt(answer.data?.pages.length ?? 0));
    return undefined;
  };
  const nextPages = async () => (await nextPage())?.data;
  useReadUpToWindow(reference, surface, drawn, nextPages);

  const readNext = async (): Promise<boolean> => {
    const before = queryClient.getQueryData(pagesRead.queryKey)?.pages.length ?? 0;
    let answer = await nextPage();
    if (
      answer !== undefined &&
      (answer.data?.pages.length ?? 0) <= before &&
      answer.hasNextPage &&
      (heldReferencedByRows(answer.data)?.length ?? 0) < wanted
    ) {
      answer = await nextPage();
    }
    return answer !== undefined;
  };
  const readAgain = async (): Promise<boolean> => {
    const answer = await query.refetch();
    if (answer.isError) {
      flushSync(() => setFailedAt(answer.data?.pages.length ?? 0));
      return false;
    }
    if (!(await readUpTo(wanted, answer.data, nextPages))) return false;
    setReadAgainPages(queryClient.getQueryData(pagesRead.queryKey));
    return true;
  };
  const readUpToWindow = () =>
    readUpTo(drawn, queryClient.getQueryData(pagesRead.queryKey), nextPages);

  const counted =
    query.data === undefined || (!more && query.data === readAgainPages) ? undefined : count;
  const left = counted !== undefined && counted > shown ? counted - shown : undefined;
  const pressRead = more
    ? held < wanted
      ? readNext
      : undefined
    : left !== undefined && held <= drawn
      ? readAgain
      : undefined;
  const short = stopsShort(query.data, drawn);
  const pagesHeld = query.data?.pages.length ?? 0;
  const pageFailed =
    failedAt !== undefined && pagesHeld <= failedAt && (short || pressRead !== undefined);
  if (!pageFailed && failedAt !== undefined) setFailedAt(undefined);

  const pressNext = (rowAt: RowAt, read: (() => Promise<boolean>) | undefined, reveal: boolean) =>
    press({
      draw: (answer) => {
        if (!reveal || (read !== undefined && answer !== true)) return;
        if (paged === undefined) setOwnDrawn(wanted);
        else paged.reveal?.(wanted);
      },
      focusTarget: (answer) => {
        if (answer === false) return nextRetry.current;
        return read === undefined || answer === true ? rowAt(shown) : undefined;
      },
      read,
    });
  return (
    <ListDrawing
      {...drawing}
      count={page ? count : query.data === undefined || more ? undefined : held}
      drawn={drawn}
      edges={edges}
      empty={query.data !== undefined && !more && held === 0}
      failedLast={query.isError && !query.isFetchNextPageError}
      page={page}
      read={query}
      sizeOf={(key) => sources.get(key)}
      under={(_rowCount, rowAt) => {
        if (pageFailed) {
          return {
            held: busy,
            kind: "retry",
            onRetry: () =>
              void (short
                ? pressNext(rowAt, readUpToWindow, false)
                : pressNext(rowAt, pressRead, true)),
            retryRef: nextRetry,
          };
        }
        if (paged !== undefined) {
          return {
            kind: "details",
            more: paged.more(left === undefined ? held : drawn + left, {
              counted: left !== undefined,
              entry: (index) => rowAt(Math.min(index, held)),
              next: pressRead,
              retryTarget: () => nextRetry.current,
            }),
          };
        }
        return {
          fetching: busy,
          hasMore: held > drawn || more,
          kind: "app",
          onFetch: () => void pressNext(rowAt, pressRead, true),
        };
      }}
    />
  );
}

interface ListRead {
  readonly data: unknown;
  readonly errorUpdateCount: number;
  readonly isFetching: boolean;
  readonly isPending: boolean;
  readonly refetch: (options?: {
    readonly cancelRefetch?: boolean;
  }) => Promise<{ readonly isError: boolean }>;
}

type ListFooter =
  | { readonly kind: "details"; readonly more: ListMoreValue | null }
  | {
      readonly kind: "app";
      readonly fetching: boolean;
      readonly hasMore: boolean;
      readonly onFetch: () => void;
    }
  | {
      readonly kind: "retry";
      readonly held: boolean;
      readonly onRetry: () => void;
      readonly retryRef: Ref<HTMLButtonElement>;
    };

function Unavailable({ children, page }: { children: ReactNode; page: boolean }): ReactNode {
  return (
    <p
      className={`flex flex-wrap items-center gap-2 text-sm ${LIST_TOKENS[page ? "page" : "app"].line}`}
    >
      <span>Referenced by unavailable.</span>
      {children}
    </p>
  );
}

function ListFooterControl({ footer, page }: { footer: ListFooter; page: boolean }): ReactNode {
  if (footer.kind === "details") return <ListMoreControl more={footer.more} />;
  if (footer.kind === "app") {
    return (
      <ShowMore fetching={footer.fetching} hasMore={footer.hasMore} onFetch={footer.onFetch} />
    );
  }
  return (
    <Unavailable page={page}>
      <Button
        onClick={(event) => {
          armHeldClick(event);
          footer.onRetry();
        }}
        pending={footer.held}
        presentation="retry"
        ref={footer.retryRef}
        surface={page ? "page" : "app"}
        type="button"
        variant="inline"
      >
        Retry
      </Button>
    </Unavailable>
  );
}

function ListDrawing({
  className,
  count,
  drawn,
  edges,
  empty,
  failedLast,
  page,
  read,
  retried,
  retryRef,
  sizeOf,
  toggle,
  under,
}: Pick<ReferencedByProps, "className" | "retried" | "retryRef" | "toggle"> & {
  count: number | undefined;
  drawn: number | undefined;
  edges: readonly ReadEdge[] | undefined;
  empty: boolean;
  failedLast: boolean;
  page: boolean;
  read: ListRead;
  sizeOf?: (key: string) => SourceSize | undefined;
  under: (rowCount: number, rowAt: RowAt) => ListFooter;
}): ReactNode {
  const groups = groupBySource(edges ?? [], sizeOf);
  const tokens = LIST_TOKENS[page ? "page" : "app"];
  let rowCount = 0;
  if (drawn !== undefined) {
    let rowsLeft = drawn;
    const drawnGroups = groups.flatMap((group) => {
      rowCount += group.edges.length;
      const drawnEdges = group.edges.slice(0, rowsLeft);
      rowsLeft -= drawnEdges.length;
      return drawnEdges.length === 0 ? [] : [{ ...group, edges: drawnEdges }];
    });
    groups.splice(0, groups.length, ...drawnGroups);
  }
  const rowsMark = useId();
  const rowAt: RowAt = (index) => {
    const marked = `[data-reference-rows="${CSS.escape(rowsMark)}"]`;
    const row = document.querySelectorAll(marked)[index];
    const card = row?.closest("[data-reference-card]");
    return card?.querySelector(marked) === row ? card : row;
  };
  const retry = () => {
    if (retried !== undefined) retried.current = true;
    void read.refetch({ cancelRefetch: false }).then((answer) => {
      if (retried !== undefined && answer.isError) retried.current = false;
    });
  };
  const failed = standsFailed(read) || (retried === undefined && failedLast);

  return (
    <section aria-label="Referenced by" className={`space-y-2 ${className ?? ""}`} id={toggle?.id}>
      {toggle === undefined ? (
        <h3 className={`text-sm font-semibold ${tokens.heading}`}>
          Referenced by{count === undefined ? "" : ` (${count})`}
        </h3>
      ) : null}
      {read.isPending && !failed ? (
        <p className={`text-sm ${tokens.line}`}>Loading references…</p>
      ) : null}
      {failed ? (
        <Unavailable page={page}>
          <button
            className={`font-medium underline ${tokens.link}`}
            {...heldPress(read.isFetching, retry)}
            ref={retryRef}
            type="button"
          >
            {read.isFetching ? "Retrying…" : "Retry"}
          </button>
        </Unavailable>
      ) : null}
      {empty ? <p className={`text-sm ${tokens.line}`}>Nothing references this yet.</p> : null}
      {groups.length === 0 ? null : (
        <ul className="space-y-2">
          {groups.map((group) => (
            <li
              className={`rounded-lg border p-3 ${tokens.row}`}
              data-reference-card={drawn === undefined ? undefined : ""}
              key={group.key}
            >
              <div className={`text-xs font-medium ${tokens.line}`}>
                {group.path === undefined ? (
                  <span>{group.label}</span>
                ) : (
                  <Link
                    {...referenceTriggerProps(group.path.route)}
                    className={`dispatch-inline-link underline ${tokens.link}`}
                    to={group.path.href}
                  >
                    {group.label}
                  </Link>
                )}
              </div>
              <ul className="space-y-2">
                {group.edges.map((edge) => {
                  const row =
                    group.nodes === 1
                      ? undefined
                      : referencePath(edge.node.ref, edge.excerpt?.block_id);
                  const cited = referencePath(edge.block?.ref);
                  const deleted = postDeletion(edge.node);
                  return (
                    <li
                      data-reference-rows={drawn === undefined ? undefined : rowsMark}
                      key={referencedByRowKey(edge)}
                    >
                      <div className={`flex flex-wrap items-center gap-x-1 text-xs ${tokens.line}`}>
                        {(page ? group.edges.length === 1 : !group.labelRows) ? null : (
                          <>
                            <span>{edgeLabel(edge)}</span>
                            <span aria-hidden="true">·</span>
                          </>
                        )}
                        {row === undefined ? (
                          <Timestamp at={edge.created_at} />
                        ) : (
                          <Link
                            {...referenceTriggerProps(row.route)}
                            className={`underline ${tokens.link}`}
                            to={row.href}
                          >
                            <Timestamp at={edge.created_at} />
                          </Link>
                        )}
                        <EditedMark at={edge.node.edited_at} deleted={deleted} />
                        {cited === undefined ? null : (
                          <>
                            <span aria-hidden="true">·</span>
                            <Link
                              {...referenceTriggerProps(cited.route)}
                              className={`underline ${tokens.link}`}
                              to={cited.href}
                            >
                              block {edge.block?.block_id}
                            </Link>
                          </>
                        )}
                      </div>
                      {deleted !== null ? (
                        <DeletedBody className="mt-1 block text-sm" deleted={deleted} />
                      ) : edge.excerpt === undefined || edge.excerpt.text === "" ? null : (
                        <Excerpt
                          rendered={excerptIsBody(edge)}
                          source={excerptSource(edge.node)}
                          text={edge.excerpt.text}
                          tokens={tokens}
                          tree={edge.excerpt.text_tree}
                          whole={page}
                          wholeText={excerptIsWholeText(edge)}
                        />
                      )}
                    </li>
                  );
                })}
              </ul>
            </li>
          ))}
        </ul>
      )}
      <ListFooterControl footer={under(rowCount, rowAt)} page={page} />
    </section>
  );
}

export function BlockReferences({ reference }: { reference: string }): ReactNode {
  const panelId = useId();
  const [open, setOpen] = useState(false);

  return (
    <div className="space-y-2">
      <ReferencedByToggle
        controls={panelId}
        expanded={open}
        onToggle={() => setOpen((shown) => !shown)}
      />
      {open ? <ReferencedBy reference={reference} toggle={{ id: panelId }} /> : null}
    </div>
  );
}
