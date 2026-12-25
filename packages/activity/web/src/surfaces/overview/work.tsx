import { Row } from "@legion/design/compositions";
import { lazy, Suspense } from "react";
import { type Work, workPageSchema } from "../../../../server/surfaces/overview/work/contract";
import type { Receipt } from "../../../../shared/contract";
import type { CompletionPoint } from "./completions";
import { Card, Claimed, formatCount, Kpi, NoRows, ReadThrough, Timestamp } from "./layout";
import { PagedRows, readOverviewPage } from "./pages";
import { formatUtcDate } from "./present";

const CompletionsPlot = lazy(() => import("./completions"));

const percent = new Intl.NumberFormat("en-GB", { style: "percent", maximumFractionDigits: 1 });

type Forecast = NonNullable<Work["forecast"]>;
type Validation = NonNullable<Forecast["validation"]>;
type WorkRow = Work["issues"]["rows"][number];

function coverageText({ coverage, covered, sample }: Validation) {
  const share = coverage === null ? "" : `${percent.format(coverage)}: `;
  return `${share}${formatCount(covered)} of ${formatCount(sample)} past test issues finished inside the predicted range`;
}

export function rangeText(range: NonNullable<WorkRow["range"]>) {
  const from = formatUtcDate(range.from);
  const to = formatUtcDate(range.to);
  return from === to ? from : `${from} – ${to}`;
}

/** The third figure: the open issues with recorded activity, and how many of them are blocked. */
export function OpenWorkFigure({ work }: { work: Work }) {
  return (
    <Kpi
      label="Open work"
      href="#open-work"
      value={
        <Claimed figure="counts" claim={work.claims.counts} value={work.counts}>
          {({ open, blocked }) =>
            `${formatCount(open)} open issues with recorded activity, ${formatCount(blocked)} blocked`
          }
        </Claimed>
      }
      detail={
        <Claimed quiet figure="counts" claim={work.claims.counts} value={work.counts}>
          {() => (
            <>
              at <Timestamp at={work.asOf} />
            </>
          )}
        </Claimed>
      }
    />
  );
}

