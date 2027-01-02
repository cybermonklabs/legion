import type { DisplayTree, GraphEdge, GraphReferences } from "@legion/contracts";
import { Button, DisclosureButton, PaletteScope } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import type { Ref, RefObject } from "react";
import { type ReactNode, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { RETRYING } from "../../components/QueryError";
import { HandingShowMore, ListMoreControl, type ListMoreValue } from "../../components/ShowMore";
import { type ButtonRead, useReadButton } from "../../hooks/read-button";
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
import { useReadAgainFocus } from "../doc/read-again-focus";
import { blockFragment } from "./block-reference";
import { edgeCase } from "./edge-names";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody, EditedMark } from "./PostMarks";
import { postDeletion } from "./post-marks";
import { referencesQuery } from "./reference-queries";
import { standsFailed, useNewIssuePageFreshness } from "./reference-target";
import { referenceTriggerProps } from "./reference-trigger";
import { blockItem, edgesBySource, referencedByRowKey } from "./referenced-by-keys";
import { drawsEdge, NODE_LABELS } from "./referenced-by-kinds";
import type { SourceSize } from "./referenced-by-pages";
import type { DispatchReferenceRoute, ItemReference } from "./routes";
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
  const label = STRUCTURAL_LABELS[edgeCase(edge.kind, edge.node.kind)];
  return label ?? NODE_LABELS[blockItem(edge.node)?.kind ?? edge.node.kind];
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
  tokens: { readonly excerpt: string };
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
        <div className="mt-1 flex items-center xl:any-pointer-coarse:min-h-11">
          <Button
            aria-expanded={expanded}
            onClick={() => setExpanded((open) => !open)}
            variant="link"
          >
            {expanded ? "Show less" : "Show more"}
          </Button>
        </div>
      ) : null}
    </>
  );
}

export function ReferencedByToggle({
  controls,
  count,
  expanded,
  look = "link",
  onToggle,
  ref,
}: {
  controls: string;
  count?: number;
  expanded: boolean;
  look?: "link" | "page" | "quiet";
  onToggle: () => void;
  ref?: Ref<HTMLButtonElement>;
}): ReactNode {
  const words = count === undefined ? "Referenced by" : `Referenced by (${count})`;
  if (look === "quiet") {
    return (
      <div className={`text-xs font-medium ${textMutedOnSurface}`}>
        <DisclosureButton
          aria-controls={controls}
          dense
          onClick={onToggle}
          open={expanded}
          ref={ref}
        >
          {words}
        </DisclosureButton>
      </div>
    );
  }
  const control = (
    <Button
      aria-controls={controls}
      aria-expanded={expanded}
      data-page-chrome={look === "page" ? "" : undefined}
      onClick={onToggle}
      ref={ref}
      variant="link"
    >
      {words}
    </Button>
  );
  return (
    <div className="flex items-center xl:any-pointer-coarse:min-h-11">
      {look === "page" ? <PaletteScope name="page">{control}</PaletteScope> : control}
    </div>
  );
}

export type RowAt = (index: number) => Element | null | undefined;

export interface ListPlace {
  className?: string;
  toggle?: { id: string };
}

interface ReferencedByProps extends ListPlace {
  reference: ItemReference;
}

export function ReferencedBy({ reference, ...drawing }: ReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const query = useQuery({ ...referencesQuery(reference), ...freshness });
  const edges = query.data?.edges?.filter(drawsEdge);
  const unavailable = standsFailed(query) || query.isError;
  return (
    <ListDrawing
      {...drawing}
      edges={edges}
      empty={edges?.length === 0}
      heading={edges?.length}
      loading={query.isPending && !unavailable}
      page={false}
      retry={() => query.refetch({ cancelRefetch: false }).then((answer) => !answer.isError)}
      unavailable={unavailable ? query : undefined}
    />
  );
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
      <HandingShowMore
        fetching={footer.fetching}
        hasMore={footer.hasMore}
        onFetch={footer.onFetch}
      />
    );
  }
  return (
    <Unavailable page={page}>
      <Button
        data-acts-at-once={undefined}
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
        {footer.held ? RETRYING : "Retry"}
      </Button>
    </Unavailable>
  );
}

