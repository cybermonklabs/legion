import { useQuery } from "@tanstack/react-query";
import {
  type ComponentType,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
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
import { isEditableTarget } from "../shell/keymap";
import { decisionTextSource, isPersonDecision } from "./decision-entries";
import { useDecisionHeadingWords } from "./decision-heading";
import {
  DECISION_PART_ORDER,
  type DecisionPartName,
  type DecisionPartRules,
  decisionParts,
} from "./decision-parts";
import {
  blocksBelowHeading,
  isUnsureBlock,
  pieceMarkdown,
  plainParagraph,
  UNSURE_PREFIX,
  wordsOf,
} from "./decision-text";
import type { DecisionBesideProps, DecisionsParts } from "./issue-frame";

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
  authorLine = false,
  Beside,
  decision,
  documentId,
  issueKey,
  shown,
  spec,
  writes,
}: {
  authorLine?: boolean;
  Beside?: ComponentType<DecisionBesideProps> | undefined;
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
    authorLine,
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
  const drawn = (
    <>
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
    </>
  );
  return Beside === undefined ? (
    <li className={`rounded-lg border p-3 ${card}`} data-decision={blockId}>
      {drawn}
    </li>
  ) : (
    <li data-decision={blockId}>
      <Beside entry={decision}>
        <div className={`rounded-lg border p-3 ${card}`}>{drawn}</div>
      </Beside>
    </li>
  );
}

interface DecisionRow {
  decision: DecisionEntry;
  documentId: string | undefined;
  shown: CardDecision;
}

