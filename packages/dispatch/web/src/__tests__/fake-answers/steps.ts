/**
 * Answers of the step routes: each a builder of its route's answer, or of one member of it, from
 * overrides of a default value, which `fake-server.test.ts` holds to the route's contract.
 */

import type { StepRecord } from "../../api/types";
import { memberAnswerBuilder } from "../fake-server";

/** The first run of an issue's steps, which names the handoff it reported in `report`, as a
 *  deployment's Dispatch answered it (`features/issue-page/fixtures/README.md`,
 *  "`step-with-report.json`"), with the members the head's schema added since: the commits the
 *  run started and ended at and the check it fixed, which a run that recorded none answers null. */
const reportedRun: StepRecord = {
  id: "5d2c8a10-7e3b-5f40-9a61-000000000001",
  issue: "ACME-1",
  task: "default",
  step: 2,
  kind: "step",
  role: "implementer",
  type: "implementation",
  agent: "legion-acme-acme-1-implementer",
  session: "5d2c8a10-7e3b-4f40-9a61-0000000000b1",
  model: "anthropic/claude-opus-5-5",
  set_model: "",
  answers: null,
  generation: 1,
  attempt: 1,
  started_at: "2026-11-21T18:54:59.295155Z",
  ended_at: "2026-11-21T19:52:47.647053978Z",
  result: "passed",
  returned_to: null,
  report: "0e9b6f1a-2c3d-4e5f-8a7b-000000000007",
  rating: null,
  rating_reason: null,
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
};

/** One run of a task's `steps` in `GET /api/v2/issues/{key}/step-tasks`: by default the run
 *  above. */
export const reportedStepRun = memberAnswerBuilder(
  "get",
  "/api/v2/issues/{key}/step-tasks",
  "properties/items/items/properties/steps/items",
  reportedRun
);
