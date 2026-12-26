import { replaceEqualDeep } from "@tanstack/react-query";
import {
  type CSSProperties,
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import type { Artifact } from "../../api/types";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import {
  pageFailedText,
  pageFocusedRow,
  pageFoldedHalo,
  pageKindBullet,
  pageKindTag,
  pageOwnWordsRule,
  pagePathRing,
  pagePathRingFolded,
  pagePointRing,
  pagePointRingFolded,
  pageRowAct,
  pageRowActs,
  pageRowOption,
  pageStateText,
  pageWordsText,
} from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { moveTheScroll } from "../doc/readers-place";
import { useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { EditedMark } from "../refs/PostMarks";
import { usePlainHeadline } from "../refs/plain-text";
import { citedPostName, citesPost } from "../refs/post-citation";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { namesBlockByLine, useKnownReferences } from "../refs/reference-names";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { DIALOG_RETURN_ATTRIBUTE } from "../shell/useDialog";
import { agentRoleWord } from "./agent-role";
import { ConversationAnswerWords, ConversationChoiceWords } from "./ConversationAuthoring";
import { type Clamp, clampRedrawn, sameClamp, watchClamp } from "./clamp-measurer";
import type { PointMark } from "./current-point";
import { DecisionActions } from "./DecisionActions";
import { useDocumentStage } from "./document-stage";
import { chipName } from "./first-line";
import { ChildIssueFacts, ChildIssueTag } from "./IssueChildren";
import { bringOnScreen } from "./identity-block";
import { isStatement, type NodeAnswer, type NodeChip, type TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { NodeFacts } from "./NodeFacts";
import { NodeGlyph } from "./NodeGlyph";
import { DeletedLine, FirstLine, NodeParentLine } from "./node-line";
import { chipWords, documentWord } from "./node-row-chip";
import { shortDay } from "./node-time";
import { type ThreadMark, ThreadReadMark } from "./outline-thread-read";
import { type OutlineWriter, replyItemOf, takesAnswer, useOutlineWriter } from "./outline-writer";
import { authorText, freeze, pageChrome } from "./page-structure";
import {
  ANSWER_LINES,
  type AuthorKind,
  BLOCK_TYPE_NAMES,
  CONTROL_LABELS,
  CURRENT_POINT,
  GAP_LINES,
  GAP_WORDS,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  type NodeType,
  nodeStateWord,
} from "./page-words";
import { RowText, useOutOfTabOrder } from "./RowText";
import { rowDepthGuides } from "./row-depth-guides";
import { titleReading } from "./statement-rules";

export function NodeRow({
  answerer,
  author,
  body,
  context,
  current,
  document,
  editable = false,
  editing,
  expanded,
  focused,
  foldable = true,
  folded,
  isClosed,
  level,
  node,
  onFocus,
  onPin,
  onToggle,
  ownAnswer,
  pinned,
  placesItself,
  report,
  rowKey,
  tabStop,
  tabStops = false,
  threadRead,
}: {
  answerer?: string;
  author: { readonly kind: AuthorKind; readonly name: string; readonly reader: boolean };
  body: boolean;
  context: boolean;
  current?: PointMark;
  document?: Artifact;
  editable?: boolean;
  editing?: string;
  expanded?: boolean;
  focused: boolean;
  foldable?: boolean;
  folded?: number;
  isClosed: boolean;
  level: number;
  node: TreeNode;
  onFocus: () => void;
  onPin: () => void;
  onToggle: () => void;
  ownAnswer: boolean;
  pinned: boolean;
  placesItself?: boolean;
  report?: string;
  rowKey: string;
  tabStop: boolean;
  tabStops?: boolean;
  threadRead?: ThreadMark;
}): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  const writer = useOutlineWriter();
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  const own = author.reader && (node.type === "comment" || node.type === "message");
  const tone = context ? "context" : toneOf(node, author.kind);
  const collapsed = expanded === false;
  const oneLine = collapsed && !body;
  const cuttable =
    !oneLine &&
    editing === undefined &&
    (node.type === "ask"
      ? node.state === "answered" && !node.waiting
      : author.kind !== "person" && node.type !== "issue" && node.type !== "child_issue");
  const clamp = useClamp(words, cuttable, node.tree ?? node.text);
  const redrawn = useCallback(() => {
    const element = words.current;
    if (cuttable && element !== null) clampRedrawn(element);
  }, [cuttable]);
  const [opened, setOpened] = useState(false);
  const clamped = clamp !== undefined && !opened && !body;

  const press = useRowOnScreen(row, focused, BELOW_WHAT_STAYS, placesItself);

  const depth = level - 1;
  const count =
    folded === undefined ? null : (
      <span className="whitespace-nowrap" data-node-count="" {...pageChrome}>
        <span {...authorText}>{folded.toLocaleString()}</span>{" "}
        {folded === 1 ? CONTROL_LABELS.folded_row : CONTROL_LABELS.folded_rows}
      </span>
    );
  const edges = node.alsoUnder.length > 0 || node.chips.length > 0 || node.gaps.length > 0;
  const trail =
    !edges && count === null ? null : (
      <span
        className={`ml-1.5 inline-flex max-w-full flex-wrap items-baseline gap-x-2 align-baseline text-xs leading-6 ${pageQuietText}`}
        data-node-trail=""
      >
        {count}
        {edges ? <NodeEdges node={node} tabStops={tabStops} /> : null}
      </span>
    );
  const trailInWords = !clamped && editing === undefined;
  const more = clamp !== undefined && !body;
  return (
    <div
      aria-current={current === "here" ? CURRENT_POINT : undefined}
      aria-expanded={expanded}
      aria-level={level}
      className="relative min-w-0 pl-[calc(var(--row-depth)*23px)] outline-none max-[761px]:pl-[calc(var(--row-depth)*17px)]"
      data-current-point={current}
      data-editable={editable ? "" : undefined}
      data-folded-count={folded}
      data-issue-comment-result={node.type === "comment" ? node.source?.id : undefined}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={node.state}
      data-node-type={node.type}
      data-row-key={rowKey}
      onFocus={onFocus}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      style={{ "--row-depth": depth } as CSSProperties}
      tabIndex={tabStop ? 0 : -1}
      {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }}
    >
      {rowDepthGuides(depth)}
      <div className={`${NODE_ROW_LAYOUT.box} ${focused ? pageFocusedRow : ""}`} data-node-card="">
        <Bullet
          collapsed={collapsed}
          current={current}
          expanded={expanded}
          foldable={foldable}
          onToggle={onToggle}
          tabStops={tabStops}
          tone={tone}
        />
        <div
          className={`${NODE_ROW_LAYOUT.content} ${own ? pageOwnWordsRule : ""}`}
          data-node-content=""
          data-node-own={own ? "" : undefined}
        >
          {oneLine ? (
            <p
              className={`text-[15px] leading-6 break-words ${context ? pageQuietText : pageWordsText}`}
            >
              {deleted === null ? (
                <FirstLine node={node} />
              ) : (
                <span data-node-first-line="" {...authorText}>
                  <DeletedLine deleted={deleted} />
                </span>
              )}
              {count === null ? null : (
                <span className={`ml-1.5 text-xs ${pageQuietText}`}>{count}</span>
              )}
            </p>
          ) : (
            <div
              className={`relative text-[15px] leading-6 ${
                context ? pageQuietText : own ? pageInkText : pageWordsText
              } ${clamped ? "overflow-clip" : ""}`}
              data-node-words=""
              ref={words}
              style={clamped ? { maxHeight: clamp.height } : undefined}
            >
              {editing !== undefined ? (
                <div className="flex min-w-0 flex-col" ref={stage} {...authorText} />
              ) : deleted !== null ? (
                <p className="break-words" {...authorText}>
                  <DeletedLine deleted={deleted} />
                </p>
              ) : node.child === undefined ? (
                <RowText
                  focused={focused}
                  markdown={node.text}
                  onRedrawn={redrawn}
                  source={node.source}
                  tabStops={tabStops}
                  tree={node.tree}
                />
              ) : (
                <p className="break-words">
                  {}
                  <span {...authorText}>{node.text}</span>
                  <ChildIssueFacts child={node.child} tabStops={tabStops} />
                </p>
              )}
              {trailInWords ? trail : null}
              {clamped && !clamp.pictures ? (
                <span
                  aria-hidden="true"
                  className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-[linear-gradient(transparent,var(--color-page-paper))]"
                />
              ) : null}
            </div>
          )}
          {more || (!oneLine && !trailInWords && trail !== null) ? (
            <p className="flex min-w-0 flex-wrap items-baseline">
              {more ? (
                <MoreWords
                  hidden={clamp.hidden}
                  onToggle={() => setOpened((held) => !held)}
                  opened={opened}
                  tabStops={tabStops}
                />
              ) : null}
              {trailInWords ? null : trail}
            </p>
          ) : null}
          {node.options === undefined || oneLine ? null : (
            <NodeOptions body={body} node={node} tabStops={tabStops} writer={writer} />
          )}
          {node.answer === undefined || oneLine ? null : (
            <AskAnswer
              answerer={answerer ?? ""}
              focused={focused}
              node={node}
              own={ownAnswer}
              tabStops={tabStops}
            />
          )}
          {}
          {node.parentLine === undefined ? null : (
            <NodeParentLine line={node.parentLine} tabStops={tabStops} />
          )}
          {body ? (
            <NodeBody
              author={author}
              document={document}
              isClosed={isClosed}
              node={node}
              onPin={onPin}
              pinned={pinned}
              tabStops={tabStops}
            />
          ) : null}
          {focused ? (
            <RowActs node={node} ownAnswer={ownAnswer} tabStops={tabStops} writer={writer} />
          ) : null}
          {report === undefined ? null : (
            <p
              className={`text-xs leading-5 ${pageMutedText}`}
              data-row-report=""
              role="status"
              {...pageChrome}
            >
              {report}
            </p>
          )}
        </div>
        <RowMargin author={author} context={context} node={node} tabStops={tabStops} tone={tone} />
        {threadRead === undefined || oneLine ? null : <ThreadReadMark mark={threadRead} />}
      </div>
    </div>
  );
}

const BULLET_BOX =
  "col-start-1 row-start-1 flex h-6 w-[18px] items-center justify-center self-start";

export const NODE_ROW_LAYOUT = {
  bullet: `${BULLET_BOX} max-[761px]:w-4`,
  foldControl: `${BULLET_BOX} cursor-pointer max-[761px]:-ml-1 max-[761px]:w-6 max-[761px]:justify-start max-[761px]:pl-[8.5px]`,
  box: "relative grid min-w-0 grid-cols-[18px_minmax(0,1fr)_fit-content(40%)] gap-x-2 rounded-md py-0.5 pr-1.5 max-[768px]:gap-x-1.5 max-[761px]:grid-cols-[16px_minmax(0,1fr)] max-[761px]:pr-1",
  content: "col-start-2 row-start-1 min-w-0",
  margin:
    "col-start-3 row-start-1 min-w-0 self-start text-right text-xs leading-6 max-[761px]:col-start-2 max-[761px]:row-start-2 max-[761px]:text-left max-[761px]:leading-4",
  marginLine:
    "flex flex-wrap items-baseline justify-end gap-x-[7px] max-[761px]:mr-1.5 max-[761px]:inline-flex max-[761px]:justify-start max-[761px]:gap-x-1.5",
  marginState:
    "flex flex-wrap items-center justify-end gap-x-1.5 leading-4 font-semibold max-[761px]:inline-flex max-[761px]:justify-start",
} as const;

export function useRowOnScreen(
  row: RefObject<HTMLElement | null>,
  focused: boolean,
  below: number = BELOW_WHAT_STAYS,
  placesItself = true
): () => void {
  const pressed = useRef(false);
  const placing = useRef(placesItself);
  placing.current = placesItself;
  const press = () => {
    pressed.current = true;
    const ended = new AbortController();
    const release = () => {
      pressed.current = false;
      ended.abort();
    };
    window.addEventListener("pointerup", release, { capture: true, signal: ended.signal });
    window.addEventListener("pointercancel", release, { capture: true, signal: ended.signal });
  };
  useLayoutEffect(() => {
    const element = row.current;
    if (!focused || element === null) return;
    const place = () => {
      if (!placing.current) return;
      if (pressed.current) return;
      bringOnScreen(element);
      belowWhatStays(element, below);
    };
    place();
    if (typeof ResizeObserver === "undefined") return;
    const grown = new ResizeObserver(place);
    grown.observe(element);
    return () => grown.disconnect();
  }, [below, focused, row]);
  return press;
}

const BELOW_WHAT_STAYS = 8;

function belowWhatStays(element: HTMLElement, below: number): void {
  if (element.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null) return;
  const stays = Number.parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop);
  if (!Number.isFinite(stays)) return;
  const top = element.getBoundingClientRect().top;
  if (top < stays) moveTheScroll(element, top - stays - below);
}