function DecisionSection({
  authorLine,
  Beside,
  elementTiming,
  empty,
  issueKey,
  rows,
  spec,
  title,
  writes,
}: {
  authorLine?: boolean;
  Beside?: ComponentType<DecisionBesideProps> | undefined;
  elementTiming?: string | undefined;
  empty: string;
  issueKey: string;
  rows: readonly DecisionRow[];
  spec: Artifact | undefined;
  title: string;
  writes: boolean;
}): ReactNode {
  return (
    <Section elementTiming={elementTiming} empty={empty} title={title}>
      {rows.map(({ decision, documentId, shown }) => (
        <TabDecision
          authorLine={authorLine}
          Beside={Beside}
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

export interface DecisionsPanelProps {
  readonly artifacts: readonly Artifact[];
  readonly besideTree?: boolean;
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly parts?: DecisionsParts;
}

export function partCard(entry: DecisionEntry, rules: DecisionPartRules): CardDecision {
  const card = fromEntry(entry);
  if (entry.node.kind === "ask" && entry.declined) {
    const by = entry.resolution?.actor;
    return {
      ...card,
      ...(by === undefined ? {} : { decided_by: by, declined_by: by }),
      kind: "person",
      text: entry.declined_note ?? "",
    };
  }
  const change = entry.replaced ? undefined : rules.changeOf(entry);
  return {
    ...card,
    ...(card.decided_by === undefined && entry.answered_by !== null
      ? { decided_by: { id: entry.answered_by, kind: "user" as const } }
      : {}),
    ...(change === undefined ? {} : { change: { author: { id: change.by, kind: "user" } } }),
  };
}

function pressDecisionKey(event: KeyboardEvent): void {
  if (event.defaultPrevented || event.repeat || !event.shiftKey) return;
  if (event.altKey || event.ctrlKey || event.metaKey) return;
  const act = event.key === "K" ? "keep" : event.key === "C" ? "change" : undefined;
  if (act === undefined || isEditableTarget(event.target)) return;
  const card = event.target instanceof Element ? event.target.closest("[data-decision]") : null;
  const control = card?.querySelector<HTMLElement>(`[data-decision-act="${act}"]`);
  if (card === null || control === null || control === undefined) return;
  event.preventDefault();
  const box = act === "change" ? card.querySelector<HTMLElement>("form textarea") : null;
  if (box === null) control.click();
  else box.focus();
}

function PartsList({
  entries,
  isClosed,
  issueKey,
  parts,
  rowOf,
  spec,
}: {
  entries: readonly DecisionEntry[];
  isClosed: boolean;
  issueKey: string;
  parts: DecisionsParts;
  rowOf: (entry: DecisionEntry, shown: CardDecision) => DecisionRow;
  spec: Artifact | undefined;
}): ReactNode {
  const list = useRef<HTMLDivElement>(null);
  const kept = useRef<string | undefined>(undefined);
  useEffect(() => {
    const root = list.current;
    const pressed = (event: MouseEvent) => {
      const target = event.target instanceof Element ? event.target : null;
      if (target?.closest('[data-decision-act="keep"]') == null) return;
      kept.current = target.closest("[data-decision]")?.getAttribute("data-decision") ?? undefined;
    };
    root?.addEventListener("keydown", pressDecisionKey);
    root?.addEventListener("click", pressed, true);
    return () => {
      root?.removeEventListener("keydown", pressDecisionKey);
      root?.removeEventListener("click", pressed, true);
    };
  }, []);
  useLayoutEffect(() => {
    const id = kept.current;
    const root = list.current;
    if (id === undefined || root === null) return;
    const active = document.activeElement;
    if (active !== null && active !== document.body) {
      if (active.closest("[data-decision]")?.getAttribute("data-decision") !== id) {
        kept.current = undefined;
      }
      return;
    }
    kept.current = undefined;
    root
      .querySelector<HTMLElement>(`[data-decision="${CSS.escape(id)}"] [data-decision-card] h3 a`)
      ?.focus({ preventScroll: true });
  });
  const drawn = decisionParts(entries, parts.rules);
  const { words } = parts;
  const titles: Readonly<Record<Exclude<DecisionPartName, "open_questions">, string>> = {
    agents: words.agents(drawn.agents.length),
    others: words.others,
    review: words.review,
    yours: words.yours,
  };
  const first = DECISION_PART_ORDER.find((part) => drawn[part].length > 0);
  const timing = (part: DecisionPartName) => (part === first ? PANEL_TIMING : undefined);
  return (
    <div className="space-y-4" ref={list}>
      {drawn.open_questions.length === 0 ? null : (
        <Section elementTiming={timing("open_questions")} empty="" title={words.open_questions}>
          {drawn.open_questions.map((entry) => (
            <OpenQuestion entry={entry} issueKey={issueKey} key={entry.ref} />
          ))}
        </Section>
      )}
      {(["review", "yours", "others", "agents"] as const).map((part) =>
        drawn[part].length === 0 ? null : (
          <DecisionSection
            authorLine
            Beside={parts.Beside}
            elementTiming={timing(part)}
            empty=""
            issueKey={issueKey}
            key={part}
            rows={drawn[part].map((entry) => rowOf(entry, partCard(entry, parts.rules)))}
            spec={spec}
            title={titles[part]}
            writes={part === "review" && !isClosed}
          />
        )
      )}
    </div>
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

const PANEL_TIMING = "issue-panel-content";

export function DecisionsPanel({
  artifacts,
  besideTree = false,
  isClosed,
  issueKey,
  parts,
}: DecisionsPanelProps): ReactNode {
  const view = useQuery(issueDecisionsQuery(issueKey, true));
  const { data: inTree, isPending: treePending } = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: false,
    select: questionsOf,
  });
  const spec = artifacts.find((artifact) => artifact.primary && artifact.kind === "doc");
  const { failure: namesFailure, statementOf: statementExcerpt } = useStatementExcerpts(
    view.data?.entries
  );
  const entries = useMemo(
    () =>
      (view.data?.entries ?? []).filter(
        ({ answer_state, declined, node }) =>
          !besideTree ||
          answer_state === "open" ||
          declined ||
          node.kind !== "ask" ||
          inTree?.has(node.id) !== true
      ),
    [besideTree, inTree, view.data?.entries]
  );
  const documents = useMemo(
    () => ({ artifacts, key: issueKey, primary_artifact_id: spec?.id ?? "" }),
    [artifacts, issueKey, spec?.id]
  );
  const rowOf = useCallback(
    (entry: DecisionEntry, shown: CardDecision): DecisionRow => ({
      decision: entry,
      documentId: decisionDocumentId(documents, entry),
      shown: withStatementTexts(shown, statementExcerpt),
    }),
    [documents, statementExcerpt]
  );
  const rows = useMemo(
    () =>
      entries
        .filter((entry) => entry.node.kind !== "ask" || entry.answered_at !== null)
        .map((entry) => rowOf(entry, fromEntry(entry))),
    [entries, rowOf]
  );
  const waits = view.isPending || parts?.ready === false;
  if (besideTree && (treePending || waits)) return null;
  if (waits) {
    return <LoadingSkeleton label="Decisions loading" />;
  }
  if (view.isError) {
    return (
      <QueryError
        error={view.error}
        message="Could not load the decisions."
        onRetry={() => view.refetch()}
        retrying={view.isFetching}
      />
    );
  }
  if (besideTree && entries.length === 0) return null;
  if (parts !== undefined) {
    return (
      <div className="space-y-4">
        {entries.length === 0 ? (
          <p
            className={`text-sm ${textMutedOnSurface}`}
            {...{ elementtiming: "issue-panel-empty" }}
          >
            This issue has no decisions yet.
          </p>
        ) : null}
        <StatementNamesError failure={namesFailure} />
        <PartsList
          entries={entries}
          isClosed={isClosed}
          issueKey={issueKey}
          parts={parts}
          rowOf={rowOf}
          spec={spec}
        />
      </div>
    );
  }
  const questions = entries.filter((entry) => entry.answer_state === "open");
  const waiting = rows.filter((row) => row.decision.waiting_review);
  const mine = rows.filter(
    ({ decision }) => !decision.replaced && (isPersonDecision(decision) || decision.kept !== null)
  );
  const replaced = rows.filter((row) => row.decision.replaced);
  return (
    <div className="space-y-4">
      {entries.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`} {...{ elementtiming: "issue-panel-empty" }}>
          This issue has no decisions yet.
        </p>
      ) : null}
      <StatementNamesError failure={namesFailure} />
      {besideTree && questions.length === 0 ? null : (
        <Section
          elementTiming={entries.length === 0 ? undefined : PANEL_TIMING}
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
