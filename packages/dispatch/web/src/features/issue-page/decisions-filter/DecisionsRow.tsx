import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import type { Artifact } from "../../../api/types";
import { pageFocusedRow, pageStateText, pageWordsText } from "../../../theme/classes";
import { pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { cardPaths, fromEntry, textBelowHeading } from "../../decision-card/adapters";
import { DecisionCard } from "../../decision-card/DecisionCard";
import { AskCard } from "../../inbox/AskCard";
import { useAgentText } from "../../refs/AgentName";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import { DecisionActions, rowActionSelector } from "../DecisionActions";
import type { ParentLine } from "../issue-tree";
import { NodeGlyph } from "../NodeGlyph";
import { KeepOpen, NodeMarks, RowActs, useRowOnScreen } from "../NodeRow";
import { DeletedLine, lineOrKindWord, NodeParentLine, useNodeLine } from "../node-line";
import { shortDay } from "../node-time";
import { neutralKindMark, resolveNodeMarks } from "../outline/node-marks";
import { type ThreadMark, ThreadReadMark } from "../outline-thread-read";
import { useOutlineWriter } from "../outline-writer";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, DECISIONS_WORDS, isReader, NODE_TYPE_NAMES } from "../page-words";
import { RowText } from "../RowText";
import { decisionQuestion, entryIsWaiting } from "./decisions-items";
import type { DecisionsEntry, NamedEntry } from "./decisions-parts";
import { entryStanding } from "./entry-standing";

/** Questions retain their complete shared card; agents use the neutral shared DecisionCard;
 * a person's decision block is a whole text row. Review and row acts stay outside each card.
 * A Change's words belong only to its anchored margin thread, never to a copied row here. */
