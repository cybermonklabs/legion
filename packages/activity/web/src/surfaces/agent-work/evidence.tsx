import { EmptyState } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useEffect, useRef, useState } from "react";
import {
  detailSchema,
  evidenceSchema,
  type Section,
  type WorkEvent,
  type WorkEvidenceRow,
} from "../../../../server/surfaces/agent-work/contract";
import type { Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { useActivityPages } from "../../pages";
import { LoadError } from "../../receipt";
import { readFocus } from "./focus";
import {
  commandLabel,
  duration,
  type MeasureCoverage,
  measureLabel,
  measureValue,
  number,
  period,
  stamp,
} from "./format";

export const evidenceId = (section: Section) => `agent-work-${section}-evidence`;

const deliveryChannels: Record<string, string> = {
  "envoy-agent": "Envoy agent message",
  "dispatch-relay": "Dispatch relay",
  envoy: "Envoy delivery",
  "codex-agent": "Codex agent message",
  irc: "Agent relay",
};

function Action({ label, action }: { label: string; action: WorkEvidenceRow["before"] }) {
  return (
    <div>
      <dt>
        {label}
        {action && <time dateTime={action.at}>{stamp(action.at, true)} UTC</time>}
      </dt>
      <dd className="agent-work-transcript">{action?.text ?? "No action available"}</dd>
    </div>
  );
}

function RecordedText({ kind, evidence }: { kind: Section; evidence: WorkEvidenceRow }) {
  if (kind === "compaction") {
    return (
      <dl className="agent-work-compaction">
        <Action label="Before" action={evidence.before} />
        <Action label="After" action={evidence.after} />
      </dl>
    );
  }
  if (kind === "subagent") {
    return (
      <dl>
        <dt>Prompt</dt>
        <dd className="agent-work-transcript">{evidence.detail ?? "No prompt available"}</dd>
        <dt>{evidence.result === null ? "Result" : "Returned"}</dt>
        <dd className="agent-work-transcript">{evidence.result ?? "No result available"}</dd>
      </dl>
    );
  }
  if (evidence.detail === null && evidence.result === null) {
    return <p className="agent-work-muted">No text available.</p>;
  }
  return (
    <>
      {evidence.detail !== null && <p className="agent-work-transcript">{evidence.detail}</p>}
      {evidence.result !== null && <p className="agent-work-transcript">{evidence.result}</p>}
    </>
  );
}

type TranscriptRequest = {
  event: WorkEvent;
  selection: Selection;
  query: Record<string, string> & { generation: string };
  reloadSummary: () => void;
};

function TranscriptText({ event, selection, query, reloadSummary }: TranscriptRequest) {
  const params = {
    ...readFocus(new URLSearchParams(query)),
    generation: query.generation,
    ...(query.checkpoint === undefined ? {} : { checkpoint: query.checkpoint }),
    section: event.kind,
    entryHost: event.host,
    entrySession: event.session,
    entryAt: event.at,
    entryId: event.id,
  };
  const read = useActivityPages(
    "/api/agent-work/evidence",
    evidenceSchema,
    selection,
    params,
    (page) => page.events
  );
  const stale = isStaleGeneration(read.error);
  useEffect(() => {
    if (stale) reloadSummary();
  }, [stale, reloadSummary]);
  const rows = read.data?.pages.flatMap((page) => page.events.rows) ?? [];
  return (
    <div className="agent-work-excerpts">
      {read.isPending && <p role="status">Loading transcript evidence…</p>}
      {read.error && (
        <LoadError
          error={read.error}
          action={stale ? "Reload agent work" : "Retry"}
          reload={
            stale
              ? reloadSummary
              : () => void (read.isFetchNextPageError ? read.fetchNextPage() : read.refetch())
          }
        />
      )}
      {!stale && rows.length > 0 && (
        <ol className="agent-work-excerpt-list" aria-label="Transcript entries">
          {rows.map((row) => (
            <li key={JSON.stringify([row.at, row.id])}>
              <time className="agent-work-muted" dateTime={row.at}>
                {stamp(row.at, true)} UTC
              </time>
              <RecordedText kind={event.kind} evidence={row} />
            </li>
          ))}
        </ol>
      )}
      {read.isSuccess && rows.length === 0 && (
        <p className="agent-work-muted">No transcript entries available for this selection.</p>
      )}
      {!read.error && read.hasNextPage && (
        <Button
          variant="secondary-compact"
          pending={read.isFetchingNextPage}
          onClick={() => void read.fetchNextPage()}
        >
          Load more transcript entries
        </Button>
      )}
    </div>
  );
}

const transcriptLabels: Record<Section, string> = {
  command: "Recorded commands",
  model: "Recorded model entries",
  subagent: "Prompt and result",
  message: "Message text",
  compaction: "Actions before and after",
  between: "Message text",
};

const rowNouns = {
  command: "command start",
  model: "model record",
  message: "delivery",
  compaction: "compaction",
  between: "delivery",
} as const;

function EventRow({
  event,
  coverage,
  selection,
  query,
  reloadSummary,
  transcriptOpen,
  setTranscriptOpen,
  onFocus,
}: TranscriptRequest & {
  coverage: MeasureCoverage;
  transcriptOpen: boolean;
  setTranscriptOpen: (open: boolean) => void;
  onFocus?: (event: WorkEvent) => void;
}) {
  const delivered = event.kind === "between" || event.kind === "message";
  const sessionLabel = `${event.host} / ${event.session}`;
  const name = event.kind === "command" ? commandLabel(event.name) : event.name;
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
          <strong>{delivered ? `From ${event.senderTitle ?? name}` : name}</strong>
          {channel && <span className="agent-work-muted"> · {channel}</span>}
        </div>
        {event.bucketFrom !== null && event.bucketTo !== null ? (
          <span className="agent-work-muted">{period(event.bucketFrom, event.bucketTo)}</span>
        ) : (
          <span className="agent-work-muted">
            {event.kind === "subagent" && "Started "}
            <time dateTime={event.at}>{stamp(event.at, true)} UTC</time>
          </span>
        )}
      </div>
      <p className="agent-work-event-session">
        {delivered && "Received by "}
        {event.title ? `${event.title} · ` : ""}
        {sessionLabel}
      </p>
      {event.kind === "subagent" ? (
        <p className="agent-work-muted">
          {event.endedAt ? (
            <>
              Last record <time dateTime={event.endedAt}>{stamp(event.endedAt, true)} UTC</time>
            </>
          ) : (
            "Last record unavailable"
          )}
        </p>
      ) : (
        <p className="agent-work-muted">
          {measureLabel(
            event.count,
            coverage,
            rowNouns[event.kind],
            delivered ? "deliveries" : undefined
          )}
          {event.kind === "command" && (
            <>
              {" · "}
              {event.durationMs === null
                ? "Duration unavailable"
                : `${duration(event.durationMs)} recorded duration`}
              {event.timed !== null &&
                event.timed > 0 &&
                event.timed < event.count &&
                ` · ${measureValue(event.timed, coverage)} timed`}
            </>
          )}
          {event.kind === "model" && (
            <>
              {" · "}
              {event.outputTokens === null
                ? "Output tokens unavailable"
                : `${number(event.outputTokens)} recorded output tokens`}
            </>
          )}
        </p>
      )}
      <details
        className="agent-work-record"
        open={transcriptOpen}
        onToggle={(change) => setTranscriptOpen(change.currentTarget.open)}
      >
        <summary>{transcriptLabels[event.kind]}</summary>
        {transcriptOpen && (
          <TranscriptText
            event={event}
            selection={selection}
            query={query}
            reloadSummary={reloadSummary}
          />
        )}
      </details>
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
  coverage,
  query,
  label,
  reloadSummary,
  reloading,
  onFocus,
}: {
  selection: Selection;
  section: Section;
  coverage: MeasureCoverage;
  query: TranscriptRequest["query"];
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
  useEffect(() => {
    if (stale) reloadSummary();
  }, [stale, reloadSummary]);
  const rows = pages.data?.pages.flatMap((page) => page.events.rows) ?? [];
  const [openTranscripts, setOpenTranscripts] = useState<ReadonlySet<string>>(() => new Set());
  function setTranscriptOpen(key: string, open: boolean) {
    setOpenTranscripts((previous) => {
      if (previous.has(key) === open) return previous;
      const next = new Set(previous);
      if (open) next.add(key);
      else next.delete(key);
      return next;
    });
  }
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
          {rows.map((event) => {
            const key = JSON.stringify([event.at, event.host, event.session, event.id]);
            return (
              <EventRow
                key={key}
                event={event}
                coverage={coverage}
                selection={selection}
                query={query}
                reloadSummary={reloadSummary}
                transcriptOpen={openTranscripts.has(key)}
                setTranscriptOpen={(open) => setTranscriptOpen(key, open)}
                onFocus={onFocus}
              />
            );
          })}
        </ol>
      )}
      {pages.isSuccess && rows.length === 0 && (
        <EmptyState
          label="Empty evidence"
          message={
            coverage !== "complete"
              ? "No recorded evidence was available for this view."
              : "No matching evidence in the available data."
          }
        />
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
