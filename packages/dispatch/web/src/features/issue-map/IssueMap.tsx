import type { IssueMapCard, IssueMapHead, IssueMapLane } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  Component,
  type CSSProperties,
  type ErrorInfo,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { isMapTooLarge } from "../../api/client";
import { issueMapQuery } from "../../api/issue-map";
import { useReadState } from "../../api/page-error";
import { Timestamp, useRelativeTimeTick } from "../../components/list/age";
import { HolderName } from "../../components/list/holder";
import { PriorityWord } from "../../components/list/priority";
import { StatusWord } from "../../components/list/status";
import { MOVING_STATUSES } from "../../components/list/status-glyph";
import { QueryError } from "../../components/QueryError";
import { useMediaQuery } from "../../hooks/useDialog";
import { remPixels } from "../../lib/rem-pixels";
import {
  textMutedOnCanvas,
  textPrimaryOnSurface,
  textSecondaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { type Box, type MapArrow, routeArrows } from "./issue-map-arrows";
import {
  type CardWords,
  drawnCards,
  issueMapWords,
  tooLargeToReadLine,
  tooManyToDrawLine,
  waitsOnLead,
} from "./issue-map-words";

const ARROWS_QUERY = "(min-width: 64rem)";

type CardState = "bright" | "dim" | "done";

function cardState(status: string): CardState {
  if (status === "done") return "done";
  return MOVING_STATUSES.has(status) ? "bright" : "dim";
}

function changedToday(activeAt: string): boolean {
  const midnight = new Date();
  midnight.setHours(0, 0, 0, 0);
  return Date.parse(activeAt) >= midnight.getTime();
}

interface Placed {
  readonly card: IssueMapCard;
  readonly column: number;
  readonly row: number;
}

function placeCards(cards: readonly IssueMapCard[]): readonly Placed[] {
  const rows = new Map<number, number>();
  return cards.map((card) => {
    const column = card.column + 1;
    const row = (rows.get(column) ?? 0) + 1;
    rows.set(column, row);
    return { card, column, row };
  });
}

interface Measured {
  readonly cards: ReadonlyMap<string, Box>;
  readonly channel: number;
  readonly gutter: number;
  readonly height: number;
  readonly width: number;
}

function measureCards(host: HTMLElement, keys: readonly string[]): Measured | undefined {
  const origin = host.getBoundingClientRect();
  if (origin.width === 0 || origin.height === 0 || keys.length === 0) return undefined;
  const cards = new Map<string, Box>();
  for (const drawn of host.querySelectorAll<HTMLElement>("[data-map-card]")) {
    const key = drawn.dataset.mapCard;
    const box = drawn.getBoundingClientRect();
    if (key === undefined || box.width === 0 || box.height === 0) return undefined;
    cards.set(key, {
      bottom: box.bottom - origin.top,
      left: box.left - origin.left,
      right: box.right - origin.left,
      top: box.top - origin.top,
    });
  }
  for (const key of keys) {
    if (!cards.has(key)) return undefined;
  }
  const rem = remPixels();
  if (!Number.isFinite(rem) || rem <= 0) return undefined;
  return { cards, channel: rem, gutter: 3 * rem, height: origin.height, width: origin.width };
}

function sameMeasure(before: Measured | undefined, now: Measured | undefined): boolean {
  if (before === undefined || now === undefined) return before === now;
  if (
    before.width !== now.width ||
    before.height !== now.height ||
    before.channel !== now.channel ||
    before.gutter !== now.gutter
  )
    return false;
  if (before.cards.size !== now.cards.size) return false;
  for (const [key, box] of now.cards) {
    const was = before.cards.get(key);
    if (
      was === undefined ||
      was.left !== box.left ||
      was.top !== box.top ||
      was.right !== box.right ||
      was.bottom !== box.bottom
    ) {
      return false;
    }
  }
  return true;
}

function useMeasuredCards(
  host: RefObject<HTMLElement | null>,
  keys: readonly string[]
): Measured | undefined {
  const [measured, setMeasured] = useState<Measured | undefined>(undefined);
  useEffect(() => {
    const box = host.current;
    if (box === null) return;
    let frame = 0;
    const read = (): void => {
      const now = measureCards(box, keys);
      setMeasured((before) => (sameMeasure(before, now) ? before : now));
    };
    const schedule = (): void => {
      if (frame !== 0) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        read();
      });
    };
    read();
    window.addEventListener("resize", schedule);
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(schedule);
    sizes?.observe(box);
    for (const drawn of box.querySelectorAll("[data-map-card]")) sizes?.observe(drawn);
    document.fonts?.addEventListener("loadingdone", schedule);
    return () => {
      if (frame !== 0) cancelAnimationFrame(frame);
      window.removeEventListener("resize", schedule);
      sizes?.disconnect();
      document.fonts?.removeEventListener("loadingdone", schedule);
    };
  }, [host, keys]);
  return measured;
}

