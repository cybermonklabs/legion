import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useMemo } from "react";
import { Link } from "react-router-dom";
import type { Artifact, DecisionEntry, DisplayTree } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { decisionUnsureAccent } from "../../theme/classes";
import {
  card,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { cardPaths, fromEntry, withStatementTexts } from "../decision-card/adapters";
import { decisionBlockId, decisionDocumentId } from "../decision-card/change-anchor";
import {
  type CardDecision,
  DecisionCard,
  type DecisionCardProps,
} from "../decision-card/DecisionCard";
import { StatementNamesError } from "../decision-card/StatementNamesError";
import { useStatementExcerpts } from "../decision-card/useStatementExcerpts";
import { WritableDecisionCard } from "../decision-card/WritableDecisionCard";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { MarkdownBody, sourceTableKey } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { isPersonDecision } from "./decision-entries";
import { useDecisionHeadingWords } from "./decision-heading";
import {
  blocksBelowHeading,
  isUnsureBlock,
  pieceMarkdown,
  plainParagraph,
  UNSURE_PREFIX,
  wordsOf,
} from "./decision-text";

/** One block of a decision's text, as the tab draws one: the block's own text, the server's
 *  reading with that block alone in it where the answer carried one, and whether the block is the
 *  decision's doubt. */
interface DecisionBlock {
  /** This block's own text and no more of the decision's: what `MarkdownBody` shows where it
   *  can draw neither a tree nor a parse. Where the answer carried a reading it is the block's
   *  flattened words; where it carried none it is the block's own markdown, spelled for the
   *  browser's parse as the piece it is (`pieceMarkdown`), since there is no reading to flatten. */
  readonly text: string;
  /** The markdown this block's references are read from (`MarkdownBody`'s `referenceText`): the
   *  whole decision where the answer carried a reading, since a block of that reading holds a
   *  link's target and a key's backticks nowhere but in the field's own markdown; this block's
   *  markdown alone where it carried none, since the browser parsed that markdown to draw this
   *  block and a reference another block cites is none of this one's - the whole decision would
   *  link an escaped `\#q2` here because some other block cites `#q2`. */
  readonly references: string;
  readonly tree: DisplayTree | undefined;
  readonly unsure: boolean;
  /** Whether `references` is read as a whole stored text (`MarkdownBody`'s `wholeText`): the
   *  decision's own extent where `references` is the whole decision, below a reading or for an
   *  ask's chosen labels; false where it is this block's own markdown, a piece of the text, since
   *  the split drops a whole text's one leading byte order mark first (`blocksBelowHeading`) and
   *  a U+FEFF a block starts with is its first character. */
  readonly wholeText: boolean;
}

/** The blocks of a decision whose answer carried no reading of its text: a pod of the build
 *  before this one serves none during a rolling deploy, and the markdown split the browser has
 *  always made is what draws the decision then, as every other view falls back to parsing. The
 *  blocks are those `blocksBelowHeading` keeps of the markdown read with the decision's extent
 *  (`wholeText`), each a piece of the text, drawn and read as one. */
function markdownBlocks(
  text: string,
  name: string | undefined,
  wholeText: boolean
): DecisionBlock[] {
  return blocksBelowHeading(text, name, { wholeText }).map((block) => {
    // The block's own markdown is its text here: with no reading there is nothing to flatten. It
    // is what the references are read from as well, because it is what the browser parsed to
    // draw this block: a reference some other block of the decision cites is no reference of
    // this one. The parse reads a whole text, so the block is spelled as the piece it is, which
    // keeps a U+FEFF it starts with as its first character.
    const markdown = pieceMarkdown(block);
    return {
      text: markdown,
      references: markdown,
      tree: undefined,
      unsure: block.startsWith(UNSURE_PREFIX),
      wholeText: false,
    };
  });
}

/** The blocks of a decision's text, each marked unsure or not, taken from the tree Go read its
 *  text into: the top-level blocks of that tree are the paragraphs the markdown would have been
 *  split into, already divided, so the browser splits nothing and parses nothing. The blocks are
 *  those `blocksBelowHeading` keeps of the tree, each reading its references from the decision's
 *  whole markdown with the decision's extent (`wholeText`). */
function readDecisionBlocks(
  markdown: string,
  tree: DisplayTree | undefined,
  name: string | undefined,
  wholeText: boolean
): readonly DecisionBlock[] {
  const content = tree?.content;
  if (tree === undefined || !Array.isArray(content)) {
    return markdownBlocks(markdown, name, wholeText);
  }
  return blocksBelowHeading(content as DisplayTree[], name).map((node) => ({
    // What this block draws is the block alone, so its text is the words that block holds and
    // never the whole field's markdown: the field is passed beside it as the text the
    // references are read from (`MarkdownBody`'s `referenceText`), since a link's target and
    // the backticks that end a key are in the markdown alone.
    text: wordsOf(node),
    references: markdown,
    tree: { ...tree, content: [node] },
    unsure: isUnsureBlock(node),
    wholeText,
  }));
}

/** The in-app path of the node a dispatch:// address names - the node that holds an entry, which
 *  is not always the spec - or undefined for one no page of this dashboard opens, a person's
 *  (`referenceHref`) among them. */
function nodePath(ref: string): string | undefined {
  const route = parseDispatchReference(ref);
  return route === undefined ? undefined : referenceHref(route);
}

function Section({
  children,
  empty,
  title,
}: {
  children: ReactNode[];
  empty: string;
  title: string;
}): ReactNode {
  const id = useId();
  return (
    <section aria-labelledby={id} className="space-y-3">
      <h2 className={`text-xs font-semibold uppercase ${textSecondaryOnSurface}`} id={id}>
        {title}
      </h2>
      {children.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`}>{empty}</p>
      ) : (
        <ul className="space-y-3">{children}</ul>
      )}
    </section>
  );
}

/** The tab's renderer of a decision's text (R21): each block drawn by `MarkdownBody` with the
 *  decision's own document as its source, omitting a plain naming block the heading already shows
 *  in full, and drawing an `Unsure:` doubt paragraph in the unsure accent. An ask answered by its
 *  chosen options alone holds plain labels with no stored text, so it is drawn from a single
 *  plain-text reading rather than parsed. The blocks are read once per answer of the decisions
 *  read, so a repaint of the tab repaints no body it already drew. Below a reading every block's
 *  references are read from the decision's whole markdown with the decision's extent; with none,
 *  each block's from its own markdown as a piece (`DecisionBlock.wholeText`). Each block's tables
 *  are keyed by the decision (`decision`, its block id, or its node's where it has none) and the
 *  block's place in its text, since one document holds several decisions' texts. */
function DecisionBlocks({
  decision,
  markdown,
  name,
  plainOptions,
  source,
  tree,
  wholeText,
}: {
  /** The decision's own identity (`decisionBlockId`, else its node's id), which keys its
   *  tables' views apart from every other decision's. */
  decision: string;
  markdown: string;
  /** The decision's own heading where the card's title is the decision's words rather than an
   *  ask's question; undefined for an ask. */
  name: string | undefined;
  /** Whether `markdown` is an ask's chosen option labels joined, which hold plain words alone
   *  and no stored reading. */
  plainOptions: boolean;
  source: TextSource | undefined;
  tree: DisplayTree | undefined;
  /** Whether `markdown` is a whole stored text (`CardDecision.whole_text`). */
  wholeText: boolean;
}): ReactNode {
  const blocks = useMemo((): readonly DecisionBlock[] => {
    if (plainOptions) {
      if (markdown === "") return [];
      return [
        {
          references: markdown,
          text: markdown,
          tree: { content: [plainParagraph(markdown)], type: "doc" },
          unsure: false,
          wholeText,
        },
      ];
    }
    return readDecisionBlocks(markdown, tree, name, wholeText);
  }, [markdown, name, plainOptions, tree, wholeText]);
  return blocks.map((block, index) => {
    const tableKey = `${source === undefined ? "decision" : sourceTableKey(source)}:${decision}:${index}`;
    return block.unsure ? (
      <div
        className={`border-l-2 pl-2 ${decisionUnsureAccent}`}
        data-testid="decision-unsure"
        // biome-ignore lint/suspicious/noArrayIndexKey: the tree's blocks have no id of their own
        key={index}
      >
        <MarkdownBody
          taskComments={EMPTY_CUT}
          markdown={block.text}
          referenceText={block.references}
          source={source}
          surface="issue-decision"
          tableKey={tableKey}
          tree={block.tree}
          wholeText={block.wholeText}
        />
      </div>
    ) : (
      <MarkdownBody
        taskComments={EMPTY_CUT}
        // biome-ignore lint/suspicious/noArrayIndexKey: the tree's blocks have no id of their own
        key={index}
        markdown={block.text}
        referenceText={block.references}
        source={source}
        surface="issue-decision"
        tableKey={tableKey}
        tree={block.tree}
        wholeText={block.wholeText}
      />
    );
  });
}

/** One decision in its section, drawn by the decision card with its setting off (R20, R21) and
 *  the tab's own renderer; in "Waiting for your review" with Keep and Change, where the issue is
 *  open and its document is known. The heading links the node that holds the decision, which is
 *  not always the spec: its plain words word that link and name Keep and Change
 *  (`useDecisionHeadingWords`), and the heading's reading draws it where there is no link. */
function TabDecision({
  decision,
  documentId,
  issueKey,
  shown,
  spec,
  writes,
}: {
  decision: DecisionEntry;
  /** The document the decision is written in, the one its node stands in, which its `#id`s name
   *  a question block of; undefined for an ask on the issue itself. */
  documentId: string | undefined;
  issueKey: string;
  /** The decision as the card draws it (`fromEntry`). */
  shown: CardDecision;
  spec: Artifact | undefined;
  /** Whether the card takes the decision's Keep and Change: in its section, on an open issue. */
  writes: boolean;
}): ReactNode {
  const source = textSourceOf("artifact", documentId, issueKey);
  // The name links the node that holds the decision, which is not always the spec.
  const path = nodePath(decision.ref);
  // The heading's plain words word its link and name Keep and Change (the reading list's
  // `decision-heading-words`); the heading's reading draws it where there is no link.
  const {
    reads,
    taskComments,
    tree: headingTree,
    words: heading,
  } = useDecisionHeadingWords(decision, source);
  const blockId = decisionBlockId(decision) ?? decision.node.id;
  const plainOptions = decision.node.kind === "ask" && decision.answer === null;
  const props: DecisionCardProps = {
    authorLine: false,
    decision: shown,
    heading: {
      // An ask's question is a whole stored text; a decision's name is cut from its words, a
      // piece of its document.
      node: (
        <MarkdownBody
          taskComments={taskComments}
          markdown={shown.heading}
          source={source}
          surface="issue-decision"
          tree={headingTree}
          variant="inline"
          wholeText={decision.question !== null}
        />
      ),
      words: heading,
    },
    paths: { ...cardPaths(issueKey, spec), decision: path },
    renderText: (text) => (
      <DecisionBlocks
        decision={blockId}
        markdown={text.markdown}
        name={decision.question === null ? shown.heading : undefined}
        plainOptions={plainOptions}
        source={source}
        tree={text.tree}
        wholeText={text.wholeText === true}
      />
    ),
  };
  return (
    <li className={`rounded-lg border p-3 ${card}`} data-decision={blockId}>
      {reads}
      {writes && documentId !== undefined ? (
        <WritableDecisionCard
          {...props}
          documentId={documentId}
          issueKey={issueKey}
          model={decision}
        />
      ) : (
        <DecisionCard {...props} />
      )}
    </li>
  );
}

/** One decision with the document it stands in and the card's shape of it: a row of a section. */
interface DecisionRow {
  decision: DecisionEntry;
  documentId: string | undefined;
  shown: CardDecision;
}

/** A section of decisions, each drawn by `TabDecision`; `writes` is whether its cards take Keep
 *  and Change. */
function DecisionSection({
  empty,
  issueKey,
  rows,
  spec,
  title,
  writes,
}: {
  empty: string;
  issueKey: string;
  rows: readonly DecisionRow[];
  spec: Artifact | undefined;
  title: string;
  writes: boolean;
}): ReactNode {
  return (
    <Section empty={empty} title={title}>
      {rows.map(({ decision, documentId, shown }) => (
        <TabDecision
          decision={decision}
          documentId={documentId}
          issueKey={issueKey}
          key={decision.ref}
          shown={shown}
          spec={spec}
          writes={writes}
        />
      ))}
    </Section>
  );
}

function OpenQuestion({ entry, issueKey }: { entry: DecisionEntry; issueKey: string }): ReactNode {
  const path =
    nodePath(entry.ref) ?? buildIssuePath({ id: entry.node.id, key: issueKey, kind: "ask" });
  return (
    <li className={`rounded-lg border p-3 ${card}`}>
      <Link className={`text-sm ${linkText} ${linkHoverText}`} to={path}>
        <PlainText
          taskComments={WHOLE_TEXT}
          markdown={entry.question ?? ""}
          source={textSourceOf("ask", entry.node.id, issueKey)}
          surface="issue-open-question"
          tree={entry.text_tree}
        >
          {/* The question as its plain words, and as written until the engine has answered:
              the reading list's `issue-open-question`. An ask's entry holds its question as its
              text, so the entry's reading is the question's. */}
          {(words) => words ?? entry.question}
        </PlainText>
      </Link>
    </li>
  );
}

/** The issue's Decisions tab: its open questions, the agent's decisions waiting for a person's
 *  review (with Keep and Change), the person's own decisions, and the replaced ones, read from
 *  the entries of `GET /api/v1/issues/{key}/decisions`. Each decision links the node that holds
 *  it and the nodes it shaped. */
export function DecisionsPanel({
  artifacts,
  isClosed,
  issueKey,
}: {
  artifacts: readonly Artifact[];
  isClosed: boolean;
  issueKey: string;
}): ReactNode {
  const view = useQuery(issueDecisionsQuery(issueKey, true));
  const spec = artifacts.find((artifact) => artifact.primary && artifact.kind === "doc");
  // The words of every statement the decisions shaped, from one read of their names. A failed
  // read is shown by `StatementNamesError`, and each statement is still drawn as a link.
  const { failure: namesFailure, statementOf: statementExcerpt } = useStatementExcerpts(
    view.data?.entries
  );
  // Each decision beside the shape the card draws it by, made once per answer of the decisions
  // read and of the statements' names, so a card's text is a new object only when the decisions
  // were read again and a repaint of the tab repaints no body it already drew. The three lists
  // below are this one reading filtered, never three readings of it. An ask is a decision once a
  // person answered it; an open one is a question, and a declined one decided nothing. Each is
  // written in the document the read names for it (`decisionDocumentId`).
  const rows = useMemo(() => {
    const documents = { artifacts, key: issueKey, primary_artifact_id: spec?.id ?? "" };
    return (view.data?.entries ?? [])
      .filter((entry) => entry.node.kind !== "ask" || entry.answered_at !== null)
      .map((entry) => ({
        decision: entry,
        documentId: decisionDocumentId(documents, entry),
        shown: withStatementTexts(fromEntry(entry), statementExcerpt),
      }));
  }, [artifacts, issueKey, spec?.id, statementExcerpt, view.data?.entries]);
  if (view.isPending) {
    return <LoadingSkeleton label="Decisions loading" />;
  }
  if (view.isError) {
    return (
      <QueryError
        message="Could not load the decisions."
        onRetry={() => void view.refetch()}
        retrying={view.isFetching}
      />
    );
  }
  const entries = view.data.entries ?? [];
  const questions = entries.filter((entry) => entry.answer_state === "open");
  const waiting = rows.filter((row) => row.decision.waiting_review);
  // Yours: the ones a person decided (`isPersonDecision`), and the agent's that the reader kept:
  // a Keep takes a decision out of "Waiting for your review", and a decision nothing holds would
  // leave the tab.
  const mine = rows.filter(
    ({ decision }) => !decision.replaced && (isPersonDecision(decision) || decision.kept !== null)
  );
  const replaced = rows.filter((row) => row.decision.replaced);
  return (
    <div className="space-y-4">
      {entries.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`}>This issue has no decisions yet.</p>
      ) : null}
      <StatementNamesError failure={namesFailure} />
      <Section empty="No open questions." title="Open questions">
        {questions.map((entry) => (
          <OpenQuestion entry={entry} issueKey={issueKey} key={entry.ref} />
        ))}
      </Section>
      <DecisionSection
        empty="Nothing waits for your review."
        issueKey={issueKey}
        rows={waiting}
        spec={spec}
        title="Waiting for your review"
        writes={!isClosed}
      />
      <DecisionSection
        empty="No decisions of yours."
        issueKey={issueKey}
        rows={mine}
        spec={spec}
        title="Your decisions"
        writes={false}
      />
      <DecisionSection
        empty="No replaced decisions."
        issueKey={issueKey}
        rows={replaced}
        spec={spec}
        title="Replaced"
        writes={false}
      />
    </div>
  );
}
