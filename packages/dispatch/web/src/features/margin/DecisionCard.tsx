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
import { decisionTextSource } from "../issue/decision-entries";
import { decisionHeading, useDecisionHeadingWords } from "../issue/decision-heading";
import { MarkdownBody } from "../refs/MarkdownBody";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { EMPTY_CUT } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { useCardStack } from "./card-stack";
import type { DecisionMarginItem, MarkPlacement } from "./useMarginItems";

function MarginDecisionText({
  name,
  source,
  tableKey,
  text,
}: {
  readonly name: string | undefined;
  readonly source: TextSource | undefined;
  readonly tableKey: string;
  readonly text: DecisionText;
}): ReactNode {
  const body = useTextBelowHeading(text, name);
  return (
    <MarkdownBody
      taskComments={EMPTY_CUT}
      markdown={body.markdown}
      source={source}
      surface="margin-decision-passage"
      tableKey={tableKey}
      tree={body.tree}
      wholeText={body.wholeText}
    />
  );
}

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
  isClosed: boolean;
  issueKey: string;
  item: DecisionMarginItem;
  onSelect(id: string): void;
  selected: boolean;
  statementExcerpt: (reference: string) => StatementWords;
}): ReactNode {
  const { decision } = item;
  const cardDecision = useMemo(() => fromEntry(decision), [decision]);
  const shown = useMemo(
    () => withStatementTexts(cardDecision, statementExcerpt),
    [cardDecision, statementExcerpt]
  );
  const route = parseDispatchReference(decision.ref);
  const href = route === undefined ? undefined : referenceHref(route);
  const active = selected || hovered;
  const unsure = decision.uncertainty === "high";
  const source = decisionTextSource(
    decision,
    item.documentId,
    route !== undefined && "key" in route ? route.key : undefined
  );
  const {
    content: headingContent,
    reads,
    taskComments,
    tree: headingTree,
    words: heading,
  } = useDecisionHeadingWords(decision, source);
  const props: DecisionCardProps = {
    authorLine: false,
    children: (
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
    decision: shown,
    heading,
    headingContent,
    paths: { ...cardPaths(issueKey, undefined), decision: href },
    renderText: (text) => (
      <MarginDecisionText
        name={decision.question === null ? shown.heading : undefined}
        source={source}
        tableKey={`decision:${decision.ref}:body`}
        text={text}
      />
    ),
  };
  return (
    <article
      aria-current={selected ? "true" : undefined}
      aria-label={`Decision: ${heading}`}
      className={`rounded-lg border p-3 text-sm shadow-sm ${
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

const decisionKey = (item: DecisionMarginItem): string => item.id;

function decisionElementFor(item: DecisionMarginItem): HTMLElement | null {
  return document.querySelector<HTMLElement>(
    `[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(item.blockId)}"]`
  );
}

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
