import { actorActText } from "@legion/contracts/actor-label";
import { createContext, type ReactNode, type Ref, useContext, useState } from "react";

import type { Ask, AskResolution, AskUrgency, AskWithTrees } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import {
  BLOCK_PILL_CLASS,
  hasUrgencyNotch,
  UrgencyBlockPill,
  UrgencyNotch,
} from "../../components/list/urgency";
import { Dot } from "../../components/RowMarks";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { badgeLow, pageLabelChip, textPrimaryOnSurface } from "../../theme/classes";
import { badgeBlocking, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { ReadingViewSlotsContext } from "../inbox/reading-view-slots";
import { AgentName, useAgentText } from "../refs/AgentName";
import { askResolutionBadge, askResolutionReason } from "../refs/actor";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskAgent, AskResolutionActor } from "./ask-agent";
import { ASK_LINE_WORDS, ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer, TextMarks } from "./ask-text";

export interface AskHeaderBlock {
  readonly malformed: boolean;
  readonly state: string;
  readonly urgency: AskUrgency;
}

export const FramedAskHeaderContext = createContext(false);

export function useNotchRoom(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  return hasUrgencyNotch(ask, inBlock) && !inReadingView;
}

interface AskHeaderAsker {
  readonly label: string;
  readonly title: string;
}

export interface AskProvenance {
  readonly asker: AskHeaderAsker | undefined;
  readonly attributes: Readonly<Record<string, string>>;
  readonly copied: ReturnType<typeof itemRoute>;
}

export function useAskProvenance(
  ask: Ask | undefined,
  owner: DocumentOwner | undefined
): AskProvenance {
  const author =
    ask === undefined || (ask.author.kind !== "session" && ask.author.id === "")
      ? undefined
      : ask.author;
  const agentText = useAgentText(author);
  if (ask === undefined) return { asker: undefined, attributes: {}, copied: undefined };
  const copied = itemRoute("ask", ask, owner);
  const attributes: Record<string, string> = { "data-ask-at": ask.created_at };
  if (copied !== undefined) attributes["data-ask-copy"] = buildDispatchReference(copied);
  if (author === undefined) return { asker: undefined, attributes, copied };
  const label = agentText.author(author);
  attributes["data-ask-asker"] = label;
  return {
    asker: { label, title: author.kind === "session" ? `${label} · ${author.id}` : label },
    attributes,
    copied,
  };
}

export function askStateLabel(state: string, resolution: AskResolution | undefined): string {
  switch (state) {
    case "open":
      return ASK_LINE_WORDS.state.open;
    case "answered":
      return ASK_LINE_WORDS.state.answered;
    case "resolved":
      return resolution === undefined
        ? ASK_LINE_WORDS.state.resolved
        : askResolutionBadge(resolution);
    default:
      return ASK_LINE_WORDS.state.closed;
  }
}

const LABEL_LOOK = {
  line: "inline-flex min-h-5 shrink-0 items-center px-1",
  pill: "inline-block px-2 py-1",
} as const;

export function AskStateLabel({
  look,
  marks,
  palette,
  resolution,
  state,
}: {
  look: keyof typeof LABEL_LOOK;
  marks?: TextMarks;
  palette: AskPalette;
  resolution: AskResolution | undefined;
  state: string;
}): ReactNode {
  return (
    <span
      className={`rounded-full text-xs font-medium ${LABEL_LOOK[look]} ${palette === "page" ? pageLabelChip : `${badgeLow.bg} ${badgeLow.text}`}`}
      data-ask-state-label=""
      data-testid={
        state === "resolved" && resolution !== undefined ? "ask-resolution-badge" : undefined
      }
      {...marks?.pageChrome}
    >
      {askStateLabel(state, resolution)}
    </span>
  );
}

export function CopyFailureLine({
  className,
  ref,
}: {
  className: string;
  ref: Ref<HTMLDivElement>;
}): ReactNode {
  return (
    <div
      className={`text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden ${className}`}
      data-ask-copy-failure=""
      ref={ref}
    />
  );
}

