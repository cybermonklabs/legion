import { CardHeader } from "@legion/design/compositions";
import { Badge, Button, Chip } from "@legion/design/ui";
import { type Ref, useCallback, useEffect, useRef, useState } from "react";
import type { Receipt, Selection } from "../../../shared/contract";
import { type Marker, markersSchema, type RoleRow } from "../../../shared/timeline";
import { isStaleGeneration } from "../api";
import { useActivityPages } from "../pages";
import { LoadError } from "../receipt";
import { sessionName, type Target, targetData } from "../surfaces/timeline/inspector";
import { countLabel, hours, measured, stamp, words } from "../surfaces/timeline/present";
import { PullLines } from "../surfaces/timeline/pull-lines";
import { SkillsPanel, WorkflowSkillsPanel } from "../surfaces/timeline/skills";
import { Agents } from "./agents";
import { ago, dayHeading, type EventGroup, eventGroup, eventWords, hhmm, stateName } from "./words";

/** The event pages one day reads by itself before it asks for a click. */
const eventPageBound = 20;
const dayMs = 24 * 3_600_000;

/** Who the events belong to: the issue, and the session when the page is a session's. */
function eventParams(target: Target, receipt: Receipt) {
  return {
    issue: target.group.key,
    generation: receipt.generation,
    visibilityRevision: "1",
    ...(target.kind === "session" && {
      host: target.session.host,
      session: target.session.sessionId,
    }),
  };
}

/** The UTC dates of the window, newest first: slice 0 runs from the last midnight to the end. */
function daySlice(receipt: Receipt, day: number) {
  const end = Date.parse(receipt.window.to);
  const midnight = Math.floor((end - 1) / dayMs) * dayMs;
  const to = day === 0 ? end : midnight - (day - 1) * dayMs;
  const from = Math.max(Date.parse(receipt.window.from), midnight - day * dayMs);
  return { from, to };
}

function sliceCount(receipt: Receipt) {
  let count = 1;
  while (daySlice(receipt, count).from < daySlice(receipt, count).to) count++;
  return count;
}

/** The events of one day of the window, newest first. The read gives them oldest first. */
function useDayEvents(target: Target, selection: Selection, receipt: Receipt, day: number) {
  const { from, to } = daySlice(receipt, day);
  const query = useActivityPages(
    "/api/timeline/markers",
    markersSchema,
    {
      scope: selection.scope,
      window: { from: new Date(from).toISOString(), to: new Date(to).toISOString() },
    },
    eventParams(target, receipt),
    (page) => page.markers,
    target.group.kind === "issue"
  );
  const pages = query.data?.pages.length ?? 0;
  const { hasNextPage, isFetchingNextPage, error, fetchNextPage } = query;
  useEffect(() => {
    if (hasNextPage && !isFetchingNextPage && error === null && pages < eventPageBound)
      void fetchNextPage();
  }, [hasNextPage, isFetchingNextPage, error, pages, fetchNextPage]);
  const rows = isStaleGeneration(query.error)
    ? []
    : (query.data?.pages.flatMap((page) => page.markers.rows) ?? []);
  const newest = [...rows].sort((a, b) =>
    a.at === b.at ? b.id.localeCompare(a.id) : b.at.localeCompare(a.at)
  );
  const reading = query.isPending || (hasNextPage && pages < eventPageBound);
  return { query, newest, reading, first: from <= Date.parse(receipt.window.from) };
}

/** "Last change 12 min ago: merged #12543", from the newest event read. */
function movedLine(newest: Marker | undefined, windowTo: string) {
  if (newest === undefined) return "Nothing moved in this window";
  const { what } = eventWords(newest);
  const since = ago(Date.parse(windowTo) - Date.parse(newest.at));
  return `Last change ${since} ago: ${what.charAt(0).toLowerCase()}${what.slice(1)}`;
}

