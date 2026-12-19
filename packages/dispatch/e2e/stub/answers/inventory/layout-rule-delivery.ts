/** The Delivery and Pipeline pages' live snapshots over the stress state, built from the facts
 *  `e2e/delivery-fixture.ts` holds and `e2e/delivery-seed.ts` writes: the timeline's issue, pull
 *  requests and deploy runs, and the Pipeline page's runs and pull requests (the stress state
 *  seeds both, `e2e/review-seed.ts`). What the server derives from those facts is derived here by
 *  the rules its code states, cited at each:
 *  - which deploy shipped a pull request: the first run on main whose production job succeeded,
 *    of the runs whose head commit is not before the merge (the fake GitHub App answers no
 *    containment, so the commit times decide);
 *  - whether a pull request is lead-timed (`lead_timed`, `delivery/deploy_attribution.go`,
 *    `PullRequestDeploy.LeadTimed`): it has a deploy, and it merged at or after the first deploy
 *    the database records of its repository, of any source;
 *  - the timeline's measures (`delivery/measures/measures.go#Compute`, `KPIStatus`);
 *  - the Pipeline's cards (`delivery/measures/pipeline.go`: `PRChecks`, `FailingJobs`,
 *    `DeployJobs`, `LeadTimes`), its quantiles linear between the nearest ranks
 *    (`samples.go#Quantile`), its medians to one decimal and its rates to four (`cellOf`).
 *  The session group's id is the one the state reads back after the seed creates the group
 *  (`states/layout-stress.ts`, `sessionGroup`), compared by value.
 *  What no fact names - a change log position, a hash of a row, the moment of the computation
 *  and the reconciler's freshness - is `minted`, not compared. */
import type { DeliveryPipelineResponse, DeliveryTimelineWithMeasures } from "@legion/contracts";

import {
  DELIVERY_SETTINGS,
  PIPELINE_AT,
  PIPELINE_JOB_NAMES,
  PIPELINE_PULLS,
  PIPELINE_ROUTE_DEPLOY,
  PIPELINE_RUNS,
  PULL_AUTHOR,
  PULL_REPO,
  pullUrl,
  runUrl,
  seededRunSha,
  TIMELINE_FIXTURE_QUERY,
  TIMELINE_ISSUE,
  TIMELINE_PULLS,
  TIMELINE_ROUTE_DEPLOY,
  TIMELINE_RUNS,
} from "../../../delivery-fixture";
import { SESSION_GROUP_NAME, stressSessions } from "../../../layout-seed-texts";
import { livePipeline, liveSnapshotFrame, liveTimeline } from "../builders/live";
import { layoutStressState } from "../states/layout-stress";
import { defineLiveEntry, type IdMap, type InventoryEntry } from "../types";
import { agentStatesEntry, alice, at } from "./layout-stress";

/** The members of the Delivery session group the seed creates: the stress layer's first eleven
 *  sessions. */
const CREW = stressSessions.slice(0, 11).map((session) => session.session_id);

/** The reconciler's freshness as the fixed run read it: it has met no event, and its pass found
 *  the fake GitHub App not installed on the deploy repository. */
export const DELIVERY_FRESHNESS = {
  last_event_at: null,
  last_reconcile_at: null,
  last_error: `the GitHub App is not installed on ${DELIVERY_SETTINGS.deploy_repo}`,
} as const;

/** The server's default targets (`delivery/measures/measures.go`, `DefaultTargets`). */
const TARGETS = {
  deploys_per_day: 20,
  change_failure_rate: 0.05,
  merge_to_production_minutes: 45,
  opened_to_merge_median_minutes: 60,
  deploy_run_success_rate: 0.9,
  unowned_p0: 0,
};

const MINUTE = 60_000;
const DAY = 24 * 60 * MINUTE;
const minutesBetween = (from: string, to: string): number =>
  (Date.parse(to) - Date.parse(from)) / MINUTE;
const utcDay = (time: string | number): string => new Date(time).toISOString().slice(0, 10);
/** A time as Go's RFC 3339 writes it: no fraction where it is whole seconds. */
const rfc3339 = (time: number): string => new Date(time).toISOString().replace(/\.?0+Z$/, "Z");

