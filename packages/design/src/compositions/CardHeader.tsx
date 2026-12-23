import { useId, useLayoutEffect, useRef, useState } from "react";
import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person } from "../forms/Person";
import { PriorityBars, Urgency } from "../forms/Priority";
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
import { CONTROL_FACE, CONTROL_ROW, CONTROL_TARGET } from "../ui/control-size";
import { Icon } from "../ui/Icon";
import { Popover, PopoverPopup, PopoverTrigger } from "../ui/Popover";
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

export type CardHeaderPriorityWrite =
  | { readonly kind: "pending" }
  | { readonly kind: "failed"; readonly detail: string; readonly retry?: ButtonActionValue };

export type CardHeaderUrgency = Omit<PriorityValue, "inheritedFrom"> & {
  readonly onPriorityChange: (level: PriorityLevel) => void;
  /** The face still shows the effective level; an inherited priority selects Unset. */
  readonly source?: { readonly issueKey: string; readonly href?: string };
  readonly write?: CardHeaderPriorityWrite;
  readonly chevron?: boolean;
};

export type CardHeaderAction =
  | Exclude<ActionValue, ButtonActionValue>
  | (ButtonActionValue & {
      readonly compact?: "snooze" | "pin" | "text";
      readonly pressed?: boolean;
    });

export type CardHeaderSnooze =
  | { readonly kind: "indefinite" }
  | { readonly kind: "until"; readonly at: TimeValue };

export type CardHeaderWording =
  | { readonly kind: "rewriting" }
  | {
      readonly kind: "rewritten";
      readonly showingOriginal: boolean;
      readonly onToggle: () => void;
    }
  | { readonly kind: "failed"; readonly detail?: string; readonly onRetry?: () => void };

export type CardHeaderWriteFailure = {
  readonly kind: "failed";
  readonly detail: string;
  readonly action?: ButtonActionValue;
};

