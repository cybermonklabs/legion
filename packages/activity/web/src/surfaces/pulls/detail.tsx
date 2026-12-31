import { EmptyState } from "@legion/design/compositions";
import { Link } from "@legion/design/forms";
import { Badge, Button, Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import { type RefObject, useState } from "react";
import type { z } from "zod";
import {
  type PullCounts,
  type PullEvent,
  type PullRow,
  type PullsList,
  pullDetailViewSchema,
  pullsDetailSchema,
} from "../../../../server/surfaces/pulls/contract";
import type { Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { activityPageOptions } from "../../pages";
import { LoadError } from "../../receipt";
import type { PullTarget } from "./page";
import {
  BehindSince,
  CutoffLine,
  countText,
  eventTone,
  Outcome,
  PullDecision,
  PullState,
  plural,
  RecordNote,
  UtcTime,
  unitLabel,
  utcParts,
} from "./parts";

type View = z.infer<typeof pullDetailViewSchema>;

const kindLabel: Record<PullEvent["kind"], string> = {
  review: "Review submission",
  decision: "Review decision",
  attempt: "Workflow attempt",
  request: "Unstarted workflow request",
  attempt_unknown: "Workflow attempt: state not kept",
  job: "Job",
  job_unknown: "Job: state not kept",
  unresolved: "Check with no job link",
  queue: "Merge queue",
};
const viewLabel: Record<View, string> = {
  findings: "Change requests and failures",
  all: "All events",
};
const viewOrder: readonly View[] = ["findings", "all"];
const viewEmpty: Record<View, string> = {
  findings:
    "No change requests and no failures in this window at this cutoff. Select All events to see every event.",
  all: "No events match this window and cutoff. Read the source coverage before you treat this as no activity.",
};
const gridUnits = [
  "reviews",
  "decisions",
  "attempts",
  "requests",
  "jobs",
] as const satisfies readonly (keyof PullCounts)[];
const eventMark =
  "group/event grid grid-cols-[3.5rem_minmax(0,1fr)] gap-x-3 [&:last-child>div]:pb-1";
const eventBody =
  "relative min-w-0 border-s-2 border-border ps-4 pb-3 before:absolute before:-start-px before:top-1 before:size-3 before:-translate-x-1/2 before:rounded-full before:border-2 before:border-border-strong before:bg-surface before:content-[''] group-data-[mark=danger]/event:before:border-danger group-data-[mark=danger]/event:before:bg-danger group-data-[mark=attention]/event:before:border-attention group-data-[mark=attention]/event:before:bg-attention group-data-[mark=success]/event:before:border-success";

function unitNote(pull: PullRow, unit: keyof PullCounts) {
  if (unit === "decisions" && pull.changesRequested)
    return [
      plural(pull.changesRequested, "change request", "change requests"),
      "attention",
    ] as const;
  if (unit === "jobs" && pull.failedJobs)
    return [`${pull.failedJobs.toLocaleString()} failed`, "danger"] as const;
  return undefined;
}

function UnitGrid({ pull }: { pull: PullRow }) {
  const unresolved = pull.counts.unresolved;
  return (
    <>
      <dl className="my-4 grid grid-cols-3 gap-2">
        {gridUnits.map((unit) => {
          const note = unitNote(pull, unit);
          const value = pull.counts[unit];
          return (
            <div
              key={unit}
              data-unit={unit}
              data-mark={unit === "requests" && value ? "attention" : undefined}
              className="min-w-0 rounded-md border border-border bg-bg p-2 data-[mark=attention]:border-attention data-[mark=attention]:bg-attention-tint"
            >
              <dt className="text-xs text-text-muted">{unitLabel[unit]}</dt>
              <dd
                data-count={value ?? "unknown"}
                className="text-xl font-semibold data-[count=unknown]:text-sm data-[count=unknown]:font-medium data-[count=unknown]:text-text-muted"
              >
                {countText(value)}
              </dd>
              {note && (
                <span
                  data-tone={note[1]}
                  className="block text-xs font-semibold data-[tone=attention]:text-attention-text data-[tone=danger]:text-danger"
                >
                  {note[0]}
                </span>
              )}
            </div>
          );
        })}
      </dl>
      {unresolved !== null && unresolved > 0 && (
        <p
          className="-mt-2 mb-4 text-xs text-text-muted"
          data-unit="unresolved"
          data-count={unresolved}
        >
          {plural(unresolved, "record is", "records are")} not in these counts: checks with no job
          link, and records with no event time.
        </p>
      )}
    </>
  );
}

function EventRow({ event }: { event: PullEvent }) {
  const at = event.at && utcParts(event.at);
  const kept = event.kind === "attempt_unknown" || event.kind === "job_unknown";
  const restReview = event.reviewProvenance?.githubRest;
  return (
    <li className={eventMark} data-kind={event.kind} data-mark={eventTone(event)}>
      <p className="text-end text-xs whitespace-nowrap tabular-nums">
        {event.at && at ? (
          <time dateTime={event.at} title={`${at.day}, ${at.clock} UTC`}>
            <span className="block font-semibold">{at.minute}</span>{" "}
            <small className="block text-xs text-text-muted">{at.day}</small>
          </time>
        ) : (
          <small className="block text-xs whitespace-normal text-text-muted">
            {event.timeReason ?? "No event time"}
          </small>
        )}
      </p>
      <div className={eventBody}>
        <p className="text-xs">
          <span className="font-semibold text-text-muted">{kindLabel[event.kind]}</span>
          {event.outcome !== null && " · "}
          <Outcome event={event} />
        </p>
        <p className="text-sm">
          {event.url ? (
            <Link href={event.url} target="_blank" rel="noreferrer">
              {event.label || event.id}
            </Link>
          ) : (
            event.label || event.id
          )}
        </p>
        <p className="flex flex-wrap gap-x-3 text-xs text-text-muted">
          <span data-receipt={kept ? "kept" : "own"}>
            {kept ? "The store's row arrived" : "Received"}{" "}
            <UtcTime value={event.receivedAt} seconds />
          </span>
          {event.startedAt && (
            <span>
              Started <UtcTime value={event.startedAt} seconds />
            </span>
          )}
          {event.availableAt && (
            <span>
              Written to the store <UtcTime value={event.availableAt} seconds />
            </span>
          )}
          {event.runId !== null && (
            <span>
              Run {event.runId}
              {event.attempt !== null && `, attempt ${event.attempt}`}
            </span>
          )}
          {event.revision && (
            <code className="text-xs" title={event.revision}>
              {event.revision.slice(0, 8)}
            </code>
          )}
        </p>
        {event.reviewProvenance && (
          <div className="mt-1 space-y-1 text-xs text-text-muted">
            {restReview ? (
              <p className="flex flex-wrap gap-x-3">
                <span>
                  Reviewed commit (GitHub REST){" "}
                  <code className="break-all" title={restReview.reviewedCommit}>
                    {restReview.reviewedCommit}
                  </code>
                </span>
                <span>
                  Submitted <UtcTime value={restReview.submittedAt} seconds />
                </span>
                <span>
                  Observed by Activity <UtcTime value={restReview.observedAt} seconds />
                </span>
              </p>
            ) : (
              <p>GitHub REST review details are unknown at this cutoff.</p>
            )}
            {event.revisionReason && <p>{event.revisionReason}</p>}
          </div>
        )}
      </div>
    </li>
  );
}

/**
 * Opens from the address alone: a deep link names only the repository and number, so the header
 * shows the list row when it is loaded and the detail response's row otherwise. The event list
 * opens on the change requests and failures; all events are one tab away.
 */
export function PullDetail({
  selection,
  first,
  target,
  row,
  heading,
  cutoff,
  close,
  reload,
}: {
  selection: Selection;
  first: PullsList | undefined;
  target: PullTarget;
  row: PullRow | undefined;
  heading: RefObject<HTMLHeadingElement | null>;
  cutoff: string | undefined;
  close: () => void;
  reload: () => void;
}) {
  const [view, setView] = useState<View>("findings");
  const query = useInfiniteQuery(
    activityPageOptions(
      "/api/pulls/detail",
      pullsDetailSchema,
      first ? { scope: first.receipt.scope, window: first.receipt.window } : selection,
      {
        repo: target.repo,
        number: String(target.number),
        generation: first?.receipt.generation ?? "",
        observedAt: first?.observedAt ?? "",
        view,
      },
      (value) => ({ rows: value.events, next: value.next }),
      first !== undefined
    )
  );
  const detail = query.data?.pages[0];
  const pull = row ?? detail?.pull;
  const recorded = pull === undefined || pull.record === "loaded";
  const stale = isStaleGeneration(query.error);

  return (
    <aside
      className="sticky top-2 max-h-[calc(100dvh-1rem)] min-w-0 overflow-y-auto rounded-lg border border-border bg-surface p-4 max-[62rem]:static max-[62rem]:max-h-none max-[62rem]:overflow-visible max-[62rem]:p-3"
      id="pulls-inspector"
      aria-labelledby="pulls-detail-title"
    >
      <div className="flex justify-end max-[62rem]:mb-2 max-[62rem]:justify-start">
        <span className="hidden max-[62rem]:inline">
          <Button variant="secondary-compact" onClick={close}>
            Back to pull requests
          </Button>
        </span>
        <span className="max-[62rem]:hidden">
          <Button variant="secondary-compact" onClick={close}>
            Close pull request
          </Button>
        </span>
      </div>
      <header>
        {pull && recorded && (
          <p className="text-xs font-medium text-text-muted">
            {target.repo} #{target.number}
          </p>
        )}
        {cutoff && (
          <p className="hidden text-xs font-semibold text-text max-[40rem]:block">
            <CutoffLine cutoff={cutoff} />
          </p>
        )}
        <h2
          id="pulls-detail-title"
          tabIndex={-1}
          ref={heading}
          className="mt-1 text-xl font-semibold"
        >
          {pull && recorded ? (pull.title ?? "Title unknown") : `${target.repo} #${target.number}`}
        </h2>
        {pull && (
          <p className="mt-1 flex flex-wrap items-center gap-x-3 text-xs text-text-muted">
            {(recorded || pull.state !== "unknown") && <PullState state={pull.state} />}
            {recorded ? <PullDecision pull={pull} /> : <RecordNote record={pull.record} />}
            {recorded && pull.headApproval?.approved === null && pull.headApproval.reason && (
              <span>{pull.headApproval.reason}</span>
            )}
            {pull.updatedAt && (
              <span>
                Updated <UtcTime value={pull.updatedAt} />
              </span>
            )}
            {pull.behind && detail?.behind && (
              <span className="font-semibold text-text">
                <BehindSince since={detail.behind.since} />
              </span>
            )}
          </p>
        )}
        <p className="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
          {pull?.issues.map((key) => (
            <Badge key={key}>{key}</Badge>
          ))}
          <Link
            href={`https://github.com/${target.repo}/pull/${target.number}`}
            target="_blank"
            rel="noreferrer"
          >
            Open in GitHub
          </Link>
        </p>
      </header>
      {query.isPending && (
        <p className="loading" role="status">
          Loading pull request events…
        </p>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload pull requests" : "Retry events"}
          reload={
            stale
              ? reload
              : () => void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      {detail && <UnitGrid pull={detail.pull} />}
      <section aria-label="Pull request events" data-view={view}>
        <h3 className="mb-2 text-sm font-semibold">
          Events{" "}
          <small className="ms-2 text-xs font-normal text-text-muted">newest first, UTC</small>
        </h3>
        <Tabs
          value={view}
          onValueChange={(next) => {
            const parsed = pullDetailViewSchema.safeParse(next);
            if (parsed.success) setView(parsed.data);
          }}
        >
          <TabList aria-label="Events to show">
            {viewOrder.map((option) => (
              <Tab key={option} value={option} data-view={option}>
                {viewLabel[option]}
              </Tab>
            ))}
          </TabList>
          {pullDetailViewSchema.options.map((option) => (
            <TabPanel key={option} value={option} className="pt-3">
              {option === view && detail && detail.events.length === 0 && (
                <EmptyState
                  label="No events"
                  marks={{ "data-empty": view }}
                  message={viewEmpty[view]}
                />
              )}
              {option === view && (
                <ol className="mb-2">
                  {query.data?.pages.map((page) =>
                    page.events.map((event) => (
                      <EventRow key={`${event.kind}:${event.id}`} event={event} />
                    ))
                  )}
                </ol>
              )}
            </TabPanel>
          ))}
        </Tabs>
        {query.hasNextPage && !query.isFetchNextPageError && (
          <Button
            variant="secondary-compact"
            pending={query.isFetchingNextPage}
            onClick={() => void query.fetchNextPage()}
          >
            Load more events
          </Button>
        )}
      </section>
    </aside>
  );
}