function Head({
  target,
  receipt,
  newest,
  reading,
  backLabel,
  close,
  headingRef,
}: {
  target: Target;
  receipt: Receipt;
  newest: Marker | undefined;
  reading: boolean;
  backLabel: string;
  close: () => void;
  headingRef: Ref<HTMLHeadingElement>;
}) {
  const { group } = target;
  const issue = group.kind === "issue" ? group.row : null;
  const dispatchHref = issue ? (issue.href ?? `dispatch://${group.key}`) : null;
  const name =
    target.kind === "group"
      ? group.kind === "issue"
        ? group.row.title || ""
        : ""
      : target.kind === "role"
        ? words(target.role.role)
        : sessionName(target.session);
  const state =
    target.kind === "group"
      ? issue
        ? words(issue.status ?? "Status not known")
        : "Experiment"
      : null;
  return (
    <div className="detail-head">
      <Button variant="secondary-compact" onClick={close}>
        {backLabel}
      </Button>
      <h2 className="sr-only" id="detail-title" ref={headingRef} tabIndex={-1}>
        {target.kind === "group" ? `${group.key} ${name}`.trim() : name}
      </h2>
      <div className="detail-title-line">
        <div className="detail-title-card">
          <CardHeader
            issue={
              target.kind === "group" && dispatchHref !== null
                ? { kind: "issue", issueKey: group.key, title: name, href: dispatchHref }
                : { kind: "item", title: target.kind === "group" ? group.key : name }
            }
          />
        </div>
        {state && <Badge>{state}</Badge>}
        {dispatchHref !== null && target.kind === "group" && (
          <a href={dispatchHref} className="text-link">
            Open in Dispatch ↗
          </a>
        )}
      </div>
      <p className="detail-line">
        {target.kind === "session" ? (
          <>
            {words(target.role.role)} on {group.key} · started {stamp(target.session.startedAt)} ·
            last step {stamp(target.session.endedAt)} UTC
          </>
        ) : target.kind === "role" ? (
          <>
            {target.role.sessions === 1 ? "1 session" : `${target.role.sessions} sessions`} on{" "}
            {group.key}
          </>
        ) : reading && newest === undefined ? (
          "Reading events…"
        ) : (
          movedLine(newest, receipt.window.to)
        )}
      </p>
    </div>
  );
}

function TimeBar({ target }: { target: Target }) {
  const data = targetData(target);
  const timeByState: RoleRow["timeByState"] = data.timeByState;
  const total = measured(timeByState);
  const unknown = data.timeByPart?.unknown ?? 0;
  const sessions = "sessions" in data ? data.sessions : undefined;
  const parts = Object.entries(timeByState ?? {})
    .filter(([, ms]) => ms >= 60_000)
    .sort((a, b) => b[1] - a[1]);
  return (
    <section className="detail-section" aria-labelledby="detail-time">
      <h3 id="detail-time">Where the time went</h3>
      {total !== null && total > 0 && sessions !== undefined && sessions > 1 && (
        <p className="detail-muted">
          {hours(total)} summed over {countLabel(sessions, "session")}
        </p>
      )}
      {total === null || total === 0 ? (
        <p className="detail-muted">No measured time in this window.</p>
      ) : (
        <>
          <div className="detail-bar-stack" role="img" aria-label={`${hours(total)} in all`}>
            {parts.map(([state, ms], index) => (
              <span
                key={state}
                data-part={index % 8}
                style={{ flexGrow: ms }}
                title={`${stateName(state)}: ${hours(ms)}`}
              />
            ))}
          </div>
          <ul className="detail-legend">
            {parts.map(([state, ms], index) => (
              <li key={state}>
                <span className="detail-swatch" data-part={index % 8} aria-hidden="true" />
                {stateName(state)} <strong>{hours(ms)}</strong>
              </li>
            ))}
            {unknown > 0 && (
              <li>
                <span className="detail-swatch" data-part="unknown" aria-hidden="true" />
                Not known <strong>{hours(unknown)}</strong>
                <span className="detail-muted"> (no transcript bounds)</span>
              </li>
            )}
          </ul>
        </>
      )}
    </section>
  );
}

