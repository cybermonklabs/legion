import type { Ask, AskAnswerWithTrees, AskEditWithTrees, AskWithTrees } from "@legion/contracts";
import { actorActText } from "@legion/contracts/actor-label";
import { Button, DisclosureButton, PaletteScope } from "@legion/design/ui";
import {
  Fragment,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { Timestamp } from "../../components/list/age";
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
import { AskAnswerResult } from "./AskAnswerResult";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskBlockLink } from "./AskBlockLink";
import { RecordAskHeader, useNotchRoom } from "./AskHeader";
import { AskOptionList } from "./AskOptionList";
import { AnswerResultDrawn } from "./answer-result-drawn";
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

function AskFold({
  children,
  label,
  palette,
  panel,
  tone,
}: {
  children: ReactNode;
  label: string;
  palette: AskPalette;
  panel: "answers" | "edits";
  tone: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <>
      <div
        className={`w-fit max-w-full font-medium any-pointer-coarse:py-1 md:any-pointer-coarse:py-2 ${tone}`}
      >
        <PaletteScope name={palette === "page" ? "page" : null}>
          <DisclosureButton
            aria-controls={open ? id : undefined}
            onClick={() => setOpen((was) => !was)}
            open={open}
            size="page"
          >
            {label}
          </DisclosureButton>
        </PaletteScope>
      </div>
      {open ? (
        <div className="mt-2 space-y-3" data-ask-history={panel} id={id}>
          {children}
        </div>
      ) : null}
    </>
  );
}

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
        <AskFold
          label={
            edits.length === 1
              ? ASK_RECORD_WORDS.previous_version
              : `${ASK_RECORD_WORDS.previous_versions.before} ${edits.length} ${ASK_RECORD_WORDS.previous_versions.after}`
          }
          palette={palette}
          panel="edits"
          tone={tones.link}
        >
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
        </AskFold>
      )}
    </div>
  );
}

export function AskAnswerHistory({
  answers,
  ask,
  framed = false,
  palette = "main",
  renderText,
}: {
  answers: AskAnswerWithTrees[];
  ask: Pick<Ask, "block_artifact" | "id" | "issue_key" | "question_document">;
  framed?: boolean;
  palette?: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  const drawn = useContext(AnswerResultDrawn);
  const source = askTextSource(ask);
  const earlier = answers.slice(0, -1);
  const latest = answers.at(-1);
  const earlierAt = earlier.map((previous) => previous.at).join(" ");
  useLayoutEffect(() => {
    if (drawn === null || earlierAt === "") return;
    return drawn(ask.id, earlierAt.split(" "));
  }, [ask.id, drawn, earlierAt]);
  if (earlier.length === 0 || latest === undefined) return null;
  const tones = TONES[palette];
  const quiet = framed ? tones.quiet : tones.answeredQuiet;
  const ink = framed ? tones.ink : tones.answeredInk;
  return (
    <div className={`mt-2 text-xs ${quiet}`}>
      <p>
        {`${ASK_RECORD_WORDS.changed} `}
        <Timestamp at={latest.at} />
      </p>
      <AskFold
        label={
          earlier.length === 1
            ? ASK_RECORD_WORDS.earlier_answer
            : `${ASK_RECORD_WORDS.earlier_answers.before} ${earlier.length} ${ASK_RECORD_WORDS.earlier_answers.after}`
        }
        palette={palette}
        panel="answers"
        tone={ink}
      >
        {earlier.map((previous) => {
          const selected = previous.selected ?? [];
          return (
            <div key={previous.at}>
              {selected.length === 0 ? null : (
                <p>
                  {selected.map((label, index) => (
                    <Fragment key={label}>
                      {index === 0 ? null : ", "}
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
      </AskFold>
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
          <p className={`mt-1 empty:hidden ${tones.link}`} data-quote-skip="">
            <AskBlockLink ask={ask} />
          </p>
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
}: AskRecordProps & {
  answers: AskAnswerWithTrees[];
  artifactSlug: string | undefined;
  ask: AskWithTrees;
  markRef?: DwellRef;
  onChangeAnswer?: () => void;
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
        {framed || onChangeAnswer === undefined ? null : (
          <div className={`pt-2 ${pressClearanceAbove}`}>
            <PaletteScope name={palette === "page" ? "page" : null}>
              <Button data-ask-change-answer="" onClick={onChangeAnswer} variant="link">
                {ASK_RECORD_WORDS.change_answer}
              </Button>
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
}: AskRecordProps & { ask: AskWithTrees }): ReactNode {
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
    <ResolvedAsk {...record} />
  ) : (
    <AnsweredAsk
      {...record}
      answers={answers}
      artifactSlug={artifactSlug}
      markRef={markRef}
      onChangeAnswer={onChangeAnswer}
    />
  );
}
