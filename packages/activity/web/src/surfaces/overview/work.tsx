import { Row } from "@legion/design/compositions";
import { lazy, Suspense } from "react";
import { type Work, workPageSchema } from "../../../../server/surfaces/overview/work/contract";
import type { Receipt } from "../../../../shared/contract";
import type { CompletionPoint } from "./completions";
import { Card, Claimed, formatCount, NoRows, ReadThrough, Timestamp } from "./layout";
import { PagedRows, readOverviewPage } from "./pages";
import { formatUtc, formatUtcDate } from "./present";

const CompletionsPlot = lazy(() => import("./completions"));

const percent = new Intl.NumberFormat("en-GB", { style: "percent", maximumFractionDigits: 1 });

type Forecast = NonNullable<Work["forecast"]>;
type Counts = NonNullable<Work["counts"]>;
type Validation = NonNullable<Forecast["validation"]>;
type WorkRow = Work["issues"]["rows"][number];

function coverageText({ coverage, covered, sample }: Validation) {
  return coverage === null
    ? "No test range has ended"
    : `${percent.format(coverage)} in range: ${formatCount(covered)} of ${formatCount(sample)} test issues with an ended range`;
}

export function forecastSummary(forecast: Forecast, counts: Counts) {
  const work = `${formatCount(counts.open)} open · ${formatCount(counts.blocked)} blocked`;
  if (forecast.status === "unavailable") return { value: "No reliable date", detail: work };
  return {
    value: `Dated ${formatCount(forecast.dated)} of ${formatCount(counts.open)} open`,
    detail: `${work} · ${coverageText(forecast.validation)}`,
  };
}

export function rangeText(range: NonNullable<WorkRow["range"]>) {
  const from = formatUtcDate(range.from);
  const to = formatUtcDate(range.to);
  return from === to ? from : `${from} – ${to}`;
}

function ForecastDetail({ forecast }: { forecast: Forecast }) {
  const { validation } = forecast;
  return (
    <div className="overview-section-note overview-muted">
      <p>
        {forecast.status === "available"
          ? `Each dated issue shows a range meant to hold ${percent.format(forecast.validation.targetCoverage)} of finishes.`
          : `No reliable date. ${forecast.reason}`}
      </p>
      {validation && (
        <details>
          <summary>{coverageText(validation)}</summary>
          <p>{validation.method}</p>
          <p>Outcome: {validation.outcome}</p>
          <p>
            The test used issues first seen open from <Timestamp at={validation.testFrom} /> to{" "}
            <Timestamp at={validation.testTo} />. Each test range used only finishes recorded before
            the first open record of its issue arrived.
          </p>
          <p>
            The test counts an issue only when its range ended before the cutoff. The range decides
            this, not the outcome.
          </p>
          <p>
            {validation.covered} of {validation.sample} counted issues finished inside their ranges.
            Both range ends count as inside. {validation.finished - validation.covered} finished
            outside their ranges and {validation.overdue} are still open. These count as outside.
          </p>
          <p>
            The method gave no range for {validation.abstained} test issues. They had too few
            earlier times, or they were done before their first open record arrived.
          </p>
          <p>
            The ranges of {validation.censored} test issues end at or after the cutoff. The test
            does not count them, finished or open.
          </p>
          <p>{validation.training} earlier finished issues gave times to the counted ranges.</p>
          <p>
            A date shows only when at least {validation.minimumSample} counted issues finished, and
            at least {percent.format(validation.minimumCoverage)} of all counted issues finished
            inside their ranges.
          </p>
        </details>
      )}
    </div>
  );
}

