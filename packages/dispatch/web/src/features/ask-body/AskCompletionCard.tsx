import { actorActText } from "@legion/contracts/actor-label";
import { Fragment, type ReactNode, type Ref, useCallback } from "react";
import { Link } from "react-router-dom";

import type {
  Ask,
  AskAnswerWithTrees,
  AskEditWithTrees,
  AskResolution,
  AskWithTrees,
} from "../../api/types";
import { InboxOpenWordsBox } from "../../components/InboxOpenWordsBox";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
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
import { WRAPPING_NAME_CLASS } from "../refs/byline-classes";
import { type DocumentOwner, issueArtifactItemPath } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { askTextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskHeader, RECORD_DOT, useNotchRoom } from "./AskHeader";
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
                    source: askTextSource(ask),
                    surface: "ask-edit-history",
                    tree: edit.previous.question_tree,
                  })}
                </div>
                <AskOptionList
                  options={edit.previous.options ?? []}
                  palette={palette}
                  renderText={renderText}
                  selected={[]}
                  source={askTextSource(ask)}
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
  ask: Pick<Ask, "block_artifact" | "id" | "issue_key">;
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

function AskRecord({
  askId,
  children,
  recordRef,
  spaced,
  tone,
}: {
  askId: string;
  children: ReactNode;
  recordRef: Ref<HTMLElement> | undefined;
  spaced: boolean;
  tone: string;
}): ReactNode {
  const identifier = useInboxOpenElementTiming();
  return (
    <article
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
      className={`relative rounded-xl p-4 text-sm ${spaced ? "mt-3" : ""} ${tone}`}
      data-ask-record={askId}
      data-testid={`ask-${askId}`}
      ref={recordRef}
    >
      <div
        data-ask-body=""
        {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
      >
        {children}
      </div>
    </article>
  );
}

function AnsweredAsk({
  agentNames,
  answers,
  artifactSlug,
  ask,
  documentLink,
  edits,
  frame,
  markRef,
  onChangeAnswer,
  owner,
  palette,
  quoteRef,
  renderText,
}: {
  agentNames: AgentNames;
  answers: AskAnswerWithTrees[];
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  documentLink: boolean;
  edits: AskEditWithTrees[];
  frame: AskFrame;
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
  const notchRoom = useNotchRoom(ask, inBlock);
  const tones = TONES[palette];
  const otherText =
    (ask.options ?? []).length > 0 && answer !== null && chosen.length === 0 ? answer.text : null;
  return (
    <AskRecord
      askId={ask.id}
      recordRef={recordRef}
      spaced={inBlock || notchRoom}
      tone={tones.answered}
    >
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
        <OrphanedAnchorNotice artifactSlug={artifactSlug} ask={ask} palette={palette} />
        {inBlock ? null : (
          <div className={`font-medium ${tones.answeredInk}`}>
            {renderText({
              markdown: ask.question,
              source: askTextSource(ask),
              surface: "answered-ask",
              tree: ask.question_tree,
            })}
          </div>
        )}
        {ask.kind === "approval" && documentLink ? (
          <p className={`mt-1 text-sm font-medium ${tones.answeredInk}`}>
            <AskApprovalLink ask={ask} />
          </p>
        ) : null}
        <AskEditHistory
          agentNames={agentNames}
          ask={ask}
          edits={edits}
          palette={palette}
          renderText={renderText}
        />
        <AskOptionList
          options={ask.options ?? []}
          palette={palette}
          renderText={renderText}
          selected={chosen}
          source={askTextSource(ask)}
        />
        {otherText !== null && otherText !== "" ? (
          <div className="mt-2">
            <p className={`text-sm font-medium ${tones.answeredInk}`}>{ASK_RECORD_WORDS.other}</p>
            <div className="mt-1">
              {renderText({
                markdown: otherText,
                source: askTextSource(ask),
                surface: "answered-ask",
                tree: answer?.text_tree,
              })}
            </div>
          </div>
        ) : answer === null || answer.text === null || answer.text === "" ? null : (
          <div className="mt-1">
            {renderText({
              markdown: answer.text,
              source: askTextSource(ask),
              surface: "answered-ask",
              tree: answer.text_tree,
            })}
          </div>
        )}
      </AskHeader>
      <AskAnswerHistory answers={answers} ask={ask} palette={palette} renderText={renderText} />
      {onChangeAnswer === undefined ? null : (
        // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
        <button
          className={`mt-2 min-h-11 text-sm font-semibold underline ${tones.answeredInk}`}
          data-ask-change-answer=""
          onClick={onChangeAnswer}
          type="button"
        >
          {ASK_RECORD_WORDS.change_answer}
        </button>
      )}
    </AskRecord>
  );
}

function ResolvedAsk({
  agentNames,
  ask,
  documentLink,
  edits,
  frame,
  owner,
  palette,
  quoteRef,
  renderText,
}: {
  agentNames: AgentNames;
  ask: AskWithTrees & { resolution: AskResolution };
  documentLink: boolean;
  edits: AskEditWithTrees[];
  frame: AskFrame;
  owner: DocumentOwner | undefined;
  palette: AskPalette;
  quoteRef?: QuoteRef;
  renderText: AskTextRenderer;
}): ReactNode {
  const { resolution } = ask;
  const inBlock = frame === "block";
  const notchRoom = useNotchRoom(ask, inBlock);
  const reason = askResolutionReason(resolution);
  const reasonBox = useInboxOpenElementTiming();
  const reasonWords =
    reason === undefined
      ? null
      : renderText({
          markdown: reason,
          source: askTextSource(ask),
          surface: "resolved-ask",
          tree: ask.resolution.reason_tree,
          variant: "inline",
        });
  const tones = TONES[palette];
  return (
    <AskRecord
      askId={ask.id}
      recordRef={quoteRef}
      spaced={inBlock || notchRoom}
      tone={tones.resolved}
    >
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
            {reason === undefined ? null : (
              <>
                {" "}
                -{" "}
                {reasonBox === undefined ? (
                  reasonWords
                ) : (
                  <InboxOpenWordsBox
                    attributes={{ "data-ask-resolution-reason": "" }}
                    className={WRAPPING_NAME_CLASS}
                    identifier={reasonBox}
                    shows={[reason]}
                  >
                    {reasonWords}
                  </InboxOpenWordsBox>
                )}
              </>
            )}
          </>
        }
      >
        {inBlock ? null : (
          <div className={`font-medium ${tones.ink}`}>
            {renderText({
              markdown: ask.question,
              source: askTextSource(ask),
              surface: "resolved-ask",
              tree: ask.question_tree,
            })}
          </div>
        )}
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
          source={askTextSource(ask)}
        />
        <AskEditHistory
          agentNames={agentNames}
          ask={ask}
          edits={edits}
          palette={palette}
          renderText={renderText}
        />
      </AskHeader>
    </AskRecord>
  );
}

export type AskFrame = "card" | "block";

interface AskCompletionCardProps {
  agentNames?: AgentNames;
  answers?: AskAnswerWithTrees[];
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  documentLink?: boolean;
  edits: AskEditWithTrees[];
  frame?: AskFrame;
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
  artifactSlug,
  ask,
  documentLink = true,
  edits,
  frame = "card",
  markRef,
  onChangeAnswer,
  owner,
  palette = "main",
  quoteRef,
  renderText = markdownText,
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
      artifactSlug={artifactSlug}
      ask={{ ...ask, answer: ask.answer }}
      documentLink={documentLink}
      edits={edits}
      frame={frame}
      markRef={markRef}
      onChangeAnswer={onChangeAnswer}
      owner={owner}
      palette={palette}
      quoteRef={quoteRef}
      renderText={renderText}
    />
  );
}