/** `p`'s quantile of sorted samples, linear between the two nearest ranks. */
function quantile(sorted: readonly number[], p: number): number {
  const rank = (sorted.length - 1) * p;
  const low = Math.floor(rank);
  const lowValue = sorted[low] ?? 0;
  if (low + 1 >= sorted.length) return sorted[sorted.length - 1] ?? 0;
  return lowValue + ((sorted[low + 1] ?? 0) - lowValue) * (rank - low);
}

/** The Pipeline fixture's samples at decimal precision via JS `toFixed`, not Python's half-to-even
 *  rule. Go uses `strconv.FormatFloat`; scaling through `Math.round` can change the float first. */
const roundTo = (x: number, places: number): number => Number(x.toFixed(places));

/** A conclusion as the Pipeline counts it; anything else (skipped, still running) is not. */
type Outcome = "success" | "failure" | "cancelled";
function outcomeOf(conclusion: string | null): Outcome | undefined {
  if (conclusion === "success" || conclusion === "cancelled") return conclusion;
  if (conclusion === "failure" || conclusion === "timed_out") return "failure";
  return undefined;
}
const timed = (outcome: Outcome): boolean => outcome !== "cancelled";

// --- Deploy runs and what each shipped --------------------------------------------------------

/** A deploy run of either fixture, with its production job's result. */
interface DeployRun {
  readonly id: number;
  readonly fixture: "timeline" | "pipeline";
  readonly onMainPush: boolean;
  readonly headAt: string;
  readonly startedAt: string;
  readonly completedAt: string;
  readonly conclusion: string;
  readonly production: { readonly conclusion: string; readonly completedAt: string | null };
}

const PRODUCTION = new Set<string>(DELIVERY_SETTINGS.production_job_names);

const DEPLOY_RUNS: readonly DeployRun[] = [
  ...TIMELINE_RUNS.map((run): DeployRun => {
    const production = run.jobs.find((job) => PRODUCTION.has(job.name));
    return {
      id: run.id,
      fixture: "timeline",
      onMainPush: true,
      headAt: run.head_commit_at,
      startedAt: run.started_at,
      completedAt: run.completed_at,
      conclusion: run.conclusion,
      production: {
        conclusion: production?.conclusion ?? "skipped",
        completedAt: production?.completed_at ?? null,
      },
    };
  }),
  ...PIPELINE_RUNS.filter((run) => run.kind === "deploy").map((run): DeployRun => {
    const production = run.jobs.find((job) => PRODUCTION.has(job.name));
    return {
      id: run.id,
      fixture: "pipeline",
      onMainPush: run.branch === "main" && run.event === "push",
      headAt: run.started,
      startedAt: run.started,
      completedAt: run.completed,
      conclusion: run.conclusion,
      production: {
        conclusion: production?.conclusion ?? "skipped",
        completedAt:
          production === undefined
            ? null
            : rfc3339(Date.parse(run.jobStart) + production.minutes * MINUTE),
      },
    };
  }),
];

const reachedProduction = (run: DeployRun): boolean => run.production.conclusion === "success";

/** The deploy that shipped a pull request merged at `mergedAt`, if one has. */
function shippedBy(mergedAt: string): DeployRun | undefined {
  return DEPLOY_RUNS.filter(
    (run) =>
      run.onMainPush && reachedProduction(run) && Date.parse(run.headAt) >= Date.parse(mergedAt)
  ).sort(
    (a, b) =>
      Date.parse(a.production.completedAt ?? "") - Date.parse(b.production.completedAt ?? "")
  )[0];
}

/** When the deploy repository's first recorded deploy, of any source, deployed: the earliest of
 *  the route's deploy each fixture records (`TIMELINE_ROUTE_DEPLOY`, `PIPELINE_ROUTE_DEPLOY`) and
 *  the deploy recorded at the production job's completion of each run `shippedBy` can attribute
 *  (`SHIP_AS_A_LINEAR_HISTORY`, `e2e/delivery-seed.ts`). Every fixture pull request, and so every
 *  deploy attributed to one, is of that repository. */
