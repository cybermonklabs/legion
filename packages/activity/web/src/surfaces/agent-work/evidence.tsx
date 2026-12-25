import { EmptyState } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useEffect, useRef } from "react";
import {
  detailSchema,
  type Section,
  type WorkEvent,
} from "../../../../server/surfaces/agent-work/contract";
import type { Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { useActivityPages } from "../../pages";
import { LoadError } from "../../receipt";
import { duration, number, stamp } from "./format";

export const evidenceId = (section: Section) => `agent-work-${section}-evidence`;

const deliveryChannels: Record<string, string> = {
  "envoy-agent": "Envoy agent message",
  "dispatch-relay": "Dispatch relay",
  envoy: "Envoy delivery",
  "codex-agent": "Codex agent message",
  irc: "Agent relay",
};

function Action({ label, action }: { label: string; action: WorkEvent["before"] }) {
  return (
    <div>
      <dt>
        {label}
        {action && <time dateTime={action.at}>{stamp(action.at, true)} UTC</time>}
      </dt>
      <dd className="agent-work-transcript">{action?.text ?? "No action recorded"}</dd>
    </div>
  );
}

function Transcript({ event }: { event: WorkEvent }) {
  if (event.kind === "compaction") {
    return (
      <dl className="agent-work-compaction">
        <Action label="Before" action={event.before} />
        <Action label="After" action={event.after} />
      </dl>
    );
  }
  if (event.kind === "subagent") {
    return (
      <details className="agent-work-record">
        <summary>Prompt and result</summary>
        <dl>
          <dt>Prompt</dt>
          <dd className="agent-work-transcript">{event.detail ?? "No prompt recorded"}</dd>
          <dt>Result</dt>
          <dd className="agent-work-transcript">{event.result ?? "No result recorded"}</dd>
        </dl>
      </details>
    );
  }
  if (event.detail === null && event.result === null) {
    return <p className="agent-work-muted">No text recorded.</p>;
  }
  return (
    <details className="agent-work-record">
      <summary>
        {event.kind === "message" || event.kind === "between" ? "Message text" : "Recorded details"}
      </summary>
      {event.detail !== null && <p className="agent-work-transcript">{event.detail}</p>}
      {event.result !== null && <p className="agent-work-transcript">{event.result}</p>}
    </details>
  );
}

function EventRow({ event, onFocus }: { event: WorkEvent; onFocus?: (event: WorkEvent) => void }) {
  const delivered = event.kind === "between" || event.kind === "message";
  const sessionLabel = `${event.host} / ${event.session}`;
  const channel =
    event.channel && Object.hasOwn(deliveryChannels, event.channel)
      ? deliveryChannels[event.channel]
      : event.channel;
  return (
    <li className="agent-work-event">
      <div className="agent-work-event-head">
        <div>
          {event.kind === "between" && (
            <p className="agent-work-direction">
              <span>{event.sourceIssue ?? "Unknown issue"}</span>
              <span aria-hidden="true"> → </span>
              <span className="sr-only"> to </span>
              <span>{event.targetIssue ?? "Unknown issue"}</span>
            </p>
          )}
          <strong>{delivered ? `From ${event.name}` : event.name}</strong>
          {channel && <span className="agent-work-muted"> · {channel}</span>}
        </div>
        <time dateTime={event.at}>{stamp(event.at, true)} UTC</time>
      </div>
      <p className="agent-work-event-session">
        {delivered && "Received by "}
        {event.title ? `${event.title} · ` : ""}
        {sessionLabel}
      </p>
      {event.kind === "command" && (
        <p className="agent-work-muted">
          {event.durationMs === null
            ? "Duration unavailable"
            : `${duration(event.durationMs)} recorded`}
        </p>
      )}
      {event.kind === "model" && (
        <p className="agent-work-muted">
          {event.outputTokens === null
            ? "Output tokens unavailable"
            : `${number(event.outputTokens)} output tokens`}
        </p>
      )}
      <Transcript event={event} />
      {onFocus && (
        <button
          className="text-link agent-work-inline-action"
          type="button"
          aria-label={`Focus session ${sessionLabel}`}
          onClick={() => onFocus(event)}
        >
          Focus session
        </button>
      )}
    </li>
  );
}

export function Evidence({
  selection,
  section,
  query,
  label,
  reloadSummary,
  reloading,
  onFocus,
}: {
  selection: Selection;
  section: Section;
  query: Record<string, string>;
  label: string;
  reloadSummary: () => void;
  reloading: boolean;
  onFocus?: (event: WorkEvent) => void;
}) {
  const pages = useActivityPages(
    "/api/agent-work/detail",
    detailSchema,
    selection,
    { ...query, section },
    (value) => value.events
  );
  const stale = isStaleGeneration(pages.error);
  const rows = pages.data?.pages.flatMap((page) => page.events.rows) ?? [];
  const headingId = `${evidenceId(section)}-heading`;
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus();
  }, []);
  return (
    <section className="agent-work-evidence" id={evidenceId(section)} aria-labelledby={headingId}>
      <h3 id={headingId} ref={heading} tabIndex={-1}>
        {label}
      </h3>
      {pages.isPending && <p role="status">Loading evidence…</p>}
      {stale && (
        <div className="agent-work-reload" role="status">
          <p>New data is available. Reload to read evidence from the latest data.</p>
          <Button variant="secondary-compact" pending={reloading} onClick={reloadSummary}>
            Reload agent work
          </Button>
        </div>
      )}
      {!stale && pages.error && (
        <LoadError
          error={pages.error}
          reload={() => void (pages.isFetchNextPageError ? pages.fetchNextPage() : pages.refetch())}
        />
      )}
      {!stale && rows.length > 0 && (
        <ol className="agent-work-events" aria-label={label}>
          {rows.map((event) => (
            <EventRow
              key={JSON.stringify([event.at, event.host, event.session, event.id])}
              event={event}
              onFocus={onFocus}
            />
          ))}
        </ol>
      )}
      {pages.isSuccess && rows.length === 0 && (
        <EmptyState label="Empty evidence" message="No matching evidence in the available data." />
      )}
      {!pages.error && pages.hasNextPage && (
        <Button
          variant="secondary-compact"
          pending={pages.isFetchingNextPage}
          onClick={() => void pages.fetchNextPage()}
        >
          Load more evidence
        </Button>
      )}
    </section>
  );
}
