import type { IssueMapHead, IssueMapResponse } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  type PointerEvent,
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { isMapTooLarge } from "../../api/client";
import { issueMapQuery } from "../../api/issue-map";
import { BarAction } from "../../components/BarAction";
import { QueryError } from "../../components/QueryError";
import { StatusGlyph } from "../../components/StatusGlyph";
import { observeScrollers } from "../../components/scroll-box-names";
import {
  borderDefault,
  card,
  linkHoverText,
  linkText,
  surfaceMutedBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { statusText } from "../project/board-model";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { requestMapLayout } from "./issue-map-jobs";
import type { IssueMapLayout, MapPoint } from "./issue-map-layout";
import { MAP_CONTENT_LEFT, type MapProfile, mapProfile } from "./issue-map-profile";
import {
  drawnCards,
  issueMapWords,
  tooLargeToReadLine,
  tooManyToDrawLine,
} from "./issue-map-words";

type MappedIssue = Pick<IssueMapHead, "key" | "title" | "status">;

const GROUP_NAME = {
  children: "Children",
  other: "Other children",
  related: "Children with links",
};
const MIN_ZOOM = 1;
const MAX_ZOOM = 2;
const ZOOM_STEP = 0.25;

function MapRegion({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <section aria-label="Map" className="mb-3 min-w-0" data-testid="issue-map">
      {children}
    </section>
  );
}

function MapTile({
  issue,
  place,
  parent = false,
  marked,
  details,
  onHover,
  onFocus,
}: {
  readonly issue: MappedIssue;
  readonly place: Omit<IssueMapLayout["tiles"][number], "key">;
  readonly parent?: boolean;
  readonly marked: boolean;
  readonly details: readonly string[];
  readonly onHover: (key: string | undefined) => void;
  readonly onFocus: (key: string | undefined) => void;
}): ReactNode {
  return (
    <Link
      aria-description={details.length === 0 ? undefined : details.join(". ")}
      className={`absolute flex min-w-0 flex-col justify-center rounded-md border px-1.5 text-[12px] leading-[16px] ${borderDefault} ${parent ? surfaceMutedBg : card} ${linkHoverText} ${marked ? "ring-1 ring-link" : ""}`}
      data-map-card={issue.key}
      data-map-child={parent ? undefined : issue.key}
      data-map-marked={marked ? "" : undefined}
      onBlur={() => onFocus(undefined)}
      onFocus={() => onFocus(issue.key)}
      onMouseEnter={() => onHover(issue.key)}
      onMouseLeave={() => onHover(undefined)}
      style={{ height: place.height, left: place.x, top: place.y, width: place.width }}
      title={[`${issue.key} · ${issue.title} · ${statusText(issue.status)}`, ...details].join("\n")}
      to={buildIssuePath({ key: issue.key, kind: "issue" })}
      {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
    >
      <strong className="flex items-center gap-1" data-map-label="">
        <StatusGlyph status={issue.status} />
        {issue.key}
      </strong>
      <span className={`block truncate ${textSecondaryOnSurface}`} data-map-label="">
        {issue.title}
      </span>
    </Link>
  );
}

function Routes({
  layout,
  marked,
}: {
  readonly layout: IssueMapLayout;
  readonly marked: string | undefined;
}): ReactNode {
  const marker = useId();
  return (
    <svg
      aria-hidden="true"
      className="pointer-events-none absolute inset-0"
      height={layout.height}
      width={layout.width}
    >
      <defs>
        <marker
          id={marker}
          markerHeight="6"
          markerWidth="6"
          orient="auto"
          refX="7"
          refY="4"
          viewBox="0 0 8 8"
        >
          <path className={linkText} d="M0 0 8 4 0 8Z" fill="currentColor" />
        </marker>
      </defs>
      <path
        className={textSecondaryOnSurface}
        d={layout.trunk}
        fill="none"
        stroke="currentColor"
        strokeWidth="1.25"
      />
      {layout.lines.map(({ kind, from, to, points }) => {
        const dependency = kind === "dependency";
        return (
          <polyline
            className={dependency ? linkText : textSecondaryOnSurface}
            data-map-dependency={dependency ? `${from}:${to}` : undefined}
            fill="none"
            key={`${kind}:${from}:${to}`}
            markerEnd={dependency ? `url(#${marker})` : undefined}
            points={points.map(({ x, y }) => `${x},${y}`).join(" ")}
            stroke="currentColor"
            strokeLinejoin="round"
            strokeWidth={marked === from || marked === to ? "2.5" : "1.5"}
          />
        );
      })}
    </svg>
  );
}

interface RenderedMap {
  readonly answer: IssueMapResponse;
  readonly profile: MapProfile;
  readonly layout: IssueMapLayout | null;
}

function MapDrawing({
  issue,
  answer,
}: {
  readonly issue: MappedIssue;
  readonly answer: IssueMapResponse;
}): ReactNode {
  const frame = useRef<HTMLDivElement>(null);
  const viewport = useRef<HTMLElement>(null);
  const targetScroll = useRef<(MapPoint & { zoom: number }) | null>(null);
  const drag = useRef<(MapPoint & { pointer: number }) | null>(null);
  const [profile, setProfile] = useState(() => mapProfile(1216));
  const [snapshot, setSnapshot] = useState<RenderedMap>();
  const [zoom, setZoom] = useState(MIN_ZOOM);
  const [hovered, setHovered] = useState<string>();
  const [focused, setFocused] = useState<string>();
  const minimum = useId();
  const maximum = useId();
  const marked = hovered ?? focused;
  const drawn = snapshot?.layout != null;

  useLayoutEffect(() => {
    const element = frame.current;
    if (element === null) return;
    const measure = () => {
      if (element.clientWidth === 0) return;
      const next = mapProfile(element.clientWidth);
      setProfile((old) =>
        old.columns === next.columns &&
        old.compact === next.compact &&
        old.tileWidth === next.tileWidth
          ? old
          : next
      );
    };
    measure();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    sizes?.observe(element);
    return () => sizes?.disconnect();
  }, []);

  useEffect(
    () => requestMapLayout(answer, profile, (layout) => setSnapshot({ answer, profile, layout })),
    [answer, profile]
  );

  useLayoutEffect(() => {
    const element = viewport.current;
    if (!drawn || element === null) return;
    return observeScrollers(element, {
      mode: "out-of-tab-order",
      name: "Pan issue map",
      rowFocus: "held",
      selfOnly: true,
    });
  }, [drawn]);

  useLayoutEffect(() => {
    const target = targetScroll.current;
    if (target?.zoom !== zoom) return;
    targetScroll.current = null;
    viewport.current?.scrollTo(target.x, target.y);
  }, [zoom]);

  const cards = useMemo(
    () => new Map(drawnCards(snapshot?.answer).map((issue) => [issue.key, issue])),
    [snapshot?.answer]
  );
  const words = useMemo(() => issueMapWords(snapshot?.answer), [snapshot?.answer]);
  if (snapshot === undefined) return <div ref={frame} />;
  const { layout } = snapshot;
  if (layout === null)
    return (
      <div ref={frame} className={textSecondaryOnSurface}>
        Could not draw the map.
      </div>
    );

  const changeZoom = (next: number, reset = false) => {
    const element = viewport.current;
    if (element === null) return;
    if (reset && next === zoom) {
      element.scrollTo(0, 0);
      return;
    }
    const centerX = element.clientWidth / 2;
    const centerY = element.clientHeight / 2;
    const ratio = next / zoom;
    targetScroll.current = reset
      ? { x: 0, y: 0, zoom: next }
      : {
          x: (element.scrollLeft + centerX) * ratio - centerX,
          y: (element.scrollTop + centerY) * ratio - centerY,
          zoom: next,
        };
    setZoom(next);
  };

  const startPan = (event: PointerEvent<HTMLElement>) => {
    if (
      event.pointerType !== "mouse" ||
      event.button !== 0 ||
      !(event.target instanceof Element) ||
      event.target.closest("a,button") !== null
    )
      return;
    const box = event.currentTarget;
    const rect = box.getBoundingClientRect();
    if (
      event.clientX >= rect.left + box.clientWidth ||
      event.clientY >= rect.top + box.clientHeight
    )
      return;
    drag.current = {
      pointer: event.pointerId,
      x: event.clientX + box.scrollLeft,
      y: event.clientY + box.scrollTop,
    };
    box.setPointerCapture(event.pointerId);
  };

  return (
    <div className={`overflow-hidden rounded-lg border ${borderDefault} ${card}`} ref={frame}>
      <div
        className={`flex flex-wrap items-center justify-between gap-x-2 border-b px-2 py-1 ${borderDefault}`}
      >
        <h3 className="text-sm font-semibold">Children map</h3>
        <div className="flex items-center gap-1">
          <span className="sr-only" id={minimum}>
            Minimum zoom
          </span>
          <span className="sr-only" id={maximum}>
            Maximum zoom
          </span>
          <BarAction
            iconOnly
            icon={<span aria-hidden="true">−</span>}
            label="Zoom out"
            onPress={() => changeZoom(Math.max(MIN_ZOOM, zoom - ZOOM_STEP))}
            refusal={zoom === MIN_ZOOM ? { id: minimum, words: "Minimum zoom" } : undefined}
          />
          <BarAction
            iconOnly
            icon={<span className="text-xs tabular-nums">{zoom * 100}%</span>}
            label="Reset map view"
            onPress={() => changeZoom(MIN_ZOOM, true)}
          />
          <BarAction
            iconOnly
            icon={<span aria-hidden="true">+</span>}
            label="Zoom in"
            onPress={() => changeZoom(Math.min(MAX_ZOOM, zoom + ZOOM_STEP))}
            refusal={zoom === MAX_ZOOM ? { id: maximum, words: "Maximum zoom" } : undefined}
          />
        </div>
      </div>
      <div
        className={`flex flex-wrap gap-x-3 gap-y-1 border-b px-2 py-1 text-xs ${borderDefault} ${textSecondaryOnSurface}`}
      >
        <span>
          <span aria-hidden="true">─ </span>Parent
        </span>
        <span>
          <span aria-hidden="true" className={linkText}>
            →{" "}
          </span>
          Blocks
        </span>
      </div>
      <section
        aria-busy={snapshot.answer !== answer || snapshot.profile !== profile}
        aria-label="Pan issue map"
        className={`cursor-grab overflow-auto overscroll-contain active:cursor-grabbing ${surfaceMutedBg}`}
        data-layout-scroll="map"
        onLostPointerCapture={() => {
          drag.current = null;
        }}
        onPointerDown={startPan}
        onPointerMove={(event) => {
          const start = drag.current;
          if (start?.pointer === event.pointerId) {
            event.currentTarget.scrollTo(start.x - event.clientX, start.y - event.clientY);
          }
        }}
        ref={viewport}
        style={{ maxHeight: profile.compact ? 400 : 620 }}
      >
        <div
          className="overflow-hidden"
          style={{ width: Math.ceil(layout.width * zoom), height: Math.ceil(layout.height * zoom) }}
        >
          <div
            className="relative origin-top-left"
            style={{ width: layout.width, height: layout.height, transform: `scale(${zoom})` }}
          >
            <Routes layout={layout} marked={marked} />
            <MapTile
              issue={issue}
              place={layout.parent}
              parent
              marked={marked === issue.key}
              details={[]}
              onHover={setHovered}
              onFocus={setFocused}
            />
            {layout.groups.map(({ kind, y, count }) => (
              <div
                className={`absolute whitespace-nowrap text-[12px] font-semibold leading-5 ${textSecondaryOnSurface}`}
                data-map-label=""
                key={kind}
                style={{ left: MAP_CONTENT_LEFT, top: y }}
              >
                {GROUP_NAME[kind]} <span className="font-normal">{count}</span>
              </div>
            ))}
            {layout.tiles.map((place) => {
              const record = cards.get(place.key);
              if (record === undefined) return null;
              const relations = words.get(record.key);
              const details = [
                ...(record.resolved_priority == null ? [] : [`P${record.resolved_priority}`]),
                `${record.subtree_done}/${record.subtree_total} done`,
                ...(relations?.lines ?? []),
              ];
              return (
                <MapTile
                  key={record.key}
                  issue={record}
                  place={place}
                  marked={
                    marked === record.key ||
                    (marked !== undefined && relations?.joins.has(marked) === true)
                  }
                  details={details}
                  onHover={setHovered}
                  onFocus={setFocused}
                />
              );
            })}
          </div>
        </div>
      </section>
    </div>
  );
}

export function IssueMap({ issue }: { readonly issue: MappedIssue }): ReactNode {
  const map = useQuery(issueMapQuery(issue.key));
  const answer = map.data === undefined || "refusal" in map.data ? undefined : map.data;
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
        <p className={`text-sm ${textSecondaryOnSurface}`}>{tooLargeToReadLine(refusal.limit)}</p>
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
        <p className={`text-sm ${textSecondaryOnSurface}`}>
          {tooManyToDrawLine(answer.too_many.cards)}
        </p>
      </MapRegion>
    );
  }
  if ((answer.lanes ?? []).length === 0) return null;
  return (
    <MapRegion>
      {refreshFailure}
      <MapDrawing answer={answer} issue={issue} />
    </MapRegion>
  );
}
