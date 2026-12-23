import { Button, Collapsible } from "@legion/design/ui";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import type { Candidate, Decision, DiscoveryRun } from "../../../../server/discovery-store";
import { api, scopeParams } from "../../lib/api";
import {
  AskAbout,
  ExternalRecordLink,
  Metric,
  RecordLink,
  recordLinkStyle,
  useDiscoveryScope,
  ViewHeading,
} from "../../lib/view-ui";
import type { ViewProps } from "../../routes";

interface DiscoveryData {
  candidates: Candidate[];
  lastRun: DiscoveryRun | null;
}
const discoveryKey = ["activity-discovery"] as const;
const pageSize = 5;
const localDate = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});

function evidenceLabel(url: string, fallback: string) {
  const source = new URL(url);
  const [, kind, id, detail] = source.pathname.split("/");
  if (kind === "agents" && id) return `Open session …${id.slice(-6)}`;
  if (kind === "issues" && id) {
    if (detail === "comments") return `Open comment …${source.pathname.slice(-6)}`;
    if (detail === "asks") return `Open ${id} ask`;
    return `Open ${id}`;
  }
  if (source.hostname !== "github.com") return fallback;
  const [, , , page, number, runId, attemptPath, attempt] = source.pathname.split("/");
  if (source.hash.startsWith("#pullrequestreview-")) return `Review …${source.hash.slice(-6)}`;
  if (page === "pull") return `Open pull request #${number}`;
  if (attemptPath === "attempts" && attempt) return `Open attempt ${attempt}`;
  if (page === "actions" && number === "runs" && runId) return `Open run …${runId.slice(-6)}`;
  return fallback;
}

function CandidateRow({
  candidate,
  resolve,
  pending,
}: {
  candidate: Candidate;
  resolve: (id: number, status: Decision) => void;
  pending: boolean;
}) {
  return (
    <li className="activity-row flex min-w-0 flex-col gap-3 px-4 py-4 sm:flex-row sm:justify-between sm:px-5">
      <div className="min-w-0 space-y-1.5">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <h2 className="text-[15px] font-semibold break-words">
            {candidate.issueKey && (
              <>
                <RecordLink issue={candidate.issueKey}>{candidate.issueKey}</RecordLink> ·{" "}
              </>
            )}
            {candidate.reason}
          </h2>
          <time className="shrink-0 text-xs text-text-muted" dateTime={candidate.occurredAt}>
            {localDate.format(new Date(candidate.occurredAt))}
          </time>
        </div>
        <div className="flex flex-wrap items-center gap-x-4">
          {candidate.evidence.map(({ label, url }) => {
            const source = new URL(url);
            const [, first, second, third, fourth] = source.pathname.split("/");
            const text = evidenceLabel(url, label);
            if (source.hostname === "github.com" && first && second && third === "pull" && fourth) {
              return (
                <RecordLink
                  key={url}
                  issue={candidate.issueKey}
                  pull={{ repo: `${first}/${second}`, number: fourth }}
                  external={url}
                >
                  {text}
                </RecordLink>
              );
            }
            if (first === "agents" && second)
              return (
                <RecordLink
                  key={url}
                  session={{ id: second, issue: candidate.issueKey }}
                  external={url}
                >
                  {text}
                </RecordLink>
              );
            if (first === "issues" && second)
              return (
                <RecordLink key={url} issue={second} external={url}>
                  {text}
                </RecordLink>
              );
            return (
              <span key={url} className={recordLinkStyle}>
                {text}
                <ExternalRecordLink href={url} />
              </span>
            );
          })}
          {candidate.issueKey && <AskAbout issue={candidate.issueKey} />}
        </div>
      </div>
      {candidate.status === "candidate" ? (
        <div className="flex shrink-0 content-start gap-2 self-start">
          <Button
            variant="secondary"
            refused={pending ? "Saving the decision." : undefined}
            onClick={() => resolve(candidate.id, "confirmed")}
          >
            Confirm
          </Button>
          <Button
            variant="ghost"
            refused={pending ? "Saving the decision." : undefined}
            onClick={() => resolve(candidate.id, "dismissed")}
          >
            Dismiss
          </Button>
        </div>
      ) : (
        <p className="self-start text-sm font-medium text-text-muted">
          {candidate.status === "confirmed" ? "Confirmed locally" : "Dismissed locally"}
        </p>
      )}
    </li>
  );
}