function WorkIssue({
  issue,
  asOf,
  coverage,
}: {
  issue: WorkRow;
  asOf: string;
  coverage: string | null;
}) {
  return (
    <li className="overview-item" data-work-issue={issue.key}>
      <Row
        title={`${issue.key}${issue.title ? ` · ${issue.title}` : ""}`}
        href={issue.href}
        mark={issue.status ? { domain: "issue", state: issue.status } : { bullet: true }}
      />
      <div className="overview-blockers overview-muted">
        {issue.status?.replaceAll("_", " ") ?? "Status unknown"}
        {issue.owner ? ` · ${issue.owner}` : ""}
        {issue.ownerEstimate && (
          <a
            className="text-link"
            href={issue.ownerEstimate.href}
            title={formatUtcDate(issue.ownerEstimate.at)}
          >
            Estimate from {issue.ownerEstimate.owner}: {issue.ownerEstimate.text}
          </a>
        )}
      </div>
      {issue.range && coverage && (
        <div className="overview-blockers overview-muted">
          Forecast (UTC): {rangeText(issue.range)}
          {Date.parse(issue.range.to) < Date.parse(asOf) && ", range ended, issue still open"}
          {` · ${coverage}`}
        </div>
      )}
      {issue.prerequisites.length > 0 && (
        <ul
          className="overview-blockers overview-muted"
          aria-label={`Prerequisites for ${issue.key}`}
        >
          {issue.prerequisites.map((blocker) => (
            <li key={blocker.key}>
              <a className="text-link" href={blocker.href} title={blocker.title ?? undefined}>
                {blocker.key}
              </a>
              {blocker.state === "unknown"
                ? " (state unknown)"
                : blocker.state === "cleared"
                  ? " (cleared)"
                  : null}
              {blocker.outsideScope && " (outside scope)"}
              {" · "}
              <a
                className="text-link"
                href={blocker.evidenceHref}
                aria-label={`Evidence for ${issue.key} waiting on ${blocker.key}`}
              >
                evidence
              </a>
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

/** The Open work and completion cards. Each figure shows what its claim allows. */
export function WorkCards({
  work,
  receipt,
  observedAt,
  reload,
}: {
  work: Work;
  receipt: Receipt;
  observedAt: string | null;
  reload: () => void;
}) {
  const { claims } = work;
  const coverage =
    work.forecast?.status === "available" ? coverageText(work.forecast.validation) : null;
  return (
    <div className="overview-stack">
      <Card
        id="open-work"
        title="Open work"
        aside={<ReadThrough figure="workThrough" claim={claims.workThrough} />}
      >
        <Claimed block quiet figure="forecast" claim={claims.forecast} value={work.forecast}>
          {(forecast) => <ForecastDetail forecast={forecast} />}
        </Claimed>
        <Claimed block figure="counts" claim={claims.counts} value={work.counts}>
          {(counts) => (
            <>
              {work.prerequisiteChain.length > 0 && (
                <div className="overview-section-note">
                  <h3 className="overview-item-title">One recorded prerequisite chain</h3>
                  <p className="overview-muted">
                    Read from the work that waits to the work it needs.
                  </p>
                  <ol className="overview-actions">
                    {work.prerequisiteChain.map(({ key, href }, i) => (
                      <li key={key}>
                        {i > 0 && <span aria-hidden="true">→ </span>}
                        <a href={href}>{key}</a>
                      </li>
                    ))}
                  </ol>
                </div>
              )}
              {counts.unknown > 0 && (
                <p className="overview-section-note overview-muted">
                  State unknown for {counts.unknown} issues.
                </p>
              )}
              <PagedRows
                queryKey={[
                  "overview-work",
                  receipt.generation,
                  receipt.scope,
                  receipt.window,
                  observedAt,
                ]}
                first={work.issues}
                claim={claims.counts}
                empty={counts.unknown ? "No issues known to be open" : "No open issues"}
                reload={reload}
                render={(issue) => (
                  <WorkIssue key={issue.key} issue={issue} asOf={work.asOf} coverage={coverage} />
                )}
                read={async (cursor, signal) => {
                  const page = await readOverviewPage(
                    "/api/overview/work/page",
                    workPageSchema,
                    receipt,
                    {
                      cursor,
                      generation: receipt.generation,
                      ...(observedAt ? { observedAt } : {}),
                    },
                    signal
                  );
                  return { page: page.issues, claim: page.claims.counts };
                }}
              />
            </>
          )}
        </Claimed>
      </Card>
      <Card title="Scope and completions">
        <Claimed block figure="series" claim={claims.series} value={work.history?.points}>
          {(points) => <CompletionsChart points={points} />}
        </Claimed>
      </Card>
    </div>
  );
}

function CompletionsChart({ points }: { points: readonly CompletionPoint[] }) {
  const latest = points.at(-1);
  if (!latest) return <NoRows label="No completion history for this selection" />;
  return (
    <>
      <p className="overview-section-note overview-muted">
        {latest.done} done · {latest.total} in scope at the end of the window.
        {latest.unknown > 0 && ` State unknown for ${latest.unknown}.`}
      </p>
      <Suspense fallback={<div className="overview-chart" aria-hidden="true" />}>
        <CompletionsPlot
          points={points}
          label={`Recorded issue states across the window, ending with ${latest.done} known done of ${latest.total}.`}
        />
      </Suspense>
      <details className="overview-muted">
        <summary>Read chart values</summary>
        <ul>
          {points.map(({ at, total, done, unknown }) => (
            <li key={at}>
              {formatUtc(at)}: {done} done of {total}
              {unknown > 0 && ` · ${unknown} unknown`}
            </li>
          ))}
        </ul>
      </details>
    </>
  );
}
