import { Row, RowGrid, RowMetadata, RowState, RowWords } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { focusVisibleRing } from "@legion/design/theme/shell-classes";
import { type ReactNode, useId } from "react";
import { Link } from "react-router-dom";
import { Timestamp, TimestampFact } from "../../refs/Timestamp";
import { textSourceOf } from "../../refs/text-references";
import { useNodeLine } from "../node-line";
import { authorText, pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";
import type { ThreadRecord } from "./thread-records";
import type { RowText } from "./thread-row";

/**
 * A record's first line (R7), as the page draws a node's one line (`node-line.tsx`'s
 * `useNodeLine`, the `node-row-first-line` form): its root's first block of words, projected
 * from the reading so a reference reads as its target's name and no mark of markdown stays, cut
 * at a word with an ellipsis by the page's first-line rule, in script and never by a style.
 */
function FirstLine({
  id,
  issueKey,
  record,
}: {
  readonly id: string;
  readonly issueKey: string;
  readonly record: ThreadRecord;
}): ReactNode {
  const ask = record.kind === "ask" ? record.root : undefined;
  const post = record.kind === "ask" ? undefined : record.root;
  const { line, reads } = useNodeLine(
    {
      id: record.id,
      source: textSourceOf(record.kind, record.root.id, issueKey),
      text: ask?.question ?? post?.body ?? "",
      tree: ask?.question_tree ?? post?.body_tree,
      type: record.kind,
    },
    { surface: "node-row-first-line" }
  );
  return (
    <span
      className="type-body text-text [overflow-wrap:anywhere]"
      data-thread-first-line=""
      id={id}
      {...authorText}
    >
      {reads}
      {line ?? ""}
    </span>
  );
}

/**
 * The whole row stays one native link, including its visible full-time fact. Its name references
 * only the live summary so the additional representation does not rename the link.
 *
 * Source groups: kind and activity, people in first-write order, unread mark, first line, then
 * the full activity fact. The foundation places these as attribution, status, words and body.
 */
export function ThreadRow({
  href,
  issueKey,
  mark,
  record,
  text,
}: {
  /** The record's address, `/issues/<KEY>/threads/<id>`. */
  readonly href: string;
  /** The issue the record is on, which its first line reads a reference by. */
  readonly issueKey: string;
  /** The count of new writes (`recordMark`), or undefined for a row with no counted write. */
  readonly mark: string | undefined;
  readonly record: ThreadRecord;
  /** What the row says of its record (`threadRow`). */
  readonly text: RowText;
}): ReactNode {
  const summary = useId();
  const timeFactId = useId();
  const tooltips = useTooltips();
  return (
    <li className="border-b border-border" data-thread-row={record.id}>
      <Link
        aria-describedby={tooltips ? undefined : timeFactId}
        aria-labelledby={`${summary}-metadata ${summary}-mark ${summary}-line ${summary}-people`}
        className={`flex w-full min-w-0 rounded-control px-2 py-2 hover:bg-surface-hover ${focusVisibleRing}`}
        to={href}
      >
        <Row className="min-w-0 flex-1">
          <RowGrid>
            <RowMetadata>
              <span
                className="flex min-w-0 flex-wrap items-baseline gap-x-2 type-meta"
                id={`${summary}-metadata`}
              >
                <span className="font-semibold text-text-muted" data-thread-kind="" {...pageChrome}>
                  <KindWords text={text} />
                </span>
                <span className="text-text-muted" data-thread-activity="">
                  <Timestamp at={text.activity} describedBy={timeFactId} />
                </span>
              </span>
              <span className="flex min-w-0 flex-wrap gap-x-2 type-meta" id={`${summary}-people`}>
                {text.people.map((name) => (
                  <span
                    className="text-text-muted [overflow-wrap:anywhere]"
                    data-thread-person=""
                    key={name}
                    {...authorText}
                  >
                    {name}
                  </span>
                ))}
              </span>
            </RowMetadata>
            <RowState>
              <span id={`${summary}-mark`}>
                {mark === undefined ? null : (
                  <span
                    className="rounded-full border border-attention bg-attention-tint px-2 font-semibold text-attention tabular-nums"
                    data-thread-mark=""
                    {...authorText}
                  >
                    {mark}
                  </span>
                )}
              </span>
            </RowState>
            <RowWords>
              <FirstLine id={`${summary}-line`} issueKey={issueKey} record={record} />
            </RowWords>
            <TimestampFact at={text.activity} id={timeFactId} />
          </RowGrid>
        </Row>
      </Link>
    </li>
  );
}

/** The words of a record's kind (R7), with the agent a message targets as a value of the page
 *  (`data-author-text`) after them, as a row and an opened record name it. */
export function KindWords({ text }: { readonly text: RowText }): ReactNode {
  return text.agent === undefined ? (
    text.kind
  ) : (
    <>
      {`${THREADS_WORDS.kinds.message_to} `}
      <span {...authorText}>{text.agent}</span>
    </>
  );
}