class ArrowBoundary extends Component<
  { children: ReactNode; arrows: readonly MapArrow[]; measured: Measured | undefined },
  { failed: boolean }
> {
  state = { failed: false };

  static getDerivedStateFromError(): { failed: boolean } {
    return { failed: true };
  }

  componentDidCatch(error: unknown, info: ErrorInfo): void {
    console.error("Dispatch: the issue map could not route its arrows", error, info.componentStack);
  }

  componentDidUpdate(previous: {
    arrows: readonly MapArrow[];
    measured: Measured | undefined;
  }): void {
    if (
      (previous.arrows !== this.props.arrows || previous.measured !== this.props.measured) &&
      this.state.failed
    ) {
      this.setState({ failed: false });
    }
  }

  render(): ReactNode {
    return this.state.failed ? (
      <p className={`px-4 pb-4 text-sm ${textSecondaryOnCanvas}`} role="alert">
        The map's arrows could not be drawn.
      </p>
    ) : (
      this.props.children
    );
  }
}

function ArrowLayer({
  arrows,
  measured,
  marked,
}: {
  arrows: readonly MapArrow[];
  measured: Measured | undefined;
  marked: string | undefined;
}): ReactNode {
  const markerId = `issue-map-arrow-${useId()}`;
  const routed = useMemo(
    () =>
      measured === undefined ||
      arrows.some((arrow) => !measured.cards.has(arrow.from) || !measured.cards.has(arrow.to))
        ? []
        : routeArrows({
            arrows,
            cards: measured.cards,
            channel: measured.channel,
            gutter: measured.gutter,
          }),
    [arrows, measured]
  );
  if (measured === undefined || routed.length === 0) return null;
  return (
    <svg
      aria-hidden="true"
      className={`pointer-events-none absolute top-0 left-0 ${textMutedOnCanvas}`}
      height={measured.height}
      width={measured.width}
    >
      <defs>
        <marker
          id={markerId}
          markerHeight="6"
          markerWidth="6"
          orient="auto-start-reverse"
          refX="5"
          refY="3"
          viewBox="0 0 6 6"
        >
          <path d="M0,0 L6,3 L0,6 z" fill="currentColor" />
        </marker>
      </defs>
      {routed.map((arrow) => {
        const joined = arrow.from === marked || arrow.to === marked;
        return (
          <path
            d={arrow.d}
            data-from={arrow.from}
            data-map-arrow=""
            data-map-marked={joined ? "" : undefined}
            data-to={arrow.to}
            fill="none"
            key={`${arrow.from}->${arrow.to}`}
            markerEnd={`url(#${markerId})`}
            stroke="currentColor"
            strokeWidth={joined ? 2.5 : 1.5}
          />
        );
      })}
    </svg>
  );
}

function MeasuredArrows({
  arrows,
  host,
  keys,
  marked,
}: {
  arrows: readonly MapArrow[];
  host: RefObject<HTMLElement | null>;
  keys: readonly string[];
  marked: string | undefined;
}): ReactNode {
  const measured = useMeasuredCards(host, keys);
  return (
    <ArrowBoundary arrows={arrows} measured={measured}>
      <ArrowLayer arrows={arrows} marked={marked} measured={measured} />
    </ArrowBoundary>
  );
}

const CARD_CLASS = "block w-64 rounded-lg border p-3 text-sm";

function cardClassName(state: CardState, marked: boolean): string {
  const ground = state === "bright" ? surfaceBg : surfaceMutedBg;
  const edge = state === "bright" ? borderStrong : borderDefault;
  return `${CARD_CLASS} ${ground} ${edge}${marked ? " shadow-md" : ""}`;
}

