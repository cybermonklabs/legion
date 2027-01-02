import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { IssueStatus } from "../forms/IssueStatus";
import { PriorityMark } from "../forms/Priority";
import type { PriorityLevel, UrgencyLevel } from "../forms/types";
import { Button } from "../ui/Button";
import { CARD_HEAD_LOOK } from "../ui/button-look";
import { Checkbox, type CheckboxProps } from "../ui/Checkbox";
import { TOUCH_TARGET } from "../ui/control-size";
import { Icon } from "../ui/Icon";
import { IconButton, type IconButtonProps } from "../ui/IconButton";
import { PaletteScope } from "../ui/PaletteScope";
import { PickerTrigger, type PickerTriggerProps } from "../ui/PickerTrigger";
import { pressOnce } from "../ui/press-once";
import { Sign, type SignProps } from "../ui/Sign";
import { useTooltipsOn } from "../ui/TooltipsOff";
import { type KindParts, useFittedTitle, watchCompactKind } from "./card-head-fit";
import { useHeadNote } from "./card-head-note";

export const CARD_HEADER_PLACES = [
  "mark",
  "priority",
  "urgency",
  "status",
  "replied",
  "issue",
  "assign",
  "snooze",
  "dismiss",
  "pin",
  "more",
  "kind",
  "note",
] as const;
export type CardHeaderPlace = (typeof CARD_HEADER_PLACES)[number];

export type CardHeaderPart =
  | CardHeaderPlace
  | "assignButton"
  | "controls"
  | "copied"
  | "dismissButton"
  | "glyph"
  | "head"
  | "issueKey"
  | "issueLink"
  | "issueStatus"
  | "kindWord"
  | "level"
  | "line"
  | "list"
  | "noteRetry"
  | "pinButton"
  | "record"
  | "second"
  | "snoozeRoom"
  | "snoozeSizes"
  | "snoozed"
  | "source"
  | "sourceLink"
  | "time"
  | "unsnooze"
  | "until";

type Palette = "page" | undefined;
type Attributes = Readonly<Record<`data-${string}`, string>>;
export type CardHeaderMarks = Readonly<Partial<Record<CardHeaderPart, Attributes | undefined>>>;

export interface CardHeaderLink {
  readonly href: string;
  readonly onFollow?: ((event: MouseEvent<HTMLAnchorElement>) => void) | undefined;
}

export type CardHeaderIssue = CardHeaderLink & {
  readonly elementTiming?: string | undefined;
} & (
    | { readonly kind: "issue"; readonly issueKey: string; readonly title: string }
    | {
        readonly kind: "document";
        readonly name?: string | undefined;
        readonly note: string;
        readonly project: string;
        readonly tall: boolean;
      }
    | { readonly kind: "session"; readonly name: string }
  );

export interface CardHeaderPress {
  readonly held?: boolean;
  readonly label: string;
  readonly name?: string;
  readonly onPress: (event: MouseEvent<HTMLButtonElement>) => void;
}

export interface CardHeaderList {
  readonly button: Omit<
    PickerTriggerProps,
    "children" | "look" | "sizing" | "wordsId" | "wordsTitle"
  >;
  readonly name: string;
  readonly nameId: string;
  readonly shownId: string;
}

export interface CardHeaderPriority {
  readonly chevron: boolean;
  readonly description?: { readonly id: string; readonly words: string } | undefined;
  readonly level: PriorityLevel;
  readonly list: CardHeaderList;
  readonly source?:
    | (CardHeaderLink & { readonly word: string; readonly issueKey: string })
    | undefined;
  readonly waits: boolean;
}

export interface CardHeaderTime {
  readonly dateTime: string;
  readonly title?: string | undefined;
  readonly words: string;
}

export type CardHeaderSnooze = {
  readonly hint: string;
  readonly says?: string | undefined;
  readonly until: "cleared" | CardHeaderTime | null;
  readonly word: string;
} & (
  | { readonly list: CardHeaderList; readonly press?: never }
  | { readonly list?: never; readonly press: Omit<CardHeaderPress, "label"> }
);

export interface CardHeaderMore {
  readonly button: Omit<IconButtonProps, "count" | "fill" | "icon" | "label" | "title" | "variant">;
  readonly copied: boolean;
  readonly name: string;
}

export interface CardHeaderActions {
  readonly assign?: CardHeaderPress | undefined;
  readonly dismiss?: CardHeaderPress | undefined;
  readonly more?: CardHeaderMore | undefined;
  readonly pin?: (CardHeaderPress & { readonly pressed: boolean }) | undefined;
  readonly snooze?: CardHeaderSnooze | undefined;
}