export function DiscoveryView({ tree, rootKey }: ViewProps) {
  const client = useQueryClient();
  const [includeReviewed, setIncludeReviewed] = useState(false);
  const scope = useDiscoveryScope();
  const [page, setPage] = useState(0);
  const query = scope === "tree" ? scopeParams(rootKey, tree.relatedRoots) : new URLSearchParams();
  query.set("scope", scope);
  const read = useQuery({
    queryKey: [...discoveryKey, query.toString()],
    queryFn: ({ signal }) => api<DiscoveryData>(`/api/discovery?${query}`, { signal }),
    refetchInterval: 60_000,
  });
  const decide = useMutation({
    mutationFn: (body: { id: number; status: Decision }) =>
      api<{ id: number; status: Decision }>("/api/discovery/decision", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      }),
    onSuccess: (change) => {
      client.setQueriesData<DiscoveryData>(
        { queryKey: discoveryKey },
        (data) =>
          data && {
            ...data,
            candidates: data.candidates.map((value) =>
              value.id === change.id ? { ...value, status: change.status } : value
            ),
          }
      );
    },
  });
  const list =
    read.data?.candidates.filter(
      (candidate) => includeReviewed || candidate.status === "candidate"
    ) ?? [];
  const pageIndex = Math.min(page, Math.max(0, Math.ceil(list.length / pageSize) - 1));
  const checked = read.data?.lastRun;
  const coveredKeys = new Set(checked?.issueKeys);
  const checkedIssues =
    scope === "tree" ? tree.nodes.filter((node) => coveredKeys.has(node.key)).length : 0;
  const errors = checked?.checks.filter((check) => check.error).length ?? 0;
  return (
    <section
      aria-labelledby="discovery-title"
      className="min-h-0 w-full min-w-0 flex-1 space-y-4 overflow-y-auto"
    >
      <ViewHeading
        id="discovery-title"
        question="Which records are worth checking?"
        readAt={checked?.to}
      />
      <p className="text-sm text-text-muted">Leads to check, not confirmed problems.</p>
      {read.isPending ? (
        <p role="status" className="text-sm text-text-muted">
          Loading candidates…
        </p>
      ) : null}
      {read.error ? (
        <div role="alert" className="rounded-xl border border-border bg-surface p-4 text-sm">
          <p>{read.error.message}</p>
          <Button variant="ghost" onClick={() => void read.refetch()}>
            Retry
          </Button>
        </div>
      ) : null}
      {read.data ? (
        <>
          <div className="flex flex-wrap items-center gap-3">
            <p className="text-sm text-text-muted empty:hidden">
              {checked
                ? scope === "tree" && checkedIssues < tree.nodes.length
                  ? `${checkedIssues} of ${tree.nodes.length} selected issues checked`
                  : ""
                : scope === "tree"
                  ? "No recent run covers this selection. The hourly tree check uses the default trees."
                  : "The first run has not finished."}
            </p>
            <Metric
              value={
                read.data.candidates.filter((candidate) => candidate.status === "candidate").length
              }
              label="to review"
            />
            <div className="ml-auto">
              <Button
                variant="secondary"
                aria-pressed={includeReviewed}
                onClick={() => {
                  setIncludeReviewed(!includeReviewed);
                  setPage(0);
                }}
              >
                {includeReviewed ? "Hide reviewed" : "Show reviewed"}
              </Button>
            </div>
          </div>
          {checked ? (
            <Collapsible
              label={errors ? `Questions checked · ${errors} incomplete` : "Questions checked"}
            >
              <ul className="space-y-2 text-sm text-text-muted">
                {checked.checks.map((check, index) => (
                  <li key={`${index}-${check.question}`}>
                    {check.question}{" "}
                    <span className="font-medium">
                      {check.error
                        ? " · Read incomplete"
                        : check.hits
                          ? ` · ${check.hits} candidates returned`
                          : " · No matching records"}
                    </span>
                  </li>
                ))}
              </ul>
            </Collapsible>
          ) : null}
          {decide.isError ? (
            <p role="alert" className="text-sm">
              {decide.error.message}
            </p>
          ) : null}
          {list.length === 0 ? (
            <p className="rounded-xl border border-border bg-surface p-4 text-sm text-text-muted">
              {checked
                ? "No candidates to show."
                : "Candidates will appear here after the first read."}
            </p>
          ) : (
            <ul className="divide-y divide-border rounded-xl border border-border bg-surface">
              {list.slice(pageIndex * pageSize, (pageIndex + 1) * pageSize).map((candidate) => (
                <CandidateRow
                  key={candidate.id}
                  candidate={candidate}
                  pending={decide.isPending}
                  resolve={(id, status) => decide.mutate({ id, status })}
                />
              ))}
            </ul>
          )}
          {list.length > pageSize ? (
            <div className="flex flex-wrap items-center justify-between gap-2 text-sm text-text-muted">
              <span>
                {pageIndex * pageSize + 1}–{Math.min((pageIndex + 1) * pageSize, list.length)} of{" "}
                {list.length} shown
              </span>
              <div className="flex gap-2">
                <Button
                  variant="ghost"
                  refused={pageIndex === 0 ? "This is the first page." : undefined}
                  onClick={() => setPage(pageIndex - 1)}
                >
                  Previous
                </Button>
                <Button
                  variant="ghost"
                  refused={
                    (pageIndex + 1) * pageSize >= list.length ? "This is the last page." : undefined
                  }
                  onClick={() => setPage(pageIndex + 1)}
                >
                  Next
                </Button>
              </div>
            </div>
          ) : null}
        </>
      ) : null}
    </section>
  );
}