const FIRST_DEPLOY_AT = Math.min(
  ...[TIMELINE_ROUTE_DEPLOY, PIPELINE_ROUTE_DEPLOY].map((deploy) => Date.parse(deploy.deployed_at)),
  ...DEPLOY_RUNS.flatMap((run) =>
    run.onMainPush && reachedProduction(run) && run.production.completedAt !== null
      ? [Date.parse(run.production.completedAt)]
      : []
  )
);

/** Whether the server sends a pull request merged at `mergedAt` and shipped by `deploy` as
 *  lead-timed (`lead_timed`, `delivery/deploy_attribution.go`, `PullRequestDeploy.LeadTimed`): it
 *  has a deploy, and it merged at or after its repository's first recorded deploy. The measures
 *  count lead times to production for such a pull request alone (`measures.go#leadTimeEnd`,
 *  `pipeline.go#LeadTimes`). */
const isLeadTimed = (mergedAt: string, deploy: DeployRun | undefined): boolean =>
  deploy !== undefined && Date.parse(mergedAt) >= FIRST_DEPLOY_AT;

/** One lead-time spread: median and p90 linear, and the largest; null with no sample. */
function spread(samples: readonly number[]) {
  const sorted = [...samples].sort((a, b) => a - b);
  if (sorted.length === 0) return { median_minutes: null, p90_minutes: null, max_minutes: null };
  return {
    median_minutes: quantile(sorted, 0.5),
    p90_minutes: quantile(sorted, 0.9),
    max_minutes: sorted[sorted.length - 1] ?? null,
  };
}

// --- The timeline ------------------------------------------------------------------------------

const WINDOW = (() => {
  const query = new URLSearchParams(TIMELINE_FIXTURE_QUERY);
  return { from: query.get("from") ?? "", to: query.get("to") ?? "" };
})();
const inWindow = (time: string): boolean =>
  Date.parse(time) >= Date.parse(WINDOW.from) && Date.parse(time) < Date.parse(WINDOW.to);
const WINDOW_DAYS = Array.from(
  { length: Math.ceil((Date.parse(WINDOW.to) - Date.parse(WINDOW.from)) / DAY) },
  (_, index) => utcDay(Date.parse(WINDOW.from) + index * DAY)
);

/** The timeline's pull requests merged in its window, each with the deploy that shipped it and
 *  whether it is lead-timed. */
const windowPulls = TIMELINE_PULLS.filter((pull) => inWindow(pull.merged_at)).map((pull) => {
  const deploy = shippedBy(pull.merged_at);
  return { pull, deploy, leadTimed: isLeadTimed(pull.merged_at, deploy) };
});
const windowRuns = DEPLOY_RUNS.filter((run) => run.onMainPush && inWindow(run.startedAt));

const pullId = (number: number): string => `${PULL_REPO}#${number}`;
const priorityOf = (issue: string | null): string | null =>
  issue === TIMELINE_ISSUE.key ? `P${TIMELINE_ISSUE.priority}` : null;

/** How many pull requests hold each value of `of`. */
function tally(of: (pull: (typeof windowPulls)[number]) => string | null) {
  const counts: Record<string, number> = {};
  for (const listed of windowPulls) {
    const value = of(listed);
    if (value !== null) counts[value] = (counts[value] ?? 0) + 1;
  }
  return counts;
}

const componentOf = ({ pull }: (typeof windowPulls)[number]): string =>
  pull.issue_key === null ? "__no_issue__" : "__no_component__";

