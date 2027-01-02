import {
  type ReactNode,
  type RefObject,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person } from "../forms/Person";
import { PersonAvatar } from "../forms/PersonAvatar";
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
import { Checkbox } from "../ui/Checkbox";
import { CONTROL_FACE, CONTROL_ROW, CONTROL_TARGET } from "../ui/control-size";
import { Icon } from "../ui/Icon";
import { Listbox, ListboxHead, ListboxOption, ListboxSearch, ListboxStatus } from "../ui/Listbox";
import { Popover, PopoverPopup, PopoverTrigger } from "../ui/Popover";
import { pressOnce } from "../ui/press-once";
import { Sign } from "../ui/Sign";
import { useTooltipsOn } from "../ui/TooltipsOff";
import { listboxOpeningWords, useListbox } from "../ui/use-listbox";
import { type KindParts, useFittedTitle, watchCompactKind } from "./card-head-fit";
import {
  type ButtonActionValue,
  MenuAction,
  type MenuActionValue,
  PlaceActions,
  PlaceStatusMessage,
  type StatusMessageValue,
} from "./places";
import type { RowSelection } from "./Row";

export const CARD_HEADER_PLACES = [
  "mark",
  "urgency",
  "status",
  "replied",
  "issue",
  "actions",
  "steps",
  "kind",
  "who",
  "time",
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

export type CardHeaderPriorityWrite =
  | { readonly kind: "pending" }
  | { readonly kind: "failed"; readonly detail: string; readonly retry?: ButtonActionValue };

export type CardHeaderUrgency = Omit<PriorityValue, "inheritedFrom"> & {
  readonly onPriorityChange: (level: PriorityLevel) => void;
  readonly source?: { readonly issueKey: string; readonly href?: string };
  readonly write?: CardHeaderPriorityWrite;
  readonly chevron?: boolean;
};

export type CardHeaderMark = Omit<RowSelection, "reveal">;

export interface CardHeaderActions {
  readonly assign?: ButtonActionValue;
  readonly snooze?: ButtonActionValue;
  readonly dismiss?: ButtonActionValue;
  readonly pin?: ButtonActionValue & { readonly pressed: boolean };
  readonly more: MenuActionValue;
}

export interface CardHeaderSteps {
  readonly previous?: () => void;
  readonly next?: () => void;
  readonly list: { readonly hidden: boolean; readonly onToggle: () => void };
}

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
  readonly placement?: "head" | "phone-strip";
  readonly mark?: CardHeaderMark;
  readonly urgency?: CardHeaderUrgency;
  readonly status?: CardHeaderStatus;
  readonly replied?: string;
  readonly actions?: CardHeaderActions;
  readonly steps?: CardHeaderSteps;
  readonly kind?: KindValue;
  readonly who?: CardHeaderWho;
  readonly time?: TimeValue;
  readonly snooze?: CardHeaderSnooze;
}

export function CardHeaderIssueTitle({ title }: { readonly title: string }) {
  const { ref, shown } = useFittedTitle(title, "keep");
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
      <CardHeaderIssueTitle title={issue.title} />
    </>
  );
  const face = `flex ${CONTROL_FACE} w-full min-w-0 items-center rounded-sm text-sm`;
  return issue.href === undefined ? (
    <span className={`${face} overflow-hidden`}>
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
    <Link
      aria-label={name}
      className={`${CONTROL_TARGET} ${face}`}
      href={issue.href}
      title={tooltips ? name : undefined}
    >
      <span className="flex w-full min-w-0 items-center overflow-hidden">{words}</span>
    </Link>
  );
}

const PRIORITIES = ["Unset", "P0", "P1", "P2", "P3"] as const;
const AFTER_MARK =
  "md:@max-card-head-tight/cardhead:-ml-1 md:any-pointer-coarse:before:left-0! md:any-pointer-coarse:before:translate-x-0!";
const PRESS_WIDTH =
  "any-pointer-coarse:[&_button]:min-w-11 @max-card-head-tight/cardhead:any-pointer-coarse:[&_button]:min-w-9";