function ForecastDetail({ forecast }: { forecast: Forecast }) {
  const { validation } = forecast;
  return (
    <div className="overview-section-note overview-muted">
      <p data-forecast-line>
        {forecast.status === "available"
          ? `Each dated issue shows a range meant to hold ${percent.format(forecast.validation.targetCoverage)} of finishes.`
          : forecast.reason}
      </p>
      {validation && (
        <details>
          <summary>
            {forecast.status === "available" ? coverageText(validation) : "How the test works"}
          </summary>
          <p>{validation.method}</p>
          <p>Outcome: {validation.outcome}</p>
          <p>
            The test used issues first seen open from <Timestamp at={validation.testFrom} /> to{" "}
            <Timestamp at={validation.testTo} />. Each test range used only finishes recorded before
            the first open record of its issue arrived.
          </p>
          <p>
            The test counts an issue only when its predicted range is over before the cutoff. The
            range decides this, not the outcome.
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

/** Whether a person is the reader, so the page leaves the name out. */
const isReader = (person: string, reader: string | null) =>
  reader !== null && person.toLowerCase() === reader.toLowerCase();

function WorkIssue({
  issue,
  asOf,
  coverage,
  reader,
}: {
  issue: WorkRow;
  asOf: string;
  coverage: string | null;
  reader: string | null;
}) {
  const owner = issue.owner && !isReader(issue.owner, reader) ? issue.owner : null;
  const estimate = issue.ownerEstimate;
  return (
    <li className="overview-item" data-work-issue={issue.key}>
      <Row
        title={`${issue.key}${issue.title ? ` · ${issue.title}` : ""}`}
        href={issue.href}
        mark={issue.status ? { domain: "issue", state: issue.status } : { bullet: true }}
      />
      <div className="overview-blockers overview-muted">
        {[issue.status?.replaceAll("_", " "), owner].filter(Boolean).join(" · ")}
        {estimate && (
          <a className="text-link" href={estimate.href} title={formatUtcDate(estimate.at)}>
            {isReader(estimate.owner, reader) ? "Your estimate" : `Estimate from ${estimate.owner}`}
            : {estimate.text}
          </a>
        )}
      </div>
      {issue.range && coverage && (
        <div className="overview-blockers overview-muted">
          Forecast (UTC): {rangeText(issue.range)}
          {Date.parse(issue.range.to) < Date.parse(asOf) &&
            ", past its predicted range and still open"}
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
              {" · since "}
              <a
                className="text-link"
                href={blocker.evidenceHref}
                aria-label={`The record of ${issue.key} waiting on ${blocker.key}`}
              >
                <Timestamp at={blocker.recordedAt} />
              </a>
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

/** The one sentence above the open issues that says for how many shown rows no status is recorded. */
function NoStatus({ rows }: { rows: readonly WorkRow[] }) {
  const missing = rows.filter(({ status }) => status === null).length;
  if (missing === 0) return null;
  return (
    <p className="overview-muted" data-no-status={missing}>
      No status is recorded for {formatCount(missing)} of the {formatCount(rows.length)} issues
      shown.
    </p>
  );
}

/**
 * The Open work and completion cards. Each figure shows what its claim allows. The list shows
 * the blocked and in-progress issues, and the rest behind "Show all".
 */
export function WorkCards({
  work,
  receipt,
  reader,
  observedAt,
  reload,
}: {
  work: Work;
  receipt: Receipt;
  /** The page's reader; an issue names its assignee only when it is someone else. */
  reader: string | null;
  observedAt: string | null;
  reload: () => void;
}) {
  const { claims } = work;
  const coverage =
    work.forecast?.status === "available" ? coverageText(work.forecast.validation) : null;
  const leading = work.issues.rows.filter(({ group }) => group !== "rest").length;
  return (
    <div className="overview-stack">
      <Card
        id="open-work"
        title="Open work"
        aside={<ReadThrough figure="workThrough" claim={claims.workThrough} />}
      >
        <Claimed block figure="forecast" claim={claims.forecast} value={work.forecast}>
          {(forecast) => <ForecastDetail forecast={forecast} />}
        </Claimed>
        <Claimed block figure="counts" claim={claims.counts} value={work.counts}>
          {(counts) => (
            <>
              <p className="overview-section-note overview-muted" data-open-work-count>
                Open issues with a Dispatch change or an agent session in the store. Issues with
                neither are not counted.
              </p>
              {work.prerequisiteChain.length > 0 && (
                <div className="overview-section-note">
                  <h3 className="overview-item-title">One recorded prerequisite chain</h3>
                  <p className="overview-muted">Each issue in the chain waits on the next one.</p>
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
                <p
                  className="overview-section-note overview-muted"
                  data-unknown-states={counts.unknown}
                >
                  State unknown for {formatCount(counts.unknown)} issues. The list leaves out those
                  with no Dispatch record by <Timestamp at={work.asOf} />.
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
                note={(shown) => <NoStatus rows={shown} />}
                empty={counts.unknown ? "No issues known to be open" : "No open issues"}
                more={
                  work.issues.total === null
                    ? "Show all"
                    : `Show all ${formatCount(work.issues.total - leading)}`
                }
                folded={({ group }) => group === "rest"}
                all
                reload={reload}
                render={(issue) => (
                  <WorkIssue
                    key={issue.key}
                    issue={issue}
                    asOf={work.asOf}
                    coverage={coverage}
                    reader={reader}
                  />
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
        {formatCount(latest.done)} done of {formatCount(latest.total)} in scope at{" "}
        <Timestamp at={latest.at} />.
        {latest.unknown > 0 && ` State unknown for ${formatCount(latest.unknown)}.`}
      </p>
      <Suspense fallback={<div className="overview-chart" aria-hidden="true" />}>
        <CompletionsPlot
          points={points}
          label={`Recorded issue states across the window, ending with ${latest.done} known done of ${latest.total}.`}
        />
      </Suspense>
      <details className="overview-muted">
        <summary>Read chart values</summary>
        <ul data-chart-values>
          {points.map(({ at, total, done, unknown }) => (
            <li key={at}>
              <Timestamp at={at} />: {done} done of {total}
              {unknown > 0 && ` · ${unknown} unknown`}
            </li>
          ))}
        </ul>
      </details>
    </>
  );
}