export const UNTYPED: Readonly<Partial<Record<NodeType, true>>> = { comment: true, message: true };

export type Tone = keyof typeof pageKindBullet;

function toneOf(node: Pick<TreeNode, "statement" | "type">, author: AuthorKind): Tone {
  switch (node.type) {
    case "ask":
      return "question";
    case "check":
    case "result":
      return "check";
    case "child_issue":
      return "child";
    case "comment":
    case "message":
      return author === "person" ? "person" : "agent";
    case "decision":
      return "decision";
    case "reading":
      return "agent";
    case "plan_role":
    case "plan_task":
      return "step";
    case "requirement":
      return isStatement(node) ? "statement" : "issue";
    // A component and a conclusion are blocks and nothing more: neither is a statement, which
    // only the spec's own requirement is (`isStatement`), so each is drawn in a block's colour.
    case "callout":
    case "component":
    case "conclusion":
    case "document":
    case "handoff":
    case "image":
    case "issue":
      return "issue";
  }
}

function stateTone(node: TreeNode): keyof typeof pageStateText {
  if (node.waiting) return node.type === "decision" ? "decision" : "waiting";
  if (node.type === "decision" && (node.state === "kept" || node.state === "change_requested")) {
    return "decision";
  }
  if (node.type === "check" && node.state === "passed") return "passed";
  if (node.type === "check" && node.state === "failed") return "failed";
  return "quiet";
}

