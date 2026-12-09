import { actorActText } from "@legion/contracts/actor-label";
import { Fragment, type ReactNode, useCallback, useId, useState } from "react";
import { Link } from "react-router-dom";

import type {
  Ask,
  AskAnswerWithTrees,
  AskEditWithTrees,
  AskResolution,
  AskWithTrees,
} from "../../api/types";
import { dsGhostControlStart } from "../../components/design-controls";
import { inlineWarningText, pageStateText, textPrimaryOnSurface } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  pageInkText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { approvalAnswer } from "../inbox/ask-approval-answer";
import { askResolutionReason } from "../refs/actor";
import type { PictureRuns } from "../refs/DispatchPicture";
import { issueArtifactItemPath } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskBlockLink } from "./AskBlockLink";
import { AskOptionList } from "./AskOptionList";
import { AskAgent, AskResolutionActor } from "./ask-agent";
import { ASK_CARD_WORDS, ASK_LINK_WORDS, ASK_RECORD_WORDS } from "./ask-body-words";
import {
  type AskPalette,
  type AskTextRenderer,
  markdownText,
  ownWords,
  type TextMarks,
} from "./ask-text";

/**
 * The colours of the settled record, and of an ask's earlier wordings and answers, by the
 * palette the ask body's host hands (`AskPalette`), as `issue-page/DecisionActions.tsx` keeps
 * its own: `main`'s are the classes every surface of today's pages draws, and the new issue
 * page's take the role `main`'s colour has. The record draws no panel of its own in any state -
 * no green fill on an answered ask, no card around a closed one - so a settled ask reads as one
 * body on the card's own ground, in the words' own colours: the question and the answer the
 * ink, a link the link colour, what qualifies them - who asked, when, who answered - the quiet
 * grey, and a quote whose words changed the page's waiting orange, as the open body's warning
 * is (CR-2 and CR-3 of
 * dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be; c-fixes row 22). Each
 * pair is one `theme/classes.ts` registers for the page.
 */
const TONES = {
  main: {
    ink: textPrimaryOnSurface,
    link: `${linkText} ${linkHoverText}`,
    quiet: textMutedOnSurface,
    warning: inlineWarningText,
  },
  page: {
    ink: pageInkText,
    link: pageInkText,
    quiet: pageQuietText,
    warning: pageStateText.waiting,
  },
} as const;

/** The question of a settled ask, drawn exactly as an open one's is (`AskBody`'s `rest`): the
 *  body size and weight in the ink, at the card's content edge, so a question reads the same
 *  before and after it is settled (CR-2). */
const RECORD_QUESTION = "min-w-0 text-sm leading-5";

/** An ask's earlier wordings, under the ask: the card draws it for an open ask, and the record
 *  for a settled one, which names the agent that reworded each as the ask body does
 *  (`agentNames`, `ask-agent.tsx`), draws each wording through the same renderer
 *  (`renderText`) and in the same palette (`palette`). */
