import { Badge, Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { skipToken, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId } from "react";
import { type Checkin, checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import { type Overview, overviewSchema } from "../../../../server/surfaces/overview/contract";
import { laggingHost } from "../../../../server/surfaces/overview/figures";
import {
  type Coverage,
  type Receipt,
  type Selection,
  selectionParams,
} from "../../../../shared/contract";
import { isStaleGeneration, readActivity, readActivityResponse, untilWarm } from "../../api";
import { LoadError } from "../../receipt";
import { formatCount, Period } from "./layout";
import { formatUtc } from "./present";

/**
 * One fact of a facts row: what it counts, its number, and the gap beside the number. A null
 * value shows "Not ready" and `reason`, never a number; a number with a `reason` is a recorded
 * lower bound, and the reason says what the records miss; a number without one is complete.
 * `detail` opens from the fact.
 */
export type OverviewFact = {
  id: string;
  label: string;
  value: number | null;
  reason: string | null;
  detail?: ReactNode;
};

function FactDetail({ label, children }: { label: string; children: ReactNode }) {
  return (
    <Popover>
      <PopoverTrigger
        render={
          <Button variant="link" aria-label={`Details of ${label}`}>
            Details
          </Button>
        }
      />
      <PopoverPopup align="start" className="grid w-[min(22rem,calc(100vw-1.5rem))] gap-2 p-3">
        <p className="text-xs font-semibold text-text-muted">{label}</p>
        {children}
      </PopoverPopup>
    </Popover>
  );
}

function Fact({ fact, own }: { fact: OverviewFact; own: string | null }) {
  const { id, label, value, reason, detail } = fact;
  const state = value === null ? "not-ready" : reason === null ? "complete" : "gap";
  return (
    <div className="grid min-w-0 content-start gap-1" data-fact={id} data-fact-state={state}>
      <dt className="text-xs font-medium text-text-muted">{label}</dt>
      <dd className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <span className="text-lg leading-6 font-semibold tabular-nums" data-fact-value="">
          {value === null ? <Badge>Not ready</Badge> : formatCount(value)}
        </span>
        {state === "gap" && (
          <span className="text-xs text-text-muted" data-lower-bound="">
            Lower bound
          </span>
        )}
        {detail !== undefined && <FactDetail label={label}>{detail}</FactDetail>}
        {own !== null && (
          <span className="basis-full text-xs text-text-muted" data-fact-reason="">
            {own}
          </span>
        )}
      </dd>
    </div>
  );
}

/** A reason's sentences; a gap that several counts share is one or more of them. */
const sentences = (text: string) => text.split(/(?<=\.)\s+(?=[A-Z0-9])/).filter(Boolean);

/**
 * Splits the gaps of the counts with a number: a sentence that two or more of them share is
 * stated once, with the counts it affects, and each count keeps only its own sentences beside it.
 * A count with no number keeps its whole reason.
 */
function splitGaps(facts: readonly OverviewFact[]) {
  const counted = facts.filter((fact) => fact.value !== null && fact.reason !== null);
  const holders = new Map<string, string[]>();
  for (const fact of counted)
    for (const sentence of new Set(sentences(fact.reason ?? "")))
      holders.set(sentence, [...(holders.get(sentence) ?? []), fact.id]);
  const shared = new Set([...holders].filter(([, ids]) => ids.length > 1).map(([text]) => text));
  const own = new Map(
    facts.map((fact) => {
      if (fact.value === null || fact.reason === null) return [fact.id, fact.reason];
      const left = sentences(fact.reason).filter((sentence) => !shared.has(sentence));
      return [fact.id, left.length > 0 ? left.join(" ") : null];
    })
  );
  // Adjacent shared sentences of the same counts are one gap, in the order they first appear.
  const blocks: { ids: string[]; text: string }[] = [];
  for (const [text, ids] of holders) {
    if (!shared.has(text)) continue;
    const last = blocks.at(-1);
    if (last && last.ids.join("\n") === ids.join("\n")) last.text = `${last.text} ${text}`;
    else blocks.push({ ids, text });
  }
  return { own, blocks };
}

/** One compact row of facts, wrapping to a grid where the row is narrow. */
export function OverviewFacts({ facts }: { facts: readonly OverviewFact[] }) {
  if (facts.length === 0) return <p className="text-xs text-text-muted">No counts to show.</p>;
  const { own, blocks } = splitGaps(facts);
  const labelOf = new Map(facts.map((fact) => [fact.id, fact.label]));
  return (
    <div className="grid gap-3">
      <dl className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,8.5rem),1fr))] gap-x-4 gap-y-3 wrap-anywhere">
        {facts.map((fact) => (
          <Fact key={fact.id} fact={fact} own={own.get(fact.id) ?? null} />
        ))}
      </dl>
      {blocks.length > 0 && (
        <details className="border-t border-border pt-2 text-xs text-text-muted">
          <summary className="cursor-pointer">
            Why {blocks.length === 1 ? "a count is a" : "some counts are"} lower bound
            {blocks.length === 1 ? "" : "s"}
          </summary>
          <ul className="grid gap-1 pt-1 wrap-anywhere">
            {blocks.map(({ ids, text }) => (
              <li key={text} data-shared-gap={ids.join(" ")}>
                <span className="font-medium">
                  Lower bound for {ids.map((id) => labelOf.get(id)).join(", ")}:
                </span>{" "}
                {text}
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

const overviewPath = "/api/overview";
const checkinPath = "/api/overview/checkin";

const labels = {
  issues: "Issues in scope",
  finished: "Issues finished in the window",
  merged: "Pull requests merged in the window",
  openPulls: "Open pull requests",
  production: "Merges running in production",
  sessions: "Sessions linked to these issues",
} as const;
type FactId = keyof typeof labels;
const order: readonly FactId[] = [
  "issues",
  "finished",
  "merged",
  "openPulls",
  "production",
  "sessions",
];

const loading = "Loading…";
const readFailed = "The read failed.";
const notKnown = "The records do not give this count for this selection.";

/**
 * A fact as its claim allows: an unknown claim or a null value is "Not ready" with the claim's
 * reason; a partial claim gives the number with the claim's gap beside it; a complete claim
 * gives the number alone. `more` adds gaps the claim's own words do not already state.
 */
function claimed(
  id: FactId,
  claim: Coverage,
  value: number | null | undefined,
  more: readonly string[] = [],
  detail?: ReactNode
): OverviewFact {
  const label = labels[id];
  if (claim.state === "unknown" || value === null || value === undefined)
    return { id, label, value: null, reason: claim.detail ?? notKnown };
  const said = claim.state === "partial" ? claim.detail : null;
  const gaps = [said, ...more.filter((gap) => !said?.includes(gap))].filter((gap) => gap !== null);
  return {
    id,
    label,
    value,
    reason: gaps.length > 0 ? gaps.join(" ") : null,
    ...(detail === undefined ? {} : { detail }),
  };
}

/** The issues that reached done in the window, as the check-in's issue rows list them. */
function FinishedIssues({ rows, more }: { rows: Checkin["doneByIssue"]; more: number }) {
  const done = rows?.rows.filter((row) => row.done === true) ?? [];
  return (
    <>
      {done.length > 0 && (
        <ul className="grid gap-1" data-finished-issues="">
          {done.map((row) => (
            <li key={row.key}>
              <a className="text-link" href={row.href} data-source-link="">
                {row.key}
                {row.title && ` ${row.title}`}
              </a>
            </li>
          ))}
        </ul>
      )}
      {more > 0 && (
        <p className="text-xs text-text-muted">
          {formatCount(more)} more finished {more === 1 ? "issue is" : "issues are"} not listed.
        </p>
      )}
    </>
  );
}

function finishedFact(checkin: Checkin): OverviewFact {
  const finished = checkin.counts?.finished ?? null;
  const rows = checkin.doneByIssue;
  const listed = rows?.rows.filter((row) => row.done === true).length ?? 0;
  const cut = rows !== null && rows.total > rows.rows.length;
  const more = cut && finished !== null ? Math.max(0, finished - listed) : 0;
  const detail =
    finished !== null && listed + more > 0 ? <FinishedIssues rows={rows} more={more} /> : undefined;
  return claimed("finished", checkin.claims.finished, finished, [], detail);
}

function productionFact(checkin: Checkin): OverviewFact {
  const production = checkin.production;
  const count = production?.notKnown ?? 0;
  const reasons = production?.reasons.map(
    ({ reason, merges }) => `${reason} (${formatCount(merges)})`
  );
  const unplaced =
    count > 0
      ? `${formatCount(count)} ${count === 1 ? "merge is" : "merges are"} not known: ${reasons?.join("; ")}.`
      : null;
  return claimed(
    "production",
    checkin.claims.production,
    production?.inProduction,
    unplaced === null ? [] : [unplaced]
  );
}

function openPullsFact(checkin: Checkin): OverviewFact {
  const unknown = checkin.pullCounts?.unknown ?? 0;
  // The claim's own gap names these when it is partial, in the server's words.
  const gap =
    unknown > 0 &&
    !checkin.claims.openPulls.detail?.includes(`${formatCount(unknown)} pull request`)
      ? [
          `${formatCount(unknown)} more ${unknown === 1 ? "pull request has" : "pull requests have"} no known state at ${formatUtc(checkin.pullsObservedAt)}.`,
        ]
      : [];
  return claimed("openPulls", checkin.claims.openPulls, checkin.pullCounts?.open, gap);
}

/** The hosts whose agent records are not complete, each one the claim's gap does not name. */
function hostGaps(claim: Coverage, checkin: Checkin | undefined) {
  const said = claim.state === "partial" ? (claim.detail ?? "") : "";
  return (checkin?.coverage ?? [])
    .filter(laggingHost)
    .filter(({ host }) => !said.includes(`${host}:`))
    .map(({ host, through, detail }) =>
      [
        through === null
          ? `${host}: no agent records read.`
          : `${host}: agent records read through ${formatUtc(through)}.`,
        detail,
      ]
        .filter((text) => text !== null)
        .join(" ")
    );
}

type Read<T> = { data: T | undefined; error: Error | null };

/**
 * The facts of an issue, project or all-projects selection for its window: the issues and the
 * linked sessions from `/api/overview`, and what the check-in counts since the window's start.
 * A fact whose read is pending or failed says so.
 */
export function overviewFacts(overview: Read<Overview>, checkin: Read<Checkin>): OverviewFact[] {
  const waiting = (id: FactId, failed: boolean): OverviewFact => ({
    id,
    label: labels[id],
    value: null,
    reason: failed ? readFailed : loading,
  });
  const page = overview.data;
  if (!page) return order.map((id) => waiting(id, overview.error !== null));
  const done = checkin.data;
  const pending = (id: FactId) => waiting(id, checkin.error !== null);
  const issues = claimed("issues", page.claims.issues, page.activity.issues);
  const facts: Record<FactId, OverviewFact> = {
    issues:
      issues.value === 0 && issues.reason === null
        ? { ...issues, reason: "No issue is in this scope." }
        : issues,
    finished: done ? finishedFact(done) : pending("finished"),
    merged: done
      ? claimed("merged", done.claims.merged, done.pullCounts?.merged)
      : pending("merged"),
    openPulls: done ? openPullsFact(done) : pending("openPulls"),
    production: done ? productionFact(done) : pending("production"),
    sessions: claimed(
      "sessions",
      page.claims.sessions,
      page.activity.linkedSessions,
      hostGaps(page.claims.sessions, done)
    ),
  };
  return order.map((id) => facts[id]);
}

/** The check-in of the receipt's scope and window, counted from the window's start. */
async function readCheckin(receipt: Receipt, observedAt: string | null, signal: AbortSignal) {
  const params = selectionParams(receipt);
  params.set("since", receipt.window.from);
  params.set("generation", receipt.generation);
  if (observedAt !== null) params.set("observedAt", observedAt);
  const response = await untilWarm(`${checkinPath}?${params}`, { signal });
  return readActivityResponse(
    response,
    checkinSchema,
    "The server returned an invalid check-in response.",
    signal
  );
}

/** The facts row above the stuck list: it reads `/api/overview` and then its check-in. */
export function OverviewCounts({
  selection,
  observedAt,
}: {
  selection: Selection;
  observedAt: string | null;
}) {
  const heading = useId();
  const client = useQueryClient();
  const overviewKey = [overviewPath, selection, observedAt] as const;
  const overview = useQuery({
    queryKey: overviewKey,
    queryFn: ({ signal }) =>
      readActivity(
        overviewPath,
        overviewSchema,
        selection,
        signal,
        observedAt === null ? {} : { observedAt }
      ),
    retry: false,
  });
  const receipt = overview.data?.receipt;
  const checkin = useQuery({
    queryKey: [checkinPath, receipt?.generation, receipt?.scope, receipt?.window, observedAt],
    queryFn: receipt ? ({ signal }) => readCheckin(receipt, observedAt, signal) : skipToken,
    retry: false,
  });
  const facts = overviewFacts(overview, checkin);
  const error = overview.error ?? checkin.error;
  function retry() {
    // A stale check-in needs the Overview's new generation first; its key then reads again.
    if (overview.error || isStaleGeneration(checkin.error))
      void client.resetQueries({ queryKey: overviewKey, exact: true });
    else void checkin.refetch();
  }
  const state = error ? "failed" : receipt && checkin.data ? "ready" : "loading";
  return (
    <section
      className="overview mb-6 grid gap-2"
      aria-labelledby={heading}
      aria-busy={state === "loading" || undefined}
      data-overview-facts={state}
    >
      <h2 id={heading} className="text-xs font-semibold text-text-muted">
        Counts
        {receipt && (
          <span className="font-normal">
            {" "}
            for <Period {...receipt.window} />
          </span>
        )}
      </h2>
      <div className="rounded-lg border border-border bg-surface px-4 py-3">
        <OverviewFacts facts={facts} />
      </div>
      {error && <LoadError error={error} reload={retry} />}
    </section>
  );
}