const filters: { group: EventGroup; label: string }[] = [
  { group: "comment", label: "Comments" },
  { group: "status", label: "Status changes" },
  { group: "question", label: "Questions" },
  { group: "pull", label: "Pull requests" },
];

/** Events in a row with the same words and no text of their own read as one line. */
function runs(events: Marker[]) {
  const out: { event: Marker; count: number }[] = [];
  for (const event of events) {
    const last = out.at(-1);
    const words = eventWords(event);
    if (
      last &&
      words.text === null &&
      eventWords(last.event).text === null &&
      eventWords(last.event).what === words.what &&
      last.event.href === event.href
    )
      last.count++;
    else out.push({ event, count: 1 });
  }
  return out;
}

function EventDay({
  target,
  selection,
  receipt,
  day,
  chosen,
  onNewest,
  onEnd,
  reload,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  day: number;
  chosen: ReadonlySet<EventGroup>;
  onNewest: (day: number, event: Marker | null) => void;
  onEnd: () => void;
  reload: () => void;
}) {
  const { query, newest, reading, first } = useDayEvents(target, selection, receipt, day);
  const top = newest[0] ?? null;
  const failed = query.error !== null;
  useEffect(() => {
    if (!reading && !failed) onNewest(day, top);
  }, [reading, failed, day, top, onNewest]);
  useEffect(() => {
    if (first && !reading) onEnd();
  }, [first, reading, onEnd]);
  const shown = chosen.size === 0 ? newest : newest.filter((e) => chosen.has(eventGroup(e.kind)));
  const stale = isStaleGeneration(query.error);
  const at = new Date(daySlice(receipt, day).to - 1).toISOString();
  return (
    <div className="detail-day" data-day={day}>
      {(shown.length > 0 || reading || query.error) && <h4>{dayHeading(shown[0]?.at ?? at)}</h4>}
      {reading && newest.length === 0 && <p role="status">Loading events…</p>}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload" : "Retry"}
          reload={stale ? reload : () => void query.refetch()}
        />
      )}
      {shown.length > 0 && (
        <ol className="detail-events">
          {runs(shown).map(({ event, count }) => {
            const { what, text } = eventWords(event);
            return (
              <li key={event.id}>
                <time dateTime={event.at}>{hhmm(event.at)}</time>
                <span className="detail-what" data-group={eventGroup(event.kind)}>
                  {event.href ? (
                    <a className="text-link" href={event.href}>
                      {what}
                    </a>
                  ) : (
                    what
                  )}
                  {count > 1 && <span className="detail-muted"> ×{count}</span>}
                </span>
                {text && <span className="detail-text">{text}</span>}
              </li>
            );
          })}
        </ol>
      )}
      {query.hasNextPage && !reading && (
        <Button pending={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
          More events of this day
        </Button>
      )}
    </div>
  );
}

