import type { ReactNode } from "react";
import { useLayoutEffect, useRef, useState } from "react";
import { Button } from "../ui/Button";
import { CARD_HEAD_LOOK } from "../ui/button-look";
import { TOUCH_TARGET } from "../ui/control-size";
import { Icon } from "../ui/Icon";
import { IconButton } from "../ui/IconButton";
import { PaletteScope } from "../ui/PaletteScope";
import { pressOnce } from "../ui/press-once";
import { useTooltipsOn } from "../ui/TooltipsOff";
import type {
  CardHeaderActions,
  CardHeaderMarks,
  CardHeaderMore,
  CardHeaderSnooze,
  CardHeaderTime,
  Palette,
} from "./card-head-data";
import { type Drawn, ListButton } from "./card-head-drawn";

const PRESS_WIDTH =
  "any-pointer-coarse:[&_button]:min-w-11 @max-card-head-tight/cardhead:any-pointer-coarse:[&_button]:min-w-9";
const GHOST = `${TOUCH_TARGET} ${CARD_HEAD_LOOK} aria-disabled:cursor-not-allowed aria-disabled:text-text-disabled`;
const TIGHT_SQUARE =
  "@max-card-head-tight/cardhead:min-w-7 @max-card-head-tight/cardhead:justify-center @max-card-head-tight/cardhead:px-1";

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
  const place = useRef<HTMLSpanElement>(null);
  const pressed = useRef(false);
  const leftWithFocus = useRef(false);
  const [noteFocus] = useState(() => (button: HTMLButtonElement) => () => {
    leftWithFocus.current = pressed.current && button === document.activeElement;
  });
  const picks = list !== undefined;
  useLayoutEffect(() => {
    if (picks && leftWithFocus.current) {
      place.current?.querySelector("button")?.focus({ preventScroll: true });
    }
    leftWithFocus.current = false;
  }, [picks]);
  const words = (
    <span
      className={`max-md:sr-only ${until === null ? "@max-card-head-snooze-word/cardhead:sr-only" : "@max-card-head-unsnooze-word/cardhead:sr-only"}`}
    >
      {word}
    </span>
  );
  return (
    <span className="relative inline-flex shrink-0 items-center" data-place="snooze" ref={place}>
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
            onBlur={() => {
              pressed.current = false;
            }}
            onClick={(event) => {
              pressed.current = true;
              press.onPress(event);
            }}
            onKeyDown={pressOnce()}
            ref={noteFocus}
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

export function ActionsPlace({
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