const PRIORITY_LEVEL = { Unset: null, P0: 0, P1: 1, P2: 2, P3: 3 } as const;
type PriorityWord = (typeof PRIORITIES)[number];

const itself = (word: string) => word;
const fold = (words: string) => words.trim().toLowerCase();

function PriorityList({
  onPick,
  selected,
  words,
}: {
  readonly onPick: (word: PriorityWord) => void;
  readonly selected: PriorityWord;
  readonly words: string;
}) {
  const id = useId();
  const pick = (word: string) => {
    const picked = PRIORITIES.find((priority) => priority === word);
    if (picked !== undefined) onPick(picked);
  };
  const list = useListbox({
    id,
    labelOf: itself,
    normalize: fold,
    onPick: pick,
    options: PRIORITIES,
    startOn: words === "" ? selected : undefined,
    startQuery: words,
  });
  const search = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => search.current?.focus({ preventScroll: true }), []);
  return (
    <>
      <ListboxHead htmlFor={list.searchProps.id}>
        <ListboxSearch
          {...list.searchProps}
          aria-label="Search priority levels"
          placeholder="Search priority levels"
          ref={search}
        />
      </ListboxHead>
      <Listbox aria-label="Priority levels" id={list.optionsId}>
        {list.visible.map((word) => (
          <ListboxOption
            active={word === list.active}
            id={list.rowId(word)}
            key={word}
            mark="check"
            onClick={() => pick(word)}
            selected={word === selected}
            tabIndex={-1}
          >
            {word}
          </ListboxOption>
        ))}
      </Listbox>
      <ListboxStatus>
        {list.visible.length > 0 ? undefined : "No priority level matches that."}
      </ListboxStatus>
    </>
  );
}

