import type { ReactNode, Ref } from "react";
import {
  type EffectInput,
  type EffectResponse,
  methodRules,
  parseDestination,
} from "../../../../server/surfaces/change-effect/contract";
import { metricLabels } from "./form";

const verdicts = {
  met: { text: "Met", tone: "border-l-success text-success" },
  "not-met": { text: "Not met", tone: "border-l-danger text-danger" },
  "not-verifiable": { text: "Not verifiable", tone: "border-l-attention text-attention-text" },
} satisfies Record<EffectResponse["verdict"], { text: string; tone: string }>;
const destinationStates = {
  observed: "Observed",
  mismatch: "Evidence mismatch",
  unknown: "Unknown",
} satisfies Record<EffectResponse["destination"]["state"], string>;
const panel = "min-w-0 rounded-lg border border-border bg-surface p-4 [overflow-wrap:anywhere]";
const sectionTitle = "mb-3 text-base font-semibold";
const number = new Intl.NumberFormat("en", { maximumFractionDigits: 3 });

function Utc({ value }: { value: string | null }) {
  return value === null ? (
    "Unknown"
  ) : (
    <time dateTime={value} className="tabular-nums">
      {value}
    </time>
  );
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="text-xs font-medium text-text-muted">{label}</dt>
      <dd>{children}</dd>
    </div>
  );
}

function Delivery({ input, destination }: Pick<EffectResponse, "input" | "destination">) {
  return (
    <section className={panel}>
      <h3 className={sectionTitle}>Destination evidence</h3>
      <div className="grid gap-4 sm:grid-cols-2">
        <div>
          <h4 className="mb-2 text-sm font-semibold">Intended</h4>
          <dl className="grid gap-2">
            <Fact label="Destination">{input.destination}</Fact>
            <Fact label="Selected revision">
              <code>{input.revision}</code>
            </Fact>
            <Fact label={input.changeKind === "merge" ? "Merge time (UTC)" : "Deploy time (UTC)"}>
              <Utc value={input.changeAt} />
            </Fact>
            {input.number !== undefined && (
              <Fact label="Selected pull request">#{input.number}</Fact>
            )}
            {parseDestination(input.destination).kind === "branch" && (
              <Fact label="Destination workflow">
                {input.destinationWorkflow ?? input.workflow ?? "Unknown"}
              </Fact>
            )}
          </dl>
        </div>
        <div>
          <h4 className="mb-2 text-sm font-semibold">
            Observation: {destinationStates[destination.state]}
          </h4>
          <p className="mb-2 text-text-muted">{destination.detail}</p>
          <dl className="grid gap-2">
            <Fact label="Observed revision">
              {destination.revision === null ? "Unknown" : <code>{destination.revision}</code>}
            </Fact>
            <Fact label="Observed at (UTC)">
              <Utc value={destination.at} />
            </Fact>
          </dl>
          {destination.href && (
            <a className="text-link mt-2 inline-block" href={destination.href}>
              Open destination evidence
            </a>
          )}
        </div>
      </div>
    </section>
  );
}

function Window({ label, window }: { label: string; window: EffectInput["baseline"] }) {
  return (
    <div>
      <h4 className="mb-1 text-sm font-semibold">{label}</h4>
      <dl className="grid gap-2">
        <Fact label="Start (inclusive)">
          <Utc value={window.from} />
        </Fact>
        <Fact label="End (exclusive)">
          <Utc value={window.to} />
        </Fact>
      </dl>
    </div>
  );
}

function Windows({ input }: { input: EffectInput }) {
  return (
    <section className={panel}>
      <h3 className={sectionTitle}>Windows and cutoff (UTC)</h3>
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-1 xl:grid-cols-2">
        <Window label="Baseline" window={input.baseline} />
        <Window label="Comparison" window={input.comparison} />
      </div>
      <dl className="mt-3 border-t border-border pt-3">
        <Fact label="Evidence cutoff">
          <Utc value={input.cutoff} />
        </Fact>
      </dl>
    </section>
  );
}

const durations = [
  ["median", "Median"],
  ["p90", "90th percentile"],
  ["min", "Minimum"],
  ["p25", "25th percentile"],
  ["p75", "75th percentile"],
  ["max", "Maximum"],
] as const;

