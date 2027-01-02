import type { Ask, AskRead, AskResolution, AskUrgency, AskWithTrees } from "@legion/contracts";
import { actorActText } from "@legion/contracts/actor-label";
import { type ComponentProps, type ReactNode, type Ref, useContext, useState } from "react";
import { Timestamp } from "../../components/list/age";
import {
  BLOCK_PILL_CLASS,
  hasUrgencyNotch,
  UrgencyBlockPill,
  UrgencyNotch,
  UrgencyWord,
} from "../../components/list/urgency";
import { Dot } from "../../components/RowMarks";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { badgeLow, pageKindTag, pageLabelChip, textPrimaryOnSurface } from "../../theme/classes";
import {
  badgeBlocking,
  pageQuietText,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { RewriteBadge, RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { ReadingViewSlotsContext } from "../inbox/reading-view-slots";
import { AgentName, useAgentText } from "../refs/AgentName";
import { askResolutionBadge, askResolutionReason } from "../refs/actor";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import { AskAnchorHeader } from "./AskAnchorLink";
import type { AskAsker } from "./AskAsker";
import { AskAgent, AskResolutionActor } from "./ask-agent";
import { ASK_APPROVAL_WORDS, ASK_LINE_WORDS, ASK_RECORD_WORDS } from "./ask-body-words";
import {
  type AskPalette,
  type AskTextRenderer,
  authored,
  ownPart,
  ownWords,
  type TextMarks,
} from "./ask-text";
import { useCardLineFit } from "./card-line-fit";

export interface AskHeaderBlock {
  readonly malformed: boolean;
  readonly state: string | undefined;
  readonly urgency: AskUrgency;
}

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
            {carded || block.malformed ? null : block.state === undefined ? (
              <span
                aria-hidden="true"
                className="inline-block py-1 text-xs before:content-['\200b']"
              />
            ) : (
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

export interface AskLead {
  readonly approval: boolean;
  readonly urgency: AskUrgency | undefined;
}

const CLIPPED_START = "[clip-path:inset(-64px_-64px_-64px_-2px)]";

const LEFT_CLIP = `${CLIPPED_START} @max-[32rem]/ask-body:[clip-path:none]`;

const SEPARATOR = "-ml-2 mr-1 w-1 shrink-0 text-center";

const LINE_WORDS = "leading-6 my-[calc((var(--copy-box)_-_1.5rem)/2)]";

const LEADING_WORDS = "leading-6 mt-[calc((var(--copy-box)_-_1.5rem)/2)]";

const KIND_GAP = "@min-[32rem]/ask-body:mr-3";

const WIDE_GAP = `hidden @min-[32rem]/ask-body:block ${KIND_GAP}`;

const BADGE_BOX = "ml-1 flex h-(--copy-box) shrink-0 items-center";

const BADGE_ROOM = "grid *:col-start-1 *:row-start-1";

const LINE_SIZES = "pointer-events-none invisible absolute inset-x-0 top-0 h-0 overflow-hidden";

type LinePart = readonly [rows: string, responsive: string];

function linePart(rows: string, wide: string): LinePart {
  return [rows, `${rows} ${wide}`];
}

const NARROW_ASKED = "col-span-full row-start-2 w-full max-w-none";
const NARROW_END = "relative grid basis-full grid-cols-[minmax(0,1fr)_auto]";
const NARROW_LABEL = "col-start-2 row-start-1 min-h-(--copy-box)";

const LED = {
  asked: linePart(NARROW_ASKED, "@min-[32rem]/ask-body:w-auto @min-[32rem]/ask-body:min-w-min"),
  askedTips: linePart(
    "",
    "@min-[32rem]/ask-body:max-w-max @min-[32rem]/ask-body:grow @min-[32rem]/ask-body:basis-[min-content]"
  ),
  asker: linePart("grow basis-[min-content]", ""),
  end: linePart(NARROW_END, "@min-[32rem]/ask-body:block"),
  hidden: linePart("hidden", "@min-[32rem]/ask-body:inline"),
  kind: linePart(
    "col-start-1 row-start-1 self-start",
    `@min-[32rem]/ask-body:float-left ${KIND_GAP} @min-[32rem]/ask-body:mb-[calc((var(--copy-box)_-_1.5rem)/2)]`
  ),
  label: linePart(
    NARROW_LABEL,
    "@min-[32rem]/ask-body:absolute @min-[32rem]/ask-body:top-0 @min-[32rem]/ask-body:right-0 @min-[32rem]/ask-body:min-h-0"
  ),
  left: linePart("contents", `${LEFT_CLIP} @min-[32rem]/ask-body:flow-root`),
  room: linePart("hidden", "@min-[32rem]/ask-body:flex"),
} as const satisfies Record<string, LinePart>;

const UNLED = {
  asked: linePart(NARROW_ASKED, "@min-[32rem]/ask-body:w-auto"),
  askedTips: LED.askedTips,
  asker: linePart(LED.asker[0], "@min-[32rem]/ask-body:grow-0 @min-[32rem]/ask-body:basis-auto"),
  end: linePart(`${NARROW_END} items-start gap-x-1`, "@min-[32rem]/ask-body:flex"),
  label: linePart(`ml-auto ${NARROW_LABEL}`, "@min-[32rem]/ask-body:min-h-0"),
  labelDot: linePart("hidden", "@min-[32rem]/ask-body:contents"),
  left: linePart(
    LED.left[0],
    `${LEFT_CLIP} @min-[32rem]/ask-body:flex @min-[32rem]/ask-body:min-w-0 @min-[32rem]/ask-body:flex-wrap @min-[32rem]/ask-body:items-start @min-[32rem]/ask-body:gap-x-3`
  ),
} as const satisfies Record<string, LinePart>;

function LeadWords({ lead, marks }: { lead: AskLead; marks: TextMarks | undefined }): ReactNode {
  const dot = ownPart(marks, <Dot />);
  return (
    <>
      {lead.approval ? (
        <>
          <span className="shrink-0 font-semibold" {...marks?.pageChrome}>
            {ASK_APPROVAL_WORDS.requested}
          </span>
          {dot}
        </>
      ) : null}
      {lead.urgency === undefined ? null : (
        <>
          <UrgencyWord urgency={lead.urgency} {...marks?.pageChrome} />
          {dot}
        </>
      )}
      <span className={`shrink-0 font-semibold ${pageKindTag.question}`} {...marks?.pageChrome}>
        {ASK_LINE_WORDS.kind}
      </span>
    </>
  );
}

export function CardAskHeader({
  Asker,
  agentNames,
  ask,
  children,
  lead,
  marks,
  owner,
  rewrite,
  thread,
}: {
  Asker: typeof AskAsker;
  agentNames: AgentNames;
  ask: Ask;
  children?: ReactNode;
  lead?: AskLead;
  marks?: TextMarks;
  owner: DocumentOwner | undefined;
  rewrite?: ComponentProps<typeof RewriteBadge>;
  thread: AskRead | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const agentText = useAgentText(ask.author);
  const firstScreen = useTurnFirstScreen();
  const { asker, attributes, copied } = useAskProvenance(ask, owner);
  const [askerOpen, setAskerOpen] = useState(false);
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  const { author } = ask;
  const session = author.kind === "session" ? author : undefined;
  const dot = ownPart(marks, <Dot />);
  const badge =
    rewrite === undefined ? null : (
      <span className={`${BADGE_BOX} empty:hidden`}>
        <RewriteBadge {...rewrite} />
      </span>
    );
  const leads = lead !== undefined;
  const fit = useCardLineFit({ badged: rewrite !== undefined, led: leads, whole: !tooltips });
  const lines = leads ? LED : UNLED;
  const slot = fit.stacked ? 0 : 1;
  const askerPart = `max-w-max ${lines.asker[slot]}`;
  const askerName = (name: ReactNode, part = "") => (
    <span
      className={
        tooltips
          ? `min-w-4 line-clamp-1 whitespace-normal text-start [overflow-wrap:anywhere] ${LINE_WORDS} ${part}`
          : `min-w-0 text-start [overflow-wrap:anywhere] ${LINE_WORDS}`
      }
      data-ask-asker-name=""
      title={tooltips ? (asker?.title ?? ASK_LINE_WORDS.asked) : undefined}
    >
      {name}
    </span>
  );
  const control = (name: ReactNode) => (
    <Asker ask={ask} onOpenChange={setAskerOpen} open={askerOpen} thread={thread}>
      {askerName(name)}
    </Asker>
  );
  const sessionParts =
    "[&>[data-agent-name]>button]:min-w-min [&>[data-agent-name]>a]:shrink-0 [&>[data-agent-name]>[data-agent-attribution]]:min-w-3 [&>[data-agent-name]>[data-agent-attribution]]:line-clamp-1 [&>[data-agent-name]>[data-agent-attribution]]:whitespace-pre-wrap";
  const sessionName = (name: ReactNode) =>
    tooltips ? (
      <span className={`flex min-h-(--copy-box) items-center ${sessionParts} ${askerPart}`}>
        {name}
      </span>
    ) : (
      name
    );
  const named =
    asker === undefined
      ? askerName(ownWords(marks, ASK_LINE_WORDS.asked), askerPart)
      : session !== undefined && agentNames === "live"
        ? sessionName(
            <AgentName
              actor={session}
              className={`flex min-h-(--copy-box) min-w-0 items-center ${tooltips ? "whitespace-pre" : "whitespace-pre-wrap"}`}
              kind="control"
            >
              {control}
            </AgentName>
          )
        : sessionName(
            control(
              session !== undefined ? (
                authored(marks, agentText.label(session))
              ) : (
                <AskAgent actor={author} agentNames={agentNames} marks={marks} />
              )
            )
          );
  return (
    <div
      className="flex flex-wrap"
      data-ask-card-row=""
      data-ask-header=""
      data-ask-state={ask.state}
      data-ask-urgency={ask.urgency}
      {...attributes}
    >
      <div
        className={`min-w-0 text-xs leading-(--copy-box) ${lines.end[slot]} ${tooltips ? `shrink-0 whitespace-nowrap ${textMutedOnSurface}` : pageQuietText}`}
        data-ask-card-end=""
        data-quote-skip=""
        ref={fit.parts.end}
      >
        <span className={lines.left[slot]}>
          {lead === undefined ? null : (
            <>
              <span
                aria-hidden="true"
                className={`invisible float-right ml-1 h-(--copy-box) items-center gap-x-1 ${LED.room[slot]}`}
                ref={fit.parts.room}
              >
                <span className="before:content-['·']" />
                <span
                  className="px-1 font-medium before:content-[attr(data-label)]"
                  data-label={askStateLabel(ask.state, ask.resolution)}
                />
                {copied === undefined ? null : <span className="w-(--copy-box)" />}
              </span>
              <span
                className={`flex flex-wrap items-center gap-x-1 ${LEADING_WORDS} ${LED.kind[slot]}`}
                ref={fit.parts.kind}
              >
                <LeadWords lead={lead} marks={marks} />
              </span>
            </>
          )}
          <span
            className={`flex min-w-0 items-start ${lines.asked[slot]} ${tooltips ? lines.askedTips[slot] : ""}`}
            data-ask-card-asked=""
            ref={fit.parts.asked}
          >
            {leads ? <span className={`${SEPARATOR} ${LED.hidden[slot]}`}>{dot}</span> : null}
            <span
              className={`flex min-w-0 grow gap-x-3 ${tooltips ? "items-center" : "items-start"} ${fit.split ? "flex-wrap" : ""} ${CLIPPED_START}`}
              ref={fit.parts.line}
            >
              {named}
              <span
                className={`flex items-start ${tooltips ? "shrink-0 whitespace-nowrap" : "min-w-0"} ${fit.split ? "basis-full" : ""}`}
              >
                <span className={`${SEPARATOR} ${fit.split ? "hidden" : ""}`}>{dot}</span>
                <Timestamp
                  at={ask.created_at}
                  className={tooltips ? "shrink-0" : LINE_WORDS}
                  elementTiming={firstScreen.elementtiming}
                  shortUnder={tooltips ? "ask-body" : undefined}
                />
                {badge === null || tooltips ? (
                  badge
                ) : (
                  <span className={BADGE_ROOM}>
                    <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} />
                    {badge}
                  </span>
                )}
              </span>
            </span>
          </span>
        </span>
        <span
          className={`flex shrink-0 items-center gap-x-1 ${lines.label[slot]}`}
          ref={fit.parts.label}
        >
          {leads ? (
            dot
          ) : (
            <span className={UNLED.labelDot[slot]} ref={fit.parts.dot}>
              {dot}
            </span>
          )}
          <AskStateLabel
            look="line"
            marks={marks}
            palette={tooltips ? "main" : "page"}
            resolution={ask.resolution}
            state={ask.state}
          />
          {copied === undefined ? null : (
            <CopyRefButton className="shrink-0" copiedMark failureIn={failureIn} route={copied} />
          )}
        </span>
        {rewrite === undefined ? null : (
          <span aria-hidden="true" className={LINE_SIZES} ref={fit.parts.strip}>
            <span className={WIDE_GAP} ref={fit.parts.gap} />
            {tooltips ? <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} /> : null}
          </span>
        )}
      </div>
      {copied === undefined ? null : (
        <CopyFailureLine className="mt-1 basis-full" ref={setFailureIn} />
      )}
      {children}
    </div>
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
  framed,
  inBlock,
  lineTone,
  owner,
  palette,
  renderText,
}: {
  agentNames: AgentNames;
  ask: AskWithTrees;
  children: ReactNode;
  framed: boolean;
  inBlock: boolean;
  lineTone: string;
  owner: DocumentOwner | undefined;
  palette: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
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
      {framed && resolution === undefined ? null : (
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
      )}
      {framed || copied === undefined ? null : (
        <CopyFailureLine className="mt-1" ref={setFailureIn} />
      )}
    </div>
  );
}
