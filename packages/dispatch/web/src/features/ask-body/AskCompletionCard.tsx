import type { Ask, AskAnswerWithTrees, AskEditWithTrees, AskWithTrees } from "@legion/contracts";
import { actorActText } from "@legion/contracts/actor-label";
import { Button, PaletteScope } from "@legion/design/ui";
import { Fragment, type ReactNode, useCallback } from "react";
import { Link } from "react-router-dom";
import { Timestamp } from "../../components/list/age";
import { compareTimestamps } from "../../lib/timestamps";
import {
  calloutSuccessBg,
  calloutSuccessBorder,
  calloutSuccessText,
  calloutSuccessTimestampText,
  inlineWarningText,
  pageHairBorder,
  pagePaneBg,
  pagePaperBg,
  pageStateText,
  textPrimaryOnSuccessCallout,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  card,
  linkHoverText,
  linkText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  pressClearanceAbove,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { type DocumentOwner, issueArtifactItemPath } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { AskAnchorHeader } from "./AskAnchorLink";
import { type AnswerTakeBackControl, AskAnswerResult } from "./AskAnswerResult";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskBlockLink } from "./AskBlockLink";
import { RecordAskHeader, useNotchRoom } from "./AskHeader";
import { AskOptionList } from "./AskOptionList";
import { takeBackKind } from "./answer-change";
import { AskAgent } from "./ask-agent";
import { ASK_LINK_WORDS, ASK_RECORD_WORDS } from "./ask-body-words";
import {
  type AskPalette,
  type AskTextRenderer,
  markdownText,
  ownWords,
  type TextMarks,
} from "./ask-text";
import { useQuestionHeading } from "./question-heading";

export const ASK_CHANGE_ANSWER_SELECTOR = "[data-ask-change-answer]";

const FRAMED_QUESTION = "text-sm leading-5 touch-floor:leading-6";

const TONES = {
  main: {
    answered: `${calloutSuccessBorder} ${calloutSuccessBg} ${calloutSuccessText}`,
    answeredInk: textPrimaryOnSuccessCallout,
    answeredQuiet: calloutSuccessTimestampText,
    ink: textPrimaryOnSurface,
    link: `${linkText} ${linkHoverText}`,
    quiet: textMutedOnSurface,
    resolved: card,
    settled: textSecondaryOnSurface,
    warning: inlineWarningText,
  },
  page: {
    answered: `${pageHairBorder} ${pagePaneBg} ${pageInkText}`,
    answeredInk: pageInkText,
    answeredQuiet: pageQuietText,
    ink: pageInkText,
    link: pageInkText,
    quiet: pageQuietText,
    resolved: `${pageHairBorder} ${pagePaperBg}`,
    settled: pageMutedText,
    warning: pageStateText.waiting,
  },
} as const;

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
  const source = askTextSource(ask);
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
                    source,
                    surface: "ask-edit-history",
                    tree: edit.previous.question_tree,
                  })}
                </div>
                <AskOptionList
                  options={edit.previous.options ?? []}
                  palette={palette}
                  renderText={renderText}
                  selected={[]}
                  source={source}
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

function lastTakenBack(answers: readonly AskAnswerWithTrees[]): AskAnswerWithTrees | undefined {
  let last: AskAnswerWithTrees | undefined;
  for (const answer of answers) {
    const at = answer.withdrawn_at;
    if (at == null) continue;
    if (last?.withdrawn_at == null || compareTimestamps(at, last.withdrawn_at) > 0) last = answer;
  }
  return last;
}