export interface CardHeaderStatus {
  readonly issue?: StatusValue & { readonly domain: "issue" };
  readonly record?: { readonly word: string; readonly version?: number };
  readonly wording?: StatusMessageValue | CardHeaderWording;
  readonly write?: StatusMessageValue | CardHeaderWriteFailure;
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
    <span className={face}>
      <span
        aria-hidden="true"
        className="flex w-full min-w-0 items-center"
        title={tooltips ? name : undefined}
      >
        {words}
      </span>
      <span className="sr-only">
        {issue.kind === "item" && issue.itemKind !== undefined ? `${issue.itemKind.word} ` : null}
        {name}
      </span>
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
  reading,
  value,
}: {
  readonly issueKey: string | undefined;
  readonly reading: boolean;
  readonly value: CardHeaderUrgency;
}) {
  const { level, source, write, chevron = true, onPriorityChange } = value;
  const sourceId = useId();
  const pending = write?.kind === "pending";
  const word = level === null ? "No priority" : `P${level}`;
  const selected = source !== undefined || level === null ? "Unset" : (`P${level}` as const);
  return (
    <Combobox<(typeof PRIORITIES)[number]>
      items={PRIORITIES}
      onValueChange={(choice) => {
        if (choice !== null && choice !== selected) onPriorityChange(PRIORITY_LEVEL[choice]);
      }}
      value={selected}
    >
      <ComboboxTrigger
        aria-busy={pending || undefined}
        aria-describedby={source === undefined ? undefined : sourceId}
        aria-label={`${issueKey === undefined ? "Priority" : `Priority of ${issueKey}`}: ${word}`}
        className={`${buttonLook("ghost", false)} gap-1! px-1! font-semibold ${
          reading ? "@max-[26rem]/cardhead:max-md:px-0!" : ""
        } ${pending ? "opacity-50" : ""}`}
        render={<button type="button" />}
      >
        {level === 0 ? (
          <svg aria-hidden="true" className="size-4 shrink-0" viewBox="0 0 14 14">
            <rect fill="currentColor" height="12" rx="3" width="12" x="1" y="1" />
            <path
              className="stroke-surface"
              d="M7 4v3.6M7 9.9v.1"
              strokeLinecap="round"
              strokeWidth="1.8"
            />
          </svg>
        ) : (
          <PriorityBars level={level} />
        )}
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
      {source === undefined ? null : (
        <span className="text-sm text-text-muted" id={sourceId}>
          <span aria-hidden="true"> · </span>
          {"from "}
          {source.href === undefined ? (
            source.issueKey
          ) : (
            <Link className="whitespace-nowrap" href={source.href} prose>
              {source.issueKey}
            </Link>
          )}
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
    if (action.kind !== "button" || action.compact === undefined)
      return <PlaceActions actions={[action]} key={key} />;
    const compact = action.compact;
    const refusal = action.refusal ?? (action.disabled ? "This action is unavailable." : undefined);
    // A text face is already a touch target at 44 px; each neighboring square only needs 4 px.
    return (
      <span
        className={
          compact === "text"
            ? "inline-flex [&>button]:max-md:min-w-9 [&>button]:max-md:border-0 [&>button]:max-md:px-0 max-md:any-pointer-coarse:[&>button]:min-w-11 @max-[26rem]/cardhead:max-md:any-pointer-coarse:not-first:-ml-1 @max-[26rem]/cardhead:max-md:any-pointer-coarse:not-last:-mr-1"
            : "inline-flex [&>button]:max-md:w-9 [&>button]:max-md:px-0 @max-[26rem]/cardhead:[&>button]:px-1"
        }
        key={key}
      >
        <PressButton
          aria-label={action.label}
          aria-pressed={action.pressed}
          {...(refusal === undefined ? {} : { refused: refusal })}
          onClick={action.onPress}
          pending={action.pending ?? false}
          square={compact === "pin"}
          variant={action.variant ?? "ghost"}
        >
          {compact === "text" ? (
            action.label
          ) : compact === "snooze" ? (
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

const BADGE_PILL =
  "inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap";
const BADGE_PRESS = `${CONTROL_TARGET} justify-center`;
const BADGE_INSET = "ml-1";
const FAILED_BADGE = "border-danger/20 bg-danger/10 text-danger";

function WordingBadge({ value }: { readonly value: CardHeaderWording }) {
  const tooltips = useTooltipsOn();
  if (value.kind === "rewriting") {
    return (
      <span
        className={`${BADGE_PILL} animate-pulse border-transparent bg-surface-hover text-text-muted`}
        role="status"
      >
        Rewriting…
      </span>
    );
  }
  if (value.kind === "failed") {
    const reason = value.detail ?? "Dispatch did not apply the rewrite.";
    if (value.onRetry === undefined) {
      return (
        <span className={`${BADGE_PILL} ${FAILED_BADGE}`} title={tooltips ? reason : undefined}>
          Rewrite failed<span className="sr-only">: {reason}</span>
        </span>
      );
    }
    return (
      <button
        aria-description={`${reason} Try again.`}
        className={`${BADGE_PRESS} ${BADGE_PILL} ${FAILED_BADGE} hover:border-danger`}
        data-design-focus=""
        onClick={value.onRetry}
        title={tooltips ? reason : undefined}
        type="button"
      >
        Rewrite failed
      </button>
    );
  }
  const { showingOriginal } = value;
  const hint = showingOriginal ? "Show the rewrite" : "Show the original wording";
  return (
    <button
      aria-description={hint}
      aria-pressed={showingOriginal}
      className={`${BADGE_PRESS} ${BADGE_PILL} text-primary dark:text-accent ${
        showingOriginal
          ? "border-accent bg-surface hover:bg-accent/10"
          : "border-accent/20 bg-accent/10 hover:border-accent"
      }`}
      data-design-focus=""
      onClick={value.onToggle}
      title={tooltips ? hint : undefined}
      type="button"
    >
      {showingOriginal ? "Original" : "Rewritten"}
    </button>
  );
}

function WriteFailureBadge({ value }: { readonly value: CardHeaderWriteFailure }) {
  const tooltips = useTooltipsOn();
  return (
    <Popover>
      <PopoverTrigger
        aria-description={value.detail}
        className={`${BADGE_PRESS} ${BADGE_PILL} ${FAILED_BADGE}`}
        render={<button type="button" />}
        title={tooltips ? value.detail : undefined}
      >
        Write failed
      </PopoverTrigger>
      <PopoverPopup align="end" aria-label="Write failed" className="w-64 p-3 text-sm">
        <p className="whitespace-pre-line">{value.detail}</p>
        {value.action === undefined ? null : <PlaceActions actions={[value.action]} />}
      </PopoverPopup>
    </Popover>
  );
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
  const { write, wording } = status ?? {};
  if (
    who === undefined &&
    time === undefined &&
    write === undefined &&
    wording === undefined &&
    snooze === undefined
  )
    return null;
  const initials = author?.name
    ?.trim()
    .split(/\s+/u, 2)
    .map((part) => part[0])
    .join("")
    .toUpperCase();
  const badge =
    write !== undefined ? (
      "kind" in write ? (
        <WriteFailureBadge value={write} />
      ) : (
        <PlaceStatusMessage message={write} />
      )
    ) : wording !== undefined ? (
      "kind" in wording ? (
        <WordingBadge value={wording} />
      ) : (
        <PlaceStatusMessage message={wording} />
      )
    ) : null;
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
                <span
                  className={`${BADGE_INSET} ${BADGE_PILL} before:content-['Rewrite_failed']`}
                />
              </span>
              <span
                className={`${BADGE_INSET} absolute inset-0 flex items-center gap-1 empty:hidden`}
              >
                {badge}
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
  const measuresKind = kind?.kind === "approval" || (showIssue && issueKey !== undefined);
  useLayoutEffect(() => {
    if (!measuresKind) return;
    const line = frame.current;
    const parts = controls.current;
    const label = kindLabel.current;
    const word = label?.querySelector("[data-kind-word]");
    const glyph = label?.querySelector("[data-kind-mark]");
    if (line === null || parts === null || label === null || word == null || glyph == null) return;
    const measure = () => {
      const outerWidth = line.clientWidth;
      if (outerWidth === 0) return;
      const style = getComputedStyle(line);
      const width =
        outerWidth - Number.parseFloat(style.paddingLeft) - Number.parseFloat(style.paddingRight);
      const range = document.createRange();
      range.selectNodeContents(word);
      const wordWidth = range.getBoundingClientRect().width;
      const issueElement = line.querySelector('[data-place="issue"]');
      const key = issueElement?.querySelector("[data-card-issue-key]")?.getBoundingClientRect();
      const issueBox = issueElement?.getBoundingClientRect();
      const controlsBox = parts.getBoundingClientRect();
      const sameLine =
        issueBox !== undefined &&
        issueBox.top < controlsBox.bottom &&
        controlsBox.top < issueBox.bottom;
      const headGap = Number.parseFloat(style.columnGap) || 0;
      const gap = Number.parseFloat(getComputedStyle(parts).columnGap) || 0;
      let controlsWidth = 0;
      for (const place of parts.children)
        controlsWidth += place.getBoundingClientRect().width + gap;
      controlsWidth = Math.max(0, controlsWidth - gap);
      // Reserve half the outer line for a keyed title. Only shared rows spend room on controls.
      const remaining =
        key !== undefined
          ? width - outerWidth / 2 - key.width - headGap - (sameLine ? controlsWidth + headGap : 0)
          : showIssue
            ? width / 2
            : width - controlsWidth - headGap;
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
  }, [kind?.word, issueKey, showIssue, measuresKind]);
  const record = status?.record;
  const statusGlyph = status?.issue;
  const urgencyWord = urgency?.urgency;
  return (
    <>
      {/* The card can be narrow even when its viewport uses desktop-sized controls. */}
      {/* The last touch target can use 4 px of the gap to the noninteractive kind. */}
      <header className="@container/cardhead">
        <div
          className={`grid min-h-9 items-start gap-x-2 rounded-t-lg px-3 py-2 md:min-h-11 md:px-4 ${
            showIssue
              ? "grid-cols-[minmax(0,1fr)_minmax(0,max-content)_auto] @max-[44rem]/cardhead:grid-cols-[minmax(0,1fr)_auto] @max-[44rem]/cardhead:gap-y-1 @max-[44rem]/cardhead:pointer-coarse:pt-1 @max-[44rem]/cardhead:pointer-coarse:pb-0"
              : "grid-cols-[minmax(0,1fr)_auto]"
          } ${reading ? "max-md:py-0" : ""} ${
            reading && kind !== undefined
              ? "@max-[26rem]/cardhead:max-md:any-pointer-coarse:gap-x-1"
              : ""
          }`}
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
              showIssue ? "@max-[44rem]/cardhead:col-span-2 @max-[44rem]/cardhead:row-start-2" : ""
            }`}
            ref={controls}
          >
            {urgency === undefined ? null : (
              <div className="flex shrink-0 items-center gap-2 max-md:gap-1" data-place="urgency">
                <PriorityPlace issueKey={issueKey} reading={reading} value={urgency} />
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
            {urgency?.write?.kind !== "failed" ? null : (
              <div
                className="flex min-w-0 flex-wrap items-center gap-x-2 text-sm text-danger"
                role="alert"
              >
                <p className="whitespace-pre-line">{urgency.write.detail}</p>
                {urgency.write.retry === undefined ? null : (
                  <PlaceActions actions={[urgency.write.retry]} />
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
              <div
                className={`${CONTROL_ROW} ml-auto shrink-0 ${
                  reading ? "@max-[26rem]/cardhead:not-any-pointer-coarse:gap-x-1" : ""
                }`}
                data-place="actions"
              >
                <HeaderActions actions={actions} />
              </div>
            ) : null}
          </div>
          {kind === undefined ? null : (
            <div
              className={`inline-flex h-7 items-center gap-2 justify-self-end text-sm font-semibold whitespace-nowrap pointer-coarse:h-9 ${showIssue ? "@max-[44rem]/cardhead:col-start-2 @max-[44rem]/cardhead:row-start-1" : ""}`}
              data-place="kind"
              ref={kindLabel}
              title={measuresKind && compactKind && tooltips ? kind.word : undefined}
            >
              <span
                aria-hidden="true"
                className="inline-flex size-5 shrink-0 items-center justify-center rounded-md border border-border text-xs font-semibold text-text-muted"
                data-kind-mark=""
              >
                {KIND_GLYPHS[kind.kind]}
              </span>
              <span
                {...kind.dataAttributes}
                className={
                  measuresKind && compactKind
                    ? "sr-only"
                    : showIssue
                      ? undefined
                      : "@max-[22rem]/cardhead:sr-only"
                }
                data-kind-word=""
              >
                {kind.word}
              </span>
            </div>
          )}
        </div>
      </header>
      <CardByline {...{ who, time, status, snooze }} reading={reading} />
    </>
  );
}
