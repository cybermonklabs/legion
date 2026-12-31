import { Badge } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import type { AskFocus, AskResult, AskTranscript } from "../../../../shared/ask";
import { type Selection, withheldWords } from "../../../../shared/contract";
import { isTranscriptWithheld } from "../../api";
import { CoverageNotice, LoadError } from "../../receipt";
import { readTranscript } from "./api";

type Link = AskResult["links"][number];

const linkKinds: Record<Link["kind"], string> = {
  transcript: "Transcript",
  dispatch: "Dispatch",
  pull: "Pull request",
};
const linkLook = "font-medium text-(--activity-link) underline underline-offset-2";

function UtcTime({ value }: { value: string }) {
  return <time dateTime={value}>{value.replace("T", " ").replace(/Z$/, " UTC")}</time>;
}

function focusText({ named, issues }: AskFocus) {
  const owner = named.length === 1 ? "its" : "their";
  return `Read ${named.join(", ")} and ${owner} descendants: ${issues} ${issues === 1 ? "issue" : "issues"}`;
}

export function AskSelection({
  selection,
  focus = null,
}: {
  selection: Selection & { label?: string };
  focus?: AskFocus | null;
}) {
  const { scope, window } = selection;
  return (
    <dl className="space-y-1 text-xs wrap-anywhere">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <dt className="text-text-muted">Scope</dt>
        <dd className="font-medium">
          {scope.kind === "roots"
            ? scope.roots.join(" + ")
            : scope.kind === "project"
              ? `${scope.project} project`
              : scope.kind === "experiments"
                ? (selection.label ?? `Experiments: ${scope.ids.join(" + ")}`)
                : "All projects"}
        </dd>
      </div>
      {focus && (
        <div className="flex flex-wrap items-baseline gap-x-2">
          <dt className="text-text-muted">Focus</dt>
          <dd className="font-medium">{focusText(focus)}</dd>
        </div>
      )}
      <div className="flex flex-wrap items-baseline gap-x-2">
        <dt className="text-text-muted">Window</dt>
        <dd>
          {"hours" in window ? (
            `Last ${window.hours === 168 ? "7 days" : "24 hours"} before the latest data`
          ) : (
            <>
              <UtcTime value={window.from} /> to <UtcTime value={window.to} />
            </>
          )}
        </dd>
      </div>
    </dl>
  );
}

function EvidenceCode({ children }: { children: string }) {
  return (
    <pre className="rounded-md bg-bg p-2 font-mono text-xs wrap-anywhere whitespace-pre-wrap">
      <code>{children}</code>
    </pre>
  );
}

function QueryReceipt({ query }: { query: AskResult["queries"][number] }) {
  const count = query.rows.length;
  return (
    <details className="rounded-md border border-border p-2">
      <summary className="py-1 text-sm font-medium wrap-anywhere">
        {query.source} · {count} {count === 1 ? "row" : "rows"}
        {query.truncated && " shown · truncated"}
      </summary>
      <div className="mt-2 space-y-2">
        {query.queryId && (
          <>
            <p className="text-xs font-medium">Store query ID</p>
            <EvidenceCode>{query.queryId}</EvidenceCode>
          </>
        )}
        <p className="text-xs font-medium">Query (SQL)</p>
        <EvidenceCode>{query.sql}</EvidenceCode>
        {Object.keys(query.params).length > 0 && (
          <>
            <p className="text-xs font-medium">Bound parameters</p>
            <EvidenceCode>{JSON.stringify(query.params, null, 2)}</EvidenceCode>
          </>
        )}
        {count > 0 ? (
          <details>
            <summary className="py-1 text-sm font-medium">Returned rows</summary>
            <EvidenceCode>{JSON.stringify(query.rows, null, 2)}</EvidenceCode>
          </details>
        ) : (
          <p className="text-sm text-text-muted">The query returned no rows.</p>
        )}
      </div>
    </details>
  );
}

function TranscriptEntries({ transcript }: { transcript: AskTranscript }) {
  const { entries } = transcript;
  return (
    <>
      {entries.length > 0 ? (
        <ol
          aria-label="Transcript entries"
          className="max-h-80 space-y-2 overflow-y-auto rounded-md bg-bg p-2"
        >
          {entries.map((entry) => (
            <li key={entry.id} className="space-y-0.5">
              <p className="flex flex-wrap gap-x-2 text-xs text-text-muted">
                <UtcTime value={entry.at} />
                <span>{entry.kind}</span>
              </p>
              <p className="font-normal wrap-anywhere whitespace-pre-wrap">{entry.text}</p>
            </li>
          ))}
        </ol>
      ) : (
        <p className="text-text-muted">The transcript has no entries in this window.</p>
      )}
      {transcript.truncated && (
        <p className="text-xs text-text-muted">
          The transcript has more entries than this page shows.
        </p>
      )}
    </>
  );
}

