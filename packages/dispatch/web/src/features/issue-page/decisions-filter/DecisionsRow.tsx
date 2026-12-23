import { type ReactNode, useRef, useState } from "react";
import { Link } from "react-router-dom";

import type { Actor, Artifact } from "../../../api/types";
import {
  pageFocusedRow,
  pageKindBullet,
  pageKindTag,
  pageOwnWordsRule,
  pageWordsText,
} from "../../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import { DecisionActions, rowActionSelector } from "../DecisionActions";
import type { ParentLine } from "../issue-tree";
import { NodeGlyph } from "../NodeGlyph";
import {
  AskAnswer,
  BodyAuthor,
  KeepOpen,
  MoreWords,
  NODE_ROW_LAYOUT,
  NodeOptions,
  RowActs,
  RowMargin,
  type Tone,
  useClamp,
  useRowOnScreen,
} from "../NodeRow";
import { DeletedLine, lineOrKindWord, NodeParentLine, useNodeLine } from "../node-line";
import { shortDay } from "../node-time";
import { type ThreadMark, ThreadReadMark } from "../outline-thread-read";
import { useOutlineWriter } from "../outline-writer";
import { authorText, pageChrome } from "../page-structure";
import {
  type AuthorKind,
  authorKind,
  CONTROL_LABELS,
  DECISIONS_WORDS,
  GLYPH_TOKENS,
  isReader,
  NODE_TYPE_NAMES,
} from "../page-words";
import { RowText } from "../RowText";
import type { AskDeclined, DecisionChange, DecisionsEntry, NamedEntry } from "./decisions-parts";
import { entryStanding } from "./entry-standing";

interface RowPerson {
  readonly kind: AuthorKind;
  readonly name: string;
  readonly reader: boolean;
}

