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
import { QueryError } from "../../components/QueryError";
import { MOVING_STATUSES } from "../../components/status-glyph";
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
import { NoTooltips } from "../issue-page/NoTooltips";
import { issueStatusWord } from "../issue-page/page-words";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { Timestamp, useRelativeTimeTick } from "../refs/Timestamp";
import { useMediaQuery } from "../shell/useDialog";
import { type Box, type MapArrow, routeArrows } from "./issue-map-arrows";
import {
  type CardWords,
  drawnCards,
  issueMapWords,
  tooLargeToReadLine,
  tooManyToDrawLine,
} from "./issue-map-words";

/**
 * The map of one issue tree, above the list of children of its Children tab (spec R1): the
 * issue's children and grandchildren as cards in lanes, with an arrow from each card to each card
 * that waits on it. One request draws it (`issueMapQuery`), and an event of any issue of the tree
 * refreshes that read, so an open map follows the work with no reload (spec R10 and R11).
 *
 * The server fixes the lanes and the columns, so the page lays the cards out in a CSS grid and
 * routes the arrows through the free space between them (`routeArrows`): no layout library, which
 * would add a large dependency to this chunk to recompute what the answer already carries.
 *
 * Below `lg` the map draws no arrow and lists the lanes one under another, the cards of each in
 * column order (spec R9). The words on each card say the same as the arrows at every width
 * (`issue-map-words.ts`), so nothing a reader needs is in the arrows alone.
 */

/** Tailwind's `lg`, in `rem` as the stylesheet declares it, so the map and the classes switch at
 *  one width whatever the reader's default font size (`features/shell/useDialog.ts`). */
const ARROWS_QUERY = "(min-width: 64rem)";

type CardState = "bright" | "dim" | "done";

/** A card is bright in the statuses of work that moves (spec R4 and its decision), the app's one
 *  typed set of them (`MOVING_STATUSES`): `retro` is dim, because its work has merged. */
function cardState(status: string): CardState {
  if (status === "done") return "done";
  return MOVING_STATUSES.has(status) ? "bright" : "dim";
}

/** Whether the newest change under a card falls since 00:00 in the reader's own time zone. */
function changedToday(activeAt: string): boolean {
  const midnight = new Date();
  midnight.setHours(0, 0, 0, 0);
  return Date.parse(activeAt) >= midnight.getTime();
}

/** Where a card stands in its lane's grid: the column of its dependency step, which the server
 *  numbers from 0 with no gap (`placeIssueMapColumns`), counted from 1, and its row inside that
 *  column, counted in the order the cards arrive in. */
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

/** The box of each drawn card in the map's own coordinates, and the size of the map, or
 *  undefined where the map is not laid out: a card the answer names that the page has not drawn
 *  yet, or a box of no size, which is every box in happy-dom, where nothing is laid out. The
 *  router is then never handed a layout its arrows have no boxes for. */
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
  // The lane's Tailwind gaps and padding are 3rem across and 1rem down. Read the root font
  // with the boxes so the router receives those same spaces in pixels at any font size.
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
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

/**
 * The boxes the arrows are routed from, measured again whenever they can have moved: the window
 * resizing, a font loading and the cards themselves changing size, which a `ResizeObserver` over
 * the map and each card reports. Every trigger joins into one measurement per animation frame,
 * because routing 300 arrows over 200 cards takes about half a second. A measurement equal to the
 * one before it keeps the same object, so the routing is not run again for it.
 */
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
    // happy-dom lays nothing out and has no `ResizeObserver`; there every box reads 0×0 anyway.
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

/**
 * Keeps a failure to route the arrows inside the arrow layer: `routeArrows` throws where it finds
 * no route, which is a defect of the layout rather than of the answer, and the cards and their
 * link words carry every link in words. Report the incomplete layer on the map as well as to
 * the console, without taking the cards down with it. Changed arrows or boxes reset it.
 */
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

/** The arrows over the cards, each from the right side of the card it leaves to the card that
 *  waits on it, and each marked with the card the reader points at. */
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
            obstacles: [],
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

/** Measurement stays outside the error boundary so a resized layout can recover a failed route. */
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

/** One ground and one border colour, never two of either: two utilities of one property leave
 *  the stylesheet's own order to decide which colour a card wears. A card the reader marks keeps
 *  its colours and takes a shadow, so the mark is no colour a reader must tell from another. */
