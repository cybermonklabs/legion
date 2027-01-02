import { CardHeader, EmptyState, Row } from "@legion/design/compositions";
import { Button, Chip, SegmentedControl, Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import {
  type InfiniteData,
  type UseInfiniteQueryResult,
  useInfiniteQuery,
} from "@tanstack/react-query";
import { type Ref, useEffect, useState } from "react";
import {
  issueTimelineVisibilitySource,
  type Receipt,
  replicaStatusCoverageFor,
  type Selection,
  type Window,
} from "../../../../shared/contract";
import { sessionMembershipGapReason } from "../../../../shared/session-membership";
import {
  type ExperimentRow,
  type IssueRow,
  type MarkerAuthor,
  type MarkerFilter,
  type Markers,
  markerFilterParam,
  markersSchema,
  type RoleRow,
  type SessionRow,
  type Transcript,
  transcriptSchema,
} from "../../../../shared/timeline";
import { isStaleGeneration } from "../../api";
import { activityPageOptions, useActivityPages } from "../../pages";
import { LoadError, ReplicaStatusNotice } from "../../receipt";
import type { SurfaceProps } from "../../surface";
import { changeEffectHref, mergedPullChange } from "../change-effect/link";
import { markerTone } from "./plot";
import {
  activeEffortLabel,
  countLabel,
  hours,
  linkEvidence,
  measured,
  stamp,
  unknownTimeLabel,
  words,
  workCoverageLabel,
} from "./present";
import { SkillsPanel, WorkflowSkillsPanel } from "./skills";

type IssueGroup = { kind: "issue"; key: string; row: IssueRow };
export type Group = IssueGroup | { kind: "experiment"; key: string; row: ExperimentRow };

type Branch =
  | { kind: "group" }
  | { kind: "role"; role: RoleRow }
  | { kind: "session"; role: RoleRow; session: SessionRow };

export type Target = Branch & { group: Group };

export function groupParam(group: Group) {
  return group.kind === "issue" ? "issue" : "experimentId";
}

export function targetData(target: Target) {
  return target.kind === "group"
    ? target.group.row
    : target.kind === "role"
      ? target.role
      : target.session;
}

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
  timeByState: RoleRow["timeByState"];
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
          : target.group.kind === "experiment"
            ? "These totals describe sessions in this experiment."
            : "These totals describe linked sessions. They do not allocate time to this issue."}
      </p>
    </div>
  );
}

function EventAuthor({ author }: { author: MarkerAuthor }) {
  if (author.kind === "person") return <span className="event-author">{author.name}</span>;
  const session = `session …${author.sessionId.slice(-6)}`;
  return (
    <span className="event-author" title={author.sessionId}>
      {author.role ? `Agent, ${words(author.role)}, ${session}` : `Agent, ${session}`}
    </span>
  );
}

function markerVisibilityNotice(page: Markers) {
  return page.receipt.coverage.find(
    ({ source, state }) => source === issueTimelineVisibilitySource && state === "unknown"
  );
}

function markerVisibilityRevision(page: Markers) {
  return page.visibilityRevision ?? markerVisibilityNotice(page)?.code === "visibility_proof_lost";
}

function eventGroup(kind: string): "comment" | "status" | "ask" | "other" {
  if (kind === "comment.created") return "comment";
  if (kind.startsWith("ask.")) return "ask";
  if (kind.startsWith("issue.")) return "status";
  return "other";
}

const eventFilters = [
  { group: "comment", label: "Comments" },
  { group: "status", label: "Status changes" },
  { group: "ask", label: "Asks" },
] as const;

