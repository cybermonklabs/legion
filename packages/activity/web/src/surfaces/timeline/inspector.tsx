import { CardHeader, EmptyState, Row } from "@legion/design/compositions";
import { Button, DialogClose, DialogTitle, Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import {
  type InfiniteData,
  type UseInfiniteQueryResult,
  useInfiniteQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type Ref, useEffect, useState } from "react";
import {
  accessScopeKey,
  issueTimelineVisibilitySource,
  type Receipt,
  replicaStatusCoverageFor,
  type Selection,
  selectionSchema,
  type Window,
  withheldSessionsText,
  withheldTitleText,
  withheldWords,
} from "../../../../shared/contract";
import {
  type ExperimentRow,
  type IssueRow,
  type Markers,
  markersSchema,
  type RoleRow,
  type SessionRow,
  type Transcript,
  transcriptSchema,
} from "../../../../shared/timeline";
import { isAccessRefusal, isStaleGeneration, isTranscriptWithheld } from "../../api";
import { activityPageOptions } from "../../pages";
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

function markerVisibilityNotice(page: Markers) {
  return page.receipt.coverage.find(
    ({ source, state }) => source === issueTimelineVisibilitySource && state === "unknown"
  );
}

function markerVisibilityRevision(page: Markers) {
  return page.visibilityRevision ?? markerVisibilityNotice(page)?.code === "visibility_proof_lost";
}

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
  const params = {
    issue: issue.key,
    generation: receipt.generation,
    visibilityRevision: "1",
    ...(branch.kind === "session" && {
      host: branch.session.host,
      session: branch.session.sessionId,
    }),
  };
  const [showAll, setShowAll] = useState(false);
  const window = showAll ? undefined : markerWindow;
  const options = activityPageOptions(
    "/api/timeline/markers",
    markersSchema,
    window ? { scope: selection.scope, window } : selection,
    params,
    (page) => page.markers
  );
  const client = useQueryClient();
  const query = useInfiniteQuery({ ...options, refetchOnMount: "always", staleTime: 0 });
  const checking = !query.isFetchedAfterMount;
  const error = checking ? null : query.error;
  const denied = isAccessRefusal(error);
  const stale = isStaleGeneration(error);
  const scopeKey = accessScopeKey(selection.scope);
  useEffect(() => {
    if (!denied && !stale) return;
    const cache = client.getQueryCache();
    for (const saved of cache.findAll({
      queryKey: ["/api/timeline/markers", {}, { issue: issue.key }],
    })) {
      const decoded = selectionSchema.safeParse(saved.queryKey[1]);
      if (decoded.success && accessScopeKey(decoded.data.scope) === scopeKey) {
        void saved.cancel({ silent: true });
        saved.setState({ data: undefined, fetchStatus: "idle" });
      }
    }
  }, [client, denied, issue.key, scopeKey, stale]);
  const canShowPages = !checking && (!error || query.isFetchNextPageError) && !denied && !stale;
  const pages = canShowPages ? (query.data?.pages ?? []) : [];
  const latest = pages.at(-1);
  const visibilityNotice = latest && markerVisibilityNotice(latest);
  const currentPages =
    latest === undefined
      ? pages
      : pages.filter((page) => markerVisibilityRevision(page) === markerVisibilityRevision(latest));
  const needsRefresh = currentPages.length !== pages.length;
  const { isFetching, refetch } = query;
  useEffect(() => {
    if (needsRefresh && !isFetching && !error) void refetch();
  }, [needsRefresh, isFetching, error, refetch]);
  const rows = currentPages.flatMap((page) => page.markers.rows);
  return (
    <>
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
      {checking && <p role="status">Loading events…</p>}
      {error && (
        <LoadError
          error={error}
          action={stale ? "Reload timeline" : "Retry"}
          reload={
            stale
              ? reload
              : () => void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      {!checking && !error && rows.length === 0 && (
        <EmptyState
          label={visibilityNotice ? "Event coverage unknown" : "No events"}
          message={
            visibilityNotice
              ? (visibilityNotice.detail ?? "Activity could not verify event coverage.")
              : "No events were recorded in this window."
          }
        />
      )}
      {rows.length > 0 && visibilityNotice?.detail && (
        <p className="ins-note">{visibilityNotice.detail}</p>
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
      {canShowPages && query.hasNextPage && !needsRefresh && !query.isFetchNextPageError && (
        <Button pending={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
          Load more events
        </Button>
      )}
    </>
  );
}

/** The transcript's pages for a session target. The panel starts the first read when it opens, and
 * the Transcript tab reads the same query. Other targets, and a withheld session, read nothing. */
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
    target.kind === "session" && !target.session.withheldSessions
  );
}

/** The note of a session whose title and transcript are withheld, in place of what it read. */
function WithheldTranscript() {
  return (
    <p className="ins-note" data-withheld-transcript>
      This session's title and transcript are withheld because {withheldWords}.
    </p>
  );
}

function TranscriptPanel({
  query,
  reload,
}: {
  query: UseInfiniteQueryResult<InfiniteData<Transcript>>;
  reload: () => void;
}) {
  // A hold recorded after the session list was read refuses the transcript, not the selection.
  if (isTranscriptWithheld(query.error)) return <WithheldTranscript />;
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
  close,
  headingRef,
  phone,
  reload,
  ask,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  initialTab: "summary" | "time" | "events";
  markerWindow?: Window;
  close: () => void;
  headingRef: Ref<HTMLHeadingElement>;
  phone: boolean;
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
  const coverage =
    target.kind === "session" ? null : workCoverageLabel(data.partialWorkSessions, sessions);
  const unknown = unknownTimeLabel(data.timeByPart);
  return (
    <aside className="inspector" aria-labelledby="inspector-title">
      <header className="ins-heading">
        <div className="ins-top">
          {phone ? (
            <DialogTitle id="inspector-title" ref={headingRef} tabIndex={-1}>
              Inspector
            </DialogTitle>
          ) : (
            <h2 id="inspector-title" ref={headingRef} tabIndex={-1}>
              Inspector
            </h2>
          )}
          {phone ? (
            <DialogClose
              render={
                <button type="button" aria-label="Close inspector">
                  ×
                </button>
              }
            />
          ) : (
            <button type="button" aria-label="Close inspector" onClick={close}>
              ×
            </button>
          )}
        </div>
        <CardHeader
          issue={
            target.kind === "group" && dispatchHref !== null
              ? { kind: "issue", issueKey: group.key, title, href: dispatchHref }
              : { kind: "item", title }
          }
        />
        <span className="ins-context">
          {target.kind === "group"
            ? issue
              ? words(issue.status ?? "Unknown status")
              : "Experiment"
            : group.key}
        </span>
      </header>
      <Tabs defaultValue={initialTab}>
        <TabList aria-label="Inspector view" activateOnFocus={false} className="ins-tabs">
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
                <dd>{countLabel(sessions, "session")}</dd>
                {target.kind !== "session" && data.withheldSessions && (
                  <dd className="work-coverage-note" data-withheld-sessions>
                    {withheldSessionsText(data.withheldSessions.count)}
                  </dd>
                )}
              </div>
            )}
            {target.kind === "session" && (
              <>
                {target.session.withheldSessions && (
                  <div>
                    <dt>Title</dt>
                    <dd data-withheld-title>{withheldTitleText}</dd>
                  </div>
                )}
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
            {target.session.withheldSessions ? (
              <WithheldTranscript />
            ) : (
              <TranscriptPanel query={transcript} reload={reload} />
            )}
          </TabPanel>
        )}
        {target.kind === "session" && (
          <TabPanel value="skills" className="ins-body">
            {target.session.withheldSessions ? (
              <WithheldTranscript />
            ) : (
              <SkillsPanel
                selection={selection}
                receipt={receipt}
                group={group}
                host={target.session.host}
                session={target.session.sessionId}
                reload={reload}
              />
            )}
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
      <footer className="flex flex-wrap items-center gap-2">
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
      </footer>
    </aside>
  );
}