function cardClassName(state: CardState, marked: boolean): string {
  const ground = state === "bright" ? surfaceBg : surfaceMutedBg;
  const edge = state === "bright" ? borderStrong : borderDefault;
  return `${CARD_CLASS} ${ground} ${edge}${marked ? " shadow-md" : ""}`;
}

/** One card: a link to the issue's own page, carrying everything the map says of it (spec R3),
 *  and the words of its links (spec R8). */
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
  words: readonly string[];
}): ReactNode {
  const state = cardState(card.status);
  useRelativeTimeTick(state === "bright");
  const today = state === "bright" && changedToday(card.active_at);
  const struck = state === "done" ? "line-through" : "";
  const title = state === "bright" ? textPrimaryOnSurface : textSecondaryOnSurfaceMuted;
  const facts = state === "bright" ? textSecondaryOnSurface : textMutedOnSurfaceMuted;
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
          <span className={facts}>P{card.resolved_priority}</span>
        )}
      </span>
      <span className={`block [overflow-wrap:anywhere] ${title} ${struck}`}>{card.title}</span>
      <span className={`mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs ${facts}`}>
        <span>{issueStatusWord(card.status)}</span>
        <span>
          {card.subtree_done} of {card.subtree_total} done
        </span>
        {card.claim == null ? null : <AgentName actor={card.claim.actor} kind="static" />}
        <Timestamp at={card.active_at} />
        {today ? <span className="font-medium">Today</span> : null}
      </span>
      {words.length === 0 ? null : (
        <span className={`mt-1 block text-xs [overflow-wrap:anywhere] ${facts}`}>
          {words.map((line) => (
            <span className="block" key={line}>
              {line}
            </span>
          ))}
        </span>
      )}
    </Link>
  );
}

/** One lane: the child at its head, where it has one, and the cards of its children standing in
 *  their columns. Its padding and its gaps are the free space the arrows are routed through. */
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
          words={words.get(lane.head.key)?.lines ?? []}
        />
      )}
      <div className={wide ? "grid items-start gap-x-12 gap-y-4" : "flex flex-col gap-y-4"}>
        {placed.map(({ card, column, row }) => (
          <MapCard
            card={card}
            key={card.key}
            marked={marked.has(card.key)}
            style={wide ? { gridColumn: column, gridRow: row } : undefined}
            onFocusChange={onFocusChange}
            onHoverChange={onHoverChange}
            words={words.get(card.key)?.lines ?? []}
          />
        ))}
      </div>
    </div>
  );
}

function MapRegion({ children }: { children: ReactNode }): ReactNode {
  return (
    <NoTooltips>
      <section aria-label="Map" className="mb-3" data-testid="issue-map">
        {children}
      </section>
    </NoTooltips>
  );
}

export function IssueMap({ issueKey }: { issueKey: string }): ReactNode {
  const map = useQuery(issueMapQuery(issueKey));
  const wide = useMediaQuery(ARROWS_QUERY);
  const [hovered, setHovered] = useState<string | undefined>(undefined);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const marked = hovered ?? focused;
  const host = useRef<HTMLDivElement | null>(null);
  const answer = map.data === undefined || "refusal" in map.data ? undefined : map.data;
  const words = useMemo(() => issueMapWords(answer), [answer]);
  const keys = useMemo(() => drawnCards(answer).map((card) => card.key), [answer]);
  const arrows = useMemo((): readonly MapArrow[] => {
    const cards = new Map(drawnCards(answer).map((card) => [card.key, card]));
    return (answer?.arrows ?? []).map((arrow) => {
      const from = cards.get(arrow.from);
      return {
        from: arrow.from,
        loop: from !== undefined && "group" in from && from.group?.includes(arrow.to) === true,
        to: arrow.to,
      };
    });
  }, [answer]);
  const markedCards = useMemo(
    () =>
      marked === undefined
        ? new Set<string>()
        : new Set([marked, ...(words.get(marked)?.joins ?? [])]),
    [marked, words]
  );

  const refusal = map.data !== undefined && "refusal" in map.data ? map.data.refusal : map.error;
  const refreshFailure =
    map.error === null || map.data === undefined ? null : (
      <QueryError
        error={map.error}
        message="Could not refresh the map. Showing the last loaded map."
        onRetry={() => void map.refetch()}
        retrying={map.isFetching}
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
          retrying={map.isFetching}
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
        className={`overflow-x-auto rounded-xl border ${borderDefault}`}
        data-layout-scroll="map"
        // Card links remain in Tab order; Firefox must not add a stop on their scroll box.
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
