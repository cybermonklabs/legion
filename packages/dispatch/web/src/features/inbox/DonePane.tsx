/**
 * An answered ask opened from Done (dispatch://INFRA-8121/spec, R1 and R4): the reading column's
 * frame and head, the Inbox's own ask card read from the ask itself, and the record of the
 * reader's answers and replies on it - every field the Answered by you page drew of them.
 */
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import { askThreadQuery } from "../../api/queries";
import type { MyAnswerRow } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { LabelPill, Pill } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownBody } from "../refs/MarkdownBody";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { AskCard } from "./AskCard";
import { AskOwnerLink } from "./AskOwnerLink";
import { DismissControl } from "./DismissControl";
import { DoneActLine, DoneViewContext, TokenAgent, throughTokenWords } from "./DoneControls";
import { answeredThroughApproveToken, REQUEST_CHANGES } from "./done";
import { DONE_WORDS } from "./done-words";
import { type AnsweredAsk, answeredReferenceRoute } from "./list-row";
import { PaneFrame } from "./PaneDocument";
import { PaneHead } from "./reading-view-slots";

const WORDS = DONE_WORDS.record;

/** The reading column's head for an answered ask: the issue or document it belongs to, **Open
 *  page** - the ask's own page, which `o` follows - **Copy ref**, Move to Inbox while its thread
 *  is dismissed, and the row's own act line, Agree and Change answer. On a phone the head stands
 *  in the reading view's More (`PaneHead`). */
function AnsweredPaneHead({ answered }: { answered: AnsweredAsk }): ReactNode {
  const [newest] = answered.entries;
  const reference = answeredReferenceRoute(answered);
  return (
    <PaneHead>
      <AskOwnerLink askId={answered.id} className="min-w-0" owner={newest.owner} />
      <WorkspaceLink
        className={`text-sm ${linkText} ${linkHoverText}`}
        data-inbox-owner=""
        to={newest.ref}
      >
        Open page
      </WorkspaceLink>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
      {answered.thread === undefined ? null : <DismissControl shown thread={answered.thread} />}
      <DoneActLine answered={answered} className="" />
    </PaneHead>
  );
}

/**
 * The ask's own card, as the Inbox draws an ask (`AskCard`), read from the ask itself
 * (`askThreadQuery`, the key the card's own thread read shares). Change answer opens it in its
 * change form, seeded with the current answer (`mode="change"`), a fresh form for each press,
 * which takes the focus once unless the reader has moved it elsewhere meanwhile; the Answered by
 * you page opened the same form under its row. A save closes the form, and the answers read puts
 * the new answer first.
 */
function DoneAskCard({ answered }: { answered: AnsweredAsk }): ReactNode {
  const view = useContext(DoneViewContext);
  const thread = useQuery(askThreadQuery(answered.id));
  const changing = view?.changing?.askId === answered.id ? view.changing : undefined;
  if (thread.isPending) return <LoadingSkeleton label={WORDS.loadingAsk} />;
  if (thread.isError) {
    return (
      <p className={`text-sm ${dangerText}`}>
        {WORDS.askFailed} {thread.error.message}
      </p>
    );
  }
  const owner = answered.entries[0].owner.document;
  return (
    <div data-answer-card={answered.id}>
      <AskCard
        ask={thread.data.ask}
        initialThread={thread.data}
        key={`${answered.id}:${changing?.press ?? 0}`}
        mode={changing === undefined ? "answer" : "change"}
        owner={owner === undefined ? undefined : { project: owner.project, slug: owner.slug }}
        takeInitialChangeFocus={changing?.takeFocus}
        variant="full"
      />
    </div>
  );
}

/** What an answer of the record is now: the ask's current one, or replaced since. An answer of
 *  an ask open again or closed is neither: the row's reason says what became of it. */
function answerState(entry: MyAnswerRow): string | undefined {
  if (entry.current) return WORDS.current;
  if (entry.ask_state === "answered") return DONE_WORDS.unchangeable.changed;
  return undefined;
}

/** Who made an answer of the record, in its line: the reader, or the agent that made it through
 *  an approve-scoped token of theirs (`TokenAgent`). */
function AnswerBy({ entry }: { entry: MyAnswerRow }): ReactNode {
  const token = entry.through_token;
  if (token !== undefined && answeredThroughApproveToken(entry)) {
    return (
      <>
        <TokenAgent token={token} /> {throughTokenWords(entry)}
      </>
    );
  }
  if (entry.ask_kind !== "approval") return WORDS.answered;
  return (entry.answer?.selected ?? []).includes(REQUEST_CHANGES) ? WORDS.changes : WORDS.approved;
}

/**
 * One answer or reply of the record, in the fields the Answered by you page's row drew: an
 * answer's picked options in the answer's own labels and the text written with it, or a reply
 * with its edited or deleted mark; then who made it and when, what the answer is now ("current",
 * or "Changed since" for one replaced since), and "Agreed" on the answer the reader's mark
 * endorses.
 */
