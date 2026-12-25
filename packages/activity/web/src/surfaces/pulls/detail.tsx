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
  attempt_unknown: "Workflow attempt: state not kept",
  job: "Job",
  job_unknown: "Job: state not kept",
  unresolved: "Unresolved check",
};
const eventMark =
  "group/event grid grid-cols-[5.25rem_minmax(0,1fr)] gap-x-3 [&:last-child>div]:pb-1";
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
  return (
    <dl className="my-4 grid grid-cols-3 gap-2">
      {pullCountsSchema.keyof().options.map((unit) => {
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
  );
}

function EventRow({ event }: { event: PullEvent }) {
  const at = event.at && utcParts(event.at);
  return (
    <li className={eventMark} data-kind={event.kind} data-mark={eventTone(event)}>
      <p className="text-end text-xs whitespace-nowrap tabular-nums">
        {event.at && at ? (
          <time dateTime={event.at}>
            <span className="block font-semibold">{at.clock}</span>{" "}
            <small className="block text-xs text-text-muted">{at.day}</small>
          </time>
        ) : (
          <small className="block text-xs text-text-muted">No event time</small>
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
          <span>
            Received <UtcTime value={event.receivedAt} />
          </span>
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
        {pull && (
          <p className="text-xs font-medium text-text-muted">
            {target.repo} #{target.number}
          </p>
        )}
        <h2
          id="pulls-detail-title"
          tabIndex={-1}
          ref={heading}
          className="mt-1 text-xl font-semibold"
        >
          {pull ? (pull.title ?? "Title unknown") : `${target.repo} #${target.number}`}
        </h2>
        {pull && (
          <p className="mt-1 flex flex-wrap items-center gap-x-3 text-xs text-text-muted">
            <PullState state={pull.state} />
            <PullDecision pull={pull} />
            {pull.updatedAt && (
              <span>
                Updated <UtcTime value={pull.updatedAt} />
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
      <section aria-label="Pull request events">
        <h3 className="mb-3 text-sm font-semibold">
          Timeline <small className="ms-2 text-xs font-normal text-text-muted">times in UTC</small>
        </h3>
        {detail && detail.events.length === 0 && (
          <EmptyState
            label="Empty timeline"
            message="No events match this window and cutoff. Read the source coverage before you treat this as no activity."
          />
        )}
        <ol className="mb-2">
          {query.data?.pages.map((page) =>
            page.events.map((event) => <EventRow key={`${event.kind}:${event.id}`} event={event} />)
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
