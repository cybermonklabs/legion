import { type ReactNode, useState } from "react";

import type { MyAnswerRow } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { PostPreview } from "../refs/PostBody";
import { postDeletion } from "../refs/post-marks";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { entryState, type DoneRecord as RecordEntries } from "./done";
import { DONE_WORDS } from "./done-words";

/** How many of the record's entries show before the fold over the earlier ones. */
const SHOWN_ENTRIES = 5;

const WORDS = DONE_WORDS.record;

/** Why the record offers no Change answer, or undefined where its current answer can change: the
 *  server changes an answer only on an answered question, and never an approval's (`POST
 *  /api/v1/asks/{id}/answer`); an ask open again takes a new answer in the card instead. */
function unchangeableReason(entry: MyAnswerRow): string | undefined {
  if (entry.ask_kind === "approval") return WORDS.unchangeable.approval;
  if (entry.ask_state === "resolved") return WORDS.unchangeable.closed;
  if (entry.ask_state !== "answered") return WORDS.unchangeable.reopened;
  return undefined;
}

/** What an answer of the reader's was, as its entry names it: answered, approved, or a request
 *  of changes. */
function answerAct(entry: MyAnswerRow): string {
  if (entry.ask_kind !== "approval") return WORDS.answered;
  return (entry.answer?.selected ?? []).includes("Request changes")
    ? WORDS.changes
    : WORDS.approved;
}

/**
 * One answer or reply of the record, in the fields today's Answered by you row drew (the panels
 * design, A4 to A12): an answer's picked options in the answer's own labels and the text written
 * with it, or a reply's first line; then who did it and when, "You answered ‹time›" and what the
 * answer is now after a "·" ("current", "replaced", "no longer current"), or "You replied ‹time›"
 * with its edited or deleted mark. A reply's line under its words is a press that shows it in the
 * card's thread (`onShowReply`); its words stand outside that press, as a record the reader
 * reads, so a link in them is a link a click follows (`ReferenceHostIs`), as it was on the
 * Answered by you row. The entry that decides the ask's answer - the current one, else the newest
 * answer - carries Change answer, or why none can change (`unchangeable`).
 */
