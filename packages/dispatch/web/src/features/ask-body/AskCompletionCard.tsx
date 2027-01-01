import { actorActText } from "@legion/contracts/actor-label";
import { Fragment, type ReactNode, useCallback } from "react";
import { Link } from "react-router-dom";

import type {
  Ask,
  AskAnswerWithTrees,
  AskEditWithTrees,
  AskResolution,
  AskWithTrees,
} from "../../api/types";
import { Timestamp } from "../../components/list/age";
import {
  badgeLow,
  calloutSuccessBg,
  calloutSuccessBorder,
  calloutSuccessText,
  calloutSuccessTimestampText,
  inlineWarningText,
  pageHairBorder,
  pageLabelChip,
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
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { askResolutionReason } from "../refs/actor";
import { type DocumentOwner, issueArtifactItemPath } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskBlockLink } from "./AskBlockLink";
import { AskHeader, FramedAskHeaderContext, RECORD_DOT, useNotchRoom } from "./AskHeader";
import { AskOptionList } from "./AskOptionList";
import { AskAgent, AskResolutionActor } from "./ask-agent";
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

const TONES = {
  main: {
    answered: `${calloutSuccessBorder} ${calloutSuccessBg} ${calloutSuccessText}`,
    answeredInk: textPrimaryOnSuccessCallout,
    answeredQuiet: calloutSuccessTimestampText,
    badge: `${badgeLow.bg} ${badgeLow.text}`,
    ink: textPrimaryOnSurface,
    link: `${linkText} ${linkHoverText}`,
    quiet: textMutedOnSurface,
    resolved: card,
    warning: inlineWarningText,
  },
  page: {
    answered: `${pageHairBorder} ${pagePaneBg} ${pageInkText}`,
    answeredInk: pageInkText,
    answeredQuiet: pageQuietText,
    badge: pageLabelChip,
    ink: pageInkText,
    link: pageInkText,
    quiet: pageQuietText,
    resolved: `${pageHairBorder} ${pagePaperBg}`,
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

export function AskAnswerHistory({
  answers,
  ask,
  palette = "main",
  renderText,
}: {
  answers: AskAnswerWithTrees[];
  ask: Pick<Ask, "block_artifact" | "id" | "issue_key" | "question_document">;
  palette?: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  const source = askTextSource(ask);
  const earlier = answers.slice(0, -1);
  const latest = answers.at(-1);
  if (earlier.length === 0 || latest === undefined) return null;
  const tones = TONES[palette];
  return (
    <div className={`mt-2 text-xs ${tones.answeredQuiet}`}>
      <p>
        {`${ASK_RECORD_WORDS.changed} `}
        <Timestamp at={latest.at} />
      </p>
      <details className="mt-1">
        <summary className={`cursor-pointer font-medium underline ${tones.answeredInk}`}>
          {earlier.length === 1
            ? ASK_RECORD_WORDS.earlier_answer
            : `${ASK_RECORD_WORDS.earlier_answers.before} ${earlier.length} ${ASK_RECORD_WORDS.earlier_answers.after}`}
        </summary>
        <div className="mt-2 space-y-3">
          {earlier.map((previous) => {
            const selected = previous.selected ?? [];
            return (
              <div key={previous.at}>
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
  approvalState,
  artifactSlug,
  ask,
  documentLink,
  framed,
  inBlock,
  palette,
  place,
}: {
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState: ReactNode;
  artifactSlug?: string | undefined;
  ask: Ask;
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
        <div className="mt-2 empty:hidden" data-ask-about="">
          <AskAnchorHeader ask={ask} inBlock={inBlock} palette={palette} tone="surface" />
          <OrphanedAnchorNotice artifactSlug={artifactSlug} ask={ask} palette={palette} />
          {inBlock ? null : (
            <p className={`mt-1 empty:hidden ${tones.link}`}>
              <AskBlockLink ask={ask} />
            </p>
          )}
        </div>
      ) : null}
      {ask.kind === "approval" && documentLink ? (
        <p className={`mt-1 text-sm ${linkTone}`}>
          <AskApprovalLink ask={ask} />
        </p>
      ) : null}
      {approvalState === undefined ? null : (
        <div className="mt-2" data-quote-skip="">
          {approvalState}
        </div>
      )}
    </>
  );
}

function AnsweredAsk({
  agentNames,
  answers,
  approvalState,
  artifactSlug,
  ask,
  documentLink,
  documentPanel,
  edits,
  frame,
  framed,
  markRef,
  onChangeAnswer,
  owner,
  palette,
  quoteRef,
  renderText,
}: {
  agentNames: AgentNames;
  answers: AskAnswerWithTrees[];
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState?: ReactNode;
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  documentLink: boolean;
  // biome-ignore lint/plugin/free-element-prop: the document of a decision, which the Inbox's PaneDocument draws and the card places after the question
  documentPanel?: ReactNode;
  edits: AskEditWithTrees[];
  frame: AskFrame;
  framed: boolean;
  markRef?: DwellRef;
  onChangeAnswer?: () => void;
  owner: DocumentOwner | undefined;
  palette: AskPalette;
  quoteRef?: QuoteRef;
  renderText: AskTextRenderer;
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
          : // biome-ignore lint/plugin/literal-style: main's answered record outside the card frame, kept as is; the framed card takes the card's own corner
            `relative rounded-xl p-4 text-sm ${inBlock || notchRoom ? "mt-3" : ""} ${tones.answered}`
      }
      data-ask-record={ask.id}
      data-testid={`ask-${ask.id}`}
      ref={recordRef}
    >
      {}
      <div data-ask-body="">
        {}
        <AskHeader
          agentNames={agentNames}
          ask={ask}
          inBlock={inBlock}
          labelTone={tones.badge}
          lineTone={tones.answeredQuiet}
          owner={owner}
          palette={palette}
          place="answered"
          trailing={
            answer === null ? null : (
              <>
                {RECORD_DOT}
                {`${ASK_RECORD_WORDS.answered_by} `}
                <span
                  className="font-semibold"
                  data-ask-answer-at={answer.at}
                  data-ask-answer-result={ask.id}
                  {...{ elementtiming: "issue-answer-result" }}
                  key={`${ask.id}:${answer.at}`}
                >
                  {actorActText(answer.user, answer.act)}
                </span>{" "}
                <Timestamp at={answer.at} />
              </>
            )
          }
        >
          {framed ? null : (
            <OrphanedAnchorNotice artifactSlug={artifactSlug} ask={ask} palette={palette} />
          )}
          {inBlock ? null : (
            <div className={`font-medium ${framed ? tones.ink : tones.answeredInk}`} {...heading}>
              {renderText({
                markdown: ask.question,
                pictures: framed ? "framed" : undefined,
                source,
                surface: "answered-ask",
                tree: ask.question_tree,
              })}
            </div>
          )}
          <AskRecordContext
            {...{ approvalState, ask, documentLink, framed, inBlock, palette }}
            artifactSlug={artifactSlug}
            place="answered"
          />
          <AskEditHistory
            agentNames={agentNames}
            ask={ask}
            edits={edits}
            palette={palette}
            renderText={renderText}
          />
          <AskOptionList
            bare={framed}
            options={ask.options ?? []}
            palette={palette}
            renderText={renderText}
            selected={chosen}
            source={source}
          />
          {otherText !== null && otherText !== "" ? (
            <div className="mt-2">
              <p className={`text-sm font-medium ${tones.answeredInk}`}>{ASK_RECORD_WORDS.other}</p>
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
        </AskHeader>
        <AskAnswerHistory answers={answers} ask={ask} palette={palette} renderText={renderText} />
        {onChangeAnswer === undefined ? null : (
          <button
            className={`mt-2 min-h-11 text-sm font-semibold underline ${tones.answeredInk}`}
            data-ask-change-answer=""
            onClick={onChangeAnswer}
            type="button"
          >
            {ASK_RECORD_WORDS.change_answer}
          </button>
        )}
        {documentPanel === undefined ? null : <div className="mt-4">{documentPanel}</div>}
      </div>
    </article>
  );
}

function ResolvedAsk({
  agentNames,
  approvalState,
  ask,
  documentLink,
  documentPanel,
  edits,
  frame,
  framed,
  owner,
  palette,
  quoteRef,
  renderText,
}: {
  agentNames: AgentNames;
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState?: ReactNode;
  ask: AskWithTrees & { resolution: AskResolution };
  documentLink: boolean;
  // biome-ignore lint/plugin/free-element-prop: the document of a decision, which the Inbox's PaneDocument draws and the card places after the question
  documentPanel?: ReactNode;
  edits: AskEditWithTrees[];
  frame: AskFrame;
  framed: boolean;
  owner: DocumentOwner | undefined;
  palette: AskPalette;
  quoteRef?: QuoteRef;
  renderText: AskTextRenderer;
}): ReactNode {
  const { resolution } = ask;
  const inBlock = frame === "block";
  const heading = useQuestionHeading(ask.id);
  const notchRoom = useNotchRoom(ask, inBlock);
  const reason = askResolutionReason(resolution);
  const tones = TONES[palette];
  const source = askTextSource(ask);
  return (
    <article
      className={
        framed
          ? `text-sm ${tones.ink}`
          : // biome-ignore lint/plugin/literal-style: main's resolved record outside the card frame, kept as is; the framed card takes the card's own corner
            `relative rounded-xl p-4 text-sm ${inBlock || notchRoom ? "mt-3" : ""} ${tones.resolved}`
      }
      data-ask-record={ask.id}
      data-testid={`ask-${ask.id}`}
      ref={quoteRef}
    >
      {}
      <div data-ask-body="">
        {}
        <AskHeader
          agentNames={agentNames}
          ask={ask}
          inBlock={inBlock}
          labelTone={tones.badge}
          lineTone={tones.quiet}
          owner={owner}
          palette={palette}
          place="resolved"
          trailing={
            <>
              {RECORD_DOT}
              <AskResolutionActor agentNames={agentNames} resolution={resolution} />
              {framed ? (
                <>
                  {" "}
                  <Timestamp at={resolution.at} />
                </>
              ) : null}
              {reason === undefined ? null : (
                <>
                  {" "}
                  -{" "}
                  {renderText({
                    markdown: reason,
                    source,
                    surface: "resolved-ask",
                    tree: ask.resolution.reason_tree,
                    variant: "inline",
                  })}
                </>
              )}
            </>
          }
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
          <AskRecordContext
            {...{ approvalState, ask, documentLink, framed, inBlock, palette }}
            place="resolved"
          />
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
        </AskHeader>
        {documentPanel === undefined ? null : <div className="mt-4">{documentPanel}</div>}
      </div>
    </article>
  );
}

export type AskFrame = "card" | "block" | "inset" | "outline";

interface AskCompletionCardProps {
  agentNames?: AgentNames;
  answers?: AskAnswerWithTrees[];
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState?: ReactNode;
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  documentLink?: boolean;
  // biome-ignore lint/plugin/free-element-prop: the document of a decision, which the Inbox's PaneDocument draws and the card places after the question
  documentPanel?: ReactNode;
  edits: AskEditWithTrees[];
  frame?: AskFrame;
  framed?: boolean;
  markRef?: DwellRef;
  onChangeAnswer?: () => void;
  owner?: DocumentOwner;
  palette?: AskPalette;
  quoteRef?: QuoteRef;
  renderText?: AskTextRenderer;
}

export function AskCompletionCard({
  agentNames = "live",
  answers = [],
  approvalState,
  artifactSlug,
  ask,
  documentLink = true,
  documentPanel,
  edits,
  frame = "card",
  framed = false,
  markRef,
  onChangeAnswer,
  owner,
  palette = "main",
  quoteRef,
  renderText = markdownText,
}: AskCompletionCardProps): ReactNode {
  const record = (): ReactNode => {
    if (ask.state === "resolved") {
      if (ask.resolution === undefined) {
        throw new Error("resolved ask is missing its resolution");
      }
      return (
        <ResolvedAsk
          agentNames={agentNames}
          approvalState={approvalState}
          ask={{ ...ask, resolution: ask.resolution }}
          documentLink={documentLink}
          documentPanel={documentPanel}
          edits={edits}
          frame={frame}
          framed={framed}
          owner={owner}
          palette={palette}
          quoteRef={quoteRef}
          renderText={renderText}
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
        documentPanel={documentPanel}
        edits={edits}
        frame={frame}
        framed={framed}
        markRef={markRef}
        onChangeAnswer={onChangeAnswer}
        owner={owner}
        palette={palette}
        quoteRef={quoteRef}
        renderText={renderText}
      />
    );
  };
  return (
    <FramedAskHeaderContext.Provider value={framed}>{record()}</FramedAskHeaderContext.Provider>
  );
}