function TranscriptLink({ link }: { link: Link }) {
  const [open, setOpen] = useState(false);
  const panel = useId();
  const transcript = useQuery({
    queryKey: ["ask-transcript", link.href],
    queryFn: ({ signal }) => readTranscript(link.href, signal),
    enabled: open,
  });
  return (
    <>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panel}
        className={`text-left ${linkLook}`}
        onClick={() => setOpen(!open)}
      >
        {linkKinds[link.kind]}: {link.label}
      </button>
      {open && (
        <div id={panel} className="mt-2 space-y-2">
          {transcript.isPending && (
            <p role="status" className="text-xs text-text-muted">
              Loading the transcript…
            </p>
          )}
          {isTranscriptWithheld(transcript.error) ? (
            // A hold recorded after the answer refuses this session's transcript, not the answer:
            // a read again would be refused too, so the note offers no retry.
            <p className="text-xs text-text-muted" data-withheld-transcript>
              This session's title and transcript are withheld because {withheldWords}.
            </p>
          ) : (
            transcript.error && (
              <LoadError error={transcript.error} reload={() => void transcript.refetch()} />
            )
          )}
          {transcript.data && <TranscriptEntries transcript={transcript.data} />}
          <a className={`text-xs ${linkLook}`} href={link.href} target="_blank" rel="noreferrer">
            Transcript JSON
            <span className="sr-only"> (opens in a new tab)</span>
          </a>
        </div>
      )}
    </>
  );
}

function SourceLinks({ links }: { links: AskResult["links"] }) {
  return (
    <ul aria-label="Source links" className="space-y-1 text-sm wrap-anywhere">
      {links.map((link) => (
        <li key={link.href}>
          {link.kind === "transcript" && link.href.startsWith("/api/ask/transcript?") ? (
            <TranscriptLink link={link} />
          ) : (
            <a className={linkLook} href={link.href} target="_blank" rel="noreferrer">
              {linkKinds[link.kind]}: {link.label}
              <span className="sr-only"> (opens in a new tab)</span>
            </a>
          )}
        </li>
      ))}
    </ul>
  );
}

export function Answer({ answer, elapsedMs }: { answer: AskResult; elapsedMs: number }) {
  const exploratory = answer.kind === "exploratory";
  const { receipt, focus, queries, links } = answer;
  const featured = (["transcript", "dispatch", "pull"] as const).flatMap((kind) => {
    const link = links.find((link) => link.kind === kind);
    return link ? [link] : [];
  });
  const more = links.filter((link) => !featured.includes(link));
  return (
    <div className="space-y-3 rounded-lg border border-border bg-surface p-3">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        {exploratory ? (
          <span className="rounded-full border border-attention px-2 text-xs font-medium">
            Exploratory · not verified
          </span>
        ) : (
          <Badge>Verified scoped answer</Badge>
        )}
        <span className="text-xs text-text-muted">{duration(elapsedMs)}</span>
      </div>
      {/* The scope and window the server read for this answer, which can differ from the request. */}
      <AskSelection selection={receipt} focus={focus} />
      {exploratory && (
        <p className="border-l-2 border-attention pl-2 text-xs text-text-muted">
          A model wrote the SQL for this answer over the selected rows. Check the query and rows
          before you rely on it.
        </p>
      )}
      {featured.length > 0 && <SourceLinks links={featured} />}
      <p className="text-sm wrap-anywhere whitespace-pre-wrap">{answer.text}</p>
      {more.length > 0 && (
        <details className="space-y-1">
          <summary className="py-1 text-sm font-medium">More source links ({more.length})</summary>
          <SourceLinks links={more} />
        </details>
      )}
      <details className="border-t border-border pt-2">
        <summary className="py-1 text-sm font-medium">
          Evidence receipt · {queries.length} {queries.length === 1 ? "query" : "queries"}
        </summary>
        <div className="mt-2 space-y-2">
          <CoverageNotice receipt={receipt} />
          <p className="text-xs text-text-muted" title={receipt.generation}>
            Generation {receipt.generation.slice(0, 8)}
          </p>
          {queries.map((query, index) => (
            <QueryReceipt key={index} query={query} />
          ))}
        </div>
      </details>
    </div>
  );
}

export function duration(ms: number): string {
  return ms < 1_000 ? `${ms} ms` : `${(ms / 1_000).toFixed(1)} s`;
}