function Distributions({
  input,
  baseline,
  comparison,
  containment,
}: Pick<EffectResponse, "input" | "baseline" | "comparison" | "containment">) {
  const missing = ({ total, measured, failed }: typeof baseline) =>
    total === null ? null : total - measured - (failed ?? 0);
  // A window that was not read, or whose population is unknown and that measured nothing, has no
  // count to show: zero would read as a count.
  const measured = ({ total, measured }: typeof baseline) =>
    total === null && measured === 0 ? null : measured;
  const rows = [
    ...durations.map(([key, label]) => {
      const before = baseline[key];
      const after = comparison[key];
      return [
        label,
        before === null ? null : before / 1000,
        after === null ? null : after / 1000,
      ] as const;
    }),
    ["Total", baseline.total, comparison.total] as const,
    ["Measured", measured(baseline), measured(comparison)] as const,
    ...(baseline.failed === null && comparison.failed === null
      ? []
      : [["Failed", baseline.failed, comparison.failed] as const]),
    ["Missing", missing(baseline), missing(comparison)] as const,
  ];
  return (
    <section className={panel}>
      <h3 className="mb-1 text-base font-semibold">{metricLabels[input.metric]}</h3>
      <p className="mb-2 text-sm text-text-muted">
        Durations are in seconds. The 90th percentile is the time at or below which 90% of measured
        results fall.
      </p>
      {input.metric === "workflow-duration" && (
        <>
          <dl className="mb-2 grid grid-cols-1 gap-x-4 gap-y-2 sm:grid-cols-[2fr_1fr_1fr]">
            <Fact label="Measured workflow">{input.workflow ?? "Unknown"}</Fact>
            <Fact label="Trigger event">{input.workflowEvent ?? "Unknown"}</Fact>
            <Fact label="Workflow head branch">{input.workflowBranch ?? "All branches"}</Fact>
          </dl>
          <p className="mb-3 text-sm text-text-muted">
            Windows group attempts by start time. Only successful attempts are measured, from start
            to recorded completion. Each run attempt counts once, so a re-run is its own attempt.
            Failed attempts are counted apart. Pending, cancelled and skipped attempts count as
            missing. In the comparison, an attempt counts when the server's mirror of the repository
            shows that its revision contains the change, or when it is a pull request run whose base
            is known to have held the change for the five minutes before the run. Each push GitHub
            recorded to the branch, and the merge on the branch the change merged into, starts a
            state; a state is known only when the next recorded push moves the branch on from it, or
            the mirror's tip still shows it, and every other time is unknown. GitHub tests a pull
            request merged with its base; one that ever had another base, or a delivery with no
            base, does not count that way. The baseline leaves out the change's own pull request and
            any attempt whose revision already contains the change.
          </p>
        </>
      )}
      <table className="w-full table-fixed text-left tabular-nums">
        <caption className="sr-only">Duration statistics in seconds and sample counts</caption>
        <thead>
          <tr className="border-b border-border text-xs font-semibold text-text-muted">
            <th scope="col" className="w-2/5 py-2">
              Statistic
            </th>
            <th scope="col" className="py-2 pl-1 text-right">
              Baseline
            </th>
            <th scope="col" className="py-2 pl-1 text-right">
              Comparison
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map(([label, before, after], index) => (
            <tr
              key={label}
              className={`border-b border-border last:border-0 ${index < 2 ? "font-semibold" : ""}`}
            >
              <th scope="row" className="py-1.5 font-medium">
                {label}
              </th>
              <td className="py-1.5 pl-1 text-right">
                {before === null ? "Unknown" : number.format(before)}
              </td>
              <td className="py-1.5 pl-1 text-right">
                {after === null ? "Unknown" : number.format(after)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {containment && (
        <p className="mt-3 text-sm text-text-muted">
          The comparison measures only attempts that tested the change: {containment.contains} did,{" "}
          {containment.lacks} tested a revision without it, and {containment.unknown} could not be
          placed.
        </p>
      )}
    </section>
  );
}

function CriteriaSource({
  criteria,
  record,
}: {
  criteria: EffectInput["criteria"];
  record: EffectResponse["criteriaRecord"];
}) {
  if (criteria.source === null) return <>Set by the reader.</>;
  const link = (
    <a className="text-link [overflow-wrap:anywhere]" href={criteria.source}>
      {criteria.source}
    </a>
  );
  return record.verified ? (
    <>
      From the change record, {link}. {record.detail}
    </>
  ) : (
    <>Set by the reader, citing {link}.</>
  );
}

function Criteria({
  value,
  metric,
  record,
}: {
  value: EffectInput["criteria"];
  metric: EffectInput["metric"];
  record: EffectResponse["criteriaRecord"];
}) {
  const median = [
    value.medianPercent === null ? null : `${value.medianPercent}% of the baseline median`,
    value.medianMinutes === null ? null : `${value.medianMinutes} minutes`,
  ].filter((limit) => limit !== null);
  return (
    <section className={panel}>
      <h3 className="mb-1 text-base font-semibold">Criteria</h3>
      <p className="mb-3 text-sm text-text-muted">
        <CriteriaSource criteria={value} record={record} />
      </p>
      <ul className="list-disc space-y-1 pl-5">
        {median.length > 0 && <li>Median at most {median.join(" or ")}.</li>}
        {value.p90Percent === 100 ? (
          <li>The 90th percentile must not rise.</li>
        ) : (
          value.p90Percent != null && (
            <li>90th percentile at most {value.p90Percent}% of the baseline 90th percentile.</li>
          )
        )}
        {value.p90Minutes != null && <li>90th percentile at most {value.p90Minutes} minutes.</li>}
        <li>At least {value.minSamples} measured results in each window.</li>
        <li>At most {value.maxMissingPercent}% of results missing in each window.</li>
      </ul>
      {metric === "workflow-duration" && (
        <>
          <h4 className="mt-3 mb-1 text-sm font-semibold">Rules of the method</h4>
          <ul className="list-disc space-y-1 pl-5 text-sm">
            <li>
              At least {methodRules.minMeasured} measured successful results in each window, at any
              criteria.
            </li>
            <li>At most {methodRules.maxFailedPercent}% of attempts failed in each window.</li>
            <li>
              No gap over {methodRules.maxCaptureGapHours} hours between the workflow's captured
              runs, inside each window or at its edges.
            </li>
            <li>
              At most {methodRules.maxWithoutChangePercent}% of comparison attempts not known to
              contain the change.
            </li>
          </ul>
        </>
      )}
    </section>
  );
}

function Changes({ rows }: { rows: EffectResponse["changes"] }) {
  return (
    <section className={panel}>
      <h3 className={sectionTitle}>Pull request evidence</h3>
      {rows.length === 0 ? (
        <p className="text-text-muted">No pull request records in this comparison.</p>
      ) : (
        <ul className="divide-y divide-border">
          {rows.map((row) => (
            <li key={row.number} className="grid gap-1 py-2 first:pt-0 last:pb-0">
              <a className="text-link w-fit" href={row.href}>
                Pull request #{row.number}
              </a>
              {row.state === "open" ? (
                <p>Open at the cutoff.</p>
              ) : row.state === "merged" ? (
                <>
                  <div>
                    Merge time (UTC): <Utc value={row.at} />
                  </div>
                  <div>
                    Merge revision:{" "}
                    {row.revision === null ? "Unknown" : <code>{row.revision}</code>}
                  </div>
                </>
              ) : (
                <p>No merge verified at the cutoff.</p>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function Coverage({ rows }: { rows: EffectResponse["coverage"] }) {
  return (
    <section className={panel}>
      <h3 className={sectionTitle}>Source coverage</h3>
      {rows.length === 0 ? (
        <p className="text-text-muted">The sources did not report coverage.</p>
      ) : (
        <ul className="divide-y divide-border">
          {rows.map((row) => (
            <li key={row.source} className="grid gap-1 py-2 first:pt-0 last:pb-0">
              <h4 className="font-medium">
                {row.source} · {row.state === "observed" ? "Observed" : "Unknown"}
              </h4>
              <p>
                Data through (UTC): <Utc value={row.through} />
              </p>
              <p className="text-text-muted">{row.detail}</p>
              {row.href && (
                <a className="text-link w-fit" href={row.href}>
                  Open {row.source} evidence
                </a>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

export function EffectResult({
  result,
  heading,
}: {
  result: EffectResponse;
  heading: Ref<HTMLHeadingElement>;
}) {
  const { input, verdict, reasons } = result;
  const { text, tone } = verdicts[verdict];
  return (
    <section className="grid min-w-0 gap-3" aria-label="Comparison result">
      <div
        className={`min-w-0 rounded-lg border border-border border-l-4 bg-surface p-4 [overflow-wrap:anywhere] ${tone}`}
      >
        <h2 ref={heading} tabIndex={-1} className="text-xl font-semibold">
          {text}
        </h2>
        <p className="mt-1 font-medium text-text">{reasons[0]}</p>
        {reasons.length > 1 && (
          <ul className="mt-2 list-disc space-y-1 pl-5 text-text-muted">
            {reasons.slice(1).map((reason) => (
              <li key={reason}>{reason}</li>
            ))}
          </ul>
        )}
        <p className="mt-3 text-sm text-text-muted">
          Criteria: <CriteriaSource criteria={input.criteria} record={result.criteriaRecord} />
        </p>
        <p className="mt-1 text-sm text-text-muted">
          Repository: <strong className="font-medium text-text">{input.repository}</strong>.
          {
            " Even when the comparison meets the criteria, it does not prove the change caused the result."
          }
        </p>
      </div>
      <div className="grid gap-3 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <Delivery input={input} destination={result.destination} />
        <Windows input={input} />
        <Distributions
          input={input}
          baseline={result.baseline}
          comparison={result.comparison}
          containment={result.containment}
        />
        <Criteria value={input.criteria} metric={input.metric} record={result.criteriaRecord} />
        <Changes rows={result.changes} />
        <Coverage rows={result.coverage} />
      </div>
    </section>
  );
}