export function AskAnswerHistory({
  answers,
  ask,
  framed = false,
  palette = "main",
  renderText,
}: {
  answers: AskAnswerWithTrees[];
  ask: Pick<Ask, "block_artifact" | "id" | "issue_key" | "question_document" | "state"> &
    Partial<Pick<Ask, "kind">>;
  framed?: boolean;
  palette?: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  const source = askTextSource(ask);
  const tones = TONES[palette];
  const current = ask.state === "answered";
  const earlier = current ? answers.slice(0, -1) : answers;
  const taken = current ? undefined : lastTakenBack(answers);
  const head = current
    ? {
        at: answers.at(-1)?.at,
        ink: framed ? tones.ink : tones.answeredInk,
        quiet: framed ? tones.quiet : tones.answeredQuiet,
        words:
          answers.at(-2)?.withdrawn_at == null
            ? ASK_RECORD_WORDS.changed
            : ASK_RECORD_WORDS.answered_again,
      }
    : {
        at: taken?.withdrawn_at ?? undefined,
        ink: tones.ink,
        quiet: tones.quiet,
        words: ASK_RECORD_WORDS.take_back[takeBackKind(ask, taken)].taken,
      };
  if (earlier.length === 0 || head.at === undefined) return null;
  return (
    <div className={`mt-2 text-xs ${head.quiet}`} data-testid="ask-answer-history">
      <p>
        {`${head.words} `}
        <Timestamp at={head.at} />
      </p>
      <details className="mt-1">
        <summary className={`cursor-pointer font-medium underline ${head.ink}`}>
          {earlier.length === 1
            ? ASK_RECORD_WORDS.earlier_answer
            : `${ASK_RECORD_WORDS.earlier_answers.before} ${earlier.length} ${ASK_RECORD_WORDS.earlier_answers.after}`}
        </summary>
        <div className="mt-2 space-y-3">
          {earlier.map((previous) => {
            const selected = previous.selected ?? [];
            return (
              <div
                data-ask-answer-taken-back={previous.withdrawn_at == null ? undefined : ""}
                key={previous.at}
              >
                {selected.length === 0 ? null : (
                  <p>
                    {selected.map((label, index) => (
                      <Fragment key={label}>
                        {index === 0 ? null : ", "}
                        {}
                        {renderText({
                          markdown: label,
                          source,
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
                      source,
                      surface: "ask-answer-history",
                      tree: previous.text_tree,
                    })}
                <p className="mt-1">
                  {actorActText(previous.user, previous.act)} · <Timestamp at={previous.at} />
                  {previous.withdrawn_at == null ? null : (
                    <>
                      {` · ${ASK_RECORD_WORDS.taken_back_on} `}
                      <Timestamp at={previous.withdrawn_at} />
                    </>
                  )}
                </p>
              </div>
            );
          })}
        </div>
      </details>
    </div>
  );
}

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
  const anchor = ask.anchor;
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

function AskRecordContext({
  artifactSlug,
  ask,
  children,
  documentLink,
  framed,
  inBlock,
  palette,
  place,
}: {
  artifactSlug?: string | undefined;
  ask: Ask;
  children: ReactNode;
  documentLink: boolean;
  framed: boolean;
  inBlock: boolean;
  palette: AskPalette;
  place: "answered" | "resolved";
}): ReactNode {
  const tones = TONES[palette];
  const linkTone = place === "answered" ? `font-medium ${tones.answeredInk}` : tones.link;
  return (
    <>
      {framed ? (
        <div className="mt-3 empty:hidden" data-ask-about="">
          <AskAnchorHeader ask={ask} inBlock={inBlock} palette={palette} tone="surface" />
          <OrphanedAnchorNotice artifactSlug={artifactSlug} ask={ask} palette={palette} />
          {inBlock ? null : (
            <p className={`mt-1 empty:hidden ${tones.link}`}>
              <AskBlockLink ask={ask} />
            </p>
          )}
        </div>
      ) : null}
      {ask.kind === "approval" && documentLink && !(framed && place === "answered") ? (
        <p className={`mt-1 text-sm ${linkTone}`}>
          <AskApprovalLink ask={ask} />
        </p>
      ) : null}
      {children === undefined ? null : (
        <div className="mt-2" data-quote-skip="">
          {children}
        </div>
      )}
    </>
  );
}

interface AskRecordProps {
  readonly agentNames: AgentNames;
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  readonly approvalState?: ReactNode;
  readonly children?: ReactNode;
  readonly documentLink: boolean;
  readonly edits: AskEditWithTrees[];
  readonly frame: AskFrame;
  readonly framed: boolean;
  readonly owner: DocumentOwner | undefined;
  readonly palette: AskPalette;
  readonly quoteRef?: QuoteRef;
  readonly renderText: AskTextRenderer;
}

function AnsweredAsk({
  agentNames,
  answers,
  approvalState,
  artifactSlug,
  ask,
  children,
  documentLink,
  edits,
  frame,
  framed,
  markRef,
  onChangeAnswer,
  owner,
  palette,
  quoteRef,
  renderText,
  takeBack,
}: AskRecordProps & {
  answers: AskAnswerWithTrees[];
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  markRef?: DwellRef;
  onChangeAnswer?: () => void;
  takeBack?: AnswerTakeBackControl;
}): ReactNode {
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
  const { answer } = ask;
  const chosen = answer?.selected ?? [];
  const inBlock = frame === "block";
  const heading = useQuestionHeading(ask.id);
  const notchRoom = useNotchRoom(ask, inBlock);
  const tones = TONES[palette];
  const source = askTextSource(ask);
  const otherText =
    (ask.options ?? []).length > 0 && answer !== null && chosen.length === 0 ? answer.text : null;
  return (
    <article
      className={
        framed
          ? `text-sm ${tones.ink}`
          : `relative rounded-lg p-4 text-sm ${inBlock || notchRoom ? "mt-3" : ""} ${tones.answered}`
      }
      data-ask-record={ask.id}
      data-testid={`ask-${ask.id}`}
      ref={recordRef}
    >
      {}
      <div data-ask-body="">
        {}
        <RecordAskHeader
          agentNames={agentNames}
          ask={ask}
          framed={framed}
          inBlock={inBlock}
          lineTone={tones.answeredQuiet}
          owner={owner}
          palette={palette}
          renderText={renderText}
        >
          {framed ? null : (
            <OrphanedAnchorNotice artifactSlug={artifactSlug} ask={ask} palette={palette} />
          )}
          {inBlock ? null : framed ? (
            <div className={`${FRAMED_QUESTION} ${tones.settled}`} {...heading}>
              <div className="flow-root">
                {renderText({
                  markdown: ask.question,
                  pictures: "framed",
                  source,
                  surface: "answered-ask",
                  tree: ask.question_tree,
                })}
              </div>
            </div>
          ) : (
            <div className={`font-medium ${tones.answeredInk}`} {...heading}>
              {renderText({
                markdown: ask.question,
                source,
                surface: "answered-ask",
                tree: ask.question_tree,
              })}
            </div>
          )}
          <AskRecordContext
            {...{ artifactSlug, ask, documentLink, framed, inBlock, palette }}
            place="answered"
          >
            {approvalState}
          </AskRecordContext>
          <AskEditHistory
            agentNames={agentNames}
            ask={ask}
            edits={edits}
            palette={palette}
            renderText={renderText}
          />
          {framed ? (
            <AskAnswerResult
              ask={ask}
              onChangeAnswer={onChangeAnswer}
              takeBack={takeBack}
              palette={palette}
              renderText={renderText}
            />
          ) : (
            <>
              <AskOptionList
                options={ask.options ?? []}
                palette={palette}
                renderText={renderText}
                selected={chosen}
                source={source}
              />
              {otherText !== null && otherText !== "" ? (
                <div className="mt-2">
                  <p className={`text-sm font-medium ${tones.answeredInk}`}>
                    {ASK_RECORD_WORDS.other}
                  </p>
                  <div className="mt-1">
                    {renderText({
                      markdown: otherText,
                      source,
                      surface: "answered-ask",
                      tree: answer?.text_tree,
                    })}
                  </div>
                </div>
              ) : answer === null || answer.text === null || answer.text === "" ? null : (
                <div className="mt-1">
                  {renderText({
                    markdown: answer.text,
                    source,
                    surface: "answered-ask",
                    tree: answer.text_tree,
                  })}
                </div>
              )}
            </>
          )}
        </RecordAskHeader>
        <AskAnswerHistory
          answers={answers}
          ask={ask}
          framed={framed}
          palette={palette}
          renderText={renderText}
        />
        {framed || (onChangeAnswer === undefined && takeBack === undefined) ? null : (
          <div
            className={`flex flex-wrap items-center gap-x-4 gap-y-2 pt-2 ${pressClearanceAbove}`}
          >
            <PaletteScope name={palette === "page" ? "page" : null}>
              {onChangeAnswer === undefined ? null : (
                <Button
                  data-ask-change-answer=""
                  onClick={onChangeAnswer}
                  pending={takeBack?.pending}
                  variant="link"
                >
                  {ASK_RECORD_WORDS.change_answer}
                </Button>
              )}
              {takeBack === undefined ? null : (
                <Button
                  data-ask-take-back=""
                  onClick={takeBack.press}
                  pending={takeBack.pending || takeBack.held}
                  variant="link"
                >
                  {takeBack.pending ? ASK_RECORD_WORDS.taking_back : takeBack.label}
                </Button>
              )}
            </PaletteScope>
          </div>
        )}
        {children}
      </div>
    </article>
  );
}

function ResolvedAsk({
  agentNames,
  answers,
  approvalState,
  ask,
  children,
  documentLink,
  edits,
  frame,
  framed,
  owner,
  palette,
  quoteRef,
  renderText,
}: AskRecordProps & { answers: AskAnswerWithTrees[]; ask: AskWithTrees }): ReactNode {
  const inBlock = frame === "block";
  const heading = useQuestionHeading(ask.id);
  const notchRoom = useNotchRoom(ask, inBlock);
  const tones = TONES[palette];
  const source = askTextSource(ask);
  return (
    <article
      className={
        framed
          ? `text-sm ${tones.ink}`
          : `relative rounded-lg p-4 text-sm ${inBlock || notchRoom ? "mt-3" : ""} ${tones.resolved}`
      }
      data-ask-record={ask.id}
      data-testid={`ask-${ask.id}`}
      ref={quoteRef}
    >
      {}
      <div data-ask-body="">
        {}
        <RecordAskHeader
          agentNames={agentNames}
          ask={ask}
          framed={framed}
          inBlock={inBlock}
          lineTone={tones.quiet}
          owner={owner}
          palette={palette}
          renderText={renderText}
        >
          {inBlock ? null : (
            <div className={`font-medium ${tones.ink}`} {...heading}>
              {renderText({
                markdown: ask.question,
                pictures: framed ? "framed" : undefined,
                source,
                surface: "resolved-ask",
                tree: ask.question_tree,
              })}
            </div>
          )}
          <AskRecordContext {...{ ask, documentLink, framed, inBlock, palette }} place="resolved">
            {approvalState}
          </AskRecordContext>
          <AskOptionList
            bare={framed}
            options={ask.options ?? []}
            palette={palette}
            renderText={renderText}
            selected={[]}
            source={source}
          />
          <AskEditHistory
            agentNames={agentNames}
            ask={ask}
            edits={edits}
            palette={palette}
            renderText={renderText}
          />
        </RecordAskHeader>
        <AskAnswerHistory
          answers={answers}
          ask={ask}
          framed={framed}
          palette={palette}
          renderText={renderText}
        />
        {children}
      </div>
    </article>
  );
}

export type AskFrame = "card" | "block" | "inset" | "outline";

type AskCompletionCardProps = Partial<AskRecordProps> &
  Pick<AskRecordProps, "edits"> & {
    answers?: AskAnswerWithTrees[];
    artifactSlug: string | undefined;
    ask: AskWithTrees;
    markRef?: DwellRef;
    onChangeAnswer?: () => void;
    takeBack?: AnswerTakeBackControl;
  };

export function AskCompletionCard({
  agentNames = "live",
  answers = [],
  artifactSlug,
  ask,
  documentLink = true,
  frame = "card",
  framed = false,
  markRef,
  onChangeAnswer,
  owner,
  palette = "main",
  renderText = markdownText,
  takeBack,
  ...shared
}: AskCompletionCardProps): ReactNode {
  if (ask.state === "resolved" && ask.resolution === undefined) {
    throw new Error("resolved ask is missing its resolution");
  }
  const record = {
    ...shared,
    agentNames,
    ask,
    documentLink,
    frame,
    framed,
    owner,
    palette,
    renderText,
  };
  return ask.state === "resolved" ? (
    <ResolvedAsk {...record} answers={answers} />
  ) : (
    <AnsweredAsk
      {...record}
      answers={answers}
      artifactSlug={artifactSlug}
      markRef={markRef}
      onChangeAnswer={onChangeAnswer}
      takeBack={takeBack}
    />
  );
}