export function DecisionsRow({
  body,
  document,
  entry,
  focused,
  isClosed,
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
  const person = (actor: Actor | undefined): RowPerson => ({
    kind: authorKind(actor),
    name: agentText.author(actor),
    reader: isReader(actor, reader),
  });
  const author = person(node.author);
  const ownAnswer = isReader(node.answer?.by, reader);
  const standing = entryStanding(entry, agentText.author);
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const writer = useOutlineWriter();
  const press = useRowOnScreen(row, focused);
  const cuttable =
    entry.kind === "ask"
      ? standing?.token === "answered" && !node.waiting
      : entry.kind === "decision"
        ? !review
        : false;
  const clamp = useClamp(words, cuttable);
  const [opened, setOpened] = useState(false);
  const clamped = clamp !== undefined && !opened && !body;
  const tone = toneOf(entry);
  const statements = entry.shapes.flatMap((shape) => {
    const name = statementNames.get(shape.id) ?? "";
    return name === "" ? [] : [{ name, shape }];
  });
  return (
    <div
      aria-level={level}
      className="relative my-0.5 min-w-0 outline-none"
      data-node-context={entry.kind === "named" ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-state={standing?.token}
      data-node-type={node.type}
      onFocus={onFocus}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <div className={`${NODE_ROW_LAYOUT.box} ${focused ? pageFocusedRow : ""}`} data-node-card="">
        <span className={NODE_ROW_LAYOUT.bullet} data-node-bullet="">
          <i
            aria-hidden="true"
            className={`block size-[7px] rounded-full ${pageKindBullet[tone]}`}
          />
        </span>
        <div className={NODE_ROW_LAYOUT.content} data-node-content="">
          {}
          <div
            className={`relative text-[15px] leading-6 ${
              standing?.token === "replaced" ? `line-through ${pageQuietText}` : pageWordsText
            } ${clamped ? "overflow-clip" : ""}`}
            data-node-words=""
            ref={words}
            style={clamped ? { maxHeight: clamp.height } : undefined}
          >
            {deleted === null ? (
              <RowText
                focused={focused}
                markdown={node.text}
                source={node.source}
                tree={node.tree}
              />
            ) : (
              <p className="break-words" {...authorText}>
                <DeletedLine deleted={deleted} />
              </p>
            )}
            {clamped && !clamp.pictures ? (
              <span
                aria-hidden="true"
                className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-[linear-gradient(transparent,var(--color-page-paper))]"
              />
            ) : null}
          </div>
          {}
          {clamp === undefined || body ? null : (
            <MoreWords
              hidden={clamp.hidden}
              onToggle={() => setOpened((held) => !held)}
              opened={opened}
              tabStops={false}
            />
          )}
          {node.options === undefined ? null : (
            <NodeOptions body={body} node={node} writer={writer} />
          )}
          {node.answer === undefined ? null : (
            <AskAnswer
              answerer={agentText.author(node.answer.by)}
              focused={focused}
              node={node}
              own={ownAnswer}
            />
          )}
          {entry.kind !== "ask" || entry.declined === undefined ? null : (
            <Declined by={person(entry.declined.by)} declined={entry.declined} focused={focused} />
          )}
          {entry.kind !== "decision" || entry.change === undefined ? null : (
            <Changed by={person(entry.change.by)} change={entry.change} focused={focused} />
          )}
          {entry.parent === undefined ? null : <EntryParentLine parent={entry.parent} />}
          {statements.length === 0 ? null : (
            <p
              className={`flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs leading-5 ${pageQuietText}`}
              data-decision-informs=""
            >
              <span className="shrink-0" {...pageChrome}>
                {DECISIONS_WORDS.informs}
              </span>
              {statements.map(({ name, shape }) => (
                <span
                  className="min-w-0 break-words"
                  data-decision-statement={shape.id}
                  key={shape.id}
                >
                  {}
                  {shape.stale ? (
                    <span {...pageChrome}>{CONTROL_LABELS.target_stale}: </span>
                  ) : null}
                  {shape.path === undefined ? (
                    <span {...authorText}>{name}</span>
                  ) : (
                    <Link
                      className={`dispatch-inline-link font-semibold hover:underline ${pageKindTag.statement}`}
                      tabIndex={-1}
                      to={shape.path}
                      {...authorText}
                    >
                      {name}
                    </Link>
                  )}
                </span>
              ))}
            </p>
          )}
          {}
          <div
            className="mt-1 mb-0.5 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 [&>[role=alert]]:order-last [&>[role=alert]]:basis-full [&>form]:order-last [&>form]:basis-full"
            data-entry-actions=""
            onClickCapture={(event) => {
              if (event.target instanceof Element && event.target.closest(KEEP) !== null)
                onReviewed();
            }}
            onSubmitCapture={onReviewed}
          >
            {review ? (
              <DecisionActions
                document={document}
                isClosed={isClosed}
                nodeReference={node.reference}
              />
            ) : null}
            {entry.path === undefined ? null : (
              <Link
                className={`dispatch-inline-link text-xs leading-5 font-medium underline decoration-page-hair underline-offset-[3px] ${pageMutedText}`}
                data-entry-link=""
                tabIndex={-1}
                to={entry.path}
                {...pageChrome}
              >
                {DECISIONS_WORDS.in_conversation} <span aria-hidden="true">›</span>
              </Link>
            )}
          </div>
          {}
          {body ? (
            <div
              className="mt-1 flex min-w-0 flex-col gap-1 text-sm"
              data-node-body=""
              data-pinned={pinned ? "" : undefined}
            >
              <BodyAuthor author={author} />
              <KeepOpen onPin={onPin} pinned={pinned} tabStops={false} />
            </div>
          ) : null}
          {focused && writer !== undefined ? (
            <RowActs node={node} ownAnswer={ownAnswer} writer={writer} />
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
        {/* The outline's own margin (`NodeRow.tsx`), given how the entry stands as its node's
            state: the token of the one reading `entryStanding` gives the row and the panel alike.
            So a decision shows its standing with the reader, not the tree's state, and "Kept
            by" with the keeper this list holds. A decision waits on the reader where it is an
            entry of the review list, which draws its state in the decisions' violet: one rule
            decides the list, and a second decides the mark on a row. An ask waits as the
            conversation says. The node an address names stands in no state here and is drawn
            for its context: in its grey, with no reader's ink on its author, and a child issue
            by its key, as the outline's row draws one. */}
        <RowMargin
          author={author}
          context={tone === "context"}
          node={{
            ...node,
            keptBy: entry.kind === "decision" ? entry.keptBy : undefined,
            state: standing?.token,
            waiting: entry.kind === "decision" ? review : node.waiting,
          }}
          tabStops={false}
          tone={tone}
        />
        {threadRead === undefined ? null : <ThreadReadMark mark={threadRead} />}
      </div>
    </div>
  );
}

const KEEP = rowActionSelector("keep");

function toneOf(entry: DecisionsEntry | NamedEntry): Tone {
  switch (entry.kind) {
    case "ask":
      return "question";
    case "decision":
      return "decision";
    case "named":
      return "context";
  }
}

function Declined({
  by,
  declined,
  focused,
}: {
  by: RowPerson;
  declined: AskDeclined;
  focused: boolean;
}): ReactNode {
  const { note } = declined;
  const own = by.reader && note !== undefined;
  return (
    <div
      className={`mt-1 flex min-w-0 flex-col ${own ? pageOwnWordsRule : ""}`}
      data-ask-declined=""
    >
      <p
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 text-xs leading-5 ${pageQuietText}`}
      >
        <span className="inline-flex items-center gap-1" data-declined-by="">
          <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[by.kind]} />
          <span className={by.reader ? `font-semibold ${pageInkText}` : ""} {...authorText}>
            {by.name}
          </span>
        </span>
        {/* A space between the two, so the line reads as one sentence to a reader who hears it
            or copies it: the gap the line draws is no character. */}{" "}
        <span {...pageChrome}>{DECISIONS_WORDS.declined}</span>
      </p>
      {note === undefined ? null : (
        <div
          className={`text-[15px] leading-6 ${own ? pageInkText : pageWordsText}`}
          data-declined-note=""
          {...authorText}
        >
          <RowText
            focused={focused}
            markdown={note}
            source={declined.source}
            tree={declined.tree}
          />
        </div>
      )}
    </div>
  );
}

function EntryParentLine({ parent }: { parent: ParentLine }): ReactNode {
  const { line, reads } = useNodeLine(parent, { surface: "node-row-parent-line" });
  const words = lineOrKindWord(line, parent.type);
  if (words !== "" && words !== NODE_TYPE_NAMES[parent.type]) {
    return <NodeParentLine line={parent} tabStops={false} />;
  }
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

function Changed({
  by,
  change,
  focused,
}: {
  by: RowPerson;
  change: DecisionChange;
  focused: boolean;
}): ReactNode {
  return (
    <div
      className={`mt-1 flex min-w-0 flex-col ${by.reader ? pageOwnWordsRule : ""}`}
      data-change-id={change.id}
      data-decision-change=""
    >
      <p
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 text-xs leading-5 ${pageQuietText}`}
      >
        <Link
          className="dispatch-inline-link underline decoration-page-hair underline-offset-[3px]"
          data-change-link=""
          tabIndex={-1}
          to={change.path}
          {...pageChrome}
        >
          {DECISIONS_WORDS.change}
        </Link>
        <span className="inline-flex items-center gap-1" data-change-by="">
          <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[by.kind]} />
          <span className={by.reader ? `font-semibold ${pageInkText}` : ""} {...authorText}>
            {by.name}
          </span>
        </span>
        <span {...pageChrome}>·</span>
        <span className="whitespace-nowrap" {...authorText}>
          {shortDay(change.at)}
        </span>
      </p>
      <div
        className={`text-[15px] leading-6 ${by.reader ? pageInkText : pageWordsText}`}
        data-change-words=""
        {...authorText}
      >
        <RowText
          focused={focused}
          markdown={change.body}
          source={change.source}
          tree={change.tree}
        />
        <EditedMark at={change.editedAt} marks={pageChrome} />
      </div>
    </div>
  );
}
