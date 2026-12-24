import { type ReactNode, useContext, useState } from "react";

import type { Ask, AskResolution, AskUrgency } from "../../api/types";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { Dot } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import {
  askBlockPill,
  badgeHigh,
  badgeLow,
  badgeMed,
  pageFailedText,
  pageLabelChip,
  pagePaperBg,
  pageStateText,
} from "../../theme/classes";
import {
  badgeBlocking,
  pageQuietText,
  surfaceBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { askUrgency } from "../inbox/ask-urgency";
import { RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { ReadingViewSlotsContext, StripMark } from "../inbox/reading-view-slots";
import { AgentName, useAgentText } from "../refs/AgentName";
import { askResolutionBadge } from "../refs/actor";
import { CUT_LINE_INK_MUTED_STRONG } from "../refs/byline-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { CutByline } from "../refs/CutByline";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { SessionNameBoxContext } from "../refs/SessionName";
import { Timestamp } from "../refs/Timestamp";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskAgent } from "./ask-agent";
import { ASK_LINE_WORDS, ASK_RECORD_WORDS, ASK_SHARED_WORDS } from "./ask-body-words";
import { type AskPalette, authored, ownPart, ownWords, type TextMarks } from "./ask-text";
import { useCardLineFit } from "./card-line-fit";

export type AskHeaderPlace = "answered" | "block" | "card" | "resolved";

export interface AskHeaderBlock {
  readonly malformed: boolean;
  readonly state: string;
  readonly urgency: AskUrgency;
}

export interface AskHeaderProps {
  agentNames?: AgentNames;
  ask?: Ask;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  badge?: ReactNode;
  block?: AskHeaderBlock;
  carded?: boolean;
  children?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  control?: (name: ReactNode) => ReactNode;
  inBlock?: boolean;
  labelTone?: string;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  leading?: ReactNode;
  lineTone?: string;
  marks?: TextMarks;
  owner?: DocumentOwner;
  palette?: AskPalette;
  place: AskHeaderPlace;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  trailing?: ReactNode;
}

const PILL_CLASS = "rounded-full px-2 py-0.5 text-[10px] font-semibold tracking-wide uppercase";

const URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: badgeBlocking.text,
  high: badgeHigh.text,
  low: badgeLow.text,
  med: badgeMed.text,
};

const ON_PAGE = {
  notch: pagePaperBg,
  quiet: pageQuietText,
  state: pageLabelChip,
} as const;

const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageStateText.waiting,
  low: pageQuietText,
  med: "text-page-question",
};

function hasUrgencyNotch(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  return !inBlock && (ask.urgency === "blocking" || ask.urgency === "high");
}

export function useNotchRoom(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  return hasUrgencyNotch(ask, inBlock) && !inReadingView;
}