function Bullet({
  collapsed,
  current,
  expanded,
  foldable,
  onToggle,
  tabStops,
  tone,
}: {
  collapsed: boolean;
  current?: PointMark;
  expanded?: boolean;
  foldable: boolean;
  onToggle: () => void;
  tabStops: boolean;
  tone: Tone;
}): ReactNode {
  const dot = (
    <i
      aria-hidden="true"
      className={`block size-[7px] rounded-full ${pageKindBullet[tone]} ${collapsed ? pageFoldedHalo : ""} ${pointRing(current, collapsed)}`}
    />
  );
  if (!foldable) {
    return (
      <span className={NODE_ROW_LAYOUT.bullet} data-node-bullet="">
        {dot}
      </span>
    );
  }
  if (expanded === undefined) {
    return (
      <span className={NODE_ROW_LAYOUT.bullet} data-node-bullet="">
        {dot}
      </span>
    );
  }
  return (
    <button
      aria-expanded={expanded}
      aria-label={expanded ? CONTROL_LABELS.fold : CONTROL_LABELS.unfold}
      className={NODE_ROW_LAYOUT.foldControl}
      data-node-bullet=""
      onClick={onToggle}
      onMouseDown={(event) => event.preventDefault()}
      tabIndex={tabStops ? undefined : -1}
      type="button"
    >
      {dot}
    </button>
  );
}