function timelineBody(ids: IdMap): DeliveryTimelineWithMeasures {
  const measured = windowPulls.filter(
    ({ deploy, leadTimed }) => leadTimed && deploy?.production.completedAt != null
  );
  const leadTimes = (from: (pull: (typeof windowPulls)[number]["pull"]) => string) =>
    spread(
      measured.map(({ pull, deploy }) =>
        minutesBetween(from(pull), deploy?.production.completedAt ?? "")
      )
    );
  const opened = spread(
    windowPulls.map(({ pull }) => minutesBetween(pull.created_at, pull.merged_at))
  );
  const successful = windowRuns.filter(reachedProduction);
  const withPulls = successful.filter((run) => windowPulls.some(({ deploy }) => deploy === run));
  const concluded = windowRuns.filter((run) => {
    const outcome = outcomeOf(run.conclusion);
    return outcome !== undefined && timed(outcome);
  });
  const cancelled = windowRuns.filter((run) => outcomeOf(run.conclusion) === "cancelled");
  const runRate = concluded.length === 0 ? null : successful.length / concluded.length;
  const unowned =
    TIMELINE_ISSUE.priority === 0 ? [{ key: TIMELINE_ISSUE.key, title: TIMELINE_ISSUE.title }] : [];
  const mergeToProduction = leadTimes((pull) => pull.merged_at);
  const counts = {
    author: tally(() => PULL_AUTHOR),
    component: tally(componentOf),
    parent_agent: tally(() => "__no_session__"),
    priority: tally(({ pull }) => priorityOf(pull.issue_key) ?? "__no_issue__"),
    repo: tally(() => PULL_REPO),
  };
  const under = (value: number | null, target: number): boolean | null =>
    value === null ? null : value < target;
  return {
    window: WINDOW,
    prs: windowPulls.map(({ pull, deploy, leadTimed }) => ({
      id: pullId(pull.number),
      repo: PULL_REPO,
      number: pull.number,
      title: pull.title,
      url: pullUrl(pull.number),
      author: PULL_AUTHOR,
      created_at: pull.created_at,
      merged_at: pull.merged_at,
      first_commit_at: null,
      additions: pull.additions,
      deletions: pull.deletions,
      partial: false,
      rework: pull.rework,
      issue: pull.issue_key,
      issue_title: pull.issue_key === TIMELINE_ISSUE.key ? TIMELINE_ISSUE.title : null,
      priority: priorityOf(pull.issue_key),
      priority_from: null,
      components: [],
      sessions: [],
      parent_agent: null,
      deploy_run: deploy?.id ?? null,
      deployed_at: deploy?.production.completedAt ?? null,
      deployed_status: deploy === undefined ? "waiting" : "deployed",
      unfetchable_reason: null,
      lead_timed: leadTimed,
    })),
    // Every pull request merged in the window has shipped, so none waits.
    waiting: [],
    runs: windowRuns.map((run) => {
      const jobs = TIMELINE_RUNS.find((candidate) => candidate.id === run.id)?.jobs ?? [];
      const failed = jobs
        .filter((job) => outcomeOf(job.conclusion) === "failure")
        .map((job) => ({ name: job.name, completed_at: job.completed_at }));
      return {
        id: run.id,
        url: runUrl(run.id),
        head_sha: seededRunSha(run.fixture, run.id),
        head_at: run.headAt,
        started_at: run.startedAt,
        completed_at: run.completedAt,
        conclusion: run.conclusion,
        production: {
          conclusion: run.production.conclusion,
          completed_at: run.production.completedAt,
        },
        failed_jobs: failed,
        root_failing_job: failed[0] ?? null,
        prs: windowPulls
          .filter(({ deploy }) => deploy === run)
          .map(({ pull }) => ({ id: pullId(pull.number), title: pull.title })),
      };
    }),
    facet_counts: {
      ...counts,
      deployed: tally(({ deploy }) => (deploy === undefined ? "waiting" : "deployed")),
      issue: tally(({ pull }) => pull.issue_key),
      rework: tally(({ pull }) => (pull.rework ? "rework" : "value")),
      session: {},
    },
    color_counts: counts,
    components: {},
    issue_titles: { [TIMELINE_ISSUE.key]: TIMELINE_ISSUE.title },
    freshness: { ...DELIVERY_FRESHNESS, unfetchable_count: 0 },
    session_groups: [
      {
        id: ids.sessionGroup,
        name: SESSION_GROUP_NAME,
        sessions: CREW,
        created_by: alice,
        created_at: at("18:06:57.538966"),
        updated_by: alice,
        updated_at: at("18:06:57.538966"),
      },
    ],
    session_titles: {},
    session_pr_counts: {},
    measures: {
      window: WINDOW,
      computed_at: at("18:06:58.480591211"),
      measures: {
        deploy_frequency: {
          successful_deploys: successful.length,
          deploys_with_prs: withPulls.length,
          per_day: successful.length / WINDOW_DAYS.length,
          with_prs_per_day: withPulls.length / WINDOW_DAYS.length,
        },
        lead_time: {
          merge_to_production: mergeToProduction,
          first_commit_to_production: spread([]),
          opened_to_production: leadTimes((pull) => pull.created_at),
          opened_to_merge: opened,
        },
        // No failure source flags a deploy, so every rate is 0 over the counted ones.
        change_failure_rate: {
          per_pr: {
            confirmed: 0,
            pending: 0,
            rejected: 0,
            reverts: 0,
            total: windowPulls.length,
            rate: 0,
          },
          per_deploy: {
            confirmed: 0,
            pending: 0,
            rejected: 0,
            reverts: 0,
            total: successful.length,
            rate: 0,
            confirmed_or_pending: 0,
            upper_bound_rate: 0,
          },
        },
        time_to_restore: { median_minutes: null },
        rework_share: windowPulls.filter(({ pull }) => pull.rework).length / windowPulls.length,
        deploy_run_success: {
          concluded: concluded.length,
          reached_production: successful.length,
          cancelled: cancelled.length,
          rate: runRate,
        },
        daily: WINDOW_DAYS.map((day) => {
          const onDay = (run: DeployRun) => utcDay(run.startedAt) === day;
          const dayConcluded = concluded.filter(onDay).length;
          const dayReached = successful.filter(onDay).length;
          return {
            day,
            partial: false,
            deploys: dayReached,
            concluded: dayConcluded,
            reached_production: dayReached,
            cancelled: cancelled.filter(onDay).length,
            run_success_rate: dayConcluded === 0 ? null : dayReached / dayConcluded,
          };
        }),
      },
      flags_source: "none",
      unowned_p0: unowned,
      targets: TARGETS,
      status: {
        deploys_per_day: successful.length / WINDOW_DAYS.length >= TARGETS.deploys_per_day,
        change_failure_rate: successful.length > 0 ? under(0, TARGETS.change_failure_rate) : null,
        change_failure_rate_upper_bound:
          successful.length > 0 ? under(0, TARGETS.change_failure_rate) : null,
        merge_to_production_median: under(
          mergeToProduction.median_minutes,
          TARGETS.merge_to_production_minutes
        ),
        merge_to_production: under(
          mergeToProduction.max_minutes,
          TARGETS.merge_to_production_minutes
        ),
        opened_to_merge: under(opened.median_minutes, TARGETS.opened_to_merge_median_minutes),
        deploy_run_success: runRate === null ? null : runRate >= TARGETS.deploy_run_success_rate,
        unowned_p0: unowned.length === TARGETS.unowned_p0,
      },
      freshness: { ...DELIVERY_FRESHNESS, unfetchable_count: 0 },
    },
  };
}

