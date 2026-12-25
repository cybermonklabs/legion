import { EmptyState } from "@legion/design/compositions";
import { Link } from "@legion/design/forms";
import { Badge, Button } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import type { RefObject } from "react";
import {
  type PullCounts,
  type PullEvent,
  type PullRow,
  type PullsList,
  pullCountsSchema,
  pullsDetailSchema,
} from "../../../../server/surfaces/pulls/contract";
import type { Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { activityPageOptions } from "../../pages";
import { LoadError } from "../../receipt";
import type { PullTarget } from "./page";
import {
  countText,
  eventTone,
  Outcome,
  PullDecision,
  PullState,
  plural,
  UtcTime,
  unitLabel,
  utcParts,
} from "./parts";

const kindLabel: Record<PullEvent["kind"], string> = {
  review: "Review submission",
  decision: "Review decision",
  attempt: "Workflow attempt",
  request: "Unstarted workflow request",
  job: "Job",
  unresolved: "Unresolved check",
};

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
  return (
    <dl className="pulls-unit-grid">
      {pullCountsSchema.keyof().options.map((unit) => {
        const note = unitNote(pull, unit);
        const value = pull.counts[unit];
        return (
          <div
            key={unit}
            data-unit={unit}
            data-mark={unit === "requests" && value ? "attention" : undefined}
          >
            <dt>{unitLabel[unit]}</dt>
            <dd data-count={value === null ? "unknown" : undefined}>{countText(value)}</dd>
            {note && (
              <span data-tone={note[1]} className="pulls-unit-note">
                {note[0]}
              </span>
            )}
          </div>
        );
      })}
    </dl>
  );
}

function EventRow({ event }: { event: PullEvent }) {
  const at = event.at && utcParts(event.at);
  return (
    <li className="pulls-event" data-kind={event.kind} data-mark={eventTone(event)}>
      <p className="pulls-event-time">
        {event.at && at ? (
          <time dateTime={event.at}>
            <span>{at.clock}</span> <small>{at.day}</small>
          </time>
        ) : (
          <small>No event time</small>
        )}
      </p>
      <div className="pulls-event-body">
        <p className="pulls-event-type">
          <span>{kindLabel[event.kind]}</span>
          {event.outcome !== null && " · "}
          <Outcome event={event} />
        </p>
        <p className="pulls-event-name">
          {event.url ? (
            <Link href={event.url} target="_blank" rel="noreferrer">
              {event.label || event.id}
            </Link>
          ) : (
            event.label || event.id
          )}
        </p>
        <p className="pulls-event-facts">
          <span>
            Received <UtcTime value={event.receivedAt} />
          </span>
          {event.runId !== null && (
            <span>
              Run {event.runId}
              {event.attempt !== null && `, attempt ${event.attempt}`}
            </span>
          )}
          {event.revision && <code title={event.revision}>{event.revision.slice(0, 8)}</code>}
        </p>
      </div>
    </li>
  );
}

/**
 * Opens from the address alone: a deep link names only the repository and number, so the header
 * shows the list row when it is loaded and the detail response's row otherwise.
 */
export function PullDetail({
  selection,
  first,
  target,
  row,
  heading,
  close,
  reload,
}: {
  selection: Selection;
  first: PullsList | undefined;
  target: PullTarget;
  row: PullRow | undefined;
  heading: RefObject<HTMLHeadingElement | null>;
  close: () => void;
  reload: () => void;
}) {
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
      },
      (value) => ({ rows: value.events, next: value.next }),
      first !== undefined
    )
  );
  const detail = query.data?.pages[0];
  const pull = row ?? detail?.pull;
  const stale = isStaleGeneration(query.error);

  return (
    <aside className="pulls-inspector" id="pulls-inspector" aria-labelledby="pulls-detail-title">
      <div className="pulls-inspector-actions">
        <span className="pulls-back">
          <Button variant="secondary-compact" onClick={close}>
            Back to pull requests
          </Button>
        </span>
        <span className="pulls-close">
          <Button variant="secondary-compact" onClick={close}>
            Close pull request
          </Button>
        </span>
      </div>
      <header className="pulls-inspector-head">
        {pull && (
          <p className="eyebrow">
            {target.repo} #{target.number}
          </p>
        )}
        <h2 id="pulls-detail-title" tabIndex={-1} ref={heading}>
          {pull ? (pull.title ?? "Title unknown") : `${target.repo} #${target.number}`}
        </h2>
        {pull && (
          <p className="pulls-detail-status">
            <PullState state={pull.state} />
            <PullDecision pull={pull} />
            {pull.updatedAt && (
              <span>
                Updated <UtcTime value={pull.updatedAt} />
              </span>
            )}
          </p>
        )}
        <p className="pulls-detail-links">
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
      <section className="pulls-timeline" aria-label="Pull request events">
        <h3>
          Timeline <small className="pulls-timeline-note">times in UTC</small>
        </h3>
        {detail && detail.events.length === 0 && (
          <EmptyState
            label="Empty timeline"
            message="No events match this window and cutoff. Read the source coverage before you treat this as no activity."
          />
        )}
        <ol className="pulls-events">
          {query.data?.pages.map((page) =>
            page.events.map((event) => <EventRow key={event.id} event={event} />)
          )}
        </ol>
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
