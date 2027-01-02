import type { Artifact, DecisionEntry, DisplayTree } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useMemo } from "react";
import { Link } from "react-router-dom";
import { usePageRead } from "../../api/page-error";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { decisionUnsureAccent } from "../../theme/classes";
import {
  card,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import {
  type ConversationPages,
  conversationTreeQuery,
} from "../conversation-tree/useConversationTree";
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
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { parseDispatchReference, referenceHref } from "../refs/routes";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { decisionTextSource, isPersonDecision } from "./decision-entries";
import { useDecisionHeadingWords } from "./decision-heading";
import {
  blocksBelowHeading,
  isUnsureBlock,
  pieceMarkdown,
  plainParagraph,
  UNSURE_PREFIX,
  wordsOf,
} from "./decision-text";

interface DecisionBlock {
  readonly text: string;
  readonly references: string;
  readonly tree: DisplayTree | undefined;
  readonly unsure: boolean;
  readonly wholeText: boolean;
}

function markdownBlocks(
  text: string,
  name: string | undefined,
  wholeText: boolean
): DecisionBlock[] {
  return blocksBelowHeading(text, name, { wholeText }).map((block) => {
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
    text: wordsOf(node),
    references: markdown,
    tree: { ...tree, content: [node] },
    unsure: isUnsureBlock(node),
    wholeText,
  }));
}

function questionsOf(read: ConversationPages): ReadonlySet<string> {
  const nodes = read.pages.flatMap((page) => page.nodes);
  return new Set(nodes.filter(({ kind }) => kind === "ask").map(({ id }) => id));
}

function nodePath(ref: string): string | undefined {
  const route = parseDispatchReference(ref);
  return route === undefined ? undefined : referenceHref(route);
}

function Section({
  children,
  elementTiming,
  empty,
  title,
}: {
  children: ReactNode[];
  elementTiming?: string | undefined;
  empty: string;
  title: string;
}): ReactNode {
  const id = useId();
  return (
    <section aria-labelledby={id} className="space-y-3">
      <h2
        className={`text-xs font-semibold ${textSecondaryOnSurface}`}
        id={id}
        {...{ elementtiming: elementTiming }}
      >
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

function DecisionBlocks({
  markdown,
  name,
  plainOptions,
  source,
  tree,
  wholeText,
}: {
  markdown: string;
  name: string | undefined;
  plainOptions: boolean;
  source: TextSource | undefined;
  tree: DisplayTree | undefined;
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
        tree={block.tree}
        wholeText={block.wholeText}
      />
    );
  });
}