export type CardHeaderNote =
  | {
      readonly alert: boolean;
      readonly id: string;
      readonly kind: "refused";
      readonly discard?: CardHeaderPress | undefined;
      readonly retry?: CardHeaderPress | undefined;
      readonly words: string;
    }
  | {
      readonly id: string;
      readonly kind: "uncopied";
      readonly text: string;
    };

export interface CardHeaderProps {
  readonly actions?: CardHeaderActions | undefined;
  readonly flow?: "line" | "wrap" | undefined;
  readonly issue?: CardHeaderIssue | undefined;
  readonly issueWaits?: boolean | undefined;
  readonly kind?:
    | {
        readonly signOnlyUnder?: "22rem" | "30rem" | undefined;
        readonly sign: SignProps["sign"];
        readonly word: string;
      }
    | undefined;
  readonly mark?:
    | Pick<CheckboxProps, "checked" | "label" | "onCheckedChange" | "onPointerDown">
    | undefined;
  readonly marks?: CardHeaderMarks;
  readonly noteOver?: string;
  readonly notes?: readonly CardHeaderNote[] | undefined;
  readonly onLineResize?: (line: HTMLElement) => void;
  readonly palette?: Palette;
  readonly place?: "card" | "pane" | "reading" | undefined;
  readonly priority?: CardHeaderPriority | undefined;
  readonly replied?: string | undefined;
  readonly status?:
    | {
        readonly issue?: { readonly state: string; readonly word: string } | undefined;
        readonly record?: string | undefined;
      }
    | undefined;
  readonly urgency?: UrgencyLevel | undefined;
}

const HEIGHT = "h-7 pointer-coarse:h-9";
const MUTED = "text-page-muted";
const HEAD_GROUND = "bg-page-mark";
const STUCK_LINE = "sticky top-0 z-10 rounded-t-lg";
const PRESS_BELOW =
  "any-pointer-coarse:[&_button:not([role=checkbox])]:before:top-[calc(50%+4px)] any-pointer-coarse:[&_button:not([role=checkbox])]:before:z-(--layer-rail-overlap)";
const PRESS_WIDTH =
  "any-pointer-coarse:[&_button]:min-w-11 @max-card-head-tight/cardhead:any-pointer-coarse:[&_button]:min-w-9";
const MARK_PRESS =
  "md:any-pointer-coarse:[&_button]:before:absolute md:any-pointer-coarse:[&_button]:before:-inset-y-[15px] md:any-pointer-coarse:[&_button]:before:-left-[29px] md:any-pointer-coarse:[&_button]:before:right-0 md:any-pointer-coarse:[&_button]:before:content-['']";
const AFTER_MARK =
  "md:@max-card-head-tight/cardhead:-ml-1 md:any-pointer-coarse:[&_button]:before:left-0 md:any-pointer-coarse:[&_button]:before:translate-x-0";
const GHOST = `${TOUCH_TARGET} ${CARD_HEAD_LOOK} aria-disabled:cursor-not-allowed aria-disabled:text-text-disabled`;
const TIGHT_SQUARE =
  "@max-card-head-tight/cardhead:min-w-7 @max-card-head-tight/cardhead:justify-center @max-card-head-tight/cardhead:px-1";
const LINK = `${TOUCH_TARGET} flex ${HEIGHT} min-w-0 flex-1 items-center rounded-sm text-sm hover:underline`;
const TEXT_LINK = "min-w-0 py-1 text-sm text-page-ink hover:underline";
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

type MovedPart = "issue" | "mark";

const MOVED_CONTROL: Readonly<Record<MovedPart, string>> = {
  issue: "a[href]",
  mark: "button",
};

function useFocusThatMoves(
  part: MovedPart,
  box: RefObject<HTMLElement | null>,
  moved: RefObject<MovedPart | null>
): void {
  useLayoutEffect(() => {
    const own = box.current;
    if (own !== null && moved.current === part) {
      moved.current = null;
      own.querySelector<HTMLElement>(MOVED_CONTROL[part])?.focus({ preventScroll: true });
    }
    return () => {
      if (own === null || !own.contains(document.activeElement)) return;
      moved.current = part;
      queueMicrotask(() => {
        if (moved.current === part) moved.current = null;
      });
    };
  }, [box, moved, part]);
}