interface ListPart {
  readonly rows: number;
  readonly sizeOf: (key: string) => SourceSize | undefined;
  readonly under: (rowAt: RowAt) => ListFooter;
}

export function ListDrawing({
  className,
  edges,
  empty,
  heading,
  loading,
  filling = loading,
  page,
  part,
  retried,
  retry,
  retryRef,
  toggle,
  unavailable,
}: ListPlace & {
  edges: readonly ReadEdge[] | undefined;
  empty: boolean;
  filling?: boolean;
  heading?: number;
  loading: boolean;
  page: boolean;
  part?: ListPart;
  retried?: RefObject<boolean>;
  retry: () => Promise<boolean>;
  retryRef?: Ref<HTMLButtonElement>;
  unavailable: ButtonRead | undefined;
}): ReactNode {
  const groups = groupBySource(edges ?? [], part?.sizeOf);
  const tokens = LIST_TOKENS[page ? "page" : "app"];
  if (part !== undefined) {
    let rowsLeft = part.rows;
    const drawnGroups = groups.flatMap((group) => {
      const drawnEdges = group.edges.slice(0, rowsLeft);
      rowsLeft -= drawnEdges.length;
      return drawnEdges.length === 0 ? [] : [{ ...group, edges: drawnEdges }];
    });
    groups.splice(0, groups.length, ...drawnGroups);
  }
  const list = useRef<HTMLElement>(null);
  const rowAt: RowAt = (index) => {
    const row = [...(list.current?.querySelectorAll("[data-reference-rows]") ?? [])].at(index);
    const card = row?.closest("[data-reference-card]");
    return card?.querySelector("[data-reference-rows]") === row ? card : row;
  };
  const pressRetry = () => {
    if (retried !== undefined) retried.current = true;
    void retry().then((answered) => {
      if (retried !== undefined && !answered) retried.current = false;
    });
  };
  const again = useReadButton({
    reads: unavailable === undefined ? [] : [unavailable],
    ref: retryRef,
    start: pressRetry,
    words: { busy: RETRYING, idle: "Retry" },
  });
  const focus = useReadAgainFocus({
    attribute: "data-reference-row",
    holder: list,
    readingAgain: filling,
  });

  return (
    <section
      {...focus}
      aria-label="Referenced by"
      className={`space-y-2 outline-none ${className ?? ""}`}
      id={toggle?.id}
      ref={list}
      tabIndex={-1}
    >
      {toggle === undefined ? (
        <h3 className={`text-sm font-semibold ${tokens.heading}`}>
          Referenced by{heading === undefined ? "" : ` (${heading})`}
        </h3>
      ) : null}
      {loading ? <p className={`text-sm ${tokens.line}`}>Loading references…</p> : null}
      {unavailable === undefined ? null : (
        <Unavailable page={page}>
          <Button
            {...again.props}
            pending={again.out}
            presentation="retry"
            surface={page ? "page" : "app"}
            variant="inline"
          >
            {again.label}
          </Button>
        </Unavailable>
      )}
      {empty ? <p className={`text-sm ${tokens.line}`}>Nothing references this yet.</p> : null}
      {groups.length === 0 ? null : (
        <ul className="space-y-2">
          {groups.map((group) => (
            <li
              className={`rounded-lg border p-3 ${tokens.row}`}
              data-reference-card={part === undefined ? undefined : ""}
              data-reference-row={group.key}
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
                      data-reference-row={referencedByRowKey(edge)}
                      data-reference-rows={part === undefined ? undefined : ""}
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
      {part === undefined ? null : <ListFooterControl footer={part.under(rowAt)} page={page} />}
    </section>
  );
}

export function BlockReferences({ reference }: { reference: ItemReference }): ReactNode {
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