function TabDecision({
  decision,
  documentId,
  issueKey,
  shown,
  spec,
  writes,
}: {
  decision: DecisionEntry;
  documentId: string | undefined;
  issueKey: string;
  shown: CardDecision;
  spec: Artifact | undefined;
  writes: boolean;
}): ReactNode {
  const source = decisionTextSource(decision, documentId, issueKey);
  const path = nodePath(decision.ref);
  const {
    content,
    reads,
    taskComments,
    tree: headingTree,
    words: heading,
  } = useDecisionHeadingWords(decision, source);
  const blockId = decisionBlockId(decision) ?? decision.node.id;
  const plainOptions = decision.node.kind === "ask" && decision.answer === null;
  const props: DecisionCardProps = {
    authorLine: false,
    children: (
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
    decision: shown,
    heading,
    headingContent: content,
    paths: { ...cardPaths(issueKey, spec), decision: path },
    renderText: (text) => (
      <DecisionBlocks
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

interface DecisionRow {
  decision: DecisionEntry;
  documentId: string | undefined;
  shown: CardDecision;
}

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
          source={decisionTextSource(entry, undefined, issueKey)}
          surface="issue-open-question"
          tree={entry.text_tree}
        >
          {}
          {(words) => words ?? entry.question}
        </PlainText>
      </Link>
    </li>
  );
}

export function DecisionsPanel({
  artifacts,
  besideTree = false,
  isClosed,
  issueKey,
}: {
  artifacts: readonly Artifact[];
  besideTree?: boolean;
  isClosed: boolean;
  issueKey: string;
}): ReactNode {
  const decisions = issueDecisionsQuery(issueKey, true);
  const view = useQuery(decisions);
  const read = usePageRead(decisions.queryKey, view);
  const treeQuery = conversationTreeQuery(issueKey);
  const tree = useQuery({ ...treeQuery, enabled: false, select: questionsOf });
  const treeRead = usePageRead(treeQuery.queryKey, tree);
  const inTree = treeRead.replaced ? undefined : tree.data;
  const spec = artifacts.find((artifact) => artifact.primary && artifact.kind === "doc");
  const { failure: namesFailure, statementOf: statementExcerpt } = useStatementExcerpts(
    view.data?.entries
  );
  const entries = useMemo(
    () =>
      (view.data?.entries ?? []).filter(
        ({ answer_state, node }) =>
          !besideTree ||
          answer_state === "open" ||
          node.kind !== "ask" ||
          inTree?.has(node.id) !== true
      ),
    [besideTree, inTree, view.data?.entries]
  );
  const rows = useMemo(() => {
    const documents = { artifacts, key: issueKey, primary_artifact_id: spec?.id ?? "" };
    return entries
      .filter((entry) => entry.node.kind !== "ask" || entry.answered_at !== null)
      .map((entry) => ({
        decision: entry,
        documentId: decisionDocumentId(documents, entry),
        shown: withStatementTexts(fromEntry(entry), statementExcerpt),
      }));
  }, [artifacts, entries, issueKey, spec?.id, statementExcerpt]);
  if (read.replaced) {
    return <PageError message="Could not load the decisions." reads={[read]} />;
  }
  if (besideTree && (treeRead.kind === "loading" || view.data === undefined)) return null;
  if (view.data === undefined) {
    return <LoadingSkeleton label="Decisions loading" />;
  }
  if (besideTree && entries.length === 0) {
    return <RefreshFailed reads={[read]} what="the decisions" />;
  }
  const questions = entries.filter((entry) => entry.answer_state === "open");
  const waiting = rows.filter((row) => row.decision.waiting_review);
  const mine = rows.filter(
    ({ decision }) => !decision.replaced && (isPersonDecision(decision) || decision.kept !== null)
  );
  const replaced = rows.filter((row) => row.decision.replaced);
  return (
    <div className="space-y-4">
      <RefreshFailed reads={[read]} what="the decisions" />
      {entries.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`} {...{ elementtiming: "issue-panel-empty" }}>
          This issue has no decisions yet.
        </p>
      ) : null}
      <StatementNamesError failure={namesFailure} />
      {besideTree && questions.length === 0 ? null : (
        <Section
          elementTiming={entries.length === 0 ? undefined : "issue-panel-content"}
          empty="No open questions."
          title="Open questions"
        >
          {questions.map((entry) => (
            <OpenQuestion entry={entry} issueKey={issueKey} key={entry.ref} />
          ))}
        </Section>
      )}
      {besideTree && waiting.length === 0 ? null : (
        <DecisionSection
          empty="Nothing waits for your review."
          issueKey={issueKey}
          rows={waiting}
          spec={spec}
          title="Waiting for your review"
          writes={!isClosed}
        />
      )}
      {besideTree && mine.length === 0 ? null : (
        <DecisionSection
          empty="No decisions of yours."
          issueKey={issueKey}
          rows={mine}
          spec={spec}
          title="Your decisions"
          writes={false}
        />
      )}
      {besideTree && replaced.length === 0 ? null : (
        <DecisionSection
          empty="No replaced decisions."
          issueKey={issueKey}
          rows={replaced}
          spec={spec}
          title="Replaced"
          writes={false}
        />
      )}
    </div>
  );
}
