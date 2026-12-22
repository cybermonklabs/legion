import { useId, useLayoutEffect, useRef, useState } from "react";
import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person } from "../forms/Person";
import { Urgency } from "../forms/Priority";
import { Status } from "../forms/Status";
import { Time } from "../forms/Time";
import type {
  KindValue,
  PersonValue,
  PriorityLevel,
  PriorityValue,
  StatusValue,
  TimeValue,
} from "../forms/types";
import { buttonLook, PressButton } from "../ui/Button";
import {
  Combobox,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  ComboboxTrigger,
} from "../ui/Combobox";
import { CONTROL_FACE, CONTROL_ROW } from "../ui/control-size";
import { Icon } from "../ui/Icon";
import { useTooltipsOn } from "../ui/TooltipsOff";
import {
  type ActionValue,
  type ButtonActionValue,
  PlaceActions,
  PlaceStatusMessage,
  type StatusMessageValue,
} from "./places";

export const CARD_HEADER_PLACES = [
  "issue",
  "urgency",
  "kind",
  "who",
  "time",
  "status",
  "actions",
] as const;
export type CardHeaderPlace = (typeof CARD_HEADER_PLACES)[number];

export type CardHeaderIssue =
  | {
      readonly kind: "issue";
      readonly issueKey: string;
      readonly title: string;
      readonly href: string;
    }
  | {
      readonly kind: "item";
      readonly itemKind?: KindValue;
      readonly title: string;
      readonly href?: string;
    };

export type CardHeaderWho =
  | {
      readonly author: PersonValue;
      readonly beforeAuthor?: string;
      readonly afterAuthor?: string;
      readonly to?: readonly PersonValue[];
      readonly avatar?: boolean;
    }
  | { readonly words: string };

const KIND_GLYPHS = {
  agent: "✦",
  approval: "✓",
  comment: "❝",
  decision: "◆",
  message: "✉\uFE0E",
  question: "?",
} as const;

export type CardHeaderKind = KindValue & { readonly kind: keyof typeof KIND_GLYPHS };

export type CardHeaderUrgency = PriorityValue & {
  readonly onPriorityChange: (level: PriorityLevel) => void;
  /** An inherited priority is shown on the face, but the picker selects the issue's own value. */
  readonly ownLevel?: PriorityLevel;
  readonly chevron?: boolean;
};

export type CardHeaderAction =
  | Exclude<ActionValue, ButtonActionValue>
  | (ButtonActionValue & { readonly compactIcon?: "snooze" | "pin"; readonly pressed?: boolean });

export type CardHeaderSnooze =
  | { readonly kind: "indefinite" }
  | { readonly kind: "until"; readonly at: TimeValue };

export interface CardHeaderStatus {
  readonly issue?: StatusValue & { readonly domain: "issue" };
  readonly record?: { readonly word: string; readonly version?: number };
  readonly wording?: StatusMessageValue;
  readonly write?: StatusMessageValue;
}

export interface CardHeaderProps {
  readonly issue?: CardHeaderIssue;
  /** The host sets phone-strip when it draws the issue in its own reading navigation. */
  readonly placement?: "head" | "phone-strip";
  readonly urgency?: CardHeaderUrgency;
  readonly kind?: CardHeaderKind;
  readonly who?: CardHeaderWho;
  readonly time?: TimeValue;
  readonly status?: CardHeaderStatus;
  readonly actions?: readonly CardHeaderAction[];
  readonly snooze?: CardHeaderSnooze;
}