function RecordEntry({ entry }: { entry: MyAnswerRow }): ReactNode {
  const view = useContext(DoneViewContext);
  const source = textSourceOf("ask", entry.ask_id, entry.owner.issue?.key);
  const meta = `flex flex-wrap items-center gap-x-2 gap-y-1 text-xs ${textMutedOnCanvas}`;
  if (entry.kind === "reply" && entry.reply !== undefined) {
    const reply = entry.reply;
    const deleted = postDeletion(reply);
    return (
      <li
        className={`border-t py-2 ${borderDefault}`}
        data-answer-row={entry.ask_id}
        data-done-entry="reply"
      >
        <div className={`flex items-baseline gap-1 text-sm ${textPrimaryOnCanvas}`}>
          <span className={`shrink-0 font-medium ${textMutedOnCanvas}`}>
            {DONE_WORDS.handled.replied}
            <EditedMark at={reply.edited_at} deleted={deleted} />:
          </span>{" "}
          <PostPreview
            className="min-w-0 flex-1"
            deleted={deleted}
            lines={3}
            markdown={reply.body}
            source={source}
            surface="answers-reply"
            tree={reply.body_tree}
          />
        </div>
        <div className={meta}>
          <span>
            {WORDS.replied} <Timestamp at={entry.at} />
          </span>
        </div>
      </li>
    );
  }
  const answer = entry.answer;
  const state = answerState(entry);
  const agreed = entry.event_id !== undefined && view?.marks.has(entry.event_id) === true;
  return (
    <li
      className={`border-t py-2 ${borderDefault}`}
      data-answer-row={entry.ask_id}
      data-done-entry="answer"
    >
      {answer === undefined ? null : (
        <div className={`text-sm ${textPrimaryOnCanvas}`}>
          {(answer.selected ?? []).length === 0 ? null : (
            <CappedGroup className="flex flex-wrap gap-1.5" label="options" name="options">
              {(answer.selected ?? []).map((label, index) => (
                <Pill className="max-w-full" key={label} tone="selected-label">
                  <span className="min-w-0 whitespace-normal [overflow-wrap:anywhere]">
                    <MarkdownBody
                      markdown={label}
                      source={source}
                      surface="answers-chosen-options"
                      tree={answer.selected_trees?.[index]}
                      variant="inline"
                    />
                  </span>
                </Pill>
              ))}
            </CappedGroup>
          )}
          {answer.text === null || answer.text === "" ? null : (
            <div className="mt-1">
              <MarkdownBody
                markdown={answer.text}
                source={source}
                surface="answers-answer"
                tree={answer.text_tree}
              />
            </div>
          )}
        </div>
      )}
      <div className={`mt-1 ${meta}`}>
        <span>
          <AnswerBy entry={entry} /> <Timestamp at={entry.at} />
        </span>
        {state === undefined ? null : state === WORDS.current ? (
          <span data-done-entry-state="current">{state}</span>
        ) : (
          <LabelPill>{state}</LabelPill>
        )}
        {agreed ? (
          <span data-done-entry-agreed="">
            <span aria-hidden="true" className={linkText}>
              ✓
            </span>{" "}
            {WORDS.agreed}
          </span>
        ) : null}
      </div>
    </li>
  );
}

/** **Your answers and replies**: every entry of the answers read for this ask, newest first,
 *  whatever the ask's state now. */
function DoneRecord({ answered }: { answered: AnsweredAsk }): ReactNode {
  return (
    <section aria-label={WORDS.label} className="mt-4" data-done-record={answered.id}>
      <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>
        {WORDS.label} · {answered.entries.length}
      </h3>
      <ul className="mt-1">
        {answered.entries.map((entry) => (
          <RecordEntry
            entry={entry}
            key={
              entry.kind === "reply"
                ? `reply:${entry.reply?.id}`
                : `answer:${entry.event_id ?? entry.at}`
            }
          />
        ))}
      </ul>
    </section>
  );
}

/** The reading column of an answered ask: its head, its card, and the record under it. */
export function AnsweredPane({ answered }: { answered: AnsweredAsk }): ReactNode {
  return (
    <PaneFrame head={<AnsweredPaneHead answered={answered} />} label="Selected answered ask">
      <div data-inbox-pane-body="answered">
        <DoneAskCard answered={answered} />
        <DoneRecord answered={answered} />
      </div>
    </PaneFrame>
  );
}

/** The drawer's card of an answered ask, which reads no column: the act line, then the ask's
 *  card in place, its change form opening there. */
export function AnsweredCard({ answered }: { answered: AnsweredAsk }): ReactNode {
  return (
    <div className="flex flex-col gap-2" data-inbox-pane-body="answered">
      <DoneActLine answered={answered} className="" />
      <DoneAskCard answered={answered} />
    </div>
  );
}
