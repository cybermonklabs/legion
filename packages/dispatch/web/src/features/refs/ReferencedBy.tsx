import { useQuery } from "@tanstack/react-query";
import type { Ref, RefObject } from "react";
import { type ReactNode, useId, useState } from "react";
import { Link } from "react-router-dom";

import type { DisplayTree, GraphEdge, GraphReferences } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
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
import { compiledBlockSchema } from "../doc/schema";
import { type BlockItemKind, blockFragment, isBlockItemKind } from "./block-reference";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody, EditedMark } from "./PostMarks";
import { type PostDeletion, postDeletion } from "./post-marks";
import { referencesQuery, standsFailed, useNewIssuePageFreshness } from "./reference-target";
import { referenceTriggerProps } from "./reference-trigger";
import type { DispatchReferenceRoute } from "./routes";
import { parseNodeReference, referenceHref } from "./routes";
import { Timestamp } from "./Timestamp";
import { EMPTY_CUT } from "./task-comments";
import { type TextSource, textSourceKind, textSourceOf } from "./text-references";

const NODE_LABELS: Record<GraphEdge["node"]["kind"], string> = {
  artifact: "Artifact",
  ask: "Ask",
  ask_block: "Ask",
  block: "Artifact",
  comment: "Comment",
  comment_block: "Comment",
  component: "Component",
  constraint: "constraint",
  interaction: "interaction",
  issue: "Issue",
  lens: "lens",
  lens_block: "lens_block",
  lens_kind: "lens_kind",
  message: "Message",
  message_block: "Message",
  page: "Agent page",
  person: "Person",
  result: "Result",
  risk: "risk",
  role: "Agent",
  session: "Session",
};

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

const RENDERED_EDGE_KINDS: Record<GraphEdge["kind"], true> = {
  affects: true,
  anchored_to: true,
  answers: true,
  attached_to: true,
  authored_by: true,
  blocked_by: true,
  changed_by_run: true,
  child_of: true,
  constrained_by: true,
  depends_on: true,
  followed_by: true,
  has_kind: true,
  mentions: true,
  owned_by: true,
  part_of: true,
  prevented_by: true,
  replies_to: true,
  triggered_by: true,
};

const MANIFEST_EDGE_KINDS = new Set(
  compiledBlockSchema.types.flatMap((type) =>
    Object.entries(type.attributes)
      .filter(([, attribute]) => attribute.kind === "block[]")
      .map(([name]) => name)
  )
);

export function drawsEdge(edge: GraphEdge): boolean {
  return (
    (Object.hasOwn(RENDERED_EDGE_KINDS, edge.kind) || MANIFEST_EDGE_KINDS.has(edge.kind)) &&
    Object.hasOwn(NODE_LABELS, edge.node.kind)
  );
}

export function listedEdges<E extends GraphEdge>(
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
  return drawn?.filter(
    (edge) =>
      !isBlockItemKind((blockItem(edge.node) ?? edge.node).kind) || edge.node.issue_key !== issueKey
  );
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

function blockItem(
  node: GraphEdge["node"]
): (NonNullable<GraphEdge["node"]["parent"]> & { kind: BlockItemKind }) | null {
  const parent = node.parent;
  return node.kind === "block" &&
    node.document === undefined &&
    parent !== null &&
    isBlockItemKind(parent.kind)
    ? { ...parent, kind: parent.kind }
    : null;
}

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
  readonly nodes: number;
  readonly path: SourcePath | undefined;
}