export function DecisionsRow({
  body,
  document,
  entry,
  focused,
  isClosed,
  issueKey,
  level,
  onFocus,
  onPin,
  onReviewed,
  pinned,
  reader,
  report,
  review,
  statementNames,
  tabStop,
  threadRead,
}: {
  body: boolean;
  document?: Artifact;
  entry: DecisionsEntry | NamedEntry;
  focused: boolean;
  isClosed: boolean;
  issueKey: string;
  level: number;
  onFocus: () => void;
  onPin: () => void;
  onReviewed: () => void;
  pinned: boolean;
  reader: string | undefined;
  report?: string;
  review: boolean;
  statementNames: ReadonlyMap<string, string>;
  tabStop: boolean;
  threadRead?: ThreadMark;
}): ReactNode {
  const node = entry.node;
  const agentText = useAgentText(entry);
  const standing = entryStanding(entry, agentText.author);
  const row = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(row, focused);
  const writer = useOutlineWriter();
  const life =
    entry.life ?? (entry.kind === "decision" ? entry.decision?.state : undefined) ?? "live";
  const inactive = life === "overtaken" || life === "gone";
  const marks = resolveNodeMarks(life, entry.visibility ?? "project");
  const waiting = !inactive && entry.kind !== "named" && entryIsWaiting(entry);
  const record = entry.kind === "decision" ? entry.decision : undefined;
  const card = record === undefined ? undefined : fromEntry(record);
  const personal = card?.kind === "person";
  const author = card?.decided_by ?? node.author;
  const kind = neutralKindMark(
    entry.kind === "ask" ? "ask" : entry.kind === "decision" ? "decision" : "block"
  );
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  const reviewable = review && waiting && !personal;
  const readings =
    entry.kind !== "decision" || personal
      ? []
      : (entry.readings ?? node.children.filter((child) => child.type === "reading"));
  const text = (
    <RowText focused={focused} markdown={node.text} source={node.source} tree={node.tree} />
  );
  let words: ReactNode;
  if (entry.kind === "ask") {
    const ask = decisionQuestion(entry);
    words = <AskCard ask={ask} variant="compact" />;
  } else if (card !== undefined && !personal) {
    const decision = {
      ...card,
      waiting_review: reviewable,
      ...(entry.kind === "decision" && entry.change !== undefined
        ? { change: { author: entry.change.by } }
        : {}),
      links: card.links.map((link) => ({
        ...link,
        text:
          entry.shapes.find((shape) => shape.node.reference === link.ref)?.node.text ?? link.text,
      })),
    };
    words = (
      <DecisionCard
        authorLine
        decision={decision}
        issueKey={issueKey}
        kindMark={{ word: kind.word, shape: <NodeGlyph token={kind.glyph} /> }}
        heading={{
          words: card.heading,
          node: <RowText markdown={card.heading} source={node.source} />,
        }}
        marks={{ authorText, pageChrome }}
        palette="page"
        paths={cardPaths(issueKey, document)}
        renderText={(value) => {
          const below = textBelowHeading(value, card.heading);
          return (
            <RowText
              focused={focused}
              markdown={below.markdown}
              source={node.source}
              tree={below.tree}
            />
          );
        }}
      />
    );
  } else {
    words =
      deleted === null ? (
        text
      ) : (
        <p {...authorText}>
          <DeletedLine deleted={deleted} />
        </p>
      );
  }
  return (
    <div
      aria-level={level}
      className={`@container/decision-entry relative mb-4 min-w-0 outline-none [overflow-wrap:anywhere] ${focused ? pageFocusedRow : ""}`}
      data-node-context={entry.kind === "named" ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={inactive ? life : standing?.token}
      data-node-type={node.type}
      data-node-visibility={entry.visibility ?? "project"}
      data-waiting={waiting ? "true" : undefined}
      onFocus={onFocus}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <div
        className="flex min-w-0 flex-col items-start gap-3 @min-[900px]/decision-entry:flex-row"
        data-node-card=""
      >
        <div className="min-w-0 flex-1" data-node-content="">
          <div className={`min-w-0 text-[15px] leading-6 ${pageWordsText}`} data-node-words="">
            {words}
          </div>
          <div
            className={`mt-1 flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs leading-5 ${pageMutedText}`}
            data-node-margin=""
          >
            {card !== undefined && !personal ? null : (
              <span
                className={`inline-flex items-center gap-1 ${kind.className}`}
                data-node-kind=""
                {...pageChrome}
              >
                <NodeGlyph token={kind.glyph} />
                {kind.word}
              </span>
            )}
            <span data-node-author="" {...authorText}>
              {agentText.author(author)}
            </span>
            {node.at === undefined ? null : (
              <span data-node-time="" {...authorText}>
                {shortDay(node.at)}
              </span>
            )}
          </div>
          {entry.parent === undefined ? null : <EntryParentLine parent={entry.parent} />}
          {entry.shapes.length === 0 ? null : (
            <p
              className={`flex min-w-0 flex-wrap gap-x-2 text-xs leading-5 ${pageQuietText}`}
              data-decision-informs=""
            >
              <span {...pageChrome}>{DECISIONS_WORDS.informs}</span>
              {entry.shapes.map((shape) => (
                <span data-decision-statement={shape.id} data-to={shape.id} key={shape.id}>
                  {shape.stale ? (
                    <span {...pageChrome}>{CONTROL_LABELS.target_stale}: </span>
                  ) : null}
                  {shape.path === undefined ? (
                    <span {...authorText}>{statementNames.get(shape.id) ?? shape.node.text}</span>
                  ) : (
                    <Link tabIndex={-1} to={shape.path} {...authorText}>
                      {statementNames.get(shape.id) ?? shape.node.text}
                    </Link>
                  )}
                </span>
              ))}
            </p>
          )}
          <div
            className={`flex min-h-5 flex-wrap gap-2 text-xs leading-5 ${waiting ? pageStateText.decision : pageQuietText}`}
            data-node-status=""
          >
            {marks.length === 0 ? null : (
              <span data-node-state={life}>
                <NodeMarks marks={marks} place="state-line" />
              </span>
            )}
            {inactive || standing === undefined ? null : (
              <span data-node-state={standing.token} {...pageChrome}>
                {standing.words}
              </span>
            )}
          </div>
          {readings.map((reading) => (
            <div
              aria-level={level + 1}
              className="mt-4 min-w-0 pl-4"
              data-decision-reading=""
              data-node-id={reading.id}
              data-node-row=""
              data-node-type="reading"
              key={reading.id}
              role="treeitem"
              tabIndex={-1}
            >
              <div data-node-words="">
                <RowText
                  focused={focused}
                  markdown={reading.text}
                  source={reading.source}
                  tree={reading.tree}
                />
              </div>
              <p className={`flex flex-wrap gap-2 text-xs ${pageMutedText}`}>
                <span className="inline-flex items-center gap-1" {...pageChrome}>
                  <NodeGlyph token="reading" />
                  {NODE_TYPE_NAMES.reading}
                </span>
                <span data-node-author="" {...authorText}>
                  {agentText.author(reading.author)}
                </span>
                {reading.at === undefined ? null : (
                  <span {...authorText}>{shortDay(reading.at)}</span>
                )}
              </p>
            </div>
          ))}
          {body ? <KeepOpen onPin={onPin} pinned={pinned} tabStops={false} /> : null}
          {report === undefined ? null : (
            <p
              className={`text-xs ${pageMutedText}`}
              data-row-report=""
              role="status"
              {...pageChrome}
            >
              {report}
            </p>
          )}
        </div>
        <div
          className="flex min-w-0 max-w-full flex-wrap items-start gap-2 @min-[900px]/decision-entry:shrink-0 @min-[900px]/decision-entry:flex-col"
          data-entry-actions=""
          onClickCapture={(event) => {
            if (
              event.target instanceof Element &&
              event.target.closest(rowActionSelector("keep")) !== null
            )
              onReviewed();
          }}
          onSubmitCapture={onReviewed}
        >
          {reviewable ? (
            <DecisionActions
              decision={record}
              document={document}
              isClosed={isClosed}
              issueKey={issueKey}
              nodeReference={node.reference}
            />
          ) : null}
          {focused && writer !== undefined ? (
            <RowActs node={node} ownAnswer={isReader(node.answer?.by, reader)} writer={writer} />
          ) : null}
          {entry.path === undefined ? null : (
            <Link
              className={`text-xs underline ${pageMutedText}`}
              data-entry-link=""
              tabIndex={-1}
              to={entry.path}
              {...pageChrome}
            >
              {DECISIONS_WORDS.in_conversation} <span aria-hidden="true">›</span>
            </Link>
          )}
        </div>
        {threadRead === undefined ? null : <ThreadReadMark mark={threadRead} />}
      </div>
    </div>
  );
}

/** A filter keeps its recorded parent as context, including that parent's edit/deletion marks. */
function EntryParentLine({ parent }: { parent: ParentLine }): ReactNode {
  const { line, reads } = useNodeLine(parent, { surface: "node-row-parent-line" });
  const words = lineOrKindWord(line, parent.type);
  if (words !== "" && words !== NODE_TYPE_NAMES[parent.type])
    return <NodeParentLine line={parent} tabStops={false} />;
  return (
    <p
      className={`flex min-w-0 items-baseline gap-1 text-xs leading-5 ${pageQuietText}`}
      data-node-parent-line=""
      data-parent-id={parent.id}
      data-parent-type={parent.type}
    >
      <span className="shrink-0" {...pageChrome}>
        {NODE_TYPE_NAMES[parent.type]}
        <EditedMark at={parent.editedAt} />
      </span>
      {reads}
    </p>
  );
}
