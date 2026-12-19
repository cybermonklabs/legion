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
import { heldPress } from "../../components/held-press";
import { ShowMore } from "../../components/ShowMore";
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
import { focusEntry } from "../shell/roving";
import { blockFragment } from "./block-reference";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody, EditedMark } from "./PostMarks";
import { postDeletion } from "./post-marks";
import { referencesQuery, standsFailed, useNewIssuePageFreshness } from "./reference-target";
import { referenceTriggerProps } from "./reference-trigger";
import { drawsEdge, NODE_LABELS } from "./referenced-by-kinds";
import {
  heldReferencedByRows,
  heldReferencedBySources,
  REFERENCED_BY_PAGE_ROWS,
  type ReferencedByPage,
  referencedByCountQuery,
  referencedByPagesQuery,
  referencedByRowKey,
  useListedCount,
} from "./referenced-by-pages";
import { blockItem, citesFromIssueConversation, edgesBySource } from "./referenced-by-sources";
import type { DispatchReferenceRoute } from "./routes";
import { parseNodeReference, referenceHref } from "./routes";
import { Timestamp } from "./Timestamp";
import { EMPTY_CUT } from "./task-comments";
import { type TextSource, textSourceKind, textSourceOf } from "./text-references";

const STRUCTURAL_LABELS: Partial<Record<GraphEdge["kind"], string>> = {
  anchored_to: "Anchored item",
  answers: "Answer",
  attached_to: "Attached document",
  blocked_by: "Blocked issue",
  child_of: "Child issue",
  followed_by: "Follower",
  // The two kinds a typed block's `block[]` attributes make (`blocks.json`): a check or a plan
  // task that names a requirement in `serves`, and a plan task that names another in `needs`.
  // Read from the named block, the edge says what the citing block does for it.
  needs: "needed by",
  owned_by: "Owned item",
  replies_to: "Reply",
  serves: "served by",
};

/** The edges a list of what references `reference` shows of a read's `edges`: those it draws
 *  (`drawsEdge`), and with `page` none whose citing item - the node, or the ask, comment or
 *  message a block of one belongs to (`blockItem`) - is an ask, comment or message of the issue
 *  `reference` names, since the new page's outline is that issue's conversation. Undefined while
 *  there is no read. */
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

/** The colours of the list's heading, its lines, its rows, its excerpts and its links: the
 *  application's, and with `page` the new page's own tokens (`PAGE_COLORS`), as every colour of
 *  Details is - a link in the page's ink, underlined under the pointer as the page's row controls
 *  are, and an excerpt in its muted grey. Its words are the application's on both. */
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

/** Beyond this the row clamps the excerpt and offers to expand it. The real clamp is CSS, so
 *  this is the text shape that makes a clamp likely rather than a measurement. */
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

/** Where `reference`, a node's own reference as the graph returned it, opens - whatever the length
 *  of its name - with `block` (the block of a document that holds the mention) as its `#b-`
 *  fragment when the reference names no block of its own. Undefined where it opens nothing: a
 *  reference that does not parse, and a party the graph records no node for (R5). */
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

/** An edge as the references read answers it, with its excerpt's tree (`GraphEdgeWithTrees`). */
type ReadEdge = NonNullable<GraphReferences["edges"]>[number];

interface SourceGroup {
  readonly edges: ReadEdge[];
  readonly key: string;
  readonly label: string;
  /** How many citing nodes the group holds: more than one only when blocks of one document, or of
   *  one comment or message, cite the node, each then shown as a row linked to its own block. */
  readonly nodes: number;
  readonly path: SourcePath | undefined;
}

/** One entry per citing source, in the server's newest-first order: a document that both holds
 *  an ask's anchor and mentions it is one source with two rows, not two cards, and the blocks of
 *  one document, or the parts or blocks of one ask, comment or message, that cite the node are
 *  that document's or item's rows. A source of one node links to that node (a block at the
 *  block); a document or item whose blocks are its rows links to itself, and each row to its own
 *  block. A list read a page at a time holds some of a source's rows: `nodesOf` gives, by the
 *  source's key, how many citing nodes all of its rows hold, as the page answer counts them, so
 *  a source the end of a page cuts links as the whole list links it; a source it does not count
 *  is counted by the rows held. */