function pointRing(current: PointMark | undefined, collapsed: boolean): string {
  if (current === "here") return collapsed ? pagePointRingFolded : pagePointRing;
  if (current === "path") return collapsed ? pagePathRingFolded : pagePathRing;
  return "";
}

export const NODE_EDITED_MARKS: Readonly<Record<string, string>> = freeze({
  "data-node-edited": "",
  ...pageChrome,
});

export function RowMargin({
  author,
  context,
  node,
  tabStops,
  tone,
}: {
  author: { readonly kind: AuthorKind; readonly name: string; readonly reader: boolean };
  context: boolean;
  node: TreeNode;
  tabStops: boolean;
  tone: Tone;
}): ReactNode {
  const stateGlyphs: Readonly<Record<string, Readonly<Record<string, string>>>> =
    GLYPH_TOKENS.states;
  const stateGlyph = node.state === undefined ? undefined : stateGlyphs[node.type]?.[node.state];
  const time = node.at === undefined ? "" : shortDay(node.at);
  const authored = author.kind !== "unknown";
  const agentText = useAgentText(node, context);
  if (node.child !== undefined) {
    return (
      <div className={`${NODE_ROW_LAYOUT.margin} ${pageQuietText}`} data-node-margin="">
        <div className={NODE_ROW_LAYOUT.marginLine} data-node-margin-line="">
          {}
          <span data-node-tag="">
            <ChildIssueTag child={node.child} tabStops={tabStops} />
          </span>
        </div>
      </div>
    );
  }
  return (
    <div className={`${NODE_ROW_LAYOUT.margin} ${pageQuietText}`} data-node-margin="">
      <div className={NODE_ROW_LAYOUT.marginLine} data-node-margin-line="">
        {UNTYPED[node.type] === true ? null : (
          <span
            className={`inline-flex items-center gap-1 font-semibold whitespace-nowrap ${pageKindTag[tone]}`}
            data-node-tag=""
          >
            {}
            {node.type === "requirement" && !isStatement(node) ? (
              <span {...pageChrome}>{BLOCK_TYPE_NAMES.requirement}</span>
            ) : (
              <>
                <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.types[node.type]} />
                <span {...pageChrome}>{NODE_TYPE_NAMES[node.type]}</span>
              </>
            )}
          </span>
        )}
        {!authored && time === "" ? null : (
          <span className="min-w-0 [overflow-wrap:anywhere]" data-node-byline="">
            {}
            {authored ? (
              <span
                className="inline-flex items-center gap-1"
                data-author-kind={author.kind}
                data-node-author=""
              >
                <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[author.kind]} />
                <span
                  className={author.reader && !context ? `font-semibold ${pageInkText}` : ""}
                  {...authorText}
                >
                  {}
                  {author.kind === "agent" ? agentRoleWord(author.name) : author.name}
                </span>
              </span>
            ) : null}
            {time === "" ? null : (
              <>
                {authored ? <span {...pageChrome}> · </span> : null}
                <span className="whitespace-nowrap" data-node-time="" {...authorText}>
                  {time}
                </span>
              </>
            )}
            {}
            <EditedMark
              at={node.editedAt}
              className="whitespace-nowrap"
              marks={NODE_EDITED_MARKS}
            />
          </span>
        )}
      </div>
      {node.state === undefined && node.unsure !== true ? null : (
        <div className={NODE_ROW_LAYOUT.marginState}>
          {node.state === undefined ? null : (
            <span
              className={`inline-flex items-center gap-1 ${context ? "" : pageStateText[stateTone(node)]}`}
            >
              {stateGlyph === undefined ? null : (
                <NodeGlyph className="size-3 shrink-0" token={stateGlyph} />
              )}
              <span data-node-state={node.state} {...pageChrome}>
                {nodeStateWord(node.state)}
                {}
                {node.state === "kept" && node.keptBy !== undefined ? (
                  <>
                    {" "}
                    <span data-kept-by="" {...authorText}>
                      {agentText.author(node.keptBy)}
                    </span>
                  </>
                ) : null}
              </span>
            </span>
          )}
          {node.unsure === true ? (
            <span data-node-unsure="" {...pageChrome}>
              {CONTROL_LABELS.unsure}
            </span>
          ) : null}
        </div>
      )}
    </div>
  );
}

