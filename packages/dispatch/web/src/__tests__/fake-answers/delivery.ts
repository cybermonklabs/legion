/**
 * Answers of the delivery routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract. The Delivery page reads its
 * timeline over the live socket, whose snapshot carries the body `GET /api/v2/delivery/timeline`
 * answers, so a row hands the socket a value of `deliveryTimeline`.
 */

import { answerBuilder } from "../fake-server";

const noFreshness = {
  last_error: null,
  last_event_at: null,
  last_reconcile_at: null,
  unfetchable_count: 0,
};

const noLeadTime = { max_minutes: null, median_minutes: null, p90_minutes: null };

const noFailures = { confirmed: 0, pending: 0, rate: 0, rejected: 0, reverts: 0, total: 0 };

/** `GET /api/v2/delivery/timeline`: a configured timeline of one day that holds nothing - no pull
 *  request, run or session - and the measures of that empty day. */
export const deliveryTimeline = answerBuilder("get", "/api/v2/delivery/timeline", {
  color_counts: { author: {}, component: {}, parent_agent: {}, priority: {}, repo: {} },
  components: {},
  facet_counts: {
    author: {},
    component: {},
    deployed: {},
    issue: {},
    parent_agent: {},
    priority: {},
    repo: {},
    rework: {},
    session: {},
  },
  freshness: noFreshness,
  issue_titles: {},
  measures: {
    computed_at: "2024-06-02T00:00:00Z",
    flags_source: "none",
    freshness: noFreshness,
    measures: {
      change_failure_rate: {
        per_deploy: { ...noFailures, confirmed_or_pending: 0, upper_bound_rate: 0 },
        per_pr: noFailures,
      },
      daily: [],
      deploy_frequency: {
        deploys_with_prs: 0,
        per_day: 0,
        successful_deploys: 0,
        with_prs_per_day: 0,
      },
      deploy_run_success: { cancelled: 0, concluded: 0, rate: null, reached_production: 0 },
      lead_time: {
        first_commit_to_production: noLeadTime,
        merge_to_production: noLeadTime,
        opened_to_merge: noLeadTime,
        opened_to_production: noLeadTime,
      },
      rework_share: 0,
      time_to_restore: { median_minutes: null },
    },
    status: {
      change_failure_rate: null,
      change_failure_rate_upper_bound: null,
      deploy_run_success: null,
      deploys_per_day: false,
      merge_to_production: null,
      merge_to_production_median: null,
      opened_to_merge: null,
      unowned_p0: true,
    },
    targets: {
      change_failure_rate: 0.05,
      deploy_run_success_rate: 0.9,
      deploys_per_day: 20,
      merge_to_production_minutes: 45,
      opened_to_merge_median_minutes: 60,
      unowned_p0: 0,
    },
    unowned_p0: [],
    window: { from: "2024-06-01T00:00:00Z", to: "2024-06-02T00:00:00Z" },
  },
  prs: [],
  runs: [],
  session_groups: [],
  session_pr_counts: {},
  session_titles: {},
  waiting: [],
  window: { from: "2024-06-01T00:00:00Z", to: "2024-06-02T00:00:00Z" },
});

/** `GET /api/v2/deploy-runs/{id}`: deploy run 500 and its two jobs, both passed. */
export const deployRun = answerBuilder("get", "/api/v2/deploy-runs/{id}", {
  id: 500,
  jobs: [
    {
      completed_at: "2024-06-01T01:30:00Z",
      conclusion: "success",
      name: "build",
      started_at: "2024-06-01T01:20:00Z",
    },
    {
      completed_at: "2024-06-01T01:40:00Z",
      conclusion: "success",
      name: "release / release",
      started_at: "2024-06-01T01:30:00Z",
    },
  ],
  url: "https://github.com/acme/widgets/actions/runs/500",
});