export function groupBySource(
  edges: readonly ReadEdge[],
  nodesOf?: (key: string) => number | undefined
): SourceGroup[] {
  return [...edgesBySource(edges)].map(([key, { edges: grouped, nodes: held }]) => {
    const [first] = grouped as [ReadEdge, ...ReadEdge[]];
    const nodes = nodesOf?.(key) ?? held.size;
    return {
      edges: grouped,
      key,
      label: sourceLabel(first),
      nodes,
      path:
        nodes === 1 ? referencePath(first.node.ref, first.excerpt?.block_id) : referencePath(key),
    };
  });
}

/** The citing nodes whose excerpt is the head of their own stored text. */
const BODY_NODE_KINDS: readonly string[] = ["ask", "block", "comment", "message"];

/** Whether `edge`'s excerpt is the head of a stored body rather than a title or a name. A citing
 *  block, ask, comment or message is listed by the head of its own text, and a document's
 *  mention by the block that holds it (`excerpt.block_id`): each is a bounded head the server
 *  cuts, which the renderer draws. A citing issue, document, component or session is listed by
 *  its title or name, which is one line of text already. */
function excerptIsBody(edge: GraphEdge): boolean {
  return edge.excerpt?.block_id !== undefined || BODY_NODE_KINDS.includes(edge.node.kind);
}

/** Whether `edge`'s excerpt is a whole text read from its start, as the server reads it
 *  (`registerGraphText` in `packages/envoy/internal/dispatch/api/display_trees.go`): the opening
 *  of an ask's, a comment's or a message's own text, a part of an ask, or a name. An excerpt cut
 *  at a document's block, and the text of a block of a document, a comment or a message, is a
 *  piece cut from inside its holder's text, whose leading U+FEFF is its first character. */
function excerptIsWholeText(edge: GraphEdge): boolean {
  const { kind, parent } = edge.node;
  if (kind === "artifact") return (edge.excerpt?.block_id ?? "") === "";
  if (kind !== "block") return true;
  return parent?.kind !== "artifact" && parent?.kind !== "comment" && parent?.kind !== "message";
}

/** The record a body excerpt is the head of, where the citing node is one a `TextSource` names:
 *  an ask, a comment or a message, or a document. A citing block is a block of its holder - a
 *  comment, an ask, a message or a document - which the node carries as its `parent`
 *  (`refs/graph.go`), so its excerpt is the holder's text and a `#id` in it names a question of
 *  the holder's document. */
