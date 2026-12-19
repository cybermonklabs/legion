import { type ReactNode, useMemo } from "react";
import { decisionUnsureBorder, selectedCardBg, selectedCardBorder } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import {
  cardPaths,
  fromEntry,
  type StatementWords,
  withStatementTexts,
} from "../decision-card/adapters";
import {
  DecisionCard as DecisionCardBody,
  type DecisionCardProps,
  type DecisionText,
} from "../decision-card/DecisionCard";
import { StatementNamesError } from "../decision-card/StatementNamesError";
import { useStatementExcerpts } from "../decision-card/useStatementExcerpts";
import { useTextBelowHeading } from "../decision-card/useTextBelowHeading";
import { WritableDecisionCard } from "../decision-card/WritableDecisionCard";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { decisionHeading, useDecisionHeadingWords } from "../issue/decision-heading";
import { MarkdownBody, sourceTableKey } from "../refs/MarkdownBody";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { EMPTY_CUT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { useCardStack } from "./card-stack";
import type { DecisionMarginItem, MarkPlacement } from "./useMarginItems";

/** The margin's renderer of a decision's text (R21): the text whole, by `MarkdownBody`, below
 *  the heading the card draws, so neither a heading of the text nor the plain block that names
 *  it is drawn again (`textBelowHeading`, as the Dashboard's renderer reads it). The passage is a
 *  record of the document the decision is written in (`source`), read with the extent the text
 *  below the heading has (`DecisionText.wholeText`): below a reading, its references are read from
 *  the decision's whole markdown with the decision's own extent; with none, from its blocks
 *  joined, read as a piece and spelled as one for the parse that draws it (`pieceMarkdown`),
 *  since `blocksBelowHeading` drops a whole text's one leading byte order mark before it splits
 *  and every block is a piece of the text.
 *  The document holds other decisions' passages too, so the passage's tables are keyed by the
 *  card's item as well (`item`, one placement of one decision); with no document, by the item
 *  alone.
 *  The card hands its renderer a new text object on each of its renders - a placement the margin
 *  moved, a hover, the card selected - so the body is made again only when the words, their
 *  reading, their extent or the name change: a body made from a reading holds a new copy of it
 *  (`tree`), which paints the passage again and takes a reader's selection of its words off the
 *  page. */
function MarginDecisionText({
  item,
  name,
  source,
  text,
}: {
  readonly item: string;
  readonly name: string | undefined;
  readonly source: TextSource | undefined;
  readonly text: DecisionText;
}): ReactNode {
  const body = useTextBelowHeading(text, name);
  return (
    <MarkdownBody
      taskComments={EMPTY_CUT}
      markdown={body.markdown}
      source={source}
      surface="margin-decision-passage"
      tableKey={source === undefined ? item : `${sourceTableKey(source)}:${item}`}
      tree={body.tree}
      wholeText={body.wholeText}
    />
  );
}

/** One decision beside a spec block it shaped, drawn by the decision card with its setting off
 *  (R20, R21): whose decision it is, its name as a link to the node that holds it, its text
 *  whole, the statements it shaped, its state, and Keep and Change where it waits for review.
 *  Selecting the card lights up the block, as selecting an anchored comment lights up its text.
 *  The name names the card and words a link, neither of which holds markup, so there it is read
 *  as its plain words (`useDecisionHeadingWords`); with no page to link to it is drawn by the
 *  renderer, as the passage is. Both are the record of the document the decision is written
 *  in, which its Keep and Change write against (`DecisionMarginItem.documentId`). */
export function DecisionCard({
  hovered = false,
  isClosed,
  issueKey,
  item,
  onSelect,
  selected,
  statementExcerpt,
}: {
  hovered?: boolean;
  /** Whether the issue is closed, where the margin writes no Keep and no Change. */
  isClosed: boolean;
  issueKey: string;
  item: DecisionMarginItem;
  onSelect(id: string): void;
  selected: boolean;
  /** The words of a statement the decision shaped, by its reference, from the list's one read
   *  of the statements' names (`useStatementExcerpts`). */
  statementExcerpt: (reference: string) => StatementWords;
}): ReactNode {
  const { decision } = item;
  // Two memos, as `fromEntry` copies a decision block's reading on each call (`ownTree`): the
  // reading is made again only when the decision changes, so a new lookup of the statements'
  // names keeps it, and with it the nodes the passage was painted into (`MarginDecisionText`).
  // `withStatementTexts` keeps the card's text and its reading.
  const cardDecision = useMemo(() => fromEntry(decision), [decision]);
  const shown = useMemo(
    () => withStatementTexts(cardDecision, statementExcerpt),
    [cardDecision, statementExcerpt]
  );
  const route = parseDispatchReference(decision.ref);
  // A decision names the record it was made in; one naming no page of this dashboard - a
  // person (R5) - leaves the heading as plain words.
  const href = route === undefined ? undefined : referenceHref(route);
  const active = selected || hovered;
  const unsure = decision.uncertainty === "high";
  const source = textSourceOf(
    "artifact",
    item.documentId,
    route !== undefined && "key" in route ? route.key : undefined
  );
  // The heading's plain words name the card and word its link (the reading list's
  // `decision-heading-words`); the heading's reading draws it where there is no link.
  const {
    reads,
    taskComments,
    tree: headingTree,
    words: heading,
  } = useDecisionHeadingWords(decision, source);
  const props: DecisionCardProps = {
    authorLine: false,
    decision: shown,
    heading: {
      // An ask's question is a whole stored text; a decision's name is cut from its words, a
      // piece of its document.
      node: (
        <MarkdownBody
          taskComments={taskComments}
          markdown={decisionHeading(decision)}
          source={source}
          surface="margin-decision-passage"
          tree={headingTree}
          variant="inline"
          wholeText={decision.question !== null}
        />
      ),
      words: heading,
    },
    // A statement of the spec opens at its block's fragment on the issue's spec page, so the card
    // is handed no spec document (`specBlockPath`).
    paths: { ...cardPaths(issueKey, undefined), decision: href },
    renderText: (text) => (
      <MarginDecisionText
        item={item.id}
        name={decision.question === null ? shown.heading : undefined}
        source={source}
        text={text}
      />
    ),
  };
  return (
    <article
      aria-current={selected ? "true" : undefined}
      // The card's name is its heading's plain words: the reading list's `decision-heading-words`.
      aria-label={`Decision: ${heading}`}
      className={`rounded-xl border p-3 text-sm shadow-sm ${
        active ? `${selectedCardBorder} ${selectedCardBg}` : card
      } ${unsure ? `border-l-4 ${decisionUnsureBorder}` : ""}`}
      data-decision-unsure={unsure ? "true" : undefined}
      data-margin-item={item.id}
      onClick={(event) => {
        if (event.target instanceof Element && event.target.closest("a, button, form") !== null) {
          return;
        }
        event.stopPropagation();
        onSelect(item.id);
      }}
      onKeyDown={(event) => {
        if (event.target !== event.currentTarget || (event.key !== "Enter" && event.key !== " ")) {
          return;
        }
        event.preventDefault();
        onSelect(item.id);
      }}
    >
      {reads}
      {decision.waiting_review && !isClosed && item.documentId !== undefined ? (
        <WritableDecisionCard
          {...props}
          documentId={item.documentId}
          issueKey={issueKey}
          model={decision}
        />
      ) : (
        <DecisionCardBody {...props} />
      )}
    </article>
  );
}

/** A decision card's key in its region's stack (`useCardStack`). */
const decisionKey = (item: DecisionMarginItem): string => item.id;

/** A decision's block, or null where it is not drawn. Its card is placed by that block, or,
 *  where folds hide it, by the block's outermost ancestor-or-self that a fold hides (`foldAnchor`,
 *  in `useCardStack`), so that no box read lays out what a fold hides. */
function decisionElementFor(item: DecisionMarginItem): HTMLElement | null {
  return document.querySelector<HTMLElement>(
    `[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(item.blockId)}"]`
  );
}

/**
 * The decision cards, each beside the spec block it shaped: placed at that block's height in the
 * document, below the card before it where two would overlap, as the anchored comments are
 * (`useCardStack`).
 *
 * Keep and Change write against the document each decision's block stands in, which its item
 * names (`DecisionMarginItem.documentId`), and none on a closed issue. A decision beside two
 * blocks is two cards, which both read `["decisions", <key>]`, so a write from one settles both.
 * The one read the margin sends of its own is the names of the statements the cards' decisions
 * shaped, which their read holds no words for: one for the whole list (`useStatementExcerpts`).
 * Where it fails, the list says so below its cards, as the Decisions tab does
 * (`StatementNamesError`), and each card still draws each statement as a link.
 */
export function DecisionList({
  blockPlacements,
  decisions,
  hoveredItemId,
  isClosed,
  issueKey,
  onSelect,
  selectedItemId,
}: {
  blockPlacements: ReadonlyMap<string, MarkPlacement>;
  decisions: readonly DecisionMarginItem[];
  hoveredItemId: string | undefined;
  isClosed: boolean;
  issueKey: string;
  onSelect(id: string, blockId: string): void;
  selectedItemId: string | undefined;
}): ReactNode {
  const drawn = useMemo(() => decisions.map((item) => item.decision), [decisions]);
  const { failure: namesFailure, statementOf: statementExcerpt } = useStatementExcerpts(drawn);
  // A card wants its block's height in the document; one whose block a fold hides wants its
  // fold's place, and one whose block has no placement yet stacks below the card before it.
  const placementOf = (item: DecisionMarginItem) => blockPlacements.get(item.blockId);
  const { cardRef, height, region, topOf } = useCardStack(
    decisions,
    decisionKey,
    placementOf,
    decisionElementFor
  );
  if (decisions.length === 0) {
    return null;
  }
  return (
    <>
      <section
        aria-label="Decisions"
        className="relative"
        ref={region}
        style={{ minHeight: height }}
      >
        {decisions.map((item) => (
          <div
            key={item.id}
            ref={cardRef(item.id)}
            style={{ left: 0, position: "absolute", right: 0, top: topOf(item.id) }}
          >
            <DecisionCard
              hovered={hoveredItemId === item.id}
              isClosed={isClosed}
              issueKey={issueKey}
              item={item}
              onSelect={(id) => onSelect(id, item.blockId)}
              selected={selectedItemId === item.id}
              statementExcerpt={statementExcerpt}
            />
          </div>
        ))}
      </section>
      <StatementNamesError failure={namesFailure} />
    </>
  );
}