function IssueTitle({ title }: { readonly title: string }) {
  const ref = useRef<HTMLSpanElement>(null);
  const [shown, setShown] = useState(title);
  useLayoutEffect(() => {
    const element = ref.current;
    const context = document.createElement("canvas").getContext("2d");
    if (element === null || context === null) return;
    const ends = Array.from(title.matchAll(/\S+(?=\s|$)/gu), (word) => word.index + word[0].length);
    const measure = () => {
      const room = element.clientWidth;
      if (room <= 0) return;
      const style = getComputedStyle(element);
      context.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      const spacing = Number.parseFloat(style.letterSpacing) || 0;
      const width = (words: string) =>
        context.measureText(words).width + Math.max(0, Array.from(words).length - 1) * spacing;
      if (width(title) <= room) {
        setShown(title);
        return;
      }
      let low = 0;
      let high = ends.length - 1;
      let fit = width("…") <= room ? "…" : "";
      while (low <= high) {
        const middle = Math.floor((low + high) / 2);
        const candidate = `${title.slice(0, ends[middle])}…`;
        if (width(candidate) <= room) {
          fit = candidate;
          low = middle + 1;
        } else high = middle - 1;
      }
      setShown(fit);
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(element);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [title]);
  return (
    <span
      className="w-0 min-w-0 flex-1 overflow-hidden whitespace-nowrap font-medium text-text"
      data-card-issue-title=""
      ref={ref}
    >
      {shown}
    </span>
  );
}
/** The host owns navigation, but the issue name uses the same word fit in either place. */
export function CardHeaderIssueName({
  issue,
  onStrip = false,
}: {
  readonly issue: CardHeaderIssue;
  readonly onStrip?: boolean;
}) {
  const tooltips = useTooltipsOn();
  const name = issue.kind === "issue" ? `${issue.issueKey} ${issue.title}`.trim() : issue.title;
  const words = (
    <>
      {issue.kind === "issue" ? (
        <span
          className={`shrink-0 whitespace-nowrap text-text-muted ${onStrip ? "max-w-full truncate text-xs" : ""}`}
          data-card-issue-key=""
        >
          {`${issue.issueKey}\u00A0`}
        </span>
      ) : issue.itemKind === undefined ? null : (
        <Kind value={issue.itemKind} />
      )}
      <IssueTitle title={issue.title} />
    </>
  );
  const face = `flex ${CONTROL_FACE} w-full min-w-0 items-center overflow-hidden rounded-sm text-sm`;
  return issue.href === undefined ? (
    <span className={face} title={tooltips ? name : undefined}>
      {words}
    </span>
  ) : (
    <Link aria-label={name} className={face} href={issue.href} title={tooltips ? name : undefined}>
      {words}
    </Link>
  );
}

const PRIORITIES = ["Unset", "P0", "P1", "P2", "P3"] as const;
const PRIORITY_LEVEL = { Unset: null, P0: 0, P1: 1, P2: 2, P3: 3 } as const;

function PriorityPlace({
  issueKey,
  value,
}: {
  readonly issueKey: string | undefined;
  readonly value: CardHeaderUrgency;
}) {
  const { level, inheritedFrom, ownLevel = level, chevron = true, onPriorityChange } = value;
  const source = useId();
  const word = level === null ? "No priority" : `P${level}`;
  const selected = ownLevel === null ? "Unset" : (`P${ownLevel}` as const);
  return (
    <Combobox<(typeof PRIORITIES)[number]>
      items={PRIORITIES}
      onValueChange={(choice) => {
        if (choice !== null && choice !== selected) onPriorityChange(PRIORITY_LEVEL[choice]);
      }}
      value={selected}
    >
      <ComboboxTrigger
        aria-describedby={inheritedFrom === undefined ? undefined : source}
        aria-label={`${issueKey === undefined ? "Priority" : `Priority of ${issueKey}`}: ${word}`}
        className={`${buttonLook("ghost", false)} gap-1! px-1! font-semibold`}
        render={<button type="button" />}
      >
        <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
          {level === 0 ? (
            <>
              <rect fill="currentColor" height="12" rx="3" width="12" x="1" y="1" />
              <path
                className="stroke-surface"
                d="M7 4v3.6M7 9.9v.1"
                strokeLinecap="round"
                strokeWidth="1.8"
              />
            </>
          ) : (
            <>
              <rect
                className={level === 1 || level === 2 ? "fill-current" : "fill-border-strong"}
                height="5"
                rx="1"
                width="3"
                x="1"
                y="8"
              />
              <rect
                className={level === 1 ? "fill-current" : "fill-border-strong"}
                height="8"
                rx="1"
                width="3"
                x="5.5"
                y="5"
              />
              <rect className="fill-border-strong" height="11" rx="1" width="3" x="10" y="2" />
            </>
          )}
        </svg>
        <span
          className={
            level === null
              ? "text-text-muted max-md:sr-only @max-[26rem]/cardhead:sr-only"
              : undefined
          }
        >
          {word}
        </span>
        {chevron ? (
          <span className="max-md:hidden @max-[26rem]/cardhead:hidden" data-priority-chevron="">
            <Icon name="chevron-down" />
          </span>
        ) : null}
      </ComboboxTrigger>
      {inheritedFrom === undefined ? null : (
        <span className="sr-only" id={source}>
          {word}, from {inheritedFrom}
        </span>
      )}
      <ComboboxPopup align="start" className="w-48" initialFocus>
        <ComboboxInput aria-label="Search priorities" placeholder="Search priorities" />
        <ComboboxEmpty>No priority matches that.</ComboboxEmpty>
        <ComboboxList aria-label="Priorities">
          {(option: (typeof PRIORITIES)[number]) => (
            <ComboboxItem key={option} value={option}>
              {option}
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxPopup>
    </Combobox>
  );
}

function WhoPlace({ who }: { readonly who: CardHeaderWho }) {
  if ("words" in who) return <span>{who.words}</span>;
  const occurrences = new Map<string, number>();
  return (
    <>
      <Person
        {...(who.beforeAuthor === undefined ? {} : { prefix: who.beforeAuthor })}
        {...(who.afterAuthor === undefined ? {} : { suffix: who.afterAuthor })}
        avatar={false}
        value={who.author}
      />
      {who.to !== undefined && who.to.length > 0 ? (
        <span className="flex flex-wrap items-center gap-1">
          <span>to</span>
          {who.to.map((person) => {
            const name = person.href ?? person.name ?? person.kind;
            const index = occurrences.get(name) ?? 0;
            occurrences.set(name, index + 1);
            return <Person key={`${name}:${index}`} value={person} />;
          })}
        </span>
      ) : null}
    </>
  );
}

function HeaderActions({ actions }: { readonly actions: readonly CardHeaderAction[] }) {
  const occurrences = new Map<string, number>();
  return actions.map((action) => {
    const name = `${action.kind}:${action.label}`;
    const index = occurrences.get(name) ?? 0;
    occurrences.set(name, index + 1);
    const key = `${name}:${index}`;
    if (action.kind !== "button" || action.compactIcon === undefined)
      return <PlaceActions actions={[action]} key={key} />;
    const icon = action.compactIcon;
    const refusal = action.refusal ?? (action.disabled ? "This action is unavailable." : undefined);
    return (
      <span
        className="inline-flex [&>button]:max-md:w-9 [&>button]:max-md:px-0 @max-[26rem]/cardhead:[&>button]:px-1"
        key={key}
      >
        <PressButton
          aria-label={action.label}
          aria-pressed={action.pressed}
          {...(refusal === undefined ? {} : { refused: refusal })}
          onClick={action.onPress}
          pending={action.pending ?? false}
          square={icon !== "snooze"}
          variant={action.variant ?? "ghost"}
        >
          {icon === "snooze" ? (
            <>
              <span className="hidden max-md:inline-flex @max-[26rem]/cardhead:inline-flex">
                <Icon name="clock" />
              </span>
              <span className="max-md:sr-only @max-[26rem]/cardhead:sr-only">{action.label}</span>
            </>
          ) : (
            <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 16 16">
              <path
                d="M5 2.5h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.25V8.5H3.5v-1L5 5.5z"
                fill={action.pressed ? "currentColor" : "none"}
                stroke="currentColor"
                strokeLinejoin="round"
                strokeWidth="1.25"
              />
            </svg>
          )}
        </PressButton>
      </span>
    );
  });
}

function CardByline({
  who,
  time,
  status,
  snooze,
  reading,
}: {
  readonly who: CardHeaderWho | undefined;
  readonly time: TimeValue | undefined;
  readonly status: CardHeaderStatus | undefined;
  readonly snooze: CardHeaderSnooze | undefined;
  readonly reading: boolean;
}) {
  const author =
    who !== undefined && "author" in who && who.avatar !== false ? who.author : undefined;
  const badge = status?.write ?? status?.wording;
  if (who === undefined && time === undefined && badge === undefined && snooze === undefined)
    return null;
  const initials = author?.name
    ?.trim()
    .split(/\s+/u, 2)
    .map((part) => part[0])
    .join("")
    .toUpperCase();
  return (
    <div className={`px-3 md:px-4 ${reading ? "pt-2" : "pt-3 any-pointer-coarse:pt-2"}`}>
      <div data-card-body-start="">
        <div className="h-5 text-xs text-text-muted md:hidden" data-card-snooze-room="">
          {snooze === undefined ? null : (
            <span role="status">
              {snooze.kind === "indefinite" ? (
                "Snoozed until you clear it"
              ) : (
                <>
                  Snoozed: back <Time value={snooze.at} />
                </>
              )}
            </span>
          )}
        </div>
        <div
          className={`@container/cardbyline grid min-h-(--byline-box) min-w-0 items-start gap-x-2 text-xs text-text-muted [--byline-box:1.75rem] max-md:[--byline-box:2.25rem] any-pointer-coarse:[--byline-box:2.75rem] ${author === undefined ? "grid-cols-1" : "grid-cols-[1.25rem_minmax(0,1fr)]"}`}
          data-card-byline=""
        >
          {author === undefined ? null : (
            <span className="flex h-(--byline-box) items-center">
              <span
                aria-hidden="true"
                className={`grid size-5 shrink-0 place-items-center overflow-hidden bg-surface-hover text-xs font-semibold ${author.kind === "agent" ? "rounded-md" : "rounded-full"}`}
                data-card-avatar=""
              >
                {author.avatarUrl === undefined || author.kind === "agent" ? (
                  initials || (author.kind === "agent" ? "✦" : "?")
                ) : (
                  <img alt="" className="size-full object-cover" src={author.avatarUrl} />
                )}
              </span>
            </span>
          )}
          <span className="flex min-w-0 flex-wrap items-start gap-x-2">
            <span className="inline-flex min-h-(--byline-box) min-w-0 max-w-full flex-wrap items-center gap-x-2 @max-[24rem]/cardbyline:gap-x-1">
              <span className="inline-flex min-w-0 items-center gap-1 font-medium" data-place="who">
                {who === undefined ? null : <WhoPlace who={who} />}
              </span>
              <span
                className="inline-flex shrink-0 items-baseline gap-x-2 whitespace-nowrap @max-[24rem]/cardbyline:gap-x-1"
                data-place="time"
              >
                {time === undefined ? null : (
                  <>
                    {who === undefined ? null : (
                      <span aria-hidden="true" className="@max-[20rem]/cardbyline:hidden">
                        ·
                      </span>
                    )}
                    <span>asked</span>
                    <Time value={time} />
                  </>
                )}
              </span>
            </span>
            <span
              className="relative grid min-h-(--byline-box) w-max shrink-0"
              data-card-badge-room=""
            >
              <span aria-hidden="true" className="invisible grid" inert>
                <span className="col-start-1 row-start-1 rounded-full border px-2 py-px font-medium before:content-['Rewrite_failed']" />
              </span>
              <span className="absolute inset-0 flex items-center gap-1 empty:hidden">
                {badge === undefined ? null : <PlaceStatusMessage message={badge} />}
              </span>
            </span>
          </span>
        </div>
      </div>
    </div>
  );
}

export function CardHeader({
  issue,
  placement = "head",
  urgency,
  kind,
  who,
  time,
  status,
  actions,
  snooze,
}: CardHeaderProps) {
  const tooltips = useTooltipsOn();
  const reading = placement === "phone-strip";
  const showIssue = !reading && issue !== undefined;
  const issueKey = issue?.kind === "issue" ? issue.issueKey : undefined;
  const frame = useRef<HTMLDivElement>(null);
  const controls = useRef<HTMLDivElement>(null);
  const kindLabel = useRef<HTMLDivElement>(null);
  const [compactKind, setCompactKind] = useState(false);
  useLayoutEffect(() => {
    const line = frame.current;
    const parts = controls.current;
    const label = kindLabel.current;
    const word = label?.querySelector("[data-kind-word]");
    const glyph = label?.querySelector("[data-kind-mark]");
    if (line === null || parts === null || label === null || word == null || glyph == null) return;
    const measure = () => {
      if (line.clientWidth === 0) return;
      const style = getComputedStyle(line);
      const width =
        line.clientWidth -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight);
      const range = document.createRange();
      range.selectNodeContents(word);
      const wordWidth = range.getBoundingClientRect().width;
      const key = line.querySelector("[data-card-issue-key]")?.getBoundingClientRect();
      const sameLine = key !== undefined && parts.getBoundingClientRect().top < key.bottom;
      const gap = Number.parseFloat(getComputedStyle(parts).columnGap) || 0;
      let controlsWidth = 0;
      for (const place of parts.children)
        controlsWidth += place.getBoundingClientRect().width + gap;
      controlsWidth = Math.max(0, controlsWidth - gap);
      const remaining =
        key === undefined
          ? width - controlsWidth - 8
          : width / 2 - key.width - 8 - (sameLine ? controlsWidth + 8 : 0);
      setCompactKind(glyph.getBoundingClientRect().width + 8 + wordWidth > remaining + 0.5);
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(line);
    observer?.observe(parts);
    for (const place of parts.children) observer?.observe(place);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [kind?.word, issueKey, showIssue]);
  const record = status?.record;
  const statusGlyph = status?.issue;
  const urgencyWord = urgency?.urgency;
  return (
    <>
      <header className="@container/cardhead">
        <div
          className={`grid min-h-9 items-start gap-x-2 rounded-t-lg px-3 md:min-h-11 md:px-4 md:py-2 ${showIssue ? "grid-cols-[minmax(0,1fr)_minmax(0,max-content)_auto] max-md:grid-cols-[minmax(0,1fr)_auto] max-md:gap-y-1" : "grid-cols-[minmax(0,1fr)_auto]"}`}
          data-card-head-line=""
          ref={frame}
        >
          {showIssue ? (
            <div className="min-w-0 text-sm" data-place="issue">
              <CardHeaderIssueName issue={issue} />
            </div>
          ) : null}
          <div
            className={`flex w-full min-w-0 flex-wrap items-center gap-2 @max-[26rem]/cardhead:gap-x-1 ${
              showIssue ? "max-md:col-span-2 max-md:row-start-2" : ""
            }`}
            ref={controls}
          >
            {urgency === undefined ? null : (
              <div className="flex shrink-0 items-center gap-2 max-md:gap-1" data-place="urgency">
                <PriorityPlace issueKey={issueKey} value={urgency} />
                {urgencyWord === undefined ? null : (
                  <span
                    aria-label={`Urgency: ${urgencyWord[0]?.toUpperCase()}${urgencyWord.slice(1)}`}
                    className={`inline-flex ${CONTROL_FACE} items-center`}
                    role="img"
                  >
                    <Urgency dataAttributes={urgency.urgencyDataAttributes} value={urgencyWord} />
                  </span>
                )}
              </div>
            )}
            {statusGlyph === undefined && record === undefined ? null : (
              <div
                className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold"
                data-place="status"
              >
                {statusGlyph === undefined ? null : <Status value={statusGlyph} />}
                {record === undefined ? null : (
                  <span>
                    {record.word}
                    {record.version === undefined ? "" : ` v${record.version}`}
                  </span>
                )}
              </div>
            )}
            {actions?.length ? (
              <div className={`${CONTROL_ROW} ml-auto shrink-0`} data-place="actions">
                <HeaderActions actions={actions} />
              </div>
            ) : null}
          </div>
          <div
            className={`inline-flex h-7 items-center gap-2 justify-self-end text-sm font-semibold whitespace-nowrap pointer-coarse:h-9 ${showIssue ? "max-md:col-start-2 max-md:row-start-1" : ""}`}
            data-place="kind"
            ref={kindLabel}
            title={compactKind && tooltips ? kind?.word : undefined}
          >
            <span
              aria-hidden="true"
              className="inline-flex size-5 shrink-0 items-center justify-center rounded-md border border-border text-xs font-semibold text-text-muted"
              data-kind-mark=""
            >
              {kind === undefined ? null : KIND_GLYPHS[kind.kind]}
            </span>
            {kind === undefined ? null : (
              <span
                {...kind.dataAttributes}
                className={compactKind ? "sr-only" : undefined}
                data-kind-word=""
              >
                {kind.word}
              </span>
            )}
          </div>
        </div>
      </header>
      <CardByline {...{ who, time, status, snooze }} reading={reading} />
    </>
  );
}