function excerptSource(node: GraphEdge["node"]): TextSource | undefined {
  const holder = node.kind === "block" ? node.parent : node;
  return holder === null
    ? undefined
    : textSourceOf(textSourceKind(holder.kind), holder.id, node.issue_key);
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
  /** Whether the text is the head of a stored body, which the renderer draws (`excerptIsBody`). */
  rendered: boolean;
  source: TextSource | undefined;
  text: string;
  tokens: { readonly excerpt: string; readonly link: string };
  /** The server's reading of the head as it cut it, so the page parses none of it. The head is a
   *  cut of its text, so each mount draws it with the cut's scope: the server reads the tree with
   *  the task form's comment already left out where it can tell, and names none to hide, so the
   *  page hides none of its own (`EMPTY_CUT`). */
  tree: DisplayTree | undefined;
  /** Whether the excerpt is drawn whole, as the new page's Details draws each one (`page`): with
   *  no clamp and no Show more, a long word broken where it must be rather than run past its row.
   *  Every other page passes nothing, and the excerpt clamps as it always has. */
  whole?: boolean;
  /** Whether the text is a whole text read from its start (`excerptIsWholeText`), whose leading
   *  U+FEFF the renderer's reading drops, rather than a piece cut from inside its holder's text. */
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
        {/* A title or a name, as the line it is: the reading list's `referenced-by-title`. */}
        {text}
      </p>
    );
  }
  const clampable = text.split("\n").length > CLAMP_LINES || text.length > CLAMP_CHARACTERS;
  const clamped = clampable && !expanded;

  return (
    <>
      {rendered ? (
        // The head of a stored body, drawn by the renderer from the reading the server made of
        // it: one clamped run until the reader opens it, the whole of it after.
        // The type is on the element around the renderer in both, as `.dispatch-markdown` takes
        // it from there (styles.css).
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
          {/* A title or a name, as the line it is: the reading list's `referenced-by-title`. */}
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

/** The control every host uses: the count comes from the list response the page already read,
 *  so a card or a header costs no graph request until the reader opens its panel. A count of
 *  zero is a fact, not an affordance: it renders as plain text, since opening it would only say
 *  nothing references the node. `controls` names the panel the host renders when expanded.
 *
 *  A block of a document has no such count - no listing the tabs read carries one - so `count`
 *  is left out there and the control offers itself without one, the panel's own read being the
 *  first thing that knows. */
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

/** The element of each row a list draws, by its place in the list's rows. */
type RowAt = (index: number) => Element | null | undefined;

/** What a host hands the panel. */
interface ReferencedByProps {
  className?: string;
  /** Whether the list is drawn in the new page's Details: in the page's colours, and without the
   *  issue's own asks, comments and messages, which that page's outline holds (`listedEdges`). */
  page?: boolean;
  /** With `page`, the pages its rows are drawn in, which Details holds (`useListPages`): how
   *  many rows the list draws, and the control under them that draws the next ones, which says
   *  the page's words. The control is handed how many rows the whole list holds and the element
   *  of each row by its place, which its press moves the focus to, and for an issue's list, read
   *  a page at a time, the read of its next page and whether that count is known. Without it the
   *  list of a node read whole draws every row, and an issue's list draws its rows 20 at a time
   *  under the application's Show more (`components/ShowMore.tsx`). */
  pages?: {
    readonly drawn: number;
    readonly more: (
      count: number,
      options: {
        readonly entry: RowAt;
        readonly next?: () => Promise<unknown>;
        readonly counted?: boolean;
      }
    ) => ReactNode;
  };
  reference: string;
  /** Notes the reader's press of Retry for the hand-off of its host (`useFocusHandOff`'s
   *  `pressed`): set as Retry is pressed, and forgotten where the list still reads as failed once
   *  the read the press sent has ended, since that press then took nothing away. Where it is
   *  passed, the failure line stands while the list holds no answer and a read of it has failed
   *  (`standsFailed`), in place of the loading line, as Details' own lines do, so the line stays
   *  while the read Retry sent is out. The new issue page's Details passes it. Elsewhere the line
   *  stands while the last read failed. */
  retried?: RefObject<boolean>;
  /** Takes Retry, so the host can hand the focus it holds on as it goes (`useFocusHandOff`). */
  retryRef?: Ref<HTMLButtonElement>;
  /** The control that discloses this panel: its `id` (which the control names in
   *  `aria-controls`) and the fact that it already reads `Referenced by (N)`, so the panel
   *  carries no heading of its own under it. Absent where the page shows the list outright,
   *  and then the panel is its own heading. */
  toggle?: { id: string };
}

/** The panel: one list of what references a node, read the first time a host renders it. Its
 *  host owns disclosure — `ReferencedByToggle` beside it, or nothing at all where the page shows
 *  the list outright — so this component has one behaviour.
 *
 *  An issue's list is read a page at a time (`referencedByPagesQuery`), since its whole read can
 *  answer thousands of links: on the new page's Details (`page`) the pages of its `details`
 *  surface, whose first page reads the list's count too, and on today's header those of its
 *  `header` surface with no count. The list of every other node (a block, a document, an ask, a
 *  comment, a message) reads the node's whole read (`referencesQuery`). */
export function ReferencedBy(props: ReferencedByProps): ReactNode {
  if (parseNodeReference(props.reference)?.kind !== "issue") return <WholeList {...props} />;
  return props.page ? <CountedPages {...props} /> : <PagedList {...props} count={undefined} />;
}

/** The list of a node read whole (`referencesQuery`): with `page` and `pages` drawn in Details'
 *  pages, and else every row. */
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
      under={(rowCount, rowAt) => paged?.more(rowCount, { entry: rowAt })}
    />
  );
}

/** The new page's Details' list of an issue: its pages, and the list's count, which its first
 *  page reads, and which Show more names and the control of Details reads (`IssueMargin.tsx`),
 *  each only once the count has answered after the read of the first page held was sent
 *  (`useListedCount`). The count is read here too where the cache holds none, so a list left open
 *  reads again the count a refresh chose without its pages. */
function CountedPages(props: ReferencedByProps): ReactNode {
  const freshness = useNewIssuePageFreshness();
  useQuery({ ...referencedByCountQuery(props.reference, "details"), ...freshness });
  const count = useListedCount(props.reference);
  return <PagedList {...props} count={count} />;
}

/**
 * An issue's list read a page at a time, of the surface it is drawn on: its rows, the pages held
 * joined (`heldReferencedByRows`), each source linked by the node count the page answers give it
 * (`heldReferencedBySources`), drawn 20 at a time. No page is read before a press of the control
 * under the rows asks for its rows: Details' Show more (`pages`), which names the rows left once
 * the list's `count` answers, or the application's (`components/ShowMore.tsx`), which says "Show
 * more" and no number. The control is drawn while rows are held past those drawn or the last page
 * answer says rows follow (`more`), never by the count, which, answering later, would move the
 * rows under it.
 *
 * A press draws the next 20 rows from the rows held, and reads the next page only where fewer
 * are held. It shows at once that it took the press: the control is held (`heldPress`), never
 * disabled, so the focus stays on it, and a press made meanwhile sends nothing. A refresh of the
 * list reads every page held again, in order (TanStack Query's infinite query), and a press made
 * while one is out waits for it, then reads the next page where the rows it draws are still not
 * held. Once its rows are drawn the press moves the focus to the first of them. A next page whose
 * read failed is said under the rows held, with a Retry of its own in the control's place, until
 * a next page lands.
 */
function PagedList({
  count,
  page = false,
  pages,
  reference,
  ...drawing
}: ReferencedByProps & { count: number | undefined }): ReactNode {
  const freshness = useNewIssuePageFreshness();
  const queryClient = useQueryClient();
  const pagesRead = referencedByPagesQuery(reference, page ? "details" : "header");
  const query = useInfiniteQuery({ ...pagesRead, ...freshness });
  const listed = (data: InfiniteData<ReferencedByPage> | undefined) =>
    listedEdges(heldReferencedByRows(data), reference, page);
  const edges = listed(query.data);
  const sources = heldReferencedBySources(query.data);
  const held = edges?.length ?? 0;
  const more = query.hasNextPage;
  const paged = page ? pages : undefined;
  const [ownDrawn, setOwnDrawn] = useState(REFERENCED_BY_PAGE_ROWS);
  const drawn = paged?.drawn ?? ownDrawn;
  // Whether a press of the application's Show more or of a next page's Retry waits on a read, as
  // the press lands (`pressing`) and as the control draws it (`busy`).
  const pressing = useRef(false);
  const [busy, setBusy] = useState(false);
  const nextRetry = useRef<HTMLButtonElement>(null);
  // The pages held when the read of a next page failed, which the list says until a next page
  // lands or no page is left to read: a refresh, which reads the pages held again, leaves it.
  const [failedAt, setFailedAt] = useState<number>();
  const pagesHeld = query.data?.pages.length ?? 0;
  const pageFailed = failedAt !== undefined && more && pagesHeld <= failedAt;
  if (!pageFailed && failedAt !== undefined) setFailedAt(undefined);

  // Reads the next page for a press that draws the list's first `wanted` rows, and answers
  // whether that read did not fail. It joins a read of the list that is out (`cancelRefetch:
  // false`), and where that was a refresh, which reads the pages held again, it then reads the
  // next page if the rows the press draws are still not held: one next page for each press.
  const readNext = async (wanted: number): Promise<boolean> => {
    const pressedFrom = document.activeElement;
    const before = queryClient.getQueryData(pagesRead.queryKey)?.pages.length ?? 0;
    let answer = await query.fetchNextPage({ cancelRefetch: false });
    if (
      !answer.isFetchNextPageError &&
      (answer.data?.pages.length ?? 0) <= before &&
      answer.hasNextPage &&
      (listed(answer.data)?.length ?? 0) < wanted
    ) {
      answer = await query.fetchNextPage({ cancelRefetch: false });
    }
    if (!answer.isFetchNextPageError) return true;
    // The failure takes the control's place: a focus the press held there goes to its Retry.
    flushSync(() => setFailedAt(answer.data?.pages.length ?? 0));
    if (pressedFrom instanceof HTMLElement && !pressedFrom.isConnected) nextRetry.current?.focus();
    return false;
  };
  const pressOwn = async (rowAt: RowAt) => {
    if (pressing.current) return;
    const first = ownDrawn;
    if (held < first + REFERENCED_BY_PAGE_ROWS && more) {
      pressing.current = true;
      setBusy(true);
      await readNext(first + REFERENCED_BY_PAGE_ROWS);
      pressing.current = false;
    }
    flushSync(() => {
      setBusy(false);
      setOwnDrawn(first + REFERENCED_BY_PAGE_ROWS);
    });
    focusEntry(rowAt(first));
  };
  // The press whose read failed drew past the rows held, so the rows the page brings are drawn as
  // it lands, and the focus goes to the first of them.
  const retryNext = async (rowAt: RowAt) => {
    if (pressing.current) return;
    pressing.current = true;
    setBusy(true);
    const read = await readNext(drawn);
    pressing.current = false;
    flushSync(() => setBusy(false));
    if (read) focusEntry(rowAt(held));
  };
  // How many rows the list holds once it is known: where no page is left to read the rows held,
  // and else the count's answer, where it names rows past those held.
  const known = more ? (count !== undefined && count > held ? count : undefined) : held;
  const tokens = LIST_TOKENS[page ? "page" : "app"];
  return (
    <ListDrawing
      {...drawing}
      count={count ?? (query.data === undefined || more ? undefined : held)}
      drawn={drawn}
      edges={edges}
      empty={query.data !== undefined && !more && held === 0}
      failedLast={query.isError && !query.isFetchNextPageError}
      nodesOf={(key) => sources.get(key)}
      page={page}
      read={query}
      under={(_rowCount, rowAt) => {
        if (pageFailed) {
          return (
            <p className={`flex flex-wrap items-center gap-2 text-sm ${tokens.line}`}>
              <span>Referenced by unavailable.</span>
              <button
                className={`font-medium underline refused:opacity-50 ${tokens.link}`}
                {...heldPress(busy, () => void retryNext(rowAt))}
                ref={nextRetry}
                type="button"
              >
                Retry
              </button>
            </p>
          );
        }
        if (paged !== undefined) {
          return paged.more(known ?? held, {
            counted: known !== undefined,
            entry: rowAt,
            next:
              more && held < paged.drawn + REFERENCED_BY_PAGE_ROWS
                ? () => readNext(paged.drawn + REFERENCED_BY_PAGE_ROWS)
                : undefined,
          });
        }
        return (
          <ShowMore
            fetching={busy}
            hasMore={held > drawn || more}
            onFetch={() => void pressOwn(rowAt)}
          />
        );
      }}
    />
  );
}

/** The read a list draws from, as its loading line, its failure line and its Retry read it. */
interface ListRead {
  readonly data: unknown;
  readonly errorUpdateCount: number;
  readonly isFetching: boolean;
  readonly isPending: boolean;
  readonly refetch: (options?: {
    readonly cancelRefetch?: boolean;
  }) => Promise<{ readonly isError: boolean }>;
}

/** The panel as both kinds of list draw it, from the rows the list holds. */
function ListDrawing({
  className,
  count,
  drawn,
  edges,
  empty,
  failedLast,
  nodesOf,
  page,
  read,
  retried,
  retryRef,
  toggle,
  under,
}: Pick<ReferencedByProps, "className" | "retried" | "retryRef" | "toggle"> & {
  /** How many rows the list holds, which its own heading says once it is known. */
  count: number | undefined;
  /** How many rows the list draws, in pages; undefined where it draws every row. */
  drawn: number | undefined;
  /** The rows the list holds, in their order; undefined while it holds no answer. */
  edges: readonly ReadEdge[] | undefined;
  /** Whether the list is known to hold no row. */
  empty: boolean;
  /** Whether the list's last read failed, as the failure line reads it outside Details. */
  failedLast: boolean;
  /** How many citing nodes each source holds among all of its rows (`groupBySource`). */
  nodesOf?: (key: string) => number | undefined;
  page: boolean;
  read: ListRead;
  /** What the list draws under its rows, handed how many rows it holds and the element of each
   *  drawn row by its place. */
  under: (rowCount: number, rowAt: RowAt) => ReactNode;
}): ReactNode {
  const groups = groupBySource(edges ?? [], nodesOf);
  const tokens = LIST_TOKENS[page ? "page" : "app"];
  // Drawn in pages, the list's rows are one sequence, each source's rows in the order its card
  // draws them, of which the list draws the first `drawn`. Each source draws those of its rows
  // that fit in what is left of that number (`rowsLeft`), in its place in the sequence, and
  // counts every one of its rows in the list's (`rowCount`), the count the control under the list
  // is handed. Another source of rows drawn after these takes and counts its rows the same way,
  // and shares the list's pages, its control and its count. A card the cut falls in draws the
  // rows before the cut, and a card after the cut is not drawn.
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
  // Each row drawn in pages carries the list's own mark, and each card its card mark
  // (`data-reference-card`), by which the press of the control finds the first row it drew, by
  // its place in the sequence: the row's card where the row is its card's first, whose link
  // names the source, and else the row itself.
  const rowsMark = useId();
  const rowAt: RowAt = (index) => {
    const marked = `[data-reference-rows="${CSS.escape(rowsMark)}"]`;
    const row = document.querySelectorAll(marked)[index];
    const card = row?.closest("[data-reference-card]");
    return card?.querySelector(marked) === row ? card : row;
  };
  // Retry's press. Where the host notes it (`retried`), the press is noted, and forgotten again
  // where the read it sent ends failed.
  const retry =
    retried === undefined
      ? () => void read.refetch()
      : () => {
          retried.current = true;
          void read.refetch({ cancelRefetch: false }).then((answer) => {
            if (answer.isError) retried.current = false;
          });
        };
  // Where the host notes Retry's press - Details - the line stands while the read stands failed
  // (`standsFailed`), as Details says each of its own reads failed: a refresh that fails over the
  // list keeps the list and draws no line over it, and the line stays while Retry's read is out,
  // so Retry keeps its focus. While the line stands in Details it takes the place of the loading
  // line, as Details' own lines do while their Retry's read is out. Every other page draws the
  // line while the last read failed, which is never while the read is pending, so the loading line
  // there is as before.
  const failed = retried === undefined ? failedLast : standsFailed(read);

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
        <p className={`flex flex-wrap items-center gap-2 text-sm ${tokens.line}`}>
          <span>Referenced by unavailable.</span>
          {/* Held while a read of the list is out (`heldPress`), never disabled: it keeps the
              focus and its Tab stop, and a press of it sends nothing then. */}
          <button
            className={`font-medium underline ${tokens.link}`}
            {...heldPress(read.isFetching, retry)}
            ref={retryRef}
            type="button"
          >
            Retry
          </button>
        </p>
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
                  // On a document's read, the block of the document the edge meets: one source
                  // citing two of its blocks is two rows, each naming and keyed by its block.
                  const cited = referencePath(edge.block?.ref);
                  // A citing comment or message, or a block of one, carries its post's marks: a
                  // deleted one has no excerpt left, and the deleted line takes its place.
                  const deleted = postDeletion(edge.node);
                  return (
                    <li
                      data-reference-rows={drawn === undefined ? undefined : rowsMark}
                      key={referencedByRowKey(edge)}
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
                      {/* A block whose text opens with a reference longer than the server's cut
                          has an empty excerpt that still names the block it links to: the row
                          then draws no excerpt rather than an empty paragraph. */}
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
      {under(rowCount, rowAt)}
    </section>
  );
}

/** The Referenced-by disclosure a typed block carries on the Spec, Verification and Plan tabs:
 *  the control, and under it, once the reader opens it, the panel that reads what points at that
 *  block. No listing those tabs read carries the block's reference count, so the control shows
 *  none and nothing is read until it is opened. */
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