function PriorityPlace({
  afterMark,
  issueKey,
  reading,
  value,
}: {
  readonly afterMark: boolean;
  readonly issueKey: string | undefined;
  readonly reading: boolean;
  readonly value: CardHeaderUrgency;
}) {
  const { level, source, write, chevron = true, onPriorityChange } = value;
  const sourceId = useId();
  const pending = write?.kind === "pending";
  const word = level === null ? "No priority level" : `P${level}`;
  const selected = source !== undefined || level === null ? "Unset" : (`P${level}` as const);
  const [openedWith, setOpenedWith] = useState<string>();
  return (
    <Popover
      onOpenChange={(open) => setOpenedWith(open ? "" : undefined)}
      open={openedWith !== undefined}
    >
      <PopoverTrigger
        aria-busy={pending || undefined}
        aria-describedby={source === undefined ? undefined : sourceId}
        aria-label={`${issueKey === undefined ? "Priority level" : `Priority level of ${issueKey}`}: ${word}`}
        className={`${buttonLook("ghost", false)} gap-1! px-1! font-semibold md:-mx-2 md:border-0 md:px-2! md:@max-card-head-tight/cardhead:-mr-1 ${afterMark ? AFTER_MARK : ""} ${
          reading ? "@max-card-head-tight/cardhead:max-md:px-0!" : ""
        } ${pending ? "opacity-50" : ""}`}
        onKeyDown={(event) => {
          const words = listboxOpeningWords(event);
          if (openedWith !== undefined || words === undefined) return;
          event.preventDefault();
          setOpenedWith(words);
        }}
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
        <span className={level === null ? "sr-only" : undefined}>{word}</span>
        {chevron ? (
          <span
            className="max-md:hidden md:-mr-1 @max-card-head-tight/cardhead:hidden"
            data-priority-chevron=""
          >
            <Icon name="chevron-down" />
          </span>
        ) : null}
      </PopoverTrigger>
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
      <PopoverPopup align="start" aria-label="Priority level" className="w-48">
        <PriorityList
          onPick={(word) => {
            setOpenedWith(undefined);
            if (word !== selected) onPriorityChange(PRIORITY_LEVEL[word]);
          }}
          selected={selected}
          words={openedWith ?? ""}
        />
      </PopoverPopup>
    </Popover>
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
        mark="none"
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

function HeadButton({
  action,
  square = false,
  children,
}: {
  readonly action: ButtonActionValue & { readonly pressed?: boolean };
  readonly square?: boolean;
  readonly children: ReactNode;
}) {
  const refusal = action.refusal ?? (action.disabled ? "This action is unavailable." : undefined);
  return (
    <PressButton
      aria-label={action.label}
      aria-pressed={action.pressed}
      {...(refusal === undefined ? {} : { refused: refusal })}
      onClick={action.onPress}
      pending={action.pending ?? false}
      square={square}
      variant={action.variant ?? "ghost"}
    >
      {children}
    </PressButton>
  );
}

const GIVES_WAY = {
  assign: "md:@min-card-head-assign/cardhead:flex",
  pin: "md:@min-card-head-tight/cardhead:flex",
} as const;

type GivenWay = keyof typeof GIVES_WAY;

function HeaderActions({
  actions,
  snooze,
}: {
  readonly actions: CardHeaderActions;
  readonly snooze: CardHeaderSnooze | undefined;
}) {
  const place = useRef<HTMLDivElement>(null);
  const [away, setAway] = useState<readonly GivenWay[]>([]);
  const { assign, dismiss, more, pin } = actions;
  const inMore = away.flatMap((part) => {
    const action = part === "assign" ? assign : pin;
    return action === undefined
      ? []
      : [
          {
            label: action.label,
            onPress: action.onPress,
            ...(action.disabled === undefined ? {} : { disabled: action.disabled }),
          },
        ];
  });
  return (
    <div
      className={`${CONTROL_ROW} ml-auto shrink-0 @max-card-head-tight/cardhead:not-any-pointer-coarse:gap-x-1`}
      data-place="actions"
      ref={place}
    >
      {assign === undefined ? null : (
        <span
          className={`hidden shrink-0 items-center ${GIVES_WAY.assign} [&_button]:border-0 [&_button]:px-0`}
          data-gives-way="assign"
        >
          <PlaceActions actions={[assign]} />
        </span>
      )}
      {snooze === undefined ? null : (
        <span className="whitespace-nowrap text-xs text-text-muted max-md:hidden @max-card-head-snooze-date/cardhead:sr-only">
          {snooze.kind === "indefinite" ? (
            "Snoozed until you clear it"
          ) : (
            <>
              Back <Time value={snooze.at} />
            </>
          )}
        </span>
      )}
      {actions.snooze === undefined ? null : (
        <span
          className={`${PRESS_WIDTH} inline-flex [&>button]:max-md:w-9 [&>button]:max-md:px-0 @max-card-head-tight/cardhead:[&>button]:px-0 @max-card-head-tight/cardhead:not-any-pointer-coarse:[&>button]:w-7`}
        >
          <HeadButton action={actions.snooze}>
            <Icon name="clock" />
            <span className="max-md:sr-only @max-card-head-snooze-word/cardhead:sr-only">
              {actions.snooze.label}
            </span>
          </HeadButton>
        </span>
      )}
      {dismiss === undefined ? null : (
        <span className="inline-flex [&>button]:border-0 [&>button]:px-0 [&>button]:max-md:min-w-9 max-md:any-pointer-coarse:[&>button]:min-w-11 @max-card-head-tight/cardhead:max-md:any-pointer-coarse:not-first:-ml-1 @max-card-head-tight/cardhead:max-md:any-pointer-coarse:not-last:-mr-1">
          <HeadButton action={dismiss}>{dismiss.label}</HeadButton>
        </span>
      )}
      {pin === undefined ? null : (
        <span
          className={`hidden shrink-0 items-center ${GIVES_WAY.pin} ${PRESS_WIDTH}`}
          data-gives-way="pin"
        >
          <HeadButton action={pin} square>
            <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 16 16">
              <path
                d="M5 2.5h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.25V8.5H3.5v-1L5 5.5z"
                fill={pin.pressed ? "currentColor" : "none"}
                stroke="currentColor"
                strokeLinejoin="round"
                strokeWidth="1.25"
              />
            </svg>
          </HeadButton>
        </span>
      )}
      <span className={`inline-flex ${PRESS_WIDTH}`}>
        <MenuAction
          action={{ ...more, items: [...inMore, ...more.items] }}
          onOpenChange={(open) => {
            if (!open) return;
            const parts: readonly GivenWay[] = ["assign", "pin"];
            setAway(
              parts.filter(
                (part) =>
                  place.current?.querySelector(`[data-gives-way="${part}"]`)?.getClientRects()
                    .length === 0
              )
            );
          }}
        />
      </span>
    </div>
  );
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
        onKeyDown={pressOnce()}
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
      onKeyDown={pressOnce()}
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
              <PersonAvatar value={author} />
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

const PHONE = "(width < 48rem)";

function subscribeToPhone(changed: () => void) {
  const media = matchMedia(PHONE);
  media.addEventListener("change", changed);
  return () => media.removeEventListener("change", changed);
}

const CARD_KIND_PARTS: KindParts = {
  glyph: "[data-kind-mark]",
  issue: '[data-place="issue"]',
  key: "[data-card-issue-key]",
  kind: '[data-place="kind"]',
  word: "[data-kind-word]",
};

function useCompactKind(
  line: RefObject<HTMLDivElement | null>,
  controls: RefObject<HTMLDivElement | null>,
  measures: boolean,
  title: string | undefined
): boolean {
  const [compact, setCompact] = useState(false);
  useLayoutEffect(() => {
    const band = line.current;
    const parts = controls.current;
    if (!measures || band === null || parts === null) return;
    return watchCompactKind(band, parts, CARD_KIND_PARTS, title, setCompact);
  });
  return measures && compact;
}

function MarkPlace({ mark }: { readonly mark: CardHeaderMark }) {
  return (
    <div
      className="flex shrink-0 items-center justify-center max-md:any-pointer-coarse:w-11 [&>label]:min-h-9 [&>label]:gap-0 md:[&>label]:min-h-7 [&>label]:text-[0px] md:any-pointer-coarse:[&>label]:relative md:any-pointer-coarse:[&>label]:before:absolute! md:any-pointer-coarse:[&>label]:before:top-[calc(50%-23px)]! md:any-pointer-coarse:[&>label]:before:right-0! md:any-pointer-coarse:[&>label]:before:bottom-[calc(50%-23px)]! md:any-pointer-coarse:[&>label]:before:left-[-29px]! md:any-pointer-coarse:[&>label]:before:size-auto! md:any-pointer-coarse:[&>label]:before:min-h-0! md:any-pointer-coarse:[&>label]:before:min-w-0! md:any-pointer-coarse:[&>label]:before:translate-none! md:any-pointer-coarse:[&>label]:before:content-['']"
      data-place="mark"
    >
      <Checkbox
        aria-label={mark.label}
        checked={mark.checked}
        disabled={mark.disabled ?? false}
        label={mark.label}
        onCheckedChange={mark.onCheckedChange}
      />
    </div>
  );
}

export function CardHeader({
  issue,
  placement = "head",
  mark,
  urgency,
  status,
  replied,
  actions,
  steps,
  kind,
  who,
  time,
  snooze,
}: CardHeaderProps) {
  const tooltips = useTooltipsOn();
  const reading = placement === "phone-strip";
  const phone = useSyncExternalStore(
    subscribeToPhone,
    () => matchMedia(PHONE).matches,
    () => false
  );
  const shown = reading ? undefined : issue;
  const stacked = phone && shown !== undefined;
  const issueKey = issue?.kind === "issue" ? issue.issueKey : undefined;
  const line = useRef<HTMLDivElement>(null);
  const controls = useRef<HTMLDivElement>(null);
  const compactKind = useCompactKind(line, controls, phone && kind !== undefined, shown?.title);
  const record = status?.record;
  const statusGlyph = status?.issue;
  const urgencyWord = urgency?.urgency;
  const markPlace = mark === undefined ? null : <MarkPlace mark={mark} />;
  const issuePlace =
    shown === undefined ? null : (
      <div
        className={`flex min-w-0 items-center gap-2 text-sm ${stacked ? "" : "flex-1"}`}
        data-place="issue"
      >
        {stacked ? markPlace : null}
        <CardHeaderIssueName issue={shown} />
      </div>
    );
  return (
    <>
      <header className="@container/cardhead">
        <div
          className={`grid min-h-9 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 rounded-t-lg px-3 py-2 md:min-h-11 md:px-4 ${
            stacked
              ? "gap-y-1 any-pointer-coarse:gap-y-2 pointer-coarse:pt-1 pointer-coarse:pb-0"
              : ""
          } ${reading ? "max-md:py-0" : ""} ${
            reading && kind !== undefined
              ? "@max-card-head-tight/cardhead:max-md:any-pointer-coarse:gap-x-1"
              : ""
          }`}
          data-card-head-line=""
          ref={line}
        >
          {stacked ? issuePlace : null}
          <div
            className={`flex w-full min-w-0 flex-wrap items-center gap-2 @max-card-head-tight/cardhead:gap-x-1 md:flex-nowrap ${
              stacked ? "col-span-2 row-start-2" : ""
            }`}
            ref={controls}
          >
            {stacked ? null : markPlace}
            {urgency === undefined ? null : (
              <div
                className="flex shrink-0 items-center gap-2 max-md:gap-1 @max-card-head-tight/cardhead:gap-1"
                data-place="urgency"
              >
                <PriorityPlace
                  afterMark={mark !== undefined && !stacked}
                  issueKey={issueKey}
                  reading={reading}
                  value={urgency}
                />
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
                className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold @max-card-head-tight/cardhead:gap-1"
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
            {replied === undefined ? null : (
              <span
                className="max-w-[40%] min-w-0 truncate text-xs text-text-muted md:@max-card-head-replied-word/cardhead:shrink-0"
                data-place="replied"
                title={tooltips ? `${replied} replied` : undefined}
              >
                <span className="md:@max-card-head-replied-word/cardhead:sr-only">
                  {`${replied} replied`}
                </span>
                <span
                  aria-hidden="true"
                  className="hidden size-5 items-center justify-center md:@max-card-head-replied-word/cardhead:inline-flex"
                >
                  <Sign sign="agent" />
                </span>
              </span>
            )}
            {stacked ? null : issuePlace}
            {actions === undefined ? null : <HeaderActions actions={actions} snooze={snooze} />}
            {steps === undefined || stacked ? null : (
              <div className="flex shrink-0 items-center gap-2 empty:hidden" data-place="steps" />
            )}
          </div>
          {kind === undefined ? null : (
            <div
              className="col-start-2 row-start-1 inline-flex h-7 items-center gap-2 justify-self-end text-sm font-semibold whitespace-nowrap pointer-coarse:h-9 @max-card-head-tight/cardhead:gap-1"
              data-place="kind"
              title={tooltips && (!phone || compactKind) ? kind.word : undefined}
            >
              <span
                aria-hidden="true"
                className="inline-flex size-5 shrink-0 items-center justify-center rounded-md border border-border text-xs font-semibold text-text-muted"
                data-kind-mark=""
              >
                <Sign sign={kind.kind} />
              </span>
              <span
                {...kind.dataAttributes}
                className={
                  !phone
                    ? "@max-card-head-kind-word/cardhead:sr-only"
                    : compactKind
                      ? "sr-only"
                      : undefined
                }
                data-kind-word=""
              >
                {kind.word}
              </span>
            </div>
          )}
          {urgency?.write?.kind !== "failed" ? null : (
            <div
              className="col-span-2 flex min-w-0 flex-wrap items-center gap-x-2 text-sm text-danger"
              role="alert"
            >
              <p className="whitespace-pre-line">{urgency.write.detail}</p>
              {urgency.write.retry === undefined ? null : (
                <PlaceActions actions={[urgency.write.retry]} />
              )}
            </div>
          )}
        </div>
      </header>
      <CardByline {...{ who, time, status, snooze }} reading={reading} />
    </>
  );
}