function Events({
  issue,
  branch,
  selection,
  receipt,
  markerWindow,
  reload,
}: {
  issue: IssueGroup;
  branch: Branch;
  selection: Selection;
  receipt: Receipt;
  markerWindow?: Window;
  reload: () => void;
}) {
  const [filter, setFilter] = useState<MarkerFilter>("all");
  const params = {
    issue: issue.key,
    generation: receipt.generation,
    visibilityRevision: "1",
    [markerFilterParam]: filter,
    ...(branch.kind === "session" && {
      host: branch.session.host,
      session: branch.session.sessionId,
    }),
  };
  const [showAll, setShowAll] = useState(false);
  const [chosen, setChosen] = useState<ReadonlySet<string>>(new Set());
  const window = showAll ? undefined : markerWindow;
  const query = useActivityPages(
    "/api/timeline/markers",
    markersSchema,
    window ? { scope: selection.scope, window } : selection,
    params,
    (page) => page.markers
  );
  const stale = isStaleGeneration(query.error);
  const pages = query.data?.pages ?? [];
  const latest = pages.at(-1);
  const visibilityNotice = latest && markerVisibilityNotice(latest);
  const currentPages =
    latest === undefined
      ? pages
      : pages.filter((page) => markerVisibilityRevision(page) === markerVisibilityRevision(latest));
  const needsRefresh = currentPages.length !== pages.length;
  const { error, isFetching, refetch } = query;
  useEffect(() => {
    if (needsRefresh && !isFetching && !error) void refetch();
  }, [needsRefresh, isFetching, error, refetch]);
  const rows = stale ? [] : currentPages.flatMap((page) => page.markers.rows);
  const ordered = [...rows].sort((a, b) =>
    a.at === b.at ? b.id.localeCompare(a.id) : b.at.localeCompare(a.at)
  );
  const shown =
    chosen.size === 0 ? ordered : ordered.filter((row) => chosen.has(eventGroup(row.kind)));
  return (
    <>
      <div className="event-filter">
        <SegmentedControl
          label="Show events"
          narrow
          size="compact"
          value={filter}
          onChange={setFilter}
          parts={[
            { value: "all", label: "All", short: "All", title: "All events" },
            {
              value: "comments",
              label: "Comments by people",
              short: "People",
              title: "Comments by people",
            },
            { value: "status", label: "Status changes", short: "Status", title: "Status changes" },
            { value: "asks", label: "Asks", short: "Asks", title: "Asks" },
          ]}
        />
        <p className="ins-note">Newest first.</p>
      </div>
      {window && (
        <p className="ins-note">
          {stamp(window.from)} – {stamp(window.to)} UTC.{" "}
          <Button variant="secondary-compact" onClick={() => setShowAll(true)}>
            Show full window
          </Button>
        </p>
      )}
      {branch.kind === "role" && (
        <p className="ins-note">
          Events are for the issue. The source does not group events by role.
        </p>
      )}
      <div className="event-filters">
        {eventFilters.map(({ group, label }) => (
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
        {chosen.size > 0 && (
          <span className="ins-note">
            {`Showing ${shown.length} of ${countLabel(rows.length, "event")} read.`}
          </span>
        )}
      </div>
      <p className="ins-note">
        The read gives the oldest events of this window first, 50 at a time; this list puts what it
        read newest first. Load more events reads the events after them.
      </p>
      <p className="ins-note">
        The read does not record who wrote an event, so comments by people and comments by agents
        read alike.
      </p>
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
        <EmptyState
          label={visibilityNotice ? "Event coverage unknown" : "No events"}
          message={
            visibilityNotice
              ? (visibilityNotice.detail ?? "Activity could not verify event coverage.")
              : filter === "all"
                ? "No events were recorded in this window."
                : "No events of this kind were recorded in this window."
          }
        />
      )}
      {rows.length > 0 && visibilityNotice?.detail && (
        <p className="ins-note">{visibilityNotice.detail}</p>
      )}
      {rows.length > 0 && shown.length === 0 && (
        <p className="ins-note">No event of the chosen kinds was read in this window.</p>
      )}
      <ol className="event-list">
        {shown.map((event) => {
          const change = mergedPullChange(event);
          return (
            <li key={event.id}>
              <Row className="evidence-row">
                <time dateTime={event.at}>{stamp(event.at)} UTC</time>
                <div>
                  <span className="event-kind" data-tone={markerTone(event.kind)}>
                    {words(event.kind)}
                  </span>
                  {event.author && <EventAuthor author={event.author} />}
                  {event.href ? (
                    <a className="text-link" href={event.href}>
                      {event.label}
                      {event.truncated && "…"}
                    </a>
                  ) : (
                    <p>
                      {event.label}
                      {event.truncated && "…"}
                    </p>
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
      {query.hasNextPage && !needsRefresh && !query.isFetchNextPageError && (
        <Button pending={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
          Load more events
        </Button>
      )}
    </>
  );
}

/** The transcript's pages for a session target. The panel starts the first read when it opens, and
 * the Transcript tab reads the same query. Other targets read nothing. */
export function transcriptPages(target: Target, selection: Selection, receipt: Receipt) {
  return activityPageOptions(
    "/api/timeline/transcript",
    transcriptSchema,
    selection,
    target.kind === "session"
      ? {
          [groupParam(target.group)]: target.group.key,
          host: target.session.host,
          session: target.session.sessionId,
          generation: receipt.generation,
        }
      : {},
    (page) => page.entries,
    target.kind === "session"
  );
}

function TranscriptPanel({
  query,
  reload,
}: {
  query: UseInfiniteQueryResult<InfiniteData<Transcript>>;
  reload: () => void;
}) {
  const stale = isStaleGeneration(query.error);
  const pages = query.data?.pages ?? [];
  const entries = pages.flatMap((page) => page.entries.rows);
  const replicaCoverage = pages.flatMap((page) =>
    replicaStatusCoverageFor(page.receipt.coverage, "timelineTranscript")
  );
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
      {replicaCoverage.length > 0 && (
        <p className="ins-note">
          <ReplicaStatusNotice coverage={replicaCoverage} />
        </p>
      )}
      {!query.isPending && !query.error && entries.length === 0 && replicaCoverage.length === 0 && (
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
  markerWindow,
  backLabel,
  close,
  headingRef,
  reload,
  ask,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  initialTab: "summary" | "time" | "events";
  markerWindow?: Window;
  backLabel: string;
  close: () => void;
  headingRef: Ref<HTMLHeadingElement>;
  reload: () => void;
  ask: SurfaceProps["ask"];
}) {
  const { group } = target;
  const issue = group.kind === "issue" ? group.row : null;
  const dispatchHref = issue ? (issue.href ?? `dispatch://${group.key}`) : null;
  const askSelection: Selection = {
    scope:
      group.kind === "experiment"
        ? { kind: "experiments", ids: [group.key] }
        : { kind: "roots", roots: [group.key] },
    window: selection.window,
  };
  const title =
    target.kind === "group"
      ? group.kind === "experiment"
        ? group.key
        : group.row.title || "Issue"
      : target.kind === "role"
        ? words(target.role.role)
        : sessionName(target.session);
  const data = targetData(target);
  const transcript = useInfiniteQuery(transcriptPages(target, selection, receipt));
  const sessions = "sessions" in data ? data.sessions : undefined;
  const membershipReason = sessions === 0 ? sessionMembershipGapReason(receipt) : undefined;
  const coverage =
    target.kind === "session" ? null : workCoverageLabel(data.partialWorkSessions, sessions);
  const unknown = unknownTimeLabel(data.timeByPart);
  return (
    <section className="inspector" aria-labelledby="inspector-title">
      <header className="ins-heading">
        <div className="ins-top">
          <Button variant="secondary-compact" onClick={close}>
            {backLabel}
          </Button>
          <span className="ins-context">
            {target.kind === "group"
              ? issue
                ? words(issue.status ?? "Unknown status")
                : "Experiment"
              : group.key}
          </span>
        </div>
        <h2 className="sr-only" id="inspector-title" ref={headingRef} tabIndex={-1}>
          {target.kind === "group" ? `${group.key} ${title}`.trim() : title}
        </h2>
        <CardHeader
          issue={
            target.kind === "group" && dispatchHref !== null
              ? { kind: "issue", issueKey: group.key, title, href: dispatchHref }
              : { kind: "item", title }
          }
        />
        <p className="ins-note">
          {stamp(receipt.window.from)} – {stamp(receipt.window.to)} UTC
        </p>
        <div className="ins-actions">
          {dispatchHref !== null && (
            <a href={dispatchHref} className="text-link">
              Open {group.key} in Dispatch ↗
            </a>
          )}
          <Button
            type="button"
            onClick={() =>
              ask(
                askSelection,
                group.kind === "experiment"
                  ? "How many sessions are there?"
                  : `What happened on ${group.key}?`
              )
            }
          >
            {`Ask about this ${group.kind}`}
          </Button>
          {target.kind === "session" && (
            <Button
              type="button"
              onClick={() =>
                ask(
                  askSelection,
                  `What did session ${target.session.sessionId} on ${target.session.host} do?`
                )
              }
            >
              Ask about this session
            </Button>
          )}
        </div>
      </header>
      <Tabs defaultValue={initialTab}>
        <TabList aria-label="Inspector view" className="ins-tabs">
          <Tab value="summary">Summary</Tab>
          <Tab value="time">Time split</Tab>
          {group.kind === "issue" && <Tab value="events">Events</Tab>}
          {target.kind === "session" && <Tab value="transcript">Transcript</Tab>}
          {target.kind === "session" && <Tab value="skills">Skills</Tab>}
          {target.kind === "group" && issue && <Tab value="workflow-skills">Workflow skills</Tab>}
        </TabList>
        <TabPanel value="summary" className="ins-body">
          <dl className="ins-facts">
            <div>
              <dt>Active effort (model and tools)</dt>
              <dd>{activeEffortLabel(data.timeByPart, data.partialWorkSessions)}</dd>
              {target.kind === "session" && target.session.workBeingMeasuredAgain && (
                <dd className="work-coverage-note">Being measured again</dd>
              )}
              {coverage && <dd className="work-coverage-note">{coverage}</dd>}
              {unknown && <dd className="work-coverage-note">{unknown}</dd>}
            </div>
            {sessions !== undefined && (
              <div>
                <dt>Linked sessions</dt>
                <dd>{membershipReason ? "Unknown" : countLabel(sessions, "session")}</dd>
                {membershipReason && <dd className="work-coverage-note">{membershipReason}</dd>}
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
                {target.session.cutCoverage && (
                  <div>
                    <dt>Session data at the cut</dt>
                    <dd>{target.session.cutCoverage.detail}</dd>
                  </div>
                )}
                <div>
                  <dt>Link evidence</dt>
                  <dd>{target.session.evidence.map(linkEvidence).join(", ")}</dd>
                </div>
                <div>
                  <dt>Recorded from</dt>
                  <dd>{stamp(target.session.startedAt)} UTC</dd>
                </div>
                <div>
                  <dt>Recorded until</dt>
                  <dd>{stamp(target.session.endedAt)} UTC</dd>
                </div>
              </>
            )}
          </dl>
        </TabPanel>
        <TabPanel value="time" className="ins-body">
          <TimeSplit
            target={target}
            timeByState={data.timeByState}
            coverage={coverage}
            unknown={unknown}
          />
        </TabPanel>
        {group.kind === "issue" && (
          <TabPanel value="events" className="ins-body">
            <Events
              issue={group}
              branch={target}
              selection={selection}
              receipt={receipt}
              markerWindow={markerWindow}
              reload={reload}
            />
          </TabPanel>
        )}
        {target.kind === "session" && (
          <TabPanel value="transcript" className="ins-body">
            <TranscriptPanel query={transcript} reload={reload} />
          </TabPanel>
        )}
        {target.kind === "session" && (
          <TabPanel value="skills" className="ins-body">
            <SkillsPanel
              selection={selection}
              receipt={receipt}
              group={group}
              host={target.session.host}
              session={target.session.sessionId}
              reload={reload}
            />
          </TabPanel>
        )}
        {target.kind === "group" && issue && (
          <TabPanel value="workflow-skills" className="ins-body">
            <WorkflowSkillsPanel
              issue={issue.key}
              selection={selection}
              receipt={receipt}
              reload={reload}
            />
          </TabPanel>
        )}
      </Tabs>
    </section>
  );
}