export function NodeOptions({
  body,
  node,
  tabStops = false,
  writer,
}: {
  body: boolean;
  node: TreeNode;
  tabStops?: boolean;
  writer: OutlineWriter | undefined;
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  useOutOfTabOrder(list, !tabStops);
  const chosen = new Set(node.answer?.selected ?? []);
  const answering = writer !== undefined && takesAnswer(node);
  const answer = node.answer;
  const source = /\/ask\/([^/#]+)$/.exec(node.reference ?? "")?.[1];
  const picks =
    writer?.answer !== undefined && writer.answer.nodeId === node.id ? writer.answer.selected : [];
  return (
    <ul className="my-0.5 text-sm leading-[21px]" data-node-options="" ref={list}>
      {(node.options ?? []).map((option) => {
        const picked = chosen.has(option.label);
        const choice = answer?.selected.indexOf(option.label) ?? -1;
        const label = (
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={option.label}
            source={node.source}
            surface="ask-option-text"
            tree={option.labelTree}
            variant="inline"
            wholeText
          />
        );
        const words = (
          <>
            <span aria-hidden="true" className="w-3 shrink-0 text-center text-xs" {...pageChrome}>
              {picked || picks.includes(option.label) ? "●" : "○"}
            </span>
            <span className="min-w-0 break-words">
              <span {...authorText}>
                {choice >= 0 &&
                answer?.by.kind === "user" &&
                !answer.by.act?.session &&
                !answer.by.act?.agent &&
                source !== undefined ? (
                  <ConversationChoiceWords at={answer.at} id={source} choice={choice}>
                    {label}
                  </ConversationChoiceWords>
                ) : (
                  label
                )}
              </span>
              {body && option.description !== undefined ? (
                <span className={`font-normal ${pageQuietText}`}>
                  <span {...pageChrome}> — </span>
                  <span {...authorText}>
                    <MarkdownBody
                      taskComments={WHOLE_TEXT}
                      markdown={option.description}
                      source={node.source}
                      surface="ask-option-text"
                      tree={option.descriptionTree}
                      variant="inline"
                      wholeText
                    />
                  </span>
                </span>
              ) : null}
            </span>
          </>
        );
        return (
          <li
            className={
              answering
                ? ""
                : `flex items-baseline gap-2 ${
                    picked
                      ? `font-semibold ${pageInkText}`
                      : node.waiting
                        ? pageStateText.waiting
                        : pageQuietText
                  }`
            }
            data-node-option={picked ? "chosen" : ""}
            key={option.label}
          >
            {answering ? (
              <button
                aria-pressed={picks.includes(option.label)}
                className={`dispatch-inline-link ${pageRowOption} ${
                  node.waiting ? pageStateText.waiting : pageQuietText
                }`}
                data-pick-option={option.label}
                onClick={(event) => {
                  writer.pick(node, option.label);
                  const row = event.currentTarget.closest<HTMLElement>("[data-node-row]");
                  if (row !== null && !row.contains(document.activeElement)) {
                    row.focus({ preventScroll: true });
                  }
                }}
                onMouseDown={(event) => event.preventDefault()}
                tabIndex={tabStops ? undefined : -1}
                type="button"
              >
                <ReferenceHostIs host="control">{words}</ReferenceHostIs>
              </button>
            ) : (
              words
            )}
          </li>
        );
      })}
    </ul>
  );
}

export function RowActs({
  node,
  ownAnswer,
  tabStops = false,
  writer,
}: {
  node: TreeNode;
  ownAnswer: boolean;
  tabStops?: boolean;
  writer: OutlineWriter | undefined;
}): ReactNode {
  const { copy, status } = useCopyFeedback();
  const acts: { readonly act: string; readonly label: string; readonly run: () => void }[] = [];
  if (writer !== undefined && takesAnswer(node)) {
    acts.push({ act: "answer", label: CONTROL_LABELS.answer, run: () => writer.answerNode(node) });
  }
  if (writer !== undefined && ownAnswer && node.type === "ask" && node.state === "answered") {
    acts.push({
      act: "change-answer",
      label: CONTROL_LABELS.change_answer,
      run: () => writer.changeAnswer(node),
    });
  }
  const item = replyItemOf(node);
  if (writer !== undefined && (item !== undefined || node.type === "issue")) {
    acts.push({
      act: "reply",
      label: CONTROL_LABELS.reply,
      run: () => (item === undefined ? writer.writeOnIssue() : writer.replyTo(item)),
    });
  }
  const reference = node.reference;
  if (acts.length === 0 && reference === undefined) return null;
  return (
    <p className={pageRowActs} data-row-acts="">
      {acts.map(({ act, label, run }) => (
        <button
          className={`dispatch-inline-link ${pageRowAct}`}
          data-row-act={act}
          key={act}
          onClick={run}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
          type="button"
          {...pageChrome}
        >
          {label}
        </button>
      ))}
      {reference === undefined ? null : (
        <button
          className={`dispatch-inline-link ${pageRowAct}`}
          data-row-copy=""
          onClick={() => copy(reference)}
          onMouseDown={(event) => event.preventDefault()}
          tabIndex={tabStops ? undefined : -1}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.copy_reference}
        </button>
      )}
      {status === "idle" ? null : (
        <span
          aria-live="polite"
          className={status === "copied" ? pageStateText.passed : pageFailedText}
          {...pageChrome}
        >
          {status === "copied" ? ANSWER_LINES.copied : ANSWER_LINES.copy_failed}
        </span>
      )}
    </p>
  );
}

export function AskAnswer({
  answerer,
  focused,
  node,
  own,
  tabStops = false,
}: {
  answerer: string;
  focused: boolean;
  node: TreeNode;
  own: boolean;
  tabStops?: boolean;
}): ReactNode {
  const answer = node.answer;
  if (answer === undefined) return null;
  const kind = answer.by.kind === "user" ? "person" : "agent";
  const source = /\/ask\/([^/#]+)$/.exec(node.reference ?? "")?.[1];
  const eligible = kind === "person" && !answer.by.act?.session && !answer.by.act?.agent;
  const words = (
    <RowText
      focused={focused}
      markdown={answer.text}
      source={node.source}
      tabStops={tabStops}
      tree={answer.textTree}
    />
  );
  return (
    <div
      className={`mt-1 flex min-w-0 flex-col ${own ? pageOwnWordsRule : ""}`}
      data-node-answer=""
    >
      <p
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 text-xs leading-5 ${pageQuietText}`}
      >
        <span {...pageChrome}>{CONTROL_LABELS.answer}</span>
        <span className="inline-flex items-center gap-1" data-answer-author="">
          <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
          <span className={own ? `font-semibold ${pageInkText}` : ""} {...authorText}>
            {answerer}
          </span>
        </span>
      </p>
      {node.options !== undefined || answer.selected.length === 0 ? null : (
        <AnswerChoices
          answer={answer}
          source={node.source}
          tabStops={tabStops}
          askId={eligible ? source : undefined}
        />
      )}
      {answer.text === "" ? (
        source === undefined ? null : (
          <ConversationAnswerWords eligible={eligible} id={source}>
            {null}
          </ConversationAnswerWords>
        )
      ) : (
        <div
          className={`text-[15px] leading-6 ${own ? pageInkText : pageWordsText}`}
          data-answer-text=""
          {...authorText}
        >
          {source === undefined ? (
            words
          ) : (
            <ConversationAnswerWords answerAt={answer.at} eligible={eligible} id={source}>
              {words}
            </ConversationAnswerWords>
          )}
        </div>
      )}
    </div>
  );
}

function AnswerChoices({
  answer,
  source,
  tabStops,
  askId,
}: {
  answer: NodeAnswer;
  source: TreeNode["source"];
  tabStops: boolean;
  askId: string | undefined;
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  useOutOfTabOrder(list, !tabStops);
  return (
    <ul className={`flex min-w-0 flex-col text-sm leading-[21px] ${pageInkText}`} ref={list}>
      {answer.selected.map((option, index) => {
        const label = (
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={option}
            source={source}
            surface="answers-chosen-options"
            tree={answer.selectedTrees?.[index]}
            variant="inline"
            wholeText
          />
        );
        return (
          <li
            className="break-words font-semibold"
            data-answer-choice=""
            key={option}
            {...authorText}
          >
            {askId === undefined ? (
              label
            ) : (
              <ConversationChoiceWords at={answer.at} id={askId} choice={index}>
                {label}
              </ConversationChoiceWords>
            )}
          </li>
        );
      })}
    </ul>
  );
}

export function NodeEdges({
  node,
  tabStops = false,
}: {
  node: TreeNode;
  tabStops?: boolean;
}): ReactNode {
  const issue = node.source?.issue;
  return (
    <>
      {node.alsoUnder.map((chip) => (
        <NodeReference
          chip={chip}
          issue={issue}
          key={`also:${chip.ref}`}
          label={CONTROL_LABELS.also_under}
          tabStops={tabStops}
        />
      ))}
      {node.chips.map((chip) => (
        <NodeReference
          chip={chip}
          issue={issue}
          key={chip.ref}
          label={chip.label}
          tabStops={tabStops}
        />
      ))}
      {node.gaps.map((gap) => (
        <span data-gap="" data-gap-kind={gap} key={gap} {...pageChrome}>
          {GAP_WORDS[gap]}
        </span>
      ))}
    </>
  );
}

function NodeReference({
  chip,
  issue,
  label,
  tabStops,
}: {
  chip: NodeChip;
  issue: string | undefined;
  label?: string;
  tabStops: boolean;
}): ReactNode {
  const ambiguous = chip.ambiguous === true;
  const gone = chip.gone && !ambiguous;
  const target = parseNodeReference(chip.ref);
  const { cited, lines } = useKnownReferences();
  const blockLine = !ambiguous && !gone && namesBlockByLine(target, chip.reading);
  const line = blockLine ? lines.get(chip.ref) : undefined;
  const { author } = useAgentText(chip, cited.get(chip.ref), ambiguous, gone, blockLine);
  const actors = { author, label: author };
  const deleted = postDeletion({ deleted_at: chip.deletedAt, deleted_by: chip.deletedBy });
  const citation =
    ambiguous ||
    gone ||
    blockLine ||
    chip.reading === undefined ||
    target === undefined ||
    !citesPost(target)
      ? undefined
      : citedPostName(target, cited.get(chip.ref), actors);
  const anyDocument = ambiguous ? undefined : documentWord(target, issue);
  const deletedDocument =
    anyDocument !== undefined &&
    citation === undefined &&
    !gone &&
    deleted !== null &&
    chip.reading !== undefined;
  const word =
    anyDocument === undefined || deletedDocument
      ? undefined
      : (chip.reading?.chipWord ?? anyDocument);
  const deletedLine =
    deleted === null || (citation === undefined && !deletedDocument)
      ? undefined
      : chipWords(deletedLineText(deleted, actors));
  const address = useMemo(() => titleReading(chip.ref), [chip.ref]);
  const { reads, text } = usePlainHeadline(
    ambiguous ||
      gone ||
      word !== undefined ||
      blockLine ||
      citation !== undefined ||
      deletedLine !== undefined
      ? undefined
      : address,
    undefined,
    { issue, surface: "node-row-chip", taskComments: WHOLE_TEXT }
  );
  const named = text !== undefined && text.named.length > 0;
  const name =
    citation !== undefined
      ? chipWords(citation)
      : deletedLine !== undefined
        ? deletedLine
        : line !== undefined
          ? chipName(target, line)
          : text !== undefined && named
            ? chipName(target, text.text)
            : "";
  const words = ambiguous ? chip.ref : (word ?? name);
  if (!gone && words === "") return reads;
  const href = chip.gone || target === undefined ? undefined : referenceHref(target);
  const opening =
    deleted === null
      ? ""
      : deleted.by === null
        ? CONTROL_LABELS.post_deleted
        : CONTROL_LABELS.post_deleted_by;
  const mark =
    chip.editedAt === undefined || name === "" ? null : (
      <EditedMark at={chip.editedAt} marks={pageChrome} />
    );
  const shown =
    ambiguous || word !== undefined ? (
      words
    ) : deletedLine !== undefined && citation === undefined ? (
      <span className="italic" data-post-deleted="" {...pageChrome}>
        {opening}
        {deletedLine === opening ? null : (
          <span {...authorText}>{deletedLine.slice(opening.length)}</span>
        )}
      </span>
    ) : deletedLine !== undefined ? (
      <span className="italic whitespace-normal" data-post-deleted="" {...pageChrome}>
        <span className="whitespace-nowrap" {...authorText}>{`${name} ·`}</span>{" "}
        <span className="whitespace-nowrap">
          {opening}
          {deletedLine === opening ? null : (
            <span {...authorText}>{deletedLine.slice(opening.length)}</span>
          )}
        </span>
      </span>
    ) : (
      <>
        {name}
        {mark}
      </>
    );
  const marks = word === undefined ? authorText : pageChrome;
  return (
    <span className="min-w-0 [overflow-wrap:anywhere]" data-node-chip="">
      {reads}
      {label === undefined ? null : <span {...pageChrome}>{label} </span>}
      {}
      {chip.stale === true ? <span {...pageChrome}>{CONTROL_LABELS.target_stale}: </span> : null}
      {gone ? (
        <span {...pageChrome}>{CONTROL_LABELS.target_gone}</span>
      ) : href === undefined ? (
        <span className={ambiguous ? undefined : "whitespace-nowrap"} data-chip-name="" {...marks}>
          {shown}
        </span>
      ) : (
        <Link
          className={`dispatch-inline-link font-medium whitespace-nowrap underline decoration-page-bullet underline-offset-[3px] ${pageMutedText}`}
          data-chip-name=""
          tabIndex={tabStops ? undefined : -1}
          to={href}
          {...marks}
        >
          {shown}
        </Link>
      )}
    </span>
  );
}

function NodeBody({
  author,
  document,
  isClosed,
  node,
  onPin,
  pinned,
  tabStops,
}: {
  author: { readonly kind: AuthorKind; readonly name: string };
  document?: Artifact;
  isClosed: boolean;
  node: TreeNode;
  onPin: () => void;
  pinned: boolean;
  tabStops: boolean;
}): ReactNode {
  return (
    <div
      className="mt-1 flex min-w-0 flex-col gap-1 text-sm"
      data-node-body=""
      data-pinned={pinned ? "" : undefined}
    >
      <BodyAuthor author={author} />
      <NodeFacts facts={node.facts} tabStops={tabStops} />
      {node.gaps.map((gap) => (
        <p className={`text-xs ${pageQuietText}`} key={gap} {...pageChrome}>
          {GAP_LINES[gap]}
        </p>
      ))}
      {node.counts === undefined ? null : (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          <span>{CONTROL_LABELS.serving_checks}: </span>
          <span {...authorText}>{node.counts.checks}</span>
          <span>, {CONTROL_LABELS.serving_plan_tasks}: </span>
          <span {...authorText}>{node.counts.planTasks}</span>
        </p>
      )}
      {node.type === "decision" && node.waiting ? (
        <DecisionActions
          document={document}
          isClosed={isClosed}
          nodeReference={node.reference}
          tabStops={tabStops}
        />
      ) : null}
      <KeepOpen onPin={onPin} pinned={pinned} tabStops={tabStops} />
    </div>
  );
}

export function BodyAuthor({
  author,
}: {
  author: { readonly kind: AuthorKind; readonly name: string };
}): ReactNode {
  if (author.kind === "unknown") {
    return (
      <p
        className={`flex min-w-0 items-center gap-1 text-xs leading-5 ${pageQuietText}`}
        data-author-kind={author.kind}
        data-node-author=""
      >
        <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.unknown} />
        <span {...pageChrome}>{author.name}</span>
      </p>
    );
  }
  if (author.kind !== "agent" || agentRoleWord(author.name) === author.name) return null;
  return (
    <p
      className={`flex min-w-0 items-center gap-1 text-xs leading-5 ${pageQuietText}`}
      data-node-author-title=""
    >
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.agent} />
      <span className="min-w-0 break-words" {...authorText}>
        {author.name}
      </span>
    </p>
  );
}

export function KeepOpen({
  onPin,
  pinned,
  tabStops,
}: {
  onPin: () => void;
  pinned: boolean;
  tabStops: boolean;
}): ReactNode {
  return (
    <p>
      <button
        className={`dispatch-inline-link text-xs leading-6 font-medium ${pageQuietText}`}
        onClick={onPin}
        onMouseDown={(event) => event.preventDefault()}
        tabIndex={tabStops ? undefined : -1}
        type="button"
        {...pageChrome}
      >
        {pinned ? CONTROL_LABELS.let_close : CONTROL_LABELS.keep_open}
      </button>
    </p>
  );
}

export function MoreWords({
  className,
  hidden,
  onToggle,
  opened,
  tabStops,
}: {
  className?: string;
  hidden: number;
  onToggle: () => void;
  opened: boolean;
  tabStops: boolean;
}): ReactNode {
  return (
    <button
      className={`dispatch-inline-link text-xs leading-[22px] font-medium underline decoration-page-hair underline-offset-[3px] ${pageQuietText}${className === undefined ? "" : ` ${className}`}`}
      data-node-more=""
      onClick={onToggle}
      onMouseDown={(event) => event.preventDefault()}
      tabIndex={tabStops ? undefined : -1}
      type="button"
      {...pageChrome}
    >
      {opened ? (
        CONTROL_LABELS.read_less
      ) : (
        <>
          {CONTROL_LABELS.read_more} · <span {...authorText}>{hidden.toLocaleString()}</span>{" "}
          {CONTROL_LABELS.read_more_words}
        </>
      )}
    </button>
  );
}

export function useClamp(
  words: RefObject<HTMLElement | null>,
  cuttable: boolean,
  drawnFrom?: unknown
): Clamp | undefined {
  const [clamp, setClamp] = useState<Clamp | undefined>(undefined);
  useLayoutEffect(() => {
    const element = words.current;
    if (!cuttable || element === null) {
      setClamp(undefined);
      return;
    }
    return watchClamp(element, (next) => setClamp((held) => (sameClamp(held, next) ? held : next)));
  }, [cuttable, words]);
  const drawn = useRef(drawnFrom);
  useLayoutEffect(() => {
    const same = replaceEqualDeep(drawn.current, drawnFrom) === drawn.current;
    drawn.current = drawnFrom;
    const element = words.current;
    if (!same && cuttable && element !== null) clampRedrawn(element);
  }, [cuttable, drawnFrom, words]);
  return cuttable ? clamp : undefined;
}