export function AskEditHistory({
  agentNames = "live",
  ask,
  edits,
  palette = "main",
  renderText,
}: {
  agentNames?: AgentNames;
  ask: Ask;
  edits: AskEditWithTrees[];
  palette?: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  if (ask.edited_at === null) {
    return null;
  }
  const tones = TONES[palette];
  return (
    <div className={`mt-2 text-xs ${tones.quiet}`}>
      <p>
        {`${ASK_RECORD_WORDS.edited} `}
        <Timestamp at={ask.edited_at} />
      </p>
      {edits.length === 0 ? null : (
        <details className="mt-1">
          <summary className={`cursor-pointer font-medium ${tones.link}`}>
            {edits.length === 1
              ? ASK_RECORD_WORDS.previous_version
              : `${ASK_RECORD_WORDS.previous_versions.before} ${edits.length} ${ASK_RECORD_WORDS.previous_versions.after}`}
          </summary>
          <div className="mt-2 space-y-3">
            {edits.map((edit) => (
              <div key={edit.at}>
                <div className={`font-medium ${tones.ink}`}>
                  {renderText({
                    markdown: edit.previous.question,
                    source: textSourceOf("ask", ask.id, ask.issue_key),
                    surface: "ask-edit-history",
                    tree: edit.previous.question_tree,
                  })}
                </div>
                <AskOptionList
                  options={edit.previous.options ?? []}
                  palette={palette}
                  renderText={renderText}
                  selected={[]}
                  source={textSourceOf("ask", ask.id, ask.issue_key)}
                />
                <p className="mt-1">
                  {`${ASK_RECORD_WORDS.reworded_by} `}
                  <AskAgent actor={edit.edited_by} agentNames={agentNames} inline /> ·{" "}
                  <Timestamp at={edit.at} />
                </p>
              </div>
            ))}
          </div>
        </details>
      )}
    </div>
  );
}

/** Earlier answers to an ask whose answer was changed, oldest first. Every text here is the
 *  ask's own (`refs.ScopeOf`), answer and question alike, so each is drawn as a record of that
 *  ask. A chosen option's label is drawn from the tree the answer carries beside it
 *  (`selected_trees`), which is the label's own whether or not the ask still holds that option.
 *  It draws in the answered record's palette (`palette`). */
export function AskAnswerHistory({
  answers,
  askId,
  issue,
  palette = "main",
  renderText,
}: {
  answers: AskAnswerWithTrees[];
  askId: string;
  /** The issue the ask is on, none for a project document's ask. */
  issue: string | null;
  palette?: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const earlier = answers.slice(0, -1);
  const latest = answers.at(-1);
  if (earlier.length === 0 || latest === undefined) return null;
  const tones = TONES[palette];
  return (
    <div className={`mt-2 text-xs ${tones.quiet}`}>
      <p>
        {`${ASK_RECORD_WORDS.changed} `}
        <Timestamp at={latest.at} />
      </p>
      {/* A control and the panel it opens, not a `details`/`summary`: a summary carries the
          disclosure's own role, which no reader names as a button and no row finds by one
          (the design's 9.3: the earlier answers are one press away). */}
      <button
        aria-controls={panelId}
        aria-expanded={open}
        className={`mt-1 cursor-pointer font-medium underline ${tones.ink}`}
        onClick={() => setOpen((shown) => !shown)}
        type="button"
      >
        {earlier.length === 1
          ? ASK_RECORD_WORDS.earlier_answer
          : `${ASK_RECORD_WORDS.earlier_answers.before} ${earlier.length} ${ASK_RECORD_WORDS.earlier_answers.after}`}
      </button>
      {open ? (
        <div className="mt-2 space-y-3" id={panelId}>
          {earlier.map((previous) => {
            const selected = previous.selected ?? [];
            return (
              <div key={previous.at}>
                {selected.length === 0 ? null : (
                  <p>
                    {selected.map((label, index) => (
                      <Fragment key={label}>
                        {index === 0 ? null : ", "}
                        {/* Only a server older than `selected_trees` answers a label with no
                            tree, and the renderer then parses it, as it parses every stored
                            text of that server's answers. */}
                        {renderText({
                          markdown: label,
                          source: textSourceOf("ask", askId, issue),
                          surface: "earlier-chosen-option",
                          tree: previous.selected_trees?.[index],
                          variant: "inline",
                        })}
                      </Fragment>
                    ))}
                  </p>
                )}
                {previous.text === null || previous.text === ""
                  ? null
                  : renderText({
                      markdown: previous.text,
                      source: textSourceOf("ask", askId, issue),
                      surface: "ask-answer-history",
                      tree: previous.text_tree,
                    })}
                <p className="mt-1">
                  {actorActText(previous.user, previous.act)} · <Timestamp at={previous.at} />
                </p>
              </div>
            );
          })}
        </div>
      ) : null}
    </div>
  );
}

/** The line over an anchored ask whose quoted words changed since, with the link to the version
 *  it was asked on, in the palette the ask body's host hands (`palette`). Where the open body's
 *  host hands `marks` (`AskBodyProps.marks`), the line's words and its link each wear the mark of
 *  the body's own words. */
export function OrphanedAnchorNotice({
  artifactSlug,
  ask,
  marks,
  palette = "main",
}: {
  artifactSlug: string | undefined;
  ask: Ask;
  marks?: TextMarks;
  palette?: AskPalette;
}): ReactNode {
  const anchor = ask.anchor ?? null;
  if (anchor === null || !anchor.orphaned || artifactSlug === undefined) {
    return null;
  }
  return (
    <p className={`mb-2 text-xs font-medium ${TONES[palette].warning}`}>
      {ownWords(marks, ASK_LINK_WORDS.text_changed)}{" "}
      {ask.issue_key === null ? null : (
        <Link
          className="underline"
          to={issueArtifactItemPath(ask.issue_key, artifactSlug, anchor.version, {
            id: ask.id,
            kind: "ask",
          })}
          {...marks?.pageChrome}
        >
          {ASK_LINK_WORDS.view_original}
        </Link>
      )}
    </p>
  );
}

/** A settled block ask's "Open in document", under what the question was about: the record
 *  says what was decided, and the document the question was written in is still where a reader
 *  goes to read it (the design's Part 2, 9.2 row 6; the triage's item 16, "A settled decision
 *  block ask ('◆ Decision') draws no 'Open in document'"). The block's own card draws none:
 *  the reader is already in that document, at that block. It is drawn as a control, the design
 *  language's ghost control in the ink, starting its line at the card's content edge, as Change
 *  answer is. */
function SettledBlockLink({
  ask,
  frame,
  tone,
}: {
  ask: AskWithTrees;
  frame: AskFrame;
  tone: string;
}): ReactNode {
  if (frame === "block") return null;
  return (
    <p className="mt-1 empty:hidden" data-ask-block-link="">
      <AskBlockLink ask={ask} className={`${dsGhostControlStart} ${tone}`} />
    </p>
  );
}

/** Who asked a settled ask, under its question, where the card draws no source line above it
 *  (`AskCompletionCardProps.sourceLine`). */
function RecordAsker({
  agentNames,
  ask,
  tone,
}: {
  agentNames: AgentNames;
  ask: AskWithTrees;
  tone: string;
}): ReactNode {
  return (
    <p className={`mt-1 text-xs ${tone}`}>
      <AskAgent
        actor={ask.author}
        agentNames={agentNames}
        inline
        unnamedAs={ASK_CARD_WORDS.unnamed_agent}
      />
    </p>
  );
}

/** The top of a settled record, as the open body draws it: the source line, the question - left
 *  out inside its decision block, whose editor content is the question - and who asked it where
 *  no source line names them. An answered and a resolved record draw it alike, each reading its
 *  question as its own surface (`surface`). */
function RecordQuestion({
  agentNames,
  ask,
  frame,
  marks,
  palette,
  pictureRuns,
  renderText,
  sourceLine,
  surface,
}: {
  agentNames: AgentNames;
  ask: AskWithTrees;
  frame: AskFrame;
  marks: TextMarks | undefined;
  palette: AskPalette;
  pictureRuns: PictureRuns | undefined;
  renderText: AskTextRenderer;
  sourceLine: ReactNode;
  surface: "answered-ask" | "resolved-ask";
}): ReactNode {
  const tones = TONES[palette];
  return (
    <>
      {sourceLine}
      {frame === "block" ? null : (
        <div className={`${RECORD_QUESTION} ${tones.ink}`} {...marks?.authorText}>
          {renderText({
            markdown: ask.question,
            pictureRuns,
            source: textSourceOf("ask", ask.id, ask.issue_key),
            surface,
            tree: ask.question_tree,
          })}
        </div>
      )}
      {sourceLine === undefined ? (
        <RecordAsker agentNames={agentNames} ask={ask} tone={tones.quiet} />
      ) : null}
    </>
  );
}

function AnsweredAsk(props: {
  agentNames: AgentNames;
  answers: AskAnswerWithTrees[];
  approvalState?: ReactNode;
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  documentLink: boolean;
  edits: AskEditWithTrees[];
  frame: AskFrame;
  markRef?: DwellRef;
  marks: TextMarks | undefined;
  onChangeAnswer?: () => void;
  palette: AskPalette;
  pictureRuns: PictureRuns | undefined;
  quoteRef?: QuoteRef;
  renderText: AskTextRenderer;
  sourceLine: ReactNode;
}): ReactNode {
  const {
    agentNames,
    answers,
    approvalState,
    artifactSlug,
    ask,
    documentLink,
    edits,
    frame,
    markRef,
    marks,
    onChangeAnswer,
    palette,
    quoteRef,
    renderText,
    sourceLine,
  } = props;
  // A read that carries no `answer` key at all - an approval answered at a revision, whose
  // record the card draws from the ask alone - is the same as one that answers with none.
  const answer = ask.answer ?? null;
  const recordRef = useCallback(
    (element: HTMLElement | null) => {
      const unmark = markRef?.(element);
      const unquote = quoteRef?.(element);
      return () => {
        unmark?.();
        unquote?.();
      };
    },
    [markRef, quoteRef]
  );
  const tones = TONES[palette];
  // The free text of an answer to a question with options stands under the label "Other",
  // whether or not a real option was picked beside it: the record reads it as a chosen option,
  // not an unlabelled addendum. An ask with no options
  // at all has no Other row to have chosen, so its free text is always the plain answer, and so
  // is an approval request's note: "Other" is never on an approval (the design's Part 2, 9.2
  // row 10a).
  const otherText =
    ask.kind !== "approval" && (ask.options ?? []).length > 0 && answer !== null
      ? answer.text
      : null;
  // Only this request's positive approval result gets a green tick. A question's pick and a
  // request for changes stay neutral, even if someone later approves the document.
  const approved = approvalAnswer(ask) === "approved" ? (answer?.selected ?? []) : [];
  return (
    // No panel: the record stands on the card's own ground, as the open body does, so the
    // question keeps its place at the content edge and its own colour (CR-2).
    <article
      className={`text-sm ${frame === "block" ? "mt-3" : ""}`}
      data-ask-record={ask.id}
      data-testid={`ask-${ask.id}`}
      ref={recordRef}
    >
      {/* The ask body's root (`AskBody`), inside the record its test id names. */}
      <div data-ask-body="">
        <RecordQuestion {...props} surface="answered-ask" />
        {/* What the question was about stands under the question, not over who asked it (the
            design's Part 2, 9.2 orders 4, 5 and 6; step 9's review, fix 3). A settled block
            ask keeps its "Open in document", as the open one does: the record says what was
            decided, and the document the question was written in is still where it stands
            (the design's 9.2 row 6; the triage's item 16). */}
        <div className="mt-2 empty:hidden">
          <AskAnchorHeader ask={ask} inBlock={frame === "block"} palette={palette} tone="surface" />
          <OrphanedAnchorNotice artifactSlug={artifactSlug} ask={ask} palette={palette} />
          <SettledBlockLink ask={ask} frame={frame} tone={tones.ink} />
        </div>
        {ask.kind === "approval" && documentLink ? (
          // The documents the request covers are links, drawn in the link colour as every
          // other link of the body is, not underlined in the ink (CR-10).
          <p className={`mt-1 text-sm font-medium ${tones.link}`}>
            <AskApprovalLink ask={ask} />
          </p>
        ) : null}
        {/* The request's state, where the open body draws it: under the question and over the
            record of what was answered (the design's Part 2, 9.6 row 2). A settled request
            still says where its document stands - "Approved v1", "Changes requested",
            "Approved v1 · changed since" with "Approve v2" - which is what a reader of the
            answered card comes for. */}
        {approvalState === undefined ? null : <div className="mt-2">{approvalState}</div>}
        <AskEditHistory
          agentNames={agentNames}
          ask={ask}
          edits={edits}
          palette={palette}
          renderText={renderText}
        />
        <AskOptionList
          approved={approved}
          options={ask.options ?? []}
          palette={palette}
          renderText={renderText}
          selected={answer?.selected ?? []}
          source={textSourceOf("ask", ask.id, ask.issue_key)}
        />
        {otherText !== null && otherText !== "" ? (
          // "Other" is an option of the record, so its word and the words under it start on the
          // options' own column - the record row's 20 px mark column and its 8 px, with no mark
          // of its own - and the parts of the section stand 12 px apart (the design's Part 5,
          // 21.2 rules 1 and 2; the triage's item 34, which read "Other" and its answer on the
          // content edge and the answer against the last option).
          <div className="mt-3 flex items-start gap-2">
            <span aria-hidden="true" className="w-5 shrink-0" />
            <div className="min-w-0">
              <p className={`text-sm font-medium ${tones.ink}`}>{ASK_RECORD_WORDS.other}</p>
              <div className="mt-1" {...marks?.authorText}>
                {renderText({
                  markdown: otherText,
                  source: textSourceOf("ask", ask.id, ask.issue_key),
                  surface: "answered-ask",
                  tree: answer?.text_tree,
                })}
              </div>
            </div>
          </div>
        ) : otherText !== null ||
          answer === null ||
          answer.text === null ||
          answer.text === "" ? null : (
          <div className="mt-3" {...marks?.authorText}>
            {renderText({
              markdown: answer.text,
              source: textSourceOf("ask", ask.id, ask.issue_key),
              surface: "answered-ask",
              tree: answer.text_tree,
            })}
          </div>
        )}
        {/* The source line owns when the question was asked. Bare records keep that fact here.
            Each age stays whole, and a separator stays with the words that follow it. */}
        {sourceLine !== undefined && answer === null ? null : (
          <p className={`mt-4 text-xs ${tones.quiet}`} data-ask-record-meta="">
            {sourceLine === undefined ? (
              <>
                {`${ASK_RECORD_WORDS.asked} `}
                <Timestamp at={ask.created_at} className="whitespace-nowrap" />
              </>
            ) : null}
            {answer === null ? null : (
              <>
                <span className="whitespace-nowrap">
                  {`${sourceLine === undefined ? " · " : ""}${ASK_RECORD_WORDS.answered_by} `}
                </span>
                <span
                  className="font-semibold"
                  data-ask-answer-at={answer.at}
                  data-ask-answer-result={ask.id}
                  {...{ elementtiming: "issue-answer-result" }}
                  key={`${ask.id}:${answer.at}`}
                >
                  {actorActText(answer.user, answer.act)}
                </span>{" "}
                <Timestamp at={answer.at} className="whitespace-nowrap" />
              </>
            )}
          </p>
        )}
        <AskAnswerHistory
          answers={answers}
          askId={ask.id}
          issue={ask.issue_key}
          palette={palette}
          renderText={renderText}
        />
        {onChangeAnswer === undefined ? null : (
          // A quiet control in the ink, as Decline to answer and Referenced by N are: no
          // underline and no link colour on a control that is not a link (CR-6). It is the
          // design language's ghost control, starting its line at the card's content edge (step
          // 9's review, fix 18).
          <button
            className={`mt-2 ${dsGhostControlStart} ${tones.ink}`}
            onClick={onChangeAnswer}
            type="button"
          >
            {ASK_RECORD_WORDS.change_answer}
          </button>
        )}
      </div>
    </article>
  );
}

function ResolvedAsk(props: {
  agentNames: AgentNames;
  ask: AskWithTrees & { resolution: AskResolution };
  documentLink: boolean;
  edits: AskEditWithTrees[];
  frame: AskFrame;
  marks: TextMarks | undefined;
  palette: AskPalette;
  pictureRuns: PictureRuns | undefined;
  quoteRef?: QuoteRef;
  renderText: AskTextRenderer;
  sourceLine: ReactNode;
}): ReactNode {
  const {
    agentNames,
    ask,
    documentLink,
    edits,
    frame,
    marks,
    palette,
    quoteRef,
    renderText,
    sourceLine,
  } = props;
  const { resolution } = ask;
  const reason = askResolutionReason(resolution);
  const tones = TONES[palette];
  return (
    <article
      className={`text-sm ${frame === "block" ? "mt-3" : ""}`}
      data-ask-record={ask.id}
      data-testid={`ask-${ask.id}`}
      ref={quoteRef}
    >
      {/* The ask body's root (`AskBody`), inside the record its test id names. */}
      <div data-ask-body="">
        <RecordQuestion {...props} surface="resolved-ask" />
        {/* What the question was about stands under the question (fix 3, as above), with the
            block ask's own "Open in document" (the triage's item 16). */}
        <div className="mt-2 empty:hidden">
          <AskAnchorHeader ask={ask} inBlock={frame === "block"} palette={palette} tone="surface" />
          <SettledBlockLink ask={ask} frame={frame} tone={tones.ink} />
        </div>
        {ask.kind === "approval" && documentLink ? (
          <p className={`mt-1 text-sm ${tones.link}`}>
            <AskApprovalLink ask={ask} />
          </p>
        ) : null}
        <AskOptionList
          options={ask.options ?? []}
          palette={palette}
          renderText={renderText}
          selected={[]}
          source={textSourceOf("ask", ask.id, ask.issue_key)}
        />
        <AskEditHistory
          agentNames={agentNames}
          ask={ask}
          edits={edits}
          palette={palette}
          renderText={renderText}
        />
        {/* Bare records keep the creation time here; a card's source line already names it.
            The resolver and resolution time remain, even when both events share a time.
            Each age and the separator beside it stay whole as the sentence wraps. */}
        <p className={`mt-4 text-xs ${tones.quiet}`} data-ask-record-meta="">
          {sourceLine === undefined ? (
            <>
              {`${ASK_RECORD_WORDS.asked} `}
              <Timestamp at={ask.created_at} className="whitespace-nowrap" />
            </>
          ) : null}
          <span className="whitespace-nowrap">
            {sourceLine === undefined ? " · " : null}
            <span className="whitespace-normal">
              <AskResolutionActor agentNames={agentNames} resolution={resolution} />
            </span>
          </span>
          <span className="whitespace-nowrap">
            {" · "}
            <Timestamp at={resolution.at} />
          </span>
        </p>
        {reason === undefined ? null : (
          // The reason the question closed is the resolver's own words: the body's text size on
          // its own line under the sentence that names them, with no dash before it (CR-7).
          <div
            className={`mt-1 ${RECORD_QUESTION} ${tones.ink}`}
            data-ask-reason=""
            {...marks?.authorText}
          >
            {renderText({
              markdown: reason,
              source: textSourceOf("ask", ask.id, ask.issue_key),
              surface: "resolved-ask",
              tree: ask.resolution.reason_tree,
            })}
          </div>
        )}
      </div>
    </article>
  );
}

/** `block`: the record sits inside its decision block, whose editor content is the question. */
export type AskFrame = "card" | "block";

interface AskCompletionCardProps {
  /** How the record names agents (`ask-agent.tsx`): as every surface of today's pages does,
   *  unless the ask body it stands in says otherwise. */
  agentNames?: AgentNames;
  /** Every real answer, oldest first, from the ask's thread read, which the record draws as the
   *  earlier answers' fold (`AskAnswerHistory`). Done's card holds every answer of the reader's
   *  in its own record (the panels design, 6.5) and hands none, so no control stands twice on
   *  its pane. */
  answers?: AskAnswerWithTrees[];
  /** The request's state, as the open body draws it (`AskBody`'s `approvalState`; the design's
   *  Part 2, 9.6 row 2): the card says "Approved v1", "Changes requested" or "Approved v1 ·
   *  changed since" once the request is settled as well as while it waits, so the reader of a
   *  settled card reads where the document stands now. */
  approvalState?: ReactNode;
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  /** Whether an approval ask's completed record also links its document and version; mirrors
   *  `AskCardProps.documentLink`. */
  documentLink?: boolean;
  edits: AskEditWithTrees[];
  frame?: AskFrame;
  /** The shared thread read mark for the ask (`AskCard`, `useMarkThreadRead`), placed on an
   *  answered record when its answer is the newest write the card shows. */
  markRef?: DwellRef;
  /** The marks of the page the record stands on (`AskBodyProps.marks`): the question, the
   *  answer's words and the reason it closed carry the mark of a value, as the open body's
   *  question does. None by default, as every surface of today's pages draws the record; inside
   *  `NoTooltips` the ask body hands the page's (R21; dispatch://INFRA-6935, U7). */
  marks?: TextMarks;
  /** Shown only to the person who gave the current, non-approval answer. */
  onChangeAnswer?: () => void;
  /** The palette the record draws in (`TONES`): `main`'s, as every surface of today's pages
   *  draws it, unless the ask body it stands in hands the page's (`AskBodyProps.palette`). */
  palette?: AskPalette;
  /** How a run of pictures in the question stands, answered or resolved (`AskText`'s
   *  `pictureRuns`): each under the last, as every surface draws it, unless the ask body it
   *  stands in hands `side-by-side` (`AskBodyProps.pictureRuns`, dispatch://INFRA-6935, O2). */
  pictureRuns?: PictureRuns;
  /** The record as a text of Quote reply (`useQuoteTargetRef` in `threads/quote-reply.ts`): the
   *  card that draws the ask says what a quote of its words does, which for an answered or a
   *  resolved ask is a quote into its thread's reply box. */
  quoteRef?: QuoteRef;
  /** The renderer of every text of the record (`AskBodyProps.renderText`): `MarkdownBody`, as
   *  every surface of today's pages draws them, unless the ask body it stands in hands another. */
  renderText?: AskTextRenderer;
  /** The ask card's source line (`AskBody`'s `framed`): who asked and when, above the question,
   *  in place of the asker's line and the record metadata's creation time. */
  sourceLine?: ReactNode;
}

export function AskCompletionCard({
  agentNames = "live",
  answers = [],
  approvalState,
  artifactSlug,
  ask,
  documentLink = true,
  edits,
  frame = "card",
  markRef,
  marks,
  onChangeAnswer,
  palette = "main",
  pictureRuns,
  quoteRef,
  renderText = markdownText,
  sourceLine,
}: AskCompletionCardProps): ReactNode {
  if (ask.state === "resolved") {
    if (ask.resolution === undefined) {
      throw new Error("resolved ask is missing its resolution");
    }
    return (
      <ResolvedAsk
        agentNames={agentNames}
        ask={{ ...ask, resolution: ask.resolution }}
        documentLink={documentLink}
        edits={edits}
        frame={frame}
        marks={marks}
        palette={palette}
        pictureRuns={pictureRuns}
        quoteRef={quoteRef}
        renderText={renderText}
        sourceLine={sourceLine}
      />
    );
  }
  return (
    <AnsweredAsk
      agentNames={agentNames}
      answers={answers}
      approvalState={approvalState}
      artifactSlug={artifactSlug}
      ask={{ ...ask, answer: ask.answer }}
      documentLink={documentLink}
      edits={edits}
      frame={frame}
      markRef={markRef}
      marks={marks}
      onChangeAnswer={onChangeAnswer}
      palette={palette}
      pictureRuns={pictureRuns}
      quoteRef={quoteRef}
      renderText={renderText}
      sourceLine={sourceLine}
    />
  );
}