function MapCard({
  card,
  head = false,
  marked,
  onFocusChange,
  onHoverChange,
  style,
  words,
}: ({ card: IssueMapHead; head: true } | { card: IssueMapCard; head?: false }) & {
  marked: boolean;
  onFocusChange: (key: string | undefined) => void;
  onHoverChange: (key: string | undefined) => void;
  style?: CSSProperties;
  words: CardWords | undefined;
}): ReactNode {
  const state = cardState(card.status);
  useRelativeTimeTick(state === "bright");
  const today = state === "bright" && changedToday(card.active_at);
  const struck = state === "done" ? "line-through" : "";
  const title = state === "bright" ? textPrimaryOnSurface : textSecondaryOnSurfaceMuted;
  const facts = state === "bright" ? textSecondaryOnSurface : textMutedOnSurfaceMuted;
  const lines = words?.lines ?? [];
  const outside = words?.outside ?? [];
  return (
    <Link
      className={cardClassName(state, marked)}
      data-map-card={card.key}
      data-map-column={"column" in card ? card.column : undefined}
      data-map-head={head ? "" : undefined}
      data-map-marked={marked ? "" : undefined}
      data-map-state={state}
      data-map-today={today ? "" : undefined}
      onBlur={() => onFocusChange(undefined)}
      onFocus={() => onFocusChange(card.key)}
      onMouseEnter={() => onHoverChange(card.key)}
      onMouseLeave={() => onHoverChange(undefined)}
      style={style}
      to={buildIssuePath({ key: card.key, kind: "issue" })}
    >
      <span className={`flex flex-wrap items-baseline gap-x-2 ${title}`}>
        <span className={`font-medium ${struck}`}>{card.key}</span>
        {card.resolved_priority === null ? null : (
          <PriorityWord className={facts} level={card.resolved_priority} />
        )}
      </span>
      <span className={`block [overflow-wrap:anywhere] ${title} ${struck}`}>{card.title}</span>
      <span className={`mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs ${facts}`}>
        <StatusWord status={card.status} wording="plain" />
        <span>
          {card.subtree_done} of {card.subtree_total} done
        </span>
        {card.claim == null ? null : (
          <HolderName claim={card.claim} className="min-w-0 [overflow-wrap:anywhere]" />
        )}
        <Timestamp at={card.active_at} />
        {today ? <span className="font-medium">Today</span> : null}
      </span>
      {lines.length + outside.length === 0 ? null : (
        <span className={`mt-1 block text-xs [overflow-wrap:anywhere] ${facts}`}>
          {lines.map((line) => (
            <span className="block" key={line}>
              {line}
            </span>
          ))}
          {outside.map((issue) => (
            <span className="block" key={issue.key}>
              {waitsOnLead(issue)}
              <StatusWord status={issue.status} wording="plain" />
            </span>
          ))}
        </span>
      )}
    </Link>
  );
}

function Lane({
  lane,
  first,
  marked,
  onFocusChange,
  onHoverChange,
  reserveHeadColumn,
  wide,
  words,
}: {
  lane: IssueMapLane;
  first: boolean;
  marked: ReadonlySet<string>;
  onFocusChange: (key: string | undefined) => void;
  onHoverChange: (key: string | undefined) => void;
  reserveHeadColumn: boolean;
  wide: boolean;
  words: ReadonlyMap<string, CardWords>;
}): ReactNode {
  const placed = placeCards(lane.cards ?? []);
  return (
    <div
      // biome-ignore lint/plugin/literal-style: 48 px is the gutter the arrows run in (`gutter` of measureCards): three tracks 8 px apart with 16 px at each side for an arrow's turn; the scale's 32 px leaves one track for all of them
      className={`${wide ? "flex w-max min-w-full items-start gap-x-12 px-12 py-4" : "flex flex-col gap-y-4 p-4"} ${first ? "" : `border-t ${borderDefault}`}`}
      data-map-lane=""
    >
      {lane.head === null ? (
        reserveHeadColumn ? (
          <div aria-hidden="true" className="w-64 shrink-0" data-map-head-slot="" />
        ) : null
      ) : (
        <MapCard
          card={lane.head}
          head
          marked={marked.has(lane.head.key)}
          onFocusChange={onFocusChange}
          onHoverChange={onHoverChange}
          words={words.get(lane.head.key)}
        />
      )}
      <div
        // biome-ignore lint/plugin/literal-style: the same 48 px gutter, between the columns of cards
        className={wide ? "grid items-start gap-x-12 gap-y-4" : "flex flex-col gap-y-4"}
      >
        {placed.map(({ card, column, row }) => (
          <MapCard
            card={card}
            key={card.key}
            marked={marked.has(card.key)}
            style={wide ? { gridColumn: column, gridRow: row } : undefined}
            onFocusChange={onFocusChange}
            onHoverChange={onHoverChange}
            words={words.get(card.key)}
          />
        ))}
      </div>
    </div>
  );
}