function groupBySource(edges: readonly ReadEdge[]): SourceGroup[] {
  const groups = new Map<string, { edges: ReadEdge[]; nodes: Set<string> }>();
  for (const edge of edges) {
    const key =
      edge.node.document ??
      blockItem(edge.node)?.ref ??
      edge.node.ref ??
      `${edge.node.kind}:${edge.node.id}`;
    const group = groups.get(key) ?? { edges: [], nodes: new Set<string>() };
    group.edges.push(edge);
    group.nodes.add(`${edge.node.kind}:${edge.node.id}`);
    groups.set(key, group);
  }
  return [...groups].map(([key, { edges: grouped, nodes }]) => {
    const [first] = grouped as [ReadEdge, ...ReadEdge[]];
    return {
      edges: grouped,
      key,
      label: sourceLabel(first),
      nodes: nodes.size,
      path:
        nodes.size === 1
          ? referencePath(first.node.ref, first.excerpt?.block_id)
          : referencePath(key),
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

function excerptSource(node: GraphEdge["node"]): TextSource | undefined {
  const holder = node.kind === "block" ? node.parent : node;
  return holder === null
    ? undefined
    : textSourceOf(textSourceKind(holder.kind), holder.id, node.issue_key);
}

function ExcerptTitle({
  children,
  className,
  shows,
}: {
  children: ReactNode;
  className: string;
  shows: string;
}): ReactNode {
  const identifier = useInboxOpenElementTiming();
  return identifier === undefined ? (
    <p className={className}>{children}</p>
  ) : (
    <InboxOpenTextBox className={className} element="div" identifier={identifier} shows={[shows]}>
      {children}
    </InboxOpenTextBox>
  );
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
      <ExcerptTitle
        className={`mt-1 whitespace-pre-wrap text-sm [overflow-wrap:anywhere] ${tokens.excerpt}`}
        shows={text}
      >
        {}
        {text}
      </ExcerptTitle>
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
        <ExcerptTitle
          className={`mt-1 whitespace-pre-wrap text-sm ${clamped ? "line-clamp-3" : ""} ${tokens.excerpt}`}
          shows={text}
        >
          {}
          {text}
        </ExcerptTitle>
      )}
      {clampable ? (
        // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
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

function DeletedCitation({ deleted }: { deleted: PostDeletion }): ReactNode {
  const inboxOpenTiming = useInboxOpenElementTiming();
  return (
    <DeletedBody
      className="mt-1 block text-sm"
      deleted={deleted}
      inboxOpenTiming={inboxOpenTiming}
    />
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
    // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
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

export function ReferencedBy({
  className,
  page = false,
  pages,
  reference,
  retried,
  retryRef,
  toggle,
}: {
  className?: string;
  page?: boolean;
  pages?: {
    readonly drawn: number;
    // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
    readonly more: (
      count: number,
      entry: (index: number) => Element | null | undefined
    ) => ReactNode;
  };
  reference: string;
  retried?: RefObject<boolean>;
  retryRef?: Ref<HTMLButtonElement>;
  toggle?: { id: string };
}): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const query = useQuery({ ...referencesQuery(reference), ...freshness });
  const edges = listedEdges(query.data?.edges, reference, page);
  const groups = groupBySource(edges ?? []);
  const tokens = LIST_TOKENS[page ? "page" : "app"];
  const paged = page ? pages : undefined;
  let rowCount = 0;
  if (paged !== undefined) {
    let rowsLeft = paged.drawn;
    const drawnGroups = groups.flatMap((group) => {
      rowCount += group.edges.length;
      const drawnEdges = group.edges.slice(0, rowsLeft);
      rowsLeft -= drawnEdges.length;
      return drawnEdges.length === 0 ? [] : [{ ...group, edges: drawnEdges }];
    });
    groups.splice(0, groups.length, ...drawnGroups);
  }
  const rowsMark = useId();
  const rowAt = (index: number) => {
    const marked = `[data-reference-rows="${CSS.escape(rowsMark)}"]`;
    const row = document.querySelectorAll(marked)[index];
    const card = row?.closest("[data-reference-card]");
    return card?.querySelector(marked) === row ? card : row;
  };
  const retry = () => {
    if (retried !== undefined) retried.current = true;
    void query.refetch({ cancelRefetch: false }).then((answer) => {
      if (retried !== undefined && answer.isError) retried.current = false;
    });
  };
  const failed = standsFailed(query) || (retried === undefined && query.isError);

  return (
    <section aria-label="Referenced by" className={`space-y-2 ${className ?? ""}`} id={toggle?.id}>
      {toggle === undefined ? (
        <h3 className={`text-sm font-semibold ${tokens.heading}`}>
          Referenced by{edges === undefined ? "" : ` (${edges.length})`}
        </h3>
      ) : null}
      {query.isPending && !failed ? (
        <p className={`text-sm ${tokens.line}`}>Loading references…</p>
      ) : null}
      {failed ? (
        <p className={`flex flex-wrap items-center gap-2 text-sm ${tokens.line}`}>
          <span>Referenced by unavailable.</span>
          {}
          {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
          <button
            className={`font-medium underline ${tokens.link}`}
            {...heldPress(query.isFetching, retry)}
            ref={retryRef}
            type="button"
          >
            {query.isFetching ? "Retrying…" : "Retry"}
          </button>
        </p>
      ) : null}
      {edges?.length === 0 ? (
        <p className={`text-sm ${tokens.line}`}>Nothing references this yet.</p>
      ) : null}
      {groups.length === 0 ? null : (
        <ul className="space-y-2">
          {groups.map((group) => (
            <li
              className={`rounded-lg border p-3 ${tokens.row}`}
              data-reference-card={paged === undefined ? undefined : ""}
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
                      data-reference-rows={paged === undefined ? undefined : rowsMark}
                      key={`${edge.node.kind}:${edge.node.id}:${edge.kind}:${edge.direction}:${edge.block?.id ?? ""}`}
                    >
                      <div className={`flex flex-wrap items-center gap-x-1 text-xs ${tokens.line}`}>
                        {group.edges.length === 1 ? null : (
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
                      {}
                      {deleted !== null ? (
                        <DeletedCitation deleted={deleted} />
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
      {paged === undefined ? null : paged.more(rowCount, rowAt)}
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
