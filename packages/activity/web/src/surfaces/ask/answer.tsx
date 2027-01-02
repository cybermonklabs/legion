import { Badge } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import type {
  AskFocus,
  AskHrefLink,
  AskLink,
  AskResult,
  AskTranscript,
} from "../../../../shared/ask";
import { type Selection, selectionParams } from "../../../../shared/contract";
import { CoverageNotice, LoadError } from "../../receipt";
import { readTranscript } from "./api";

const sourceGroups = [
  { kind: "issue", title: "Issues" },
  { kind: "transcript", title: "Sessions" },
  { kind: "pull", title: "Pull requests" },
  { kind: "dispatch", title: "Dispatch" },
] as const;
const groupLimit = 20;
const linkLook = "font-medium text-(--activity-link) underline underline-offset-2";
// A source link's press area: 44 px on a phone, 24 px rows on a laptop.
const rowLook = "flex min-h-11 w-full items-center text-left sm:min-h-6";

function UtcTime({ value }: { value: string }) {
  return <time dateTime={value}>{`${value.slice(0, 16).replace("T", " ")} UTC`}</time>;
}

function focusText({ named, issues }: AskFocus) {
  const owner = named.length === 1 ? "its" : "their";
  return `${named.join(", ")} and ${owner} descendants: ${issues} ${issues === 1 ? "issue" : "issues"}`;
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

function TranscriptLink({ link }: { link: AskHrefLink }) {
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
        className={`${rowLook} ${linkLook}`}
        onClick={() => setOpen(!open)}
      >
        {link.label}
      </button>
      {open && (
        <div id={panel} className="mt-2 space-y-2">
          {transcript.isPending && (
            <p role="status" className="text-xs text-text-muted">
              Loading the transcript…
            </p>
          )}
          {transcript.error && (
            <LoadError error={transcript.error} reload={() => void transcript.refetch()} />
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

type Navigate = (href: string) => void;

function SourceLink({
  link,
  window,
  onNavigate,
}: {
  link: AskLink;
  window: AskResult["receipt"]["window"];
  onNavigate?: Navigate;
}) {
  if (link.kind === "issue") {
    const href = `/timeline?${selectionParams({ scope: { kind: "roots", roots: [link.issue] }, window })}`;
    return (
      <a
        className={`${rowLook} ${linkLook}`}
        href={href}
        onClick={(event) => {
          if (!onNavigate || event.button !== 0) return;
          if (event.metaKey || event.altKey || event.ctrlKey || event.shiftKey) return;
          event.preventDefault();
          onNavigate(href);
        }}
      >
        {link.label}
      </a>
    );
  }
  if (link.kind === "transcript" && link.href.startsWith("/api/ask/transcript?"))
    return <TranscriptLink link={link} />;
  return (
    <a className={`${rowLook} ${linkLook}`} href={link.href} target="_blank" rel="noreferrer">
      {link.label}
      <span className="sr-only"> (opens in a new tab)</span>
    </a>
  );
}

function SourceGroup({
  title,
  links,
  window,
  onNavigate,
}: {
  title: string;
  links: AskLink[];
  window: AskResult["receipt"]["window"];
  onNavigate?: Navigate;
}) {
  const [all, setAll] = useState(false);
  const heading = useId();
  return (
    <div className="space-y-1">
      <h4 id={heading} className="text-xs font-medium text-text-muted">
        {title} ({links.length})
      </h4>
      <ul aria-labelledby={heading} className="text-sm wrap-anywhere">
        {(all ? links : links.slice(0, groupLimit)).map((link) => (
          <li key={link.kind === "issue" ? link.issue : link.href}>
            <SourceLink link={link} window={window} onNavigate={onNavigate} />
          </li>
        ))}
      </ul>
      {links.length > groupLimit && (
        <button
          type="button"
          className={`min-h-11 text-xs sm:min-h-6 ${linkLook}`}
          aria-expanded={all}
          onClick={() => setAll(!all)}
        >
          {all ? `Show ${groupLimit}` : `Show all ${links.length}`}
        </button>
      )}
    </div>
  );
}

export function Answer({
  answer,
  elapsedMs,
  onNavigate,
}: {
  answer: AskResult;
  elapsedMs: number;
  onNavigate?: Navigate;
}) {
  const exploratory = answer.kind === "exploratory";
  const { receipt, focus, queries, links } = answer;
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
      {exploratory && (
        <p className="border-l-2 border-attention pl-2 text-xs text-text-muted">
          A model wrote the SQL for this answer over the selected rows. Check the query and rows
          before you rely on it.
        </p>
      )}
      <div className="space-y-2 text-sm wrap-anywhere whitespace-pre-wrap">
        {answer.text.split(/\n{2,}/).map((paragraph, index) =>
          index === 0 && paragraph.startsWith("Window: ") ? (
            <p key={index} className="text-xs text-text-muted">
              {paragraph}
            </p>
          ) : (
            <p key={index}>{paragraph}</p>
          )
        )}
      </div>
      <section aria-label="Sources" className="space-y-2 border-t border-border pt-2">
        <h3 className="text-sm font-medium">Sources</h3>
        {links.length === 0 && <p className="text-xs text-text-muted">None linked</p>}
        {sourceGroups.map(({ kind, title }) => {
          const group = links.filter((link) => link.kind === kind);
          return (
            group.length > 0 && (
              <SourceGroup
                key={kind}
                title={title}
                links={group}
                window={receipt.window}
                onNavigate={onNavigate}
              />
            )
          );
        })}
      </section>
      <AskSelection selection={receipt} focus={focus} />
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