interface Drawn extends CardHeaderProps {
  readonly compactKind: boolean;
  readonly marks: CardHeaderMarks;
  readonly moved: RefObject<MovedPart | null>;
  readonly phone: boolean;
  readonly stacked: boolean;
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

function HeadIssueTitle({ title }: { readonly title: string }) {
  const { ref, shown } = useFittedTitle(title, "empty");
  return (
    <span
      className="w-0 min-w-0 flex-1 overflow-hidden whitespace-nowrap font-medium text-page-ink"
      data-card-issue-title=""
      ref={ref}
    >
      {shown}
    </span>
  );
}

function timed(elementTiming: string | undefined) {
  return elementTiming === undefined ? {} : { elementtiming: elementTiming };
}

function IssueName({
  issue,
  marks,
}: {
  readonly issue: CardHeaderIssue;
  readonly marks: CardHeaderMarks;
}) {
  const tooltips = useTooltipsOn();
  const link = {
    ...marks.issueLink,
    "data-design-focus": "",
    onClick: issue.onFollow,
  };
  const timing = timed(issue.elementTiming);
  if (issue.kind === "issue") {
    const name = `${issue.issueKey} ${issue.title}`.trim();
    return (
      <a
        {...link}
        aria-label={name}
        className={LINK}
        data-design-dense=""
        href={issue.href}
        title={tooltips ? name : undefined}
      >
        <span className="flex w-full min-w-0 items-center overflow-hidden">
          <span
            {...marks.issueKey}
            {...timing}
            className={`shrink-0 pe-1 whitespace-nowrap ${MUTED}`}
            data-card-issue-key=""
          >
            {`${issue.issueKey}\u00a0`}
          </span>
          <HeadIssueTitle title={issue.title} />
        </span>
      </a>
    );
  }
  if (issue.kind === "session") {
    return (
      <a
        {...link}
        {...timing}
        className="min-w-0 truncate text-sm font-semibold text-page-ink"
        href={issue.href}
        title={issue.name}
      >
        {issue.name}
      </a>
    );
  }
  return (
    <a
      {...link}
      {...(issue.tall ? timing : {})}
      className={issue.tall ? `${LINK} text-page-ink` : TEXT_LINK}
      data-design-dense={issue.tall ? "" : undefined}
      href={issue.href}
    >
      <span {...timing}>
        <span className={MUTED}>{issue.project}</span>
        {issue.name === undefined ? null : ` ${issue.name}`}
        <span className={MUTED}>{` · ${issue.note}`}</span>
      </span>
    </a>
  );
}

function MarkPlace({ mark, marks, moved }: Pick<Drawn, "mark" | "marks" | "moved">) {
  const box = useRef<HTMLSpanElement>(null);
  useFocusThatMoves("mark", box, moved);
  return mark === undefined ? null : (
    <span className={`contents ${MARK_PRESS}`} data-place="mark" ref={box}>
      <Checkbox {...mark} {...marks.mark} labelHidden />
    </span>
  );
}

function IssuePlace({
  inLine = false,
  issue,
  mark,
  marks,
  moved,
}: Pick<Drawn, "issue" | "mark" | "marks" | "moved"> & { readonly inLine?: boolean }) {
  const box = useRef<HTMLSpanElement>(null);
  useFocusThatMoves("issue", box, moved);
  return issue === undefined ? null : (
    <span
      {...marks.issue}
      className={`flex min-w-0 items-center gap-2 ${inLine ? "flex-1 md:@max-[24rem]/cardhead:basis-full" : ""}`}
      data-place="issue"
    >
      {inLine ? null : <MarkPlace mark={mark} marks={marks} moved={moved} />}
      <span className="contents" ref={box}>
        <IssueName issue={issue} marks={marks} />
      </span>
    </span>
  );
}

function ListButton({
  children,
  list: { button, name, nameId, shownId },
  palette,
}: {
  readonly children: ReactNode;
  readonly list: CardHeaderList;
  readonly palette: Palette;
}) {
  return (
    <PaletteScope name={palette ?? null}>
      <span hidden id={nameId}>
        {name}
      </span>
      <PickerTrigger {...button} look="head" wordsId={shownId}>
        {children}
      </PickerTrigger>
    </PaletteScope>
  );
}

const SOURCE = {
  app: { line: "text-ink-muted", link: "text-link hover:text-link-hover" },
  page: {
    line: "text-page-quiet",
    link: "text-page-ink max-xl:any-pointer-coarse:py-inline-link-padding",
  },
} as const;

function PriorityPlace({
  afterMark,
  marks,
  palette,
  priority,
}: {
  readonly afterMark: boolean;
  readonly marks: CardHeaderMarks;
  readonly palette: Palette;
  readonly priority: CardHeaderPriority;
}) {
  const { chevron, description, level, list, source, waits } = priority;
  const sourceLook = SOURCE[palette ?? "app"];
  return (
    <span
      {...marks.priority}
      className={`inline-flex shrink-0 md:-ml-2 ${afterMark ? AFTER_MARK : ""} ${source === undefined ? "md:-mr-2 md:@max-card-head-tight/cardhead:-mr-1" : ""}`}
      data-place="priority"
    >
      <span
        {...marks.list}
        aria-busy={waits || undefined}
        className={`inline-flex min-w-0 shrink-0 items-center ${waits ? "opacity-60" : ""}`}
      >
        <ListButton list={list} palette={palette}>
          <span
            className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold whitespace-nowrap ${level === null ? MUTED : "text-page-ink"}`}
          >
            {level === null ? (
              <span aria-label="No priority" className="inline-flex shrink-0" role="img">
                <PriorityMark level={level} />
              </span>
            ) : (
              <>
                <PriorityMark level={level} />
                <span {...marks.level}>{`P${level}`}</span>
              </>
            )}
            {chevron ? (
              <span className="-mr-1 max-md:hidden @max-card-head-tight/cardhead:hidden">
                <Icon name="chevron-down" />
              </span>
            ) : null}
          </span>
        </ListButton>
        {source === undefined ? null : (
          <span
            {...marks.source}
            className={`ml-1 min-w-0 text-sm wrap-anywhere ${sourceLook.line}`}
          >
            {` · ${source.word} `}
            <a
              {...marks.sourceLink}
              className={`underline wrap-anywhere ${sourceLook.link}`}
              data-design-dense={palette === "page" ? "" : undefined}
              data-design-focus=""
              href={source.href}
              onClick={source.onFollow}
            >
              {source.issueKey}
            </a>
          </span>
        )}
        {description === undefined ? null : (
          <span className="sr-only" id={description.id}>
            {description.words}
          </span>
        )}
      </span>
    </span>
  );
}

const URGENCY_TONE: Readonly<Record<UrgencyLevel, string>> = {
  blocking: "text-page-failed",
  high: "text-page-ink",
  low: MUTED,
  medium: MUTED,
};

const URGENCY_WORD: Readonly<Record<UrgencyLevel, string>> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  medium: "Medium",
};

function UrgencyPlace({ marks, urgency }: Pick<Drawn, "marks" | "urgency">) {
  if (urgency === undefined) return null;
  const word = URGENCY_WORD[urgency];
  return (
    <span
      {...marks.urgency}
      aria-label={`Urgency: ${word}`}
      className={`inline-flex ${HEIGHT} shrink-0 items-center text-xs font-semibold ${URGENCY_TONE[urgency]}`}
      data-place="urgency"
      role="img"
    >
      {word}
    </span>
  );
}

function StatusPlace({ marks, status }: Pick<Drawn, "marks" | "status">) {
  if (status === undefined) return null;
  const { issue, record } = status;
  return (
    <span
      {...marks.status}
      className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold @max-card-head-tight/cardhead:gap-1"
      data-place="status"
    >
      {issue === undefined ? null : <IssueStatus marks={marks.issueStatus} {...issue} />}
      {record === undefined ? null : <span {...marks.record}>{record}</span>}
    </span>
  );
}

function RepliedPlace({ marks, replied }: Pick<Drawn, "marks" | "replied">) {
  return replied === undefined ? null : (
    <span
      {...marks.replied}
      className={`max-w-[40%] min-w-0 truncate text-xs ${MUTED}`}
      data-place="replied"
      title={`${replied} replied`}
    >
      <span className="md:@max-card-head-replied-word/cardhead:sr-only">{`${replied} replied`}</span>
      <span
        aria-hidden="true"
        className="hidden size-5 items-center justify-center md:@max-card-head-replied-word/cardhead:inline-flex"
      >
        <Sign sign="agent" />
      </span>
    </span>
  );
}

const GIVES_WAY = {
  assign: "md:@min-card-head-assign/cardhead:flex",
  pin: "md:@min-card-head-tight/cardhead:flex",
} as const;

function GivesWay({
  children,
  marks,
  place,
}: {
  readonly children: ReactNode;
  readonly marks: CardHeaderMarks;
  readonly place: keyof typeof GIVES_WAY;
}) {
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: when a narrower window moves the focused control into More, More takes the focus; the control inside is the interactive element
    <span
      {...marks[place]}
      className={`hidden shrink-0 items-center pointer-coarse:[&_button]:h-9 ${GIVES_WAY[place]}`}
      data-place={place}
      onBlur={({ currentTarget, relatedTarget, target }) => {
        if (relatedTarget !== null || !target.isConnected || target.getClientRects().length > 0)
          return;
        currentTarget
          .closest('[data-place="controls"]')
          ?.querySelector<HTMLElement>('[data-place="more"] button')
          ?.focus({ preventScroll: true });
      }}
    >
      {children}
    </span>
  );
}

function BackAt({
  marks,
  time,
}: {
  readonly marks: CardHeaderMarks;
  readonly time: CardHeaderTime;
}) {
  return (
    <>
      {"Back "}
      <time {...marks.time} dateTime={time.dateTime} title={time.title}>
        {time.words}
      </time>
    </>
  );
}

const ROOM_LINES = ["Until you", "59 minutes"] as const;

function SnoozePlace({
  marks,
  palette,
  snooze,
}: {
  readonly marks: CardHeaderMarks;
  readonly palette: Palette;
  readonly snooze: CardHeaderSnooze;
}) {
  const tooltips = useTooltipsOn();
  const { hint, list, press, says, until, word } = snooze;
  const words = (
    <span className="max-md:sr-only @max-card-head-snooze-word/cardhead:sr-only">{word}</span>
  );
  return (
    <span className="relative inline-flex shrink-0 items-center" data-place="snooze">
      <span
        {...marks.snoozeRoom}
        className={`relative mr-1 grid shrink-0 text-xs text-ink-muted @max-[30rem]/cardhead:pointer-coarse:-mr-1 md:hidden`}
      >
        <span
          {...marks.snoozeSizes}
          aria-hidden="true"
          className="invisible col-start-1 row-start-1"
          inert
        >
          {ROOM_LINES.map((line) => (
            <span className="block whitespace-nowrap" key={line}>
              {line}
            </span>
          ))}
        </span>
        <span className="absolute inset-0 flex items-center">
          <span {...marks.snoozed} className="text-balance" role="status">
            {until === null ? null : (
              <>
                <span className="sr-only">Snoozed: </span>
                {until === "cleared" ? "Until you clear it" : <BackAt marks={marks} time={until} />}
              </>
            )}
          </span>
        </span>
      </span>
      <span className="sr-only" role="status">
        {says}
      </span>
      {until === null ? null : (
        <span {...marks.until} className="text-xs whitespace-nowrap text-ink-muted max-md:hidden">
          <span className="@max-card-head-snooze-date/cardhead:sr-only">
            {until === "cleared" ? (
              "Snoozed until you clear it"
            ) : (
              <BackAt marks={marks} time={until} />
            )}
          </span>
        </span>
      )}
      {list === undefined ? (
        <span className={`inline-flex ${PRESS_WIDTH}`}>
          <button
            {...marks.unsnooze}
            aria-disabled={press.held || undefined}
            aria-label={press.name}
            className={`${GHOST} ${TIGHT_SQUARE} bg-badge-info-raised text-filter-active-ink`}
            data-design-dense=""
            data-design-focus=""
            onClick={press.onPress}
            onKeyDown={pressOnce()}
            title={tooltips ? hint : undefined}
            type="button"
          >
            <Icon name={until === "cleared" ? "clock-paused" : "clock"} />
            {words}
          </button>
        </span>
      ) : (
        <span
          className={`inline-flex min-w-0 ${PRESS_WIDTH} @max-card-head-tight/cardhead:not-any-pointer-coarse:[&>button]:min-w-7 @max-card-head-tight/cardhead:[&>button]:justify-center @max-card-head-tight/cardhead:[&>button]:px-1`}
          title={tooltips ? hint : undefined}
        >
          <ListButton list={list} palette={palette}>
            <span className="inline-flex items-center gap-1">
              <Icon name="clock" />
              <span aria-hidden="true" className="contents">
                {words}
              </span>
              <span className="max-md:hidden @max-card-head-tight/cardhead:hidden">
                <Icon name="chevron-down" />
              </span>
            </span>
          </ListButton>
        </span>
      )}
    </span>
  );
}

function MorePlace({
  marks,
  more: { button, copied, name },
  palette,
}: {
  readonly marks: CardHeaderMarks;
  readonly more: CardHeaderMore;
  readonly palette: Palette;
}) {
  const tooltips = useTooltipsOn();
  return (
    <span
      className={`relative inline-flex [&>button]:h-7 [&>button]:w-8 pointer-coarse:[&>button]:h-9 @max-card-head-tight/cardhead:[&>button]:w-7 @max-[14rem]/cardhead:pointer-fine:[&>button]:w-6 ${PRESS_WIDTH}`}
      data-place="more"
    >
      <PaletteScope name={palette ?? null}>
        <IconButton
          {...button}
          {...marks.more}
          data-design-dense=""
          icon="more"
          label={name}
          title={tooltips ? name : undefined}
        />
      </PaletteScope>
      <span
        {...marks.copied}
        aria-label="Reference copy status"
        className="absolute top-full right-0 z-30 mt-1 rounded-md border border-page-hair bg-page-paper px-2 py-1 text-xs whitespace-nowrap empty:hidden"
        role="status"
      >
        {copied ? (
          <span
            aria-live="polite"
            className={`text-xs font-medium ${palette === undefined ? "text-success" : "text-page-passed"}`}
            data-copy-status="copied"
          >
            Copied
          </span>
        ) : null}
      </span>
    </span>
  );
}

function ActionsPlace({
  actions: { assign, dismiss, more, pin, snooze },
  flow,
  marks,
  palette,
  place,
}: Pick<Drawn, "flow" | "marks" | "palette" | "place"> & {
  readonly actions: CardHeaderActions;
}) {
  const tooltips = useTooltipsOn();
  const wraps = flow === "wrap";
  const room = place === "reading" ? "min-h-9" : dismiss === undefined ? "" : "max-md:min-h-8";
  const ofThread =
    dismiss === undefined
      ? ""
      : "@max-[24rem]/cardhead:basis-full @max-[30rem]/cardhead:pointer-coarse:-mr-2";
  return (
    <span
      className={
        wraps
          ? `ml-auto flex max-w-full ${tooltips ? "shrink-0" : "min-w-0"} flex-wrap items-center justify-end gap-2 @max-card-head-tight/cardhead:not-any-pointer-coarse:gap-x-1 md:shrink-0 md:flex-nowrap ${room} ${ofThread}`
          : "ml-auto flex shrink-0 items-center gap-2 @max-card-head-tight/cardhead:not-any-pointer-coarse:gap-x-1"
      }
    >
      {assign === undefined ? null : (
        <GivesWay marks={marks} place="assign">
          <Button
            aria-label={assign.name}
            data-design-dense=""
            onClick={assign.onPress}
            pending={assign.held ?? false}
            {...marks.assignButton}
          >
            {assign.label}
          </Button>
        </GivesWay>
      )}
      {snooze === undefined ? null : (
        <SnoozePlace marks={marks} palette={palette} snooze={snooze} />
      )}
      {dismiss === undefined ? null : (
        <span
          {...marks.dismiss}
          className="inline-flex shrink-0 items-center [&_button]:h-7 pointer-coarse:[&_button]:h-9"
          data-place="dismiss"
        >
          <Button
            aria-label={dismiss.name}
            data-design-dense=""
            onClick={dismiss.onPress}
            pending={dismiss.held ?? false}
            variant="link"
            {...marks.dismissButton}
          >
            {dismiss.label}
          </Button>
        </span>
      )}
      {pin === undefined ? null : (
        <GivesWay marks={marks} place="pin">
          <span className={`inline-flex ${PRESS_WIDTH}`}>
            <button
              {...marks.pinButton}
              aria-label={pin.label}
              className={`${GHOST} not-aria-disabled:hover:bg-page-hair`}
              data-design-dense=""
              data-design-focus=""
              onClick={pin.onPress}
              onKeyDown={pressOnce()}
              title={tooltips ? pin.label : undefined}
              type="button"
            >
              <Icon filled={pin.pressed} name="pin" />
            </button>
          </span>
        </GivesWay>
      )}
      {more === undefined ? null : <MorePlace marks={marks} more={more} palette={palette} />}
    </span>
  );
}

function ControlsPlace({
  controls,
  drawn,
}: {
  readonly controls: RefObject<HTMLSpanElement | null>;
  readonly drawn: Drawn;
}) {
  const { actions, flow, issue, issueWaits, mark, marks, moved, phone, priority, stacked } = drawn;
  const place = `${phone ? PRESS_BELOW : ""} ${stacked ? "col-span-2 row-start-2" : ""}`;
  return (
    <span
      {...marks.controls}
      className={
        flow === "wrap"
          ? `flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @max-card-head-tight/cardhead:gap-x-1 pointer-coarse:gap-y-2 md:@min-[24rem]/cardhead:flex-nowrap ${place}`
          : `flex min-w-0 items-center gap-2 @max-card-head-tight/cardhead:gap-x-1 md:@max-[24rem]/cardhead:flex-wrap md:@max-[24rem]/cardhead:gap-y-1 ${place}`
      }
      data-place="controls"
      ref={controls}
    >
      {stacked ? null : <MarkPlace mark={mark} marks={marks} moved={moved} />}
      {priority === undefined ? null : (
        <PriorityPlace
          afterMark={mark !== undefined && !stacked}
          marks={marks}
          palette={drawn.palette}
          priority={priority}
        />
      )}
      <UrgencyPlace marks={marks} urgency={drawn.urgency} />
      <StatusPlace marks={marks} status={drawn.status} />
      <RepliedPlace marks={marks} replied={drawn.replied} />
      {stacked || issueWaits === true ? null : (
        <IssuePlace inLine issue={issue} mark={mark} marks={marks} moved={moved} />
      )}
      {actions === undefined ? null : (
        <ActionsPlace
          actions={actions}
          flow={flow}
          marks={marks}
          palette={drawn.palette}
          place={drawn.place}
        />
      )}
    </span>
  );
}

const SIGN_ONLY_UNDER = {
  "22rem": "@max-[22rem]/cardhead:sr-only",
  "30rem": "@max-[30rem]/cardhead:sr-only",
} as const;

function KindPlace({ compactKind, kind, marks, phone, place }: Drawn) {
  const tooltips = useTooltipsOn();
  if (kind === undefined) return null;
  const under = place === "pane" ? undefined : kind.signOnlyUnder;
  const wordLook = !phone
    ? "@max-card-head-kind-word/cardhead:sr-only"
    : compactKind
      ? "sr-only"
      : under === undefined
        ? undefined
        : SIGN_ONLY_UNDER[under];
  return (
    <span className="-col-start-2 row-start-1 flex self-center justify-self-end">
      <span
        {...marks.kind}
        className={`inline-flex ${HEIGHT} shrink-0 items-center gap-2 text-xs font-normal whitespace-nowrap @max-card-head-tight/cardhead:gap-1 ${MUTED}`}
        data-place="kind"
        title={tooltips && (compactKind || !phone) ? kind.word : undefined}
      >
        <span
          {...marks.glyph}
          aria-hidden="true"
          className="inline-flex size-5 shrink-0 items-center justify-center rounded-md border border-page-hair text-xs font-semibold"
          data-kind-mark=""
        >
          <Sign sign={kind.sign} />
        </span>
        <span {...marks.kindWord} className={wordLook} data-kind-word="">
          {kind.word}
        </span>
      </span>
    </span>
  );
}

function NoteWords({
  marks,
  note,
  palette,
}: {
  readonly marks: CardHeaderMarks;
  readonly note: CardHeaderNote;
  readonly palette: Palette;
}) {
  const failed = palette === undefined ? "text-danger" : "text-page-failed";
  if (note.kind === "uncopied") {
    return (
      <span
        aria-live="polite"
        className={`text-xs font-medium wrap-anywhere ${failed}`}
        data-copy-status="failed"
      >
        {"Copy failed - "}
        <code className="max-w-full font-mono wrap-anywhere select-all">{note.text}</code>
      </span>
    );
  }
  const { discard, retry } = note;
  const role = note.alert ? "alert" : undefined;
  return (
    <PaletteScope name={palette ?? null}>
      <div
        className="flex min-w-0 flex-wrap items-center gap-3 text-sm"
        role={palette === undefined ? role : undefined}
      >
        <p
          className={`min-w-0 wrap-anywhere whitespace-pre-line ${failed}`}
          role={palette === undefined ? undefined : role}
        >
          {note.words}
        </p>
        <span className="flex shrink-0 items-center gap-3 any-pointer-coarse:min-h-11">
          {retry === undefined ? null : (
            <Button
              {...marks.noteRetry}
              onClick={retry.onPress}
              pending={retry.held ?? false}
              variant="link"
            >
              {retry.label}
            </Button>
          )}
          {discard === undefined ? null : (
            <Button onClick={discard.onPress} variant="link">
              {discard.label}
            </Button>
          )}
        </span>
      </div>
    </PaletteScope>
  );
}

function NotePlace({
  host,
  marks,
  notes,
  palette,
}: Pick<Drawn, "marks" | "notes" | "palette"> & {
  readonly host: RefObject<HTMLSpanElement | null>;
}) {
  return (
    <span
      {...marks.note}
      className="absolute z-20 flex flex-col overflow-y-auto rounded-md border border-page-hair bg-page-paper px-2 py-1 *:my-auto empty:hidden"
      data-place="note"
      ref={host}
    >
      {notes?.map((note) => (
        <NoteWords key={note.id} marks={marks} note={note} palette={palette} />
      ))}
    </span>
  );
}

function useCompactKind(
  band: RefObject<HTMLDivElement | null>,
  controls: RefObject<HTMLSpanElement | null>,
  measures: boolean,
  title: string | undefined
): boolean {
  const [compact, setCompact] = useState(false);
  useLayoutEffect(() => {
    if (!measures || band.current === null || controls.current === null) return;
    return watchCompactKind(band.current, controls.current, CARD_KIND_PARTS, title, setCompact);
  });
  return measures && compact;
}

export function CardHeader({
  flow = "line",
  marks = {},
  place = "card",
  ...values
}: CardHeaderProps) {
  const { issue, kind, noteOver, notes, onLineResize, palette } = values;
  const phone = useSyncExternalStore(
    subscribeToPhone,
    () => matchMedia(PHONE).matches,
    () => false
  );
  const stacked = phone && issue !== undefined;
  const band = useRef<HTMLDivElement>(null);
  const controls = useRef<HTMLSpanElement>(null);
  const line = useRef<HTMLDivElement>(null);
  const note = useRef<HTMLSpanElement>(null);
  const moved = useRef<MovedPart | null>(null);
  const title = issue?.kind === "issue" ? issue.title : undefined;
  const compactKind = useCompactKind(band, controls, phone && kind !== undefined, title);
  useHeadNote(band, note, noteOver, place);
  useLayoutEffect(() => {
    const element = line.current;
    if (element === null || onLineResize === undefined) return;
    onLineResize(element);
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => onLineResize(element));
    observer.observe(element);
    return () => observer.disconnect();
  }, [onLineResize]);
  const drawn: Drawn = { ...values, compactKind, flow, marks, moved, phone, place, stacked };
  const issuePlace = <IssuePlace issue={issue} mark={values.mark} marks={marks} moved={moved} />;
  const kindPlace = <KindPlace {...drawn} />;
  const notePlace = <NotePlace host={note} marks={marks} notes={notes} palette={palette} />;
  const controlsPlace = <ControlsPlace controls={controls} drawn={drawn} />;
  if (place === "pane") {
    return (
      <div
        {...marks.head}
        className={
          phone
            ? "contents"
            : `${STUCK_LINE} @container/cardhead grid grid-cols-[minmax(0,1fr)_auto] gap-x-2 ${HEAD_GROUND}`
        }
        data-card-head=""
      >
        <div
          {...marks.line}
          className={phone ? STUCK_LINE : "col-span-full row-start-1 grid grid-cols-subgrid"}
          ref={line}
        >
          <div
            className={`relative grid items-center gap-x-2 px-4 py-2 max-md:px-3 ${phone ? `@container/cardhead grid-cols-[minmax(0,1fr)_auto] rounded-t-lg ${HEAD_GROUND}` : "col-span-full grid-cols-subgrid"}`}
            data-card-head-line=""
            ref={band}
          >
            {stacked ? issuePlace : <span />}
            {kindPlace}
            {notePlace}
          </div>
        </div>
        <div
          {...(phone ? marks.second : undefined)}
          className={
            phone
              ? `@container/cardhead relative px-4 pb-2 max-md:px-3 ${HEAD_GROUND}`
              : "relative col-start-1 row-start-1 min-w-0 self-center py-2 pl-4"
          }
        >
          {controlsPlace}
        </div>
      </div>
    );
  }
  const wraps = flow === "wrap";
  const lines = stacked ? `gap-y-1 ${wraps ? "pointer-coarse:pt-1 pointer-coarse:pb-0" : ""}` : "";
  const reading = place === "reading";
  return (
    <div className="@container/cardhead relative">
      <div
        {...marks.head}
        className={`relative grid grid-cols-[minmax(0,1fr)_auto] ${wraps || reading ? "items-start" : "items-center"} gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${lines} ${reading ? "min-h-9 max-md:py-0" : ""} ${HEAD_GROUND}`}
        data-card-head=""
        data-card-head-line=""
        ref={band}
      >
        {stacked ? issuePlace : null}
        {controlsPlace}
        {kindPlace}
        {notePlace}
      </div>
    </div>
  );
}