const timeline = defineLiveEntry(layoutStressState, {
  id: "layout-rule-delivery-timeline",
  answer: (ids) => liveTimeline([liveSnapshotFrame({ body: timelineBody(ids) })]),
  compare: [{ kind: "value", pointer: "" }],
  minted: [
    "/0/sub",
    "/0/seq",
    "/0/changed_at",
    "/0/revs",
    "/0/body/freshness",
    "/0/body/session_groups/0/created_at",
    "/0/body/session_groups/0/updated_at",
    "/0/body/measures/computed_at",
    "/0/body/measures/freshness",
  ],
  request: () => ({
    subscribe: {
      type: "subscribe",
      sub: "timeline-1",
      view: { kind: "timeline", window: WINDOW, query: "" },
    },
    principal: { kind: "user", login: "alice" },
  }),
});

// --- The Pipeline ------------------------------------------------------------------------------

/** The seven UTC days the Pipeline shows, ending on its pinned day (`ShownDays`). */
const SHOWN_DAYS = Array.from({ length: 7 }, (_, index) =>
  utcDay(Date.parse(`${utcDay(PIPELINE_AT)}T00:00:00Z`) - (6 - index) * DAY)
);

/** One result of a stage: its outcome, and its minutes when timed. */
interface Sample {
  readonly day: string;
  readonly outcome: Outcome;
  readonly minutes: number | null;
}

