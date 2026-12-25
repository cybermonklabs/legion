import { CardHeader, EmptyState, Row } from "@legion/design/compositions";
import { Button, Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import type { Ref } from "react";
import type { Receipt, Selection } from "../../../../shared/contract";
import {
  type IssueRow,
  markersSchema,
  type RoleRow,
  type SessionRow,
  transcriptSchema,
} from "../../../../shared/timeline";
import { isStaleGeneration } from "../../api";
import { useActivityPages } from "../../pages";
import { LoadError } from "../../receipt";
import { changeEffectHref, mergedPullChange } from "../change-effect/link";
import { markerTone } from "./plot";
import {
  activeEffortLabel,
  countLabel,
  hours,
  measured,
  stamp,
  unknownTimeLabel,
  words,
  workCoverageLabel,
} from "./present";

export type Target =
  | { kind: "issue"; issue: IssueRow }
  | { kind: "role"; issue: IssueRow; role: RoleRow }
  | { kind: "session"; issue: IssueRow; role: RoleRow; session: SessionRow };

export function sessionName(session: SessionRow) {
  return session.title || `Session …${session.sessionId.slice(-6)}`;
}

function TimeSplit({
  target,
  timeByState,
  coverage,
  unknown,
}: {
  target: Target;
  timeByState: IssueRow["timeByState"];
  coverage: string | null;
  unknown: string | null;
}) {
  const total = measured(timeByState);
  if (timeByState === null || total === null || (total === 0 && coverage))
    return (
      <div className="time-split">
        <EmptyState
          label="Time unavailable"
          message="No measured time is available for this selection."
        />
        {coverage && <p className="work-coverage-note">{coverage}</p>}
      </div>
    );
  const entries = Object.entries(timeByState).sort((a, b) => b[1] - a[1]);
  return (
    <div className="time-split">
      <h3>Measured time by state</h3>
      <p>Total measured time across all states: {hours(total)}</p>
      {coverage && <p className="work-coverage-note">{coverage}</p>}
      {unknown && <p className="work-coverage-note">{unknown}</p>}
      {entries.map(([state, duration]) => (
        <div className="time-part" key={state}>
          <div>
            <span title={state}>{words(state)}</span>
            <strong>{hours(duration)}</strong>
          </div>
          {total > 0 && <meter max={total} value={duration} aria-label={words(state)} />}
        </div>
      ))}
      <p>
        {target.kind === "session"
          ? "Unclassified time appears only when both transcript bounds are known."
          : "These totals describe linked sessions. They do not allocate time to this issue."}
      </p>
    </div>
  );
}

function Events({
  target,
  selection,
  receipt,
  reload,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  reload: () => void;
}) {
  const params = {
    issue: target.issue.key,
    generation: receipt.generation,
    ...(target.kind === "session" && {
      host: target.session.host,
      session: target.session.sessionId,
    }),
  };
  const query = useActivityPages(
    "/api/timeline/markers",
    markersSchema,
    selection,
    params,
    (page) => page.markers
  );
  const stale = isStaleGeneration(query.error);
  const rows = query.data?.pages.flatMap((page) => page.markers.rows) ?? [];
  return (
    <>
      {target.kind === "role" && (
        <p className="ins-note">
          Events are for the issue. The source does not group events by role.
        </p>
      )}
      {query.isPending && <p role="status">Loading events…</p>}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload timeline" : "Retry"}
          reload={
            stale
              ? reload
              : () => void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      {!query.isPending && !query.error && rows.length === 0 && (
        <EmptyState label="No events" message="No events were recorded in this window." />
      )}
      <ol className="event-list">
        {rows.map((event) => {
          const change = mergedPullChange(event);
          return (
            <li key={event.id}>
              <Row className="evidence-row">
                <time dateTime={event.at}>{stamp(event.at)} UTC</time>
                <div>
                  <span className="event-kind" data-tone={markerTone(event.kind)}>
                    {words(event.kind)}
                  </span>
                  {event.href ? (
                    <a className="text-link" href={event.href}>
                      {event.label}
                    </a>
                  ) : (
                    <p>{event.label}</p>
                  )}
                  {change && (
                    <a
                      className="text-link mt-1 block w-fit"
                      href={changeEffectHref(selection, change)}
                    >
                      Measure change effect
                    </a>
                  )}
                </div>
              </Row>
            </li>
          );
        })}
      </ol>
      {query.hasNextPage && !query.isFetchNextPageError && (
        <Button pending={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
          Load more events
        </Button>
      )}
    </>
  );
}

function Transcript({
  target,
  selection,
  receipt,
  reload,
}: {
  target: Extract<Target, { kind: "session" }>;
  selection: Selection;
  receipt: Receipt;
  reload: () => void;
}) {
  const { host, sessionId } = target.session;
  const query = useActivityPages(
    "/api/timeline/transcript",
    transcriptSchema,
    selection,
    {
      issue: target.issue.key,
      host,
      session: sessionId,
      generation: receipt.generation,
    },
    (page) => page.entries
  );
  const stale = isStaleGeneration(query.error);
  const entries = query.data?.pages.flatMap((page) => page.entries.rows) ?? [];
  return (
    <>
      {query.isPending && <p role="status">Loading transcript…</p>}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload timeline" : "Retry"}
          reload={
            stale
              ? reload
              : () => void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      {!query.isPending && !query.error && entries.length === 0 && (
        <EmptyState
          label="No transcript entries"
          message="No transcript entries were recorded in this window."
        />
      )}
      <ol className="transcript-list">
        {entries.map((entry) => (
          <li key={entry.id}>
            <div className="transcript-entry-meta">
              <strong>{words(entry.kind)}</strong>
              <time dateTime={entry.at}>{stamp(entry.at)} UTC</time>
            </div>
            <p>{entry.text}</p>
          </li>
        ))}
      </ol>
      {query.hasNextPage && !query.isFetchNextPageError && (
        <Button pending={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
          Load more transcript
        </Button>
      )}
    </>
  );
}

export function Inspector({
  target,
  selection,
  receipt,
  initialTab,
  close,
  headingRef,
  reload,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  initialTab: "summary" | "time" | "events";
  close: () => void;
  headingRef: Ref<HTMLHeadingElement>;
  reload: () => void;
}) {
  const dispatchHref = target.issue.href ?? `dispatch://${target.issue.key}`;
  const title =
    target.kind === "issue"
      ? target.issue.title || "Issue"
      : target.kind === "role"
        ? words(target.role.role)
        : sessionName(target.session);
  const data =
    target.kind === "issue" ? target.issue : target.kind === "role" ? target.role : target.session;
  const sessions = "sessions" in data ? data.sessions : undefined;
  const coverage = workCoverageLabel(data.partialWorkSessions, sessions, data.activityThrough);
  const unknown = unknownTimeLabel(data.timeByPart);
  return (
    <aside className="inspector" aria-labelledby="inspector-title">
      <header className="ins-heading">
        <div className="ins-top">
          <h2 id="inspector-title" ref={headingRef} tabIndex={-1}>
            Inspector
          </h2>
          <button type="button" aria-label="Close inspector" onClick={close}>
            ×
          </button>
        </div>
        <CardHeader
          issue={
            target.kind === "issue"
              ? { kind: "issue", issueKey: target.issue.key, title, href: dispatchHref }
              : { kind: "item", title }
          }
        />
        <span className="ins-context">
          {target.kind === "issue"
            ? words(target.issue.status ?? "Unknown status")
            : target.issue.key}
        </span>
      </header>
      <Tabs defaultValue={initialTab}>
        <TabList aria-label="Inspector view" activateOnFocus={false} className="ins-tabs">
          <Tab value="summary">Summary</Tab>
          <Tab value="time">Time split</Tab>
          <Tab value="events">Events</Tab>
          {target.kind === "session" && <Tab value="transcript">Transcript</Tab>}
        </TabList>
        <TabPanel value="summary" className="ins-body">
          <dl className="ins-facts">
            <div>
              <dt>Active effort (model and tools)</dt>
              <dd>{activeEffortLabel(data.timeByPart, data.partialWorkSessions)}</dd>
              {coverage && <dd className="work-coverage-note">{coverage}</dd>}
              {unknown && <dd className="work-coverage-note">{unknown}</dd>}
            </div>
            {target.kind !== "session" && (
              <div>
                <dt>Linked sessions</dt>
                <dd>
                  {countLabel(
                    target.kind === "role" ? target.role.sessions : target.issue.sessions,
                    "session"
                  )}
                </dd>
              </div>
            )}
            {target.kind === "session" && (
              <>
                <div>
                  <dt>Host</dt>
                  <dd>{target.session.host}</dd>
                </div>
                <div>
                  <dt>Session ID</dt>
                  <dd>{target.session.sessionId}</dd>
                </div>
                <div>
                  <dt>Link evidence</dt>
                  <dd>{target.session.evidence.map(words).join(", ")}</dd>
                </div>
                <div>
                  <dt>Started</dt>
                  <dd>{stamp(target.session.startedAt)} UTC</dd>
                </div>
                <div>
                  <dt>Ended</dt>
                  <dd>
                    {target.session.endedAt
                      ? `${stamp(target.session.endedAt)} UTC`
                      : "No end recorded"}
                  </dd>
                </div>
              </>
            )}
          </dl>
          <p className="ins-note">
            {stamp(receipt.window.from)} – {stamp(receipt.window.to)} UTC
          </p>
        </TabPanel>
        <TabPanel value="time" className="ins-body">
          <TimeSplit
            target={target}
            timeByState={data.timeByState}
            coverage={coverage}
            unknown={unknown}
          />
        </TabPanel>
        <TabPanel value="events" className="ins-body">
          <Events target={target} selection={selection} receipt={receipt} reload={reload} />
        </TabPanel>
        {target.kind === "session" && (
          <TabPanel value="transcript" className="ins-body">
            <Transcript target={target} selection={selection} receipt={receipt} reload={reload} />
          </TabPanel>
        )}
      </Tabs>
      <footer>
        <a href={dispatchHref} className="text-link">
          Open {target.issue.key} in Dispatch ↗
        </a>
      </footer>
    </aside>
  );
}