function Entry({
  changing,
  decides,
  entries,
  entry,
  onChange,
  onShowReply,
}: {
  changing: boolean;
  decides: boolean;
  entries: RecordEntries;
  entry: MyAnswerRow;
  onChange: () => void;
  onShowReply: (replyId: string) => void;
}): ReactNode {
  const source = textSourceOf("ask", entry.ask_id, entry.owner.issue?.key);
  const state = entryState(entry, entries);
  const unchangeable = decides ? unchangeableReason(entry) : undefined;
  const changeable = decides && entry.current && unchangeable === undefined;
  const meta = `text-xs ${textMutedOnCanvas}`;
  if (entry.kind === "reply" && entry.reply !== undefined) {
    const reply = entry.reply;
    const deleted = postDeletion(reply);
    const edited = reply.edited_at !== null && reply.edited_at !== undefined;
    return (
      <li className="flex flex-col gap-1" data-answer-row={entry.ask_id} data-done-entry="reply">
        <div className={`min-w-0 text-sm ${textPrimaryOnCanvas}`}>
          <PostPreview
            deleted={deleted}
            fullTitle
            lines={1}
            markdown={reply.body}
            source={source}
            surface="answers-reply"
            tree={reply.body_tree}
          />
        </div>
        <button
          // A press that shows the reply in the card's thread is a control, so it stands at the
          // design language's control height, 28 px and 36 px below 768 px, its words centred
          // on that one line and its 44 px press square under a finger taking no room
          // (`ds-control`; the design's Part 3, 15.1): at its words' own 16 px line it stood
          // as no control of the card does.
          className={`ds-control self-start text-left leading-7 hover:underline max-md:leading-9 ${meta}`}
          data-done-show-reply=""
          onClick={() => onShowReply(reply.id)}
          type="button"
        >
          {`${WORDS.replied} `}
          <Timestamp at={entry.at} />
          {deleted !== null ? ` · ${WORDS.deleted}` : edited ? ` · ${WORDS.edited}` : null}
        </button>
      </li>
    );
  }
  const selected = entry.answer?.selected ?? [];
  const text = entry.answer?.text;
  return (
    <li className="flex flex-col gap-1" data-answer-row={entry.ask_id} data-done-entry="answer">
      {selected.length === 0 ? null : (
        <p className={`text-sm ${textPrimaryOnCanvas}`} data-done-entry-options="">
          {selected.map((label, index) => (
            <span key={label}>
              {index === 0 ? null : ", "}
              {/* Each label from its own tree, beside it at the same index, as the answers read
                  carries them (`selected_trees`). */}
              <MarkdownBody
                markdown={label}
                source={source}
                surface="answers-chosen-options"
                tree={entry.answer?.selected_trees?.[index]}
                variant="inline"
              />
            </span>
          ))}
        </p>
      )}
      {text === null || text === undefined || text === "" ? null : (
        <div className={`text-sm ${textPrimaryOnCanvas}`}>
          <MarkdownBody
            markdown={text}
            source={source}
            surface="answers-answer"
            tree={entry.answer?.text_tree}
          />
        </div>
      )}
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <p className={meta}>
          {`${answerAct(entry)} `}
          <Timestamp at={entry.at} />
          {state === undefined
            ? null
            : ` · ${state === "current" ? WORDS.current : state === "replaced" ? WORDS.replaced : WORDS.stale}`}
        </p>
        {changeable && !changing ? (
          <button
            className={`min-h-7 text-sm font-medium ${linkText} ${linkHoverText}`}
            onClick={onChange}
            type="button"
          >
            {WORDS.change}
          </button>
        ) : null}
        {unchangeable === undefined ? null : (
          <span className={meta} data-answer-unchangeable="">
            {unchangeable}
          </span>
        )}
      </div>
    </li>
  );
}

/**
 * Done's record of one ask (the panels design, 6.5): **Your answers and replies · N**, every
 * answer and reply of the reader's on the ask that the answers read holds, newest first, whatever
 * the ask's state now - today's Answered by you list narrowed to the one ask, so every field of
 * today's row stays. Past five entries, the newest five show and "Show N earlier" opens the rest.
 * The card it stands in draws neither its own Change answer nor its earlier answers' fold
 * (`AskCard`'s `record`), so none stands twice.
 */
export function DoneRecord({
  changing,
  onChange,
  onShowReply,
  record,
}: {
  /** Whether the card's change form is open, which takes Change answer's place. */
  changing: boolean;
  /** Opens the card's change form (`AskCard`'s `mode="change"`). */
  onChange: () => void;
  /** Shows one reply of the reader's in the card's thread. */
  onShowReply: (replyId: string) => void;
  record: RecordEntries;
}): ReactNode {
  const [whole, setWhole] = useState(false);
  const shown = whole ? record : record.slice(0, SHOWN_ENTRIES);
  const decider =
    record.find((entry) => entry.kind === "answer" && entry.current) ??
    record.find((entry) => entry.kind === "answer");
  return (
    <section
      aria-label={WORDS.heading}
      className={`flex flex-col gap-2 border-t pt-3 ${borderDefault}`}
      data-done-record=""
    >
      <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>
        {`${WORDS.heading} · ${record.length}`}
      </h3>
      <ol className="flex flex-col gap-3">
        {shown.map((entry) => (
          <Entry
            changing={changing}
            decides={entry === decider}
            entries={record}
            entry={entry}
            key={entry.kind === "reply" ? `reply:${entry.reply?.id}` : `answer:${entry.at}`}
            onChange={onChange}
            onShowReply={onShowReply}
          />
        ))}
      </ol>
      {shown.length === record.length ? null : (
        <button
          className={`self-start text-sm font-medium ${linkText} ${linkHoverText}`}
          onClick={() => setWhole(true)}
          type="button"
        >
          {WORDS.earlier(record.length - shown.length)}
        </button>
      )}
    </section>
  );
}