/** One stage's results folded: the median and p90 of its timed minutes to one decimal, each
 *  outcome counted, and its success rate to four. */
function cell(samples: readonly Sample[]) {
  const minutes = samples
    .filter((sample) => timed(sample.outcome) && sample.minutes !== null)
    .map((sample) => sample.minutes ?? 0)
    .sort((a, b) => a - b);
  const count = (outcome: Outcome) => samples.filter((sample) => sample.outcome === outcome).length;
  const success = count("success");
  const failure = count("failure");
  return {
    n: minutes.length,
    median_minutes: minutes.length === 0 ? null : roundTo(quantile(minutes, 0.5), 1),
    p90_minutes: minutes.length === 0 ? null : roundTo(quantile(minutes, 0.9), 1),
    success,
    failure,
    cancelled: count("cancelled"),
    success_rate: success + failure === 0 ? null : roundTo(success / (success + failure), 4),
  };
}

/** One stage by shown day, the last day partial, and over all the shown days. */
function byShownDay(samples: readonly Sample[]) {
  const shown = samples.filter((sample) => SHOWN_DAYS.includes(sample.day));
  return {
    days: SHOWN_DAYS.map((day, index) => ({
      day,
      partial: index === SHOWN_DAYS.length - 1,
      ...cell(shown.filter((sample) => sample.day === day)),
    })),
    total: cell(shown),
  };
}

/** One lead time by shown merge day, unrounded, and over all the shown days. */
function leadByShownDay(samples: readonly { readonly day: string; readonly minutes: number }[]) {
  const leadCell = (rows: readonly { readonly minutes: number }[]) => ({
    n: rows.length,
    ...spread(rows.map((row) => row.minutes)),
  });
  const shown = samples.filter((sample) => SHOWN_DAYS.includes(sample.day));
  return {
    days: SHOWN_DAYS.map((day, index) => ({
      day,
      partial: index === SHOWN_DAYS.length - 1,
      ...leadCell(shown.filter((sample) => sample.day === day)),
    })),
    total: leadCell(shown),
  };
}

/** The PR checks: the deploy repository's `pull_request` runs. */
const CHECK_RUNS = PIPELINE_RUNS.filter(
  (run) => run.kind === "pr_checks" && run.event === "pull_request"
);

type FailingJob = NonNullable<DeliveryPipelineResponse["pr_checks"]["failing_jobs"]>[number];

