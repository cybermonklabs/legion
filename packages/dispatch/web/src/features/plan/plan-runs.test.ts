import { expect, test } from "bun:test";

import { stepRecord } from "../steps/step-record-fixture";
import { newestRun } from "./plan-runs";

test("newestRun takes a planning run only where no run has a plan", () => {
  const planning = stepRecord({
    generation: null,
    id: "planning",
    started_at: "2026-11-16T12:00:00Z",
    task: "@plan",
  });
  const earlier = stepRecord({
    generation: null,
    id: "earlier",
    started_at: "2026-11-16T08:00:00Z",
    task: "@plan",
  });
  const planned = stepRecord({ id: "planned" });
  const issue = (...steps: (typeof planning)[]) => ({
    issue: "CORE-1",
    tasks: steps.map((step) => ({ document: null, needs: null, steps: [step], task: step.task })),
  });
  expect(newestRun(issue(planning, planned))?.id).toBe("planned");
  expect(newestRun(issue(planned, planning))?.id).toBe("planned");
  expect(newestRun(issue(planning, earlier))?.id).toBe("planning");
});
