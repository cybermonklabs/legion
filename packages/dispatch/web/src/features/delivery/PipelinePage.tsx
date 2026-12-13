// The prototype's web/src/pages/Pipeline.tsx, ported as it is: the header line, six cards, the
// slowest-jobs table and the failed-in-24-hours table, each with the prototype's data-* attributes.
// Every number, every target and every day comes from GET /api/v1/delivery/pipeline; nothing is
// computed here but the two lead-time cards' met/missed, which the prototype judges on the page as
// this does, against the targets the response carries. Differences, each from LEGION-567's slice 3
// plan or for the same reason as the measures panel's: Dispatch's sidebar replaces the
// prototype's row of page links; the cards take the prototype's column counts at the prototype's
// content widths (one column, two from 46rem, six from 78rem: its `md:grid-cols-2
// xl:grid-cols-6` less its `px-4` page padding) measured on the page's own width rather than the
// viewport, since beside Dispatch's sidebar the viewport rule put six cards in too little room for
// their figures; a pipeline whose settings name no staging end-to-end gate (or no staging deploy)
// omits that card; the prototype's note counting runs whose jobs are not fetched yet is gone, so a
// run whose jobs are not stored (intake and reconcile write a run and its jobs separately, and a
// run whose jobs listing GitHub refuses is marked jobs-unfetchable and never gets any) counts in
// the PR CI card and adds nothing to the two job tables, unremarked; the failing-jobs note names
// the roll-up job by its role, since the job's name is a setting; and the colours are the theme's
// tokens.
//
// `?at=` is the test and screenshot hook: the page forwards it to the route, which then names the
// seven days ending on at's day and looks back 24 hours from it, so a fixture dated in the past
// renders as "today", and a failure's age is measured from it. The page never writes it.
import { ageText } from "@legion/contracts/elapsed-text";
import { Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "@legion/design/components/TableShell";
import { textMutedOnCanvas, textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  borderDefault,
  dangerText,
  linkText,
  surfaceBg,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";
import { isDeliveryNotConfigured } from "../../api/client";
import { deliveryPipelineQuery } from "../../api/queries";
import type {
  DeliveryLeadTimeCell,
  DeliveryLeadTimeDay,
  DeliveryPipelineResponse,
  DeliveryTiming,
  DeliveryTimingDay,
} from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { useAddressParams } from "../../lib/page-address";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { formatDue, formatMinutes, formatRate } from "./lib/format";
import { SourceFreshness } from "./SourceFreshness";
import { Sparkbars } from "./Sparkbars";
import { SpreadBars } from "./SpreadBars";
import { TargetBadge } from "./TargetBadge";

const CARD = `flex min-w-0 flex-col gap-2 rounded-card border px-3 py-2 ${surfaceBg} ${borderDefault}`;

/** `/pipeline`: how long PR checks, the staging end-to-end gate and the two deploys take, and how
 *  often each ends in success, over the last seven UTC days. */
export function PipelinePage(): ReactNode {
  useDocumentTitle("Pipeline · Dispatch");
  const params = useAddressParams();
  const at = params.get("at");
  const query = useQuery(
    deliveryPipelineQuery(at === null ? { kind: "pipeline" } : { kind: "pipeline", at })
  );
  // The page's "now": a pinned at, else the clock, so a failure's age is from the moment the
  // failing-jobs table looked back from.
  const nowMs = at === null ? Date.now() : Date.parse(at);
  // When the answer on screen was read, kept across a refetch, as the Delivery page keeps it.
  const answeredAtRef = useRef(0);
  if (query.dataUpdatedAt > 0) answeredAtRef.current = query.dataUpdatedAt;

  return (
    <section className="flex flex-col gap-3">
      <header className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
        <h1 className={`type-title font-bold ${textPrimaryOnCanvas}`}>Pipeline</h1>
        {query.data === undefined ? null : (
          <div className={`type-meta ${textMutedOnCanvas}`}>
            Generated {new Date(answeredAtRef.current).toLocaleString()}
          </div>
        )}
      </header>
      {query.isPending ? <p className={textMutedOnCanvas}>Loading pipeline…</p> : null}
      {isDeliveryNotConfigured(query.error) ? (
        <p className={`type-body ${textSecondaryOnCanvas}`}>
          The Pipeline page reads the delivery timeline's deploy repository and workflows.{" "}
          <Link className={`underline ${linkText}`} to="/delivery">
            Set up the delivery timeline
          </Link>
        </p>
      ) : query.isError ? (
        <QueryError
          message="Couldn't load the pipeline."
          onRetry={() => void query.refetch()}
          retrying={query.isFetching}
        />
      ) : null}
      {query.data === undefined ? null : (
        <PipelineView nowMs={nowMs} pipeline={query.data} readAtMs={answeredAtRef.current} />
      )}
    </section>
  );
}

/** The page's body for one answer of the route; `readAtMs` is when that answer was read, and
 *  `nowMs` the moment a failure's age is measured from. */
export function PipelineView({
  pipeline,
  readAtMs,
  nowMs,
}: {
  pipeline: DeliveryPipelineResponse;
  readAtMs: number;
  nowMs: number;
}): ReactNode {
  const days = pipeline.days ?? [];
  const first = days[0];
  const last = days[days.length - 1];
  if (first === undefined || last === undefined) throw new Error("the pipeline has no days");
  const { pr_checks: checks } = pipeline;

  return (
    <>
      <SourceFreshness freshness={pipeline.freshness} readAtMs={readAtMs} />
      <p className={`type-meta ${textMutedOnCanvas}`}>
        Last 7 days, {formatDue(first)} to {formatDue(last)} (UTC), by the day each run started;
        today is partial and drawn faded. Not filtered by the timeline&apos;s window or facets.
        Times are wall clock. Success is success over success plus failure; cancelled runs and jobs
        are counted beside it, not in it.
      </p>

      <div className="@container">
        <div
          className="grid grid-cols-1 gap-3 @min-[46rem]:grid-cols-2 @min-[78rem]:grid-cols-6"
          data-section="stage-cards"
        >
          <TimingCard
            detail="PR Checks on a pull request, from run start to its last job"
            metric="pr_ci"
            timing={checks.run}
            title="PR CI"
          />
          {pipeline.staging_e2e === null ? null : (
            <TimingCard
              detail={pipeline.staging_e2e.job}
              metric="staging_e2e"
              timing={pipeline.staging_e2e}
              title="Staging end-to-end gate"
            />
          )}
          {pipeline.staging_apply === null ? null : (
            <TimingCard
              detail={pipeline.staging_apply.job}
              metric="staging_apply"
              timing={pipeline.staging_apply}
              title="Deploy to staging"
            />
          )}
          <TimingCard
            detail={pipeline.production_apply.job}
            metric="production_apply"
            timing={pipeline.production_apply}
            title="Deploy to production"
          />
          <LeadTimeCard
            detail="DORA lead time, PRs by the day they merged"
            judged="longest"
            metric="merge_to_production"
            target={pipeline.targets.merge_to_production_minutes}
            timing={pipeline.merge_to_production}
            title="Merge to production"
          />
          <LeadTimeCard
            detail="Opened to merged, every merged PR, by the day it merged"
            judged="median"
            metric="opened_to_merge"
            target={pipeline.targets.opened_to_merge_median_minutes}
            timing={pipeline.opened_to_merge}
            title="PR open to merge"
          />
        </div>
      </div>

      <section aria-label="PR CI slowest jobs" className="mt-1" data-section="slowest-jobs">
        <h2 className={`type-body font-semibold ${textPrimaryOnCanvas}`}>PR CI: slowest jobs</h2>
        <p className={`type-meta ${textMutedOnCanvas}`}>
          Ranked by their 7-day median; a job needs 50 timed results in the 7 days to be ranked.
        </p>
        {(checks.slowest_jobs ?? []).length === 0 ? (
          <p className={`mt-1 type-meta ${textMutedOnCanvas}`}>No job has 50 timed results yet.</p>
        ) : (
          <TableShell className="mt-1 max-w-6xl" label="PR CI: slowest jobs" size="compact">
            <TableHead>
              <TableHeadCell>Job</TableHeadCell>
              <TableHeadCell align="right">Today median</TableHeadCell>
              <TableHeadCell align="right">Today p90</TableHeadCell>
              <TableHeadCell align="right">Today</TableHeadCell>
              <TableHeadCell align="right">7-day median</TableHeadCell>
              <TableHeadCell align="right">7-day p90</TableHeadCell>
              <TableHeadCell align="right">7 days</TableHeadCell>
              <TableHeadCell align="right">Success</TableHeadCell>
              <TableHeadCell style={{ width: "10rem" }}>Trend</TableHeadCell>
            </TableHead>
            <TableBody>
              {(checks.slowest_jobs ?? []).map((job) => {
                const today = lastDay(job);
                return (
                  <TableRow data-job={job.name} key={job.name}>
                    <TableCell>{job.name}</TableCell>
                    <TableCell align="right" weight="semibold">
                      {formatMinutes(today.median_minutes)}
                    </TableCell>
                    <TableCell align="right">{formatMinutes(today.p90_minutes)}</TableCell>
                    <TableCell align="right" tone="muted">
                      {today.n}
                    </TableCell>
                    <TableCell align="right" weight="semibold">
                      {formatMinutes(job.total.median_minutes)}
                    </TableCell>
                    <TableCell align="right">{formatMinutes(job.total.p90_minutes)}</TableCell>
                    <TableCell align="right" tone="muted">
                      {job.total.n}
                    </TableCell>
                    <TableCell align="right">{formatRate(job.total.success_rate)}</TableCell>
                    <TableCell>
                      <SpreadBars days={job.days ?? []} format={formatMinutes} noun="results" />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </TableShell>
        )}
      </section>

      <section aria-label="PR CI failing jobs" className="mt-1" data-section="failing-jobs">
        <h2 className={`type-body font-semibold ${textPrimaryOnCanvas}`}>
          PR CI: jobs that failed in the last 24 hours
        </h2>
        <p className={`type-meta ${textMutedOnCanvas}`}>
          Every failed job but the roll-up job the settings name, most failures first; a failure is
          often the pull request&apos;s own change.
        </p>
        {(checks.failing_jobs ?? []).length === 0 ? (
          <p className={`mt-1 type-meta ${textMutedOnCanvas}`}>
            No job failed in the last 24 hours.
          </p>
        ) : (
          <TableShell
            className="mt-1 max-w-4xl"
            // Each row links its last failure's run.
            holdsControls
            label="PR CI: jobs that failed in the last 24 hours"
            size="compact"
          >
            <TableHead>
              <TableHeadCell>Job</TableHeadCell>
              <TableHeadCell align="right">Failures</TableHeadCell>
              <TableHeadCell align="right">Of runs</TableHeadCell>
              <TableHeadCell align="right">Failure share</TableHeadCell>
              <TableHeadCell>Last failure</TableHeadCell>
            </TableHead>
            <TableBody>
              {(checks.failing_jobs ?? []).map((job) => (
                <TableRow data-failing-job={job.name} key={job.name}>
                  <TableCell>{job.name}</TableCell>
                  <TableCell align="right" tone="danger" weight="semibold">
                    {job.failures}
                  </TableCell>
                  <TableCell align="right" tone="muted">
                    {job.results}
                  </TableCell>
                  <TableCell align="right">{formatRate(job.failures / job.results)}</TableCell>
                  <TableCell>
                    <a
                      className={`hover:underline ${linkText}`}
                      href={job.last_run_url}
                      rel="noreferrer"
                      target="_blank"
                    >
                      {ageText(nowMs - Date.parse(job.last_failed_at), "seconds")}
                    </a>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </TableShell>
        )}
      </section>
    </>
  );
}

/** Today: the last shown day. */
function lastDay<T>(timing: { readonly days: readonly T[] | null }): T {
  const days = timing.days ?? [];
  const today = days[days.length - 1];
  if (today === undefined) throw new Error("a pipeline timing has no days");
  return today;
}

function Figure(props: {
  label: string;
  median: number | null;
  p90: number | null;
  n: number;
  noun: string;
}): ReactNode {
  return (
    <div className="min-w-0">
      <div className={`type-meta ${textMutedOnSurface}`}>{props.label}</div>
      <div className="flex items-baseline gap-1">
        <span className={`type-title font-semibold ${textPrimaryOnSurface}`}>
          {formatMinutes(props.median)}
        </span>
        <span className={`type-meta ${textMutedOnSurface}`}>median</span>
      </div>
      <div className={`type-meta ${textSecondaryOnSurface}`}>
        p90 {formatMinutes(props.p90)} · {props.n}{" "}
        {props.n === 1 ? props.noun.replace(/s$/, "") : props.noun}
      </div>
    </div>
  );
}

function CardTitle({ title, detail }: { title: string; detail: string }): ReactNode {
  const tooltips = useTooltips();
  return (
    <div className="min-w-0">
      <div className={`type-body font-semibold ${textPrimaryOnSurface}`}>{title}</div>
      <Tooltip content={detail}>
        {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the card detail has no existing focus owner or disabled control. */}
        <div
          className={`truncate type-meta ${textMutedOnSurface}`}
          tabIndex={tooltips && detail.trim() !== "" ? 0 : undefined}
        >
          {detail}
        </div>
      </Tooltip>
    </div>
  );
}

function TimingCard(props: {
  metric: string;
  title: string;
  detail: string;
  timing: DeliveryTiming;
}): ReactNode {
  const { timing } = props;
  const today: DeliveryTimingDay = lastDay(timing);
  return (
    <div className={CARD} data-metric={props.metric}>
      <CardTitle detail={props.detail} title={props.title} />
      <div className="grid grid-cols-2 gap-2">
        <Figure
          label="Today"
          median={today.median_minutes}
          n={today.n}
          noun="runs"
          p90={today.p90_minutes}
        />
        <Figure
          label="Last 7 days"
          median={timing.total.median_minutes}
          n={timing.total.n}
          noun="runs"
          p90={timing.total.p90_minutes}
        />
      </div>
      <SpreadBars days={timing.days ?? []} format={formatMinutes} noun="runs" />
      <div className={`type-meta ${textSecondaryOnSurface}`} data-health>
        Success today <span className="font-semibold">{formatRate(today.success_rate)}</span>
        <span className={textMutedOnSurface}>
          {" "}
          ({today.success} of {today.success + today.failure})
        </span>
        , 7 days <span className="font-semibold">{formatRate(timing.total.success_rate)}</span>
        <span className={textMutedOnSurface}>
          {" "}
          ({timing.total.success} of {timing.total.success + timing.total.failure})
        </span>
      </div>
      <Sparkbars
        format={(v) => `${formatRate(v)} success`}
        max={1}
        points={(timing.days ?? []).map((d) => ({
          label: d.day,
          partial: d.partial,
          value: d.success_rate,
        }))}
      />
      <div className={`type-meta ${textMutedOnSurface}`}>
        {timing.total.cancelled} cancelled in 7 days, not counted
      </div>
    </div>
  );
}

/** One of the two lead-time cards: merge to production is judged on the seven days' longest
 *  change, PR open to merge on their median, each strictly under the response's target (the
 *  prototype's Pipeline.tsx MergeCard and OpenedToMergeCard). */
function LeadTimeCard(props: {
  metric: string;
  title: string;
  detail: string;
  timing: {
    readonly days: readonly DeliveryLeadTimeDay[] | null;
    readonly total: DeliveryLeadTimeCell;
  };
  target: number;
  judged: "longest" | "median";
}): ReactNode {
  const { timing, target, judged } = props;
  const today = lastDay(timing);
  const total = timing.total;
  const judgedValue = judged === "longest" ? total.max_minutes : total.median_minutes;
  const met = judgedValue === null ? null : judgedValue < target;
  return (
    <div className={CARD} data-metric={props.metric}>
      <div className="flex items-start justify-between gap-2">
        <CardTitle detail={props.detail} title={props.title} />
        <TargetBadge met={met} metLabel="target met" missedLabel="target missed" />
      </div>
      <div className="grid grid-cols-2 gap-2">
        <Figure
          label="Today"
          median={today.median_minutes}
          n={today.n}
          noun="PRs"
          p90={today.p90_minutes}
        />
        <Figure
          label="Last 7 days"
          median={total.median_minutes}
          n={total.n}
          noun="PRs"
          p90={total.p90_minutes}
        />
      </div>
      <SpreadBars days={timing.days ?? []} format={formatMinutes} noun="PRs" target={target} />
      <div className={`type-meta ${textSecondaryOnSurface}`}>
        {judged === "longest" ? "Longest" : "Median"} today{" "}
        <span className="font-semibold">
          {formatMinutes(judged === "longest" ? today.max_minutes : today.median_minutes)}
        </span>
        , 7 days{" "}
        <span className={`font-semibold ${met === false ? dangerText : ""}`}>
          {formatMinutes(judgedValue)}
        </span>
      </div>
      <div className={`type-meta ${textMutedOnSurface}`}>
        {judged === "longest"
          ? `target under ${target}m for every change (the dashed line)`
          : `target median under ${target}m (the dashed line)`}
      </div>
    </div>
  );
}