/** Events, newest first, one day at a time; the next day loads as the page scrolls to it. */
function Events({
  target,
  selection,
  receipt,
  onNewest,
  reload,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  onNewest: (day: number, event: Marker | null) => void;
  reload: () => void;
}) {
  const [chosen, setChosen] = useState<ReadonlySet<EventGroup>>(new Set());
  const [asked, setDays] = useState(1);
  const [ended, setEnded] = useState(false);
  const windowDays = sliceCount(receipt);
  // The head names the newest change: until a day has one, the next older day loads by itself.
  const found = useRef(false);
  const report = useCallback(
    (day: number, event: Marker | null) => {
      onNewest(day, event);
      if (event) found.current = true;
      else if (!found.current) setDays((count) => Math.max(count, day + 2));
    },
    [onNewest]
  );
  const days = Math.min(asked, windowDays);
  const sentinel = useRef<HTMLDivElement>(null);
  const end = useCallback(() => setEnded(true), []);
  useEffect(() => {
    const node = sentinel.current;
    if (node === null || ended || typeof IntersectionObserver === "undefined") return;
    if (days >= windowDays) return;
    const watcher = new IntersectionObserver((entries) => {
      if (entries.some((entry) => entry.isIntersecting)) setDays((count) => count + 1);
    });
    watcher.observe(node);
    return () => watcher.disconnect();
  }, [ended, days, windowDays]);
  return (
    <section className="detail-section" aria-labelledby="detail-events">
      <h3 id="detail-events">Events</h3>
      <div className="event-filters">
        {filters.map(({ group, label }) => (
          <Chip
            key={group}
            label={label}
            selected={chosen.has(group)}
            onClick={() =>
              setChosen((current) => {
                const next = new Set(current);
                if (!next.delete(group)) next.add(group);
                return next;
              })
            }
          />
        ))}
      </div>
      {Array.from({ length: days }, (_, day) => (
        <EventDay
          key={day}
          target={target}
          selection={selection}
          receipt={receipt}
          day={day}
          chosen={chosen}
          onNewest={report}
          onEnd={end}
          reload={reload}
        />
      ))}
      {!ended && days < windowDays && (
        <div ref={sentinel} className="detail-sentinel" aria-hidden="true" />
      )}
    </section>
  );
}

/** One page that scrolls: head, agents, where the time went, events, skills. */
export function DetailPage({
  target,
  selection,
  receipt,
  bucketMs,
  backLabel,
  close,
  headingRef,
  reload,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  bucketMs: number;
  backLabel: string;
  close: () => void;
  headingRef: Ref<HTMLHeadingElement>;
  reload: () => void;
}) {
  const [newestByDay, setNewestByDay] = useState<ReadonlyMap<number, Marker | null>>(new Map());
  const onNewest = useCallback(
    (day: number, event: Marker | null) =>
      setNewestByDay((known) =>
        known.get(day) === event ? known : new Map(known).set(day, event)
      ),
    []
  );
  const { group } = target;
  let newest: Marker | undefined;
  let reading = true;
  for (let day = 0; newestByDay.has(day); day++) {
    const event = newestByDay.get(day);
    if (event) {
      newest = event;
      reading = false;
      break;
    }
    if (day + 1 >= sliceCount(receipt)) reading = false;
  }
  return (
    <article className="detail-page-body" aria-labelledby="detail-title">
      <Head
        target={target}
        receipt={receipt}
        newest={newest}
        reading={reading}
        backLabel={backLabel}
        close={close}
        headingRef={headingRef}
      />
      <Agents target={target} selection={selection} receipt={receipt} bucketMs={bucketMs} />
      <TimeBar target={target} />
      {group.kind === "issue" && target.kind !== "role" && (
        <PullLines
          target={
            target.kind === "session" ? { session: target.session.sessionId } : { issue: group.key }
          }
          selection={selection}
          receipt={receipt}
          reload={reload}
        />
      )}
      {group.kind === "issue" && (
        <Events
          target={target}
          selection={selection}
          receipt={receipt}
          onNewest={onNewest}
          reload={reload}
        />
      )}
      {target.kind === "group" && group.kind === "issue" && (
        <section className="detail-section" aria-labelledby="detail-skills">
          <h3 id="detail-skills">Skills read</h3>
          <WorkflowSkillsPanel
            issue={group.key}
            selection={selection}
            receipt={receipt}
            reload={reload}
          />
        </section>
      )}
      {target.kind === "session" && (
        <section className="detail-section" aria-labelledby="detail-skills">
          <h3 id="detail-skills">Skills read</h3>
          <SkillsPanel
            selection={selection}
            receipt={receipt}
            group={group}
            host={target.session.host}
            session={target.session.sessionId}
            reload={reload}
          />
        </section>
      )}
    </article>
  );
}
