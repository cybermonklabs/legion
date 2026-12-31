import { type ComponentProps, type ReactNode, useState } from "react";

import type { Ask, AskRead, AskUrgency } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { UrgencyWord } from "../../components/list/urgency";
import { Dot } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { pageKindTag } from "../../theme/classes";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { RewriteBadge, RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { AgentName, useAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import type { DocumentOwner } from "../refs/routes";
import { AskAsker } from "./AskAsker";
import { AskStateLabel, askStateLabel, CopyFailureLine, useAskProvenance } from "./AskHeader";
import { AskAgent } from "./ask-agent";
import { ASK_APPROVAL_WORDS, ASK_LINE_WORDS } from "./ask-body-words";
import { authored, ownPart, ownWords, type TextMarks } from "./ask-text";
import { useCardLineFit } from "./card-line-fit";

export interface AskLead {
  readonly approval: boolean;
  readonly urgency: AskUrgency | undefined;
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
  agentNames,
  ask,
  children,
  lead,
  marks,
  owner,
  rewrite,
  thread,
}: {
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
    <AskAsker
      ask={ask}
      label={askerName(name)}
      onOpenChange={setAskerOpen}
      open={askerOpen}
      thread={thread}
    />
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
              control={control}
              kind="control"
            />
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
                {rewrite === undefined ? null : tooltips ? (
                  <span className={`${BADGE_BOX} empty:hidden`}>
                    <RewriteBadge {...rewrite} />
                  </span>
                ) : (
                  <span className={BADGE_ROOM}>
                    <RewriteBadgeSizes box={BADGE_BOX} ref={fit.parts.sizes} />
                    <span className={`${BADGE_BOX} empty:hidden`}>
                      <RewriteBadge {...rewrite} />
                    </span>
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