function MapRegion({ children }: { children: ReactNode }): ReactNode {
  return (
    <section aria-label="Map" className="mb-3" data-testid="issue-map">
      {children}
    </section>
  );
}

export function IssueMap({ issueKey }: { issueKey: string }): ReactNode {
  const mapQuery = issueMapQuery(issueKey);
  const map = useQuery(mapQuery);
  const error = useReadState(mapQuery.queryKey).error ?? null;
  const wide = useMediaQuery(ARROWS_QUERY);
  const [hovered, setHovered] = useState<string | undefined>(undefined);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const marked = hovered ?? focused;
  const host = useRef<HTMLDivElement | null>(null);
  const answer = map.data === undefined || "refusal" in map.data ? undefined : map.data;
  const cards = useMemo(() => drawnCards(answer), [answer]);
  const words = useMemo(() => issueMapWords(answer), [answer]);
  const keys = useMemo(() => cards.map((card) => card.key), [cards]);
  const arrows = useMemo((): readonly MapArrow[] => {
    const cardByKey = new Map(cards.map((card) => [card.key, card]));
    return (answer?.arrows ?? []).map((arrow) => {
      const from = cardByKey.get(arrow.from);
      return {
        from: arrow.from,
        loop: from !== undefined && "group" in from && from.group?.includes(arrow.to) === true,
        to: arrow.to,
      };
    });
  }, [answer, cards]);
  const markedCards = useMemo(
    () =>
      marked === undefined
        ? new Set<string>()
        : new Set([marked, ...(words.get(marked)?.joins ?? [])]),
    [marked, words]
  );

  const refusal = map.data !== undefined && "refusal" in map.data ? map.data.refusal : error;
  const refreshFailure =
    error === null || map.data === undefined ? null : (
      <QueryError
        error={error}
        message="Could not refresh the map. Showing the last loaded map."
        onRetry={() => void map.refetch()}
        reads={[map]}
      />
    );
  if (isMapTooLarge(refusal) && refusal.limit !== undefined) {
    return (
      <MapRegion>
        {refreshFailure}
        <p className={`text-sm ${textSecondaryOnCanvas}`}>{tooLargeToReadLine(refusal.limit)}</p>
      </MapRegion>
    );
  }
  if (answer === undefined) {
    return refusal === null ? null : (
      <MapRegion>
        <QueryError
          error={refusal}
          message="Could not load the map."
          onRetry={() => void map.refetch()}
          reads={[map]}
        />
      </MapRegion>
    );
  }
  if (answer.too_many !== undefined) {
    return (
      <MapRegion>
        {refreshFailure}
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {tooManyToDrawLine(answer.too_many.cards)}
        </p>
      </MapRegion>
    );
  }
  const lanes = answer.lanes ?? [];
  if (lanes.length === 0) return null;
  const reserveHeadColumn = wide && lanes.some((lane) => lane.head !== null);

  return (
    <MapRegion>
      {refreshFailure}
      <div
        className={`overflow-x-auto rounded-lg border ${borderDefault}`}
        data-layout-scroll="map"
        tabIndex={keys.length > 0 ? -1 : undefined}
      >
        <div className={`relative ${wide ? "w-max min-w-full" : "w-full"}`} ref={host}>
          {lanes.map((lane, index) => (
            <Lane
              first={index === 0}
              key={lane.head?.key ?? `lane-${index}`}
              lane={lane}
              marked={markedCards}
              onFocusChange={setFocused}
              onHoverChange={setHovered}
              reserveHeadColumn={reserveHeadColumn}
              wide={wide}
              words={words}
            />
          ))}
          {wide ? <MeasuredArrows arrows={arrows} host={host} keys={keys} marked={marked} /> : null}
        </div>
      </div>
    </MapRegion>
  );
}