export function BlockAskHeader({
  ask,
  block,
  carded,
  children,
  owner,
}: {
  ask: Ask | undefined;
  block: AskHeaderBlock;
  carded: boolean;
  children: ReactNode;
  owner: DocumentOwner | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const asked = carded ? undefined : ask;
  const { asker, attributes, copied } = useAskProvenance(asked, owner);
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  return (
    <header
      className={`@container mb-3 flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm ${textMutedOnSurfaceMuted}`}
      data-ask-header=""
      data-ask-state={block.state}
      data-ask-urgency={block.urgency}
      {...attributes}
    >
      <span className="flex min-w-0 items-center gap-x-2 whitespace-nowrap @max-ask-block-line:contents">
        <span className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:contents">
          <span className="flex shrink-0 items-baseline gap-x-2 @max-ask-block-line:flex-1 @max-ask-block-line:flex-wrap @max-ask-block-line:gap-y-1 @max-ask-block-line:self-center">
            {block.malformed ? (
              <span className={`${BLOCK_PILL_CLASS} ${badgeBlocking.bg} ${badgeBlocking.text}`}>
                {ASK_LINE_WORDS.malformed}
              </span>
            ) : (
              <UrgencyBlockPill urgency={block.urgency} />
            )}
            <strong className={textPrimaryOnSurface}>{ASK_LINE_WORDS.decision}</strong>
            {carded || block.malformed ? null : (
              <AskStateLabel
                look="pill"
                palette={tooltips ? "main" : "page"}
                resolution={undefined}
                state={block.state}
              />
            )}
          </span>
          {asked === undefined ? null : (
            <span
              className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:order-1 @max-ask-block-line:basis-full"
              data-dispatch-ask-asked=""
            >
              {asker === undefined ? (
                <span className="shrink-0">{ASK_RECORD_WORDS.asked}</span>
              ) : (
                <>
                  <TruncatedText className="min-w-0" title={asker.title}>
                    {`${ASK_LINE_WORDS.asked_by} `}
                    <AgentName actor={asked.author} inline />
                  </TruncatedText>
                  <Dot />
                </>
              )}
              <span className="shrink-0">
                <Timestamp at={asked.created_at} />
              </span>
            </span>
          )}
        </span>
        {copied === undefined ? null : (
          <CopyRefButton
            className="@max-ask-block-line:self-start"
            copiedMark
            failureIn={failureIn}
            route={copied}
          />
        )}
      </span>
      {children}
      {copied === undefined ? null : (
        <CopyFailureLine className="order-last basis-full" ref={setFailureIn} />
      )}
    </header>
  );
}

export const RECORD_DOT = (
  <span className="[-webkit-nbsp-mode:normal]" data-ask-record-dot="">
    {"\u00a0·\u00a0"}
  </span>
);

function AnswerOutcome({ ask }: { ask: AskWithTrees }): ReactNode {
  const { answer } = ask;
  if (answer === null) return null;
  return (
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
  );
}

function ResolvedOutcome({
  agentNames,
  ask,
  framed,
  renderText,
  resolution,
}: {
  agentNames: AgentNames;
  ask: AskWithTrees;
  framed: boolean;
  renderText: AskTextRenderer;
  resolution: NonNullable<AskWithTrees["resolution"]>;
}): ReactNode {
  const reason = askResolutionReason(resolution);
  return (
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
            source: askTextSource(ask),
            surface: "resolved-ask",
            tree: resolution.reason_tree,
            variant: "inline",
          })}
        </>
      )}
    </>
  );
}

export function RecordAskHeader({
  agentNames,
  ask,
  children,
  inBlock,
  lineTone,
  owner,
  palette,
  renderText,
}: {
  agentNames: AgentNames;
  ask: AskWithTrees;
  children: ReactNode;
  inBlock: boolean;
  lineTone: string;
  owner: DocumentOwner | undefined;
  palette: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  const framed = useContext(FramedAskHeaderContext);
  const { asker, attributes, copied } = useAskProvenance(ask, owner);
  const firstScreen = useTurnFirstScreen();
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  const resolution = ask.state === "resolved" ? ask.resolution : undefined;
  return (
    <div
      data-ask-header=""
      data-ask-state={ask.state}
      data-ask-urgency={ask.urgency}
      {...attributes}
    >
      {framed ? null : (
        <>
          <UrgencyNotch ask={ask} inBlock={inBlock} />
          <AskAnchorHeader
            ask={ask}
            inBlock={inBlock}
            palette={palette}
            tone={resolution === undefined ? "success" : "surface"}
          />
        </>
      )}
      {children}
      <div className={`mt-2 flex items-start gap-x-2 text-xs ${lineTone}`} data-ask-record-row="">
        <span
          className={`min-w-0 [&>[data-ask-state-label]]:mr-2 ${framed ? "[&>[data-ask-record-dot]:first-child]:hidden" : ""}`}
          {...firstScreen}
        >
          {framed ? null : (
            <>
              <AskStateLabel
                look="pill"
                palette={palette}
                resolution={ask.resolution}
                state={ask.state}
              />
              {asker === undefined ? null : (
                <>
                  <AskAgent actor={ask.author} agentNames={agentNames} inline />
                  {RECORD_DOT}
                </>
              )}
              {`${ASK_RECORD_WORDS.asked} `}
              <Timestamp at={ask.created_at} />
            </>
          )}
          {resolution === undefined ? (
            <AnswerOutcome ask={ask} />
          ) : (
            <ResolvedOutcome
              agentNames={agentNames}
              ask={ask}
              framed={framed}
              renderText={renderText}
              resolution={resolution}
            />
          )}
        </span>
        {framed || copied === undefined ? null : (
          <CopyRefButton className="shrink-0" copiedMark failureIn={failureIn} route={copied} />
        )}
      </div>
      {framed || copied === undefined ? null : (
        <CopyFailureLine className="mt-1" ref={setFailureIn} />
      )}
    </div>
  );
}