function pipelineBody(): DeliveryPipelineResponse {
  const runSamples: Sample[] = [];
  const jobSamples = new Map<string, Sample[]>();
  for (const run of CHECK_RUNS) {
    const outcome = outcomeOf(run.conclusion);
    if (outcome === undefined) continue;
    const day = utcDay(run.started);
    runSamples.push({
      day,
      outcome,
      minutes: timed(outcome) ? minutesBetween(run.started, run.completed) : null,
    });
    if (!timed(outcome)) continue;
    for (const job of run.jobs) {
      const jobOutcome = outcomeOf(job.conclusion);
      if (jobOutcome === undefined || !timed(jobOutcome)) continue;
      // A job's minutes are its duration rounded to the whole second.
      const minutes = Math.round(job.minutes * 60) / 60;
      jobSamples.set(job.name, [
        ...(jobSamples.get(job.name) ?? []),
        { day, outcome: jobOutcome, minutes },
      ]);
    }
  }
  // The jobs with at least 50 timed results over the shown days, slowest median first, then by
  // name; the first five.
  const slowest = [...jobSamples]
    .map(([name, samples]) => ({ name, ...byShownDay(samples) }))
    .filter((job) => job.total.n >= 50)
    .sort(
      (a, b) =>
        (b.total.median_minutes ?? 0) - (a.total.median_minutes ?? 0) ||
        a.name.localeCompare(b.name)
    )
    .slice(0, 5);
  // Every job that failed in a run completed in the 24 hours up to the pinned moment, leaving out
  // the roll-up job, most failures first, then by name.
  const end = Date.parse(PIPELINE_AT);
  const recent = CHECK_RUNS.filter((run) => {
    const outcome = outcomeOf(run.conclusion);
    const completed = Date.parse(run.completed);
    return outcome !== undefined && timed(outcome) && completed >= end - DAY && completed <= end;
  }).sort((a, b) => Date.parse(a.completed) - Date.parse(b.completed) || a.id - b.id);
  const tallies = new Map<string, FailingJob>();
  for (const run of recent) {
    for (const job of run.jobs) {
      const outcome = outcomeOf(job.conclusion);
      if (outcome === undefined || !timed(outcome)) continue;
      if (job.name === PIPELINE_JOB_NAMES.pr_checks_rollup_job_name) continue;
      const tallied = tallies.get(job.name) ?? {
        name: job.name,
        failures: 0,
        results: 0,
        last_failed_at: "",
        last_run_url: "",
      };
      tallied.results += 1;
      if (outcome === "failure") {
        tallied.failures += 1;
        tallied.last_failed_at = rfc3339(Date.parse(run.completed));
        tallied.last_run_url = runUrl(run.id);
      }
      tallies.set(job.name, tallied);
    }
  }
  const failing = [...tallies.values()]
    .filter((tallied) => tallied.failures > 0)
    .sort((a, b) => b.failures - a.failures || a.name.localeCompare(b.name));
  // Each deploy card from the push runs on main: its followed job's outcome and minutes.
  const card = (job: string) => {
    const samples: Sample[] = [];
    for (const run of PIPELINE_RUNS) {
      if (run.kind !== "deploy" || run.branch !== "main" || run.event !== "push") continue;
      const followed = run.jobs.find((candidate) => candidate.name === job);
      const outcome = followed === undefined ? undefined : outcomeOf(followed.conclusion);
      if (followed === undefined || outcome === undefined) continue;
      samples.push({
        day: utcDay(run.started),
        outcome,
        minutes: timed(outcome) ? followed.minutes : null,
      });
    }
    return { job, ...byShownDay(samples) };
  };
  const pulls = [...TIMELINE_PULLS, ...PIPELINE_PULLS];
  const mergeToProduction = pulls.flatMap((pull) => {
    const deploy = shippedBy(pull.merged_at);
    const deployedAt = deploy?.production.completedAt;
    return deployedAt == null || !isLeadTimed(pull.merged_at, deploy)
      ? []
      : [{ day: utcDay(pull.merged_at), minutes: minutesBetween(pull.merged_at, deployedAt) }];
  });
  const openedToMerge = pulls.map((pull) => ({
    day: utcDay(pull.merged_at),
    minutes: minutesBetween(pull.created_at, pull.merged_at),
  }));
  return {
    days: SHOWN_DAYS,
    computed_at: at("18:07:25.617331271"),
    pr_checks: { run: byShownDay(runSamples), slowest_jobs: slowest, failing_jobs: failing },
    staging_e2e: card(PIPELINE_JOB_NAMES.staging_e2e_job_name),
    staging_apply: card(PIPELINE_JOB_NAMES.staging_apply_job_name),
    production_apply: card(DELIVERY_SETTINGS.production_job_names.join(" or ")),
    merge_to_production: leadByShownDay(mergeToProduction),
    opened_to_merge: leadByShownDay(openedToMerge),
    targets: TARGETS,
    freshness: { ...DELIVERY_FRESHNESS, unfetchable_count: 0 },
  };
}

const pipeline = defineLiveEntry(layoutStressState, {
  id: "layout-rule-pipeline",
  answer: () => livePipeline([liveSnapshotFrame({ body: pipelineBody() })]),
  compare: [{ kind: "value", pointer: "" }],
  minted: [
    "/0/sub",
    "/0/seq",
    "/0/changed_at",
    "/0/revs",
    "/0/body/computed_at",
    "/0/body/freshness",
  ],
  request: () => ({
    subscribe: {
      type: "subscribe",
      sub: "pipeline-1",
      view: { kind: "pipeline", at: PIPELINE_AT },
    },
    principal: { kind: "user", login: "alice" },
  }),
});

/** The Delivery page's agent states read, which names the session group's members. */
const crewAgentStates = agentStatesEntry("layout-stress-agent-states-10", CREW);

export const layoutRuleDeliveryInventory: readonly InventoryEntry[] = [
  timeline,
  pipeline,
  crewAgentStates,
];