export function AskUrgencyNotch({
  ask,
  inBlock,
}: {
  ask: Pick<Ask, "urgency">;
  inBlock: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const dense = useContext(ReadingViewSlotsContext) !== null;
  if (!hasUrgencyNotch(ask, inBlock)) return null;
  const urgency = askUrgency(ask.urgency);
  const notchClass = `rounded px-1.5 text-[10px] leading-4 font-semibold tracking-wide uppercase ${tooltips ? `${surfaceBg} ${URGENCY_NOTCH_TEXT[urgency]}` : `${ON_PAGE.notch} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`}`;
  const notch = (
    <span
      aria-hidden="true"
      className={dense ? notchClass : `absolute -top-2 left-3 ${notchClass}`}
      data-ask-urgency-notch=""
    >
      {ASK_SHARED_WORDS.urgency[urgency].toUpperCase()}
    </span>
  );
  return dense ? <StripMark>{notch}</StripMark> : notch;
}

interface AskHeaderAsker {
  readonly label: string;
  readonly title: string;
}

export function AskHeader(props: AskHeaderProps): ReactNode {
  const { ask, carded = false } = props;
  return ask !== undefined && !carded && (ask.author.kind === "session" || ask.author.id !== "") ? (
    <NamedAskHeader {...props} ask={ask} />
  ) : (
    <DrawnAskHeader {...props} asker={undefined} />
  );
}

function NamedAskHeader(props: AskHeaderProps & { ask: Ask }): ReactNode {
  const agentText = useAgentText(props.ask.author);
  const { author } = props.ask;
  const label = agentText.author(author);
  return (
    <DrawnAskHeader
      {...props}
      asker={{
        label,
        title: author.kind === "session" ? `${label} · ${author.id}` : label,
      }}
    />
  );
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

interface AskHeaderFacts {
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly askedAt: ReactNode;
  readonly attributes: Record<string, string>;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly copy: (className: string, failureIn: Element | null) => ReactNode;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly notch: ReactNode;
  readonly provenance: boolean;
  readonly stateLabel: {
    readonly attributes: Record<string, string>;
    readonly words: string;
  } | null;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly urgencyPill: ReactNode;
}

function askHeaderFacts(
  { ask, block, carded = false, inBlock = false, marks, owner }: AskHeaderProps,
  asker: AskHeaderAsker | undefined
): AskHeaderFacts {
  const reference = ask === undefined ? undefined : itemRoute("ask", ask, owner);
  const urgency = block?.urgency ?? ask?.urgency;
  const state = block?.state ?? ask?.state;
  const provenance = ask !== undefined && !carded;
  const copied = provenance ? reference : undefined;

  const attributes: Record<string, string> = { "data-ask-header": "" };
  if (urgency !== undefined) attributes["data-ask-urgency"] = urgency;
  if (state !== undefined) attributes["data-ask-state"] = state;
  if (provenance && ask !== undefined) attributes["data-ask-at"] = ask.created_at;
  if (asker !== undefined) attributes["data-ask-asker"] = asker.label;
  if (copied !== undefined) attributes["data-ask-copy"] = buildDispatchReference(copied);

  const urgencyPill =
    block === undefined ? null : block.malformed ? (
      <span className={`${PILL_CLASS} ${badgeBlocking.bg} ${badgeBlocking.text}`}>
        {ASK_LINE_WORDS.malformed}
      </span>
    ) : (
      <span
        className={`${PILL_CLASS} ${askBlockPill[block.urgency].bg} ${askBlockPill[block.urgency].text}`}
        data-dispatch-ask-pill={block.urgency}
      >
        {ASK_SHARED_WORDS.urgency[block.urgency]}
      </span>
    );
  const notch = ask === undefined ? null : <AskUrgencyNotch ask={ask} inBlock={inBlock} />;
  const resolution = block === undefined ? ask?.resolution : undefined;
  const labelAttributes: Record<string, string> = { "data-ask-state-label": "" };
  if (state === "resolved" && resolution !== undefined) {
    labelAttributes["data-testid"] = "ask-resolution-badge";
  }
  const stateLabel =
    state === undefined || carded || block?.malformed === true
      ? null
      : {
          attributes: { ...labelAttributes, ...marks?.pageChrome },
          words: askStateLabel(state, resolution),
        };

  return {
    askedAt: ask === undefined ? null : <Timestamp at={ask.created_at} />,
    attributes,
    copy: (className, failureIn) =>
      copied === undefined ? null : (
        <CopyRefButton
          className={className}
          copiedMark={true}
          failureIn={failureIn}
          route={copied}
        />
      ),
    notch,
    provenance,
    stateLabel,
    urgencyPill,
  };
}

type PlaceProps = AskHeaderProps & {
  asker: AskHeaderAsker | undefined;
  facts: AskHeaderFacts;
  tooltips: boolean;
};

function DrawnAskHeader(props: AskHeaderProps & { asker: AskHeaderAsker | undefined }): ReactNode {
  const tooltips = useTooltips();
  const facts = askHeaderFacts(props, props.asker);
  if (props.place === "block") {
    return <BlockAskHeader {...props} facts={facts} tooltips={tooltips} />;
  }
  if (props.place === "card") {
    return <CardAskHeader {...props} facts={facts} tooltips={tooltips} />;
  }
  return <RecordAskHeader {...props} facts={facts} tooltips={tooltips} />;
}

function BlockAskHeader({ ask, asker, facts, leading, tooltips, trailing }: PlaceProps): ReactNode {
  const author = ask?.author;
  const labelBox = useInboxOpenElementTiming();
  const labelClass = `inline-block rounded-full px-2.5 py-1 text-xs font-medium ${tooltips ? `${badgeLow.bg} ${badgeLow.text}` : ON_PAGE.state}`;
  const cutsName = labelBox !== undefined && author?.kind === "session";
  const { copy, failureLine } = useCopyControl(
    facts,
    "@max-ask-block-line:self-start",
    "basis-full order-last"
  );
  return (
    <header
      className={`@container mb-3 flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm ${textMutedOnSurfaceMuted}`}
      {...facts.attributes}
    >
      <span className="flex min-w-0 items-center gap-x-2 whitespace-nowrap @max-ask-block-line:contents">
        <span className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:contents">
          <span className="flex shrink-0 items-baseline gap-x-2 @max-ask-block-line:flex-1 @max-ask-block-line:flex-wrap @max-ask-block-line:gap-y-1 @max-ask-block-line:self-center">
            {facts.urgencyPill}
            {leading}
            {facts.stateLabel === null ? null : labelBox === undefined ? (
              <span className={labelClass} {...facts.stateLabel.attributes}>
                {facts.stateLabel.words}
              </span>
            ) : (
              <InboxOpenTextBox
                attributes={{ ...facts.stateLabel.attributes, [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}
                className={labelClass}
                identifier={labelBox}
                shows={[facts.stateLabel.words]}
              >
                {facts.stateLabel.words}
              </InboxOpenTextBox>
            )}
          </span>
          {!facts.provenance || author === undefined ? null : (
            <span
              className="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:order-1 @max-ask-block-line:basis-full"
              data-dispatch-ask-asked=""
            >
              {asker === undefined ? (
                <span className="shrink-0">{ASK_RECORD_WORDS.asked}</span>
              ) : (
                <>
                  <CutByline
                    actor={author}
                    className="truncate min-w-0"
                    cuts={cutsName}
                    ink={CUT_LINE_INK_MUTED_STRONG}
                    keepsName
                    title={asker.title}
                    words={`${ASK_LINE_WORDS.asked_by} `}
                  />
                  <Dot />
                </>
              )}
              <span className="shrink-0">{facts.askedAt}</span>
            </span>
          )}
        </span>
        {copy}
      </span>
      {trailing}
      {failureLine}
    </header>
  );
}

const FAILURE_LINE = "text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden";

function useCopyControl(
  facts: AskHeaderFacts,
  className: string,
  place: string
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
): { copy: ReactNode; failureLine: ReactNode } {
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  const copy = facts.copy(className, failureIn);
  return {
    copy,
    failureLine:
      copy === null ? null : (
        <div className={`${FAILURE_LINE} ${place}`} data-ask-copy-failure="" ref={setFailureIn} />
      ),
  };
}

const CLIPPED_START = "[clip-path:inset(-64px_-64px_-64px_-2px)]";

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
  left: linePart(
    "contents",
    `${CLIPPED_START} @max-[32rem]/ask-body:[clip-path:none] @min-[32rem]/ask-body:flow-root`
  ),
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
    `${CLIPPED_START} @max-[32rem]/ask-body:[clip-path:none] @min-[32rem]/ask-body:flex @min-[32rem]/ask-body:min-w-0 @min-[32rem]/ask-body:flex-wrap @min-[32rem]/ask-body:items-start @min-[32rem]/ask-body:gap-x-3`
  ),
} as const satisfies Record<string, LinePart>;

function AskerName({
  children,
  className,
  title,
}: {
  children: ReactNode;
  className: string;
  title: string | undefined;
}): ReactNode {
  const box = useContext(SessionNameBoxContext);
  return box === undefined ? (
    <span className={className} data-ask-asker-name="" title={title}>
      {children}
    </span>
  ) : (
    <InboxOpenTextBox
      attributes={{ "data-ask-asker-name": "", title }}
      className={className}
      {...box}
    >
      {children}
    </InboxOpenTextBox>
  );
}

function CardAskHeader({
  agentNames = "live",
  ask,
  asker,
  badge,
  children,
  control,
  facts,
  leading,
  marks,
  tooltips,
}: PlaceProps): ReactNode {
  const agentText = useAgentText(ask?.author);
  const firstScreen = useTurnFirstScreen();
  const author = ask?.author;
  const session = author?.kind === "session" ? author : undefined;
  const dot = ownPart(marks, <Dot />);
  const leads = leading !== null && leading !== undefined;
  const fit = useCardLineFit({ badged: badge != null, led: leads, whole: !tooltips });
  const lines = leads ? LED : UNLED;
  const slot = fit.stacked ? 0 : 1;
  const askerPart = `max-w-max ${lines.asker[slot]}`;
  const askerName = (name: ReactNode, part = "") => (
    <AskerName
      className={
        tooltips
          ? `min-w-4 line-clamp-1 whitespace-normal text-start [overflow-wrap:anywhere] ${LINE_WORDS} ${part}`
          : `min-w-0 text-start [overflow-wrap:anywhere] ${LINE_WORDS}`
      }
      title={tooltips ? (asker?.title ?? ASK_LINE_WORDS.asked) : undefined}
    >
      {name}
    </AskerName>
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
    author === undefined
      ? null
      : asker === undefined || control === undefined
        ? askerName(
            asker === undefined ? (
              ownWords(marks, ASK_LINE_WORDS.asked)
            ) : (
              <AskAgent actor={author} agentNames={agentNames} marks={marks} />
            ),
            askerPart
          )
        : session !== undefined && agentNames === "live"
          ? sessionName(
              <AgentName
                actor={session}
                className={`flex min-h-(--copy-box) min-w-0 items-center ${tooltips ? "whitespace-pre" : "whitespace-pre-wrap"}`}
                control={(name) => control(askerName(name))}
                kind="control"
              />
            )
          : sessionName(
              control(
                askerName(
                  session !== undefined ? (
                    authored(marks, agentText.label(session))
                  ) : (
                    <AskAgent actor={author} agentNames={agentNames} marks={marks} />
                  )
                )
              )
            );
  const label = facts.stateLabel;
  const labelled = label !== null || facts.provenance;
  const { copy, failureLine } = useCopyControl(facts, "shrink-0", "mt-1 basis-full");
  const labelBox = useInboxOpenElementTiming();
  const labelClass = `inline-block shrink-0 rounded-full px-1 text-xs leading-5 font-medium ${tooltips ? `${badgeLow.bg} ${badgeLow.text}` : ON_PAGE.state}`;
  return (
    <div className="flex flex-wrap" data-ask-card-row="" {...facts.attributes}>
      {}
      <div
        className={`min-w-0 text-xs leading-(--copy-box) ${lines.end[slot]} ${tooltips ? `shrink-0 whitespace-nowrap ${textMutedOnSurface}` : ON_PAGE.quiet}`}
        data-ask-card-end=""
        data-quote-skip=""
        ref={fit.parts.end}
      >
        <span className={lines.left[slot]}>
          {leads && labelled ? (
            <span
              aria-hidden="true"
              className={`invisible float-right ml-1 h-(--copy-box) items-center gap-x-1 ${LED.room[slot]}`}
              ref={fit.parts.room}
            >
              {label === null ? null : (
                <>
                  <span className="before:content-['·']" />
                  <span
                    className="px-1 font-medium before:content-[attr(data-label)]"
                    data-label={label.words}
                  />
                </>
              )}
              {copy === null ? null : <span className="w-(--copy-box)" />}
            </span>
          ) : null}
          {leads ? (
            <span
              className={`flex flex-wrap items-center gap-x-1 ${LEADING_WORDS} ${LED.kind[slot]}`}
              ref={fit.parts.kind}
            >
              {leading}
            </span>
          ) : null}
          {!facts.provenance || ask === undefined ? null : (
            <span
              className={`flex min-w-0 items-start ${lines.asked[slot]} ${tooltips ? lines.askedTips[slot] : ""}`}
              data-ask-card-asked=""
              ref={fit.parts.asked}
            >
              {leads ? <span className={`${SEPARATOR} ${LED.hidden[slot]}`}>{dot}</span> : null}
              {}
              <span
                className={`flex min-w-0 grow gap-x-3 ${tooltips ? "items-center" : "items-start"} ${fit.split ? "flex-wrap" : ""} ${CLIPPED_START}`}
                ref={fit.parts.line}
              >
                {named}
                {}
                <span
                  className={`flex items-start ${tooltips ? "shrink-0 whitespace-nowrap" : "min-w-0"} ${fit.split ? "basis-full" : ""}`}
                >
                  <span className={`${SEPARATOR} ${fit.split ? "hidden" : ""}`}>{dot}</span>
                  {}
                  {tooltips ? (
                    <Timestamp
                      at={ask.created_at}
                      className="shrink-0"
                      elementTiming={firstScreen.elementtiming}
                      shortUnder="ask-body"
                    />
                  ) : (
                    <Timestamp
                      at={ask.created_at}
                      className={LINE_WORDS}
                      elementTiming={firstScreen.elementtiming}
                    />
                  )}
                  {badge == null ? null : tooltips ? (
                    <span className={`${BADGE_BOX} empty:hidden`}>{badge}</span>
                  ) : (
                    <span className={BADGE_ROOM}>
                      <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} />
                      <span className={`${BADGE_BOX} empty:hidden`}>{badge}</span>
                    </span>
                  )}
                </span>
              </span>
            </span>
          )}
        </span>
        {!labelled ? null : (
          <span
            className={`flex shrink-0 items-center gap-x-1 ${lines.label[slot]}`}
            ref={fit.parts.label}
          >
            {label === null ? null : (
              <>
                {leads ? (
                  dot
                ) : (
                  <span className={UNLED.labelDot[slot]} ref={fit.parts.dot}>
                    {dot}
                  </span>
                )}
                {labelBox === undefined ? (
                  <span className={labelClass} {...label.attributes}>
                    {label.words}
                  </span>
                ) : (
                  <InboxOpenTextBox
                    attributes={{ ...label.attributes, [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}
                    className={labelClass}
                    identifier={labelBox}
                    shows={[label.words]}
                  >
                    {label.words}
                  </InboxOpenTextBox>
                )}
              </>
            )}
            {copy}
          </span>
        )}
        {!facts.provenance || ask === undefined || badge == null ? null : (
          <span aria-hidden="true" className={LINE_SIZES} ref={fit.parts.strip}>
            <span className={WIDE_GAP} ref={fit.parts.gap} />
            {tooltips ? <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} /> : null}
          </span>
        )}
      </div>
      {failureLine}
      {children}
    </div>
  );
}

export const RECORD_DOT = <span className="[-webkit-nbsp-mode:normal]">{"\u00a0·\u00a0"}</span>;

function RecordAskHeader({
  agentNames = "live",
  ask,
  asker,
  children,
  facts,
  inBlock = false,
  labelTone = `${badgeLow.bg} ${badgeLow.text}`,
  lineTone = textMutedOnSurface,
  palette = "main",
  place,
  trailing,
}: PlaceProps): ReactNode {
  const author = ask?.author;
  const firstScreen = useTurnFirstScreen();
  const labelBox = useInboxOpenElementTiming();
  const labelClass = `inline-block rounded-full px-2.5 py-1 text-xs font-medium ${labelTone}`;
  const { copy, failureLine } = useCopyControl(facts, "shrink-0", "mt-1");
  return (
    <div {...facts.attributes}>
      {facts.notch}
      {ask === undefined ? null : (
        <AskAnchorHeader
          ask={ask}
          inBlock={inBlock}
          palette={palette}
          tone={place === "answered" ? "success" : "surface"}
        />
      )}
      {children}
      {/* biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open */}
      <div className={`mt-2 flex items-start gap-x-1.5 text-xs ${lineTone}`} data-ask-record-row="">
        {/* biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open */}
        <span className="min-w-0 [&>[data-ask-state-label]]:mr-1.5" {...firstScreen}>
          {facts.stateLabel === null ? null : labelBox === undefined ? (
            <span className={labelClass} {...facts.stateLabel.attributes}>
              {facts.stateLabel.words}
            </span>
          ) : (
            <InboxOpenTextBox
              attributes={facts.stateLabel.attributes}
              className={labelClass}
              identifier={labelBox}
              shows={[facts.stateLabel.words]}
            >
              {facts.stateLabel.words}
            </InboxOpenTextBox>
          )}
          {!facts.provenance || author === undefined ? null : (
            <>
              {asker === undefined ? null : (
                <>
                  <AskAgent actor={author} agentNames={agentNames} inline />
                  {RECORD_DOT}
                </>
              )}
              {`${ASK_RECORD_WORDS.asked} `}
              {facts.askedAt}
            </>
          )}
          {trailing}
        </span>
        {copy}
      </div>
      {failureLine}
    </div>
  );
}
