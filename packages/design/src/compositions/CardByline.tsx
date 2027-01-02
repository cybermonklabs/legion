import type { ReactNode } from "react";
import { PersonAvatar } from "../forms/PersonAvatar";
import type { PersonValue } from "../forms/types";
import { CardBadge, CardBadgeSizes, type CardBadgeValue } from "./CardBadge";
import type { CardHeaderTime, Palette } from "./card-head-data";

type BylinePart =
  | "asked"
  | "badge"
  | "badgeRoom"
  | "byline"
  | "clock"
  | "lead"
  | "line"
  | "time"
  | "who";

export interface CardBylineProps {
  readonly asked: string;
  readonly badge?: CardBadgeValue | undefined;
  readonly badgeWords?: readonly string[] | undefined;
  readonly children?: ReactNode;
  readonly marks?: Readonly<
    Partial<Record<BylinePart, Readonly<Record<`data-${string}`, string>> | undefined>>
  >;
  readonly palette?: Palette;
  readonly place?: "card" | "reading" | undefined;
  readonly time: CardHeaderTime;
  readonly who?: { readonly avatar: PersonValue; readonly title?: string | undefined } | undefined;
}

const BADGE_BOX = "ml-1 flex h-(--byline-box) shrink-0 items-center";
const PRESS_BELOW =
  "any-pointer-coarse:[&>button]:relative any-pointer-coarse:[&>button]:after:absolute any-pointer-coarse:[&>button]:after:-inset-x-px any-pointer-coarse:[&>button]:after:top-[calc(100%+1px)] any-pointer-coarse:[&>button]:after:h-2";

function Clock({
  marks,
  palette,
  time: { dateTime, short, title, words },
}: {
  readonly marks: Readonly<Record<`data-${string}`, string>> | undefined;
  readonly palette: Palette;
  readonly time: CardHeaderTime;
}) {
  return (
    <time
      {...marks}
      className={palette === "page" ? "max-w-full wrap-anywhere" : undefined}
      dateTime={dateTime}
      title={title}
    >
      {short === undefined ? (
        words
      ) : (
        <>
          <span className="@max-[32rem]/cardbyline:hidden" data-time-form="long">
            {words}
          </span>
          <span className="hidden @max-[32rem]/cardbyline:inline" data-time-form="short">
            {short}
          </span>
        </>
      )}
    </time>
  );
}

export function CardByline({
  asked,
  badge,
  badgeWords,
  children,
  marks = {},
  palette,
  place = "card",
  time,
  who,
}: CardBylineProps) {
  return (
    <div
      {...marks.byline}
      className={`@container/cardbyline grid min-h-(--byline-box) min-w-0 items-start gap-x-2 text-xs [--byline-box:1.75rem] max-md:[--byline-box:2.25rem] max-md:first:-mt-2 max-xl:any-pointer-coarse:[--byline-box:44px] ${who === undefined ? "grid-cols-1" : "grid-cols-[1.25rem_minmax(0,1fr)]"} ${palette === "page" ? "text-page-quiet" : "text-ink-secondary"}`}
      data-card-byline=""
    >
      {who === undefined ? null : (
        <span className="flex h-(--byline-box) items-center">
          <PersonAvatar size="small" solid={palette === "page"} value={who.avatar} />
        </span>
      )}
      <span
        {...marks.line}
        className="flex min-h-(--byline-box) min-w-0 flex-wrap items-center gap-x-2 whitespace-nowrap @max-[24rem]/cardbyline:gap-x-1"
      >
        <span
          {...marks.lead}
          className="contents max-xl:any-pointer-coarse:flex max-xl:any-pointer-coarse:max-w-full max-xl:any-pointer-coarse:min-w-0 max-xl:any-pointer-coarse:items-center max-xl:any-pointer-coarse:gap-x-2 max-xl:any-pointer-coarse:@max-[24rem]/cardbyline:gap-x-1"
        >
          <span className="flex max-w-max min-w-0 shrink grow basis-36 items-center gap-x-2 @max-[24rem]/cardbyline:gap-x-1 max-xl:any-pointer-coarse:basis-auto">
            {who === undefined ? null : (
              <span
                {...marks.who}
                className="flex min-w-0 items-center font-medium"
                data-place="who"
                title={who.title}
              >
                {children}
              </span>
            )}
            <span {...marks.asked} className="shrink-0">
              {who === undefined ? null : (
                <span aria-hidden="true" className="mr-2 @max-[24rem]/cardbyline:mr-1">
                  ·
                </span>
              )}
              {asked}
            </span>
          </span>
          <span {...marks.time} className="shrink-0" data-place="time">
            <Clock marks={marks.clock} palette={palette} time={time} />
          </span>
        </span>
        {badgeWords === undefined ? null : (
          <span
            {...marks.badgeRoom}
            className="pointer-events-none relative grid w-max [&_button]:pointer-events-auto"
            data-card-badge-room=""
          >
            <CardBadgeSizes box={BADGE_BOX} words={badgeWords} />
            <span
              {...marks.badge}
              className={`${BADGE_BOX} absolute inset-0 min-w-0 empty:hidden ${place === "reading" ? PRESS_BELOW : ""}`}
            >
              {badge === undefined ? null : <CardBadge badge={badge} palette={palette} />}
            </span>
          </span>
        )}
      </span>
    </div>
  );
}
