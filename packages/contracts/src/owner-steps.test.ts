import { expect, test } from "bun:test";
import {
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  LEGION_PLAN_REASON_MAX,
  LegionCompleteStepRequest,
  LegionPhaseBackwardRequest,
  LegionSignOffRequest,
} from "./legion-api";

test("the owner's report names its actual task, place and run", () => {
  const required = { grantId: "grant-208", issue: "LEGION-208", step: 2, task: "a", run: 1, summary: "Reported the owner's step." };
  expect(LegionCompleteStepRequest.parse(required)).toEqual(required);
  for (const field of ["grantId", "issue", "step", "task", "run", "summary"] as const) {
    const missing: Record<string, unknown> = { ...required };
    delete missing[field];
    expect(LegionCompleteStepRequest.safeParse(missing).success, `missing ${field}`).toBeFalse();
  }
  expect(LegionCompleteStepRequest.parse({ ...required, run: 0 })).toEqual({ ...required, run: 0 });
  for (const field of ["step", "run"] as const) {
    for (const value of [-1, 1.5, "1", null, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(LegionCompleteStepRequest.safeParse({ ...required, [field]: value }).success, `${field}: ${String(value)}`).toBeFalse();
    }
  }
  for (const field of ["grantId", "task", "summary", "handoffId"] as const) {
    for (const value of ["", 1, null]) {
      expect(LegionCompleteStepRequest.safeParse({ ...required, [field]: value }).success, `${field}: ${String(value)}`).toBeFalse();
    }
  }
  for (const issue of ["", "not-an-issue", 208, null]) {
    expect(LegionCompleteStepRequest.safeParse({ ...required, issue }).success).toBeFalse();
  }
  const head = "abcdef0123".repeat(4);
  const reported = { ...required, verdict: "fail" as const, commit: head, handoffId: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", handoffVersion: 1, returnTo: 2, planRating: 3, planReason: "The tester found the case the plan omitted." };
  expect(LegionCompleteStepRequest.parse(reported)).toEqual(reported);
  for (const commit of ["", head.slice(0, 12), head.toUpperCase(), "g".repeat(40), `${head}0`, 1, null]) {
    expect(LegionCompleteStepRequest.safeParse({ ...reported, commit }).success).toBeFalse();
  }
  for (const verdict of ["pass", "fail"] as const) {
    expect(LegionCompleteStepRequest.parse({ ...required, verdict })).toEqual({ ...required, verdict });
  }
  for (const verdict of ["", "pending", "approved", null]) {
    expect(LegionCompleteStepRequest.safeParse({ ...required, verdict }).success).toBeFalse();
  }
  for (const field of ["handoffVersion", "returnTo"] as const) {
    expect(LegionCompleteStepRequest.parse({ ...reported, [field]: 1 })).toEqual({ ...reported, [field]: 1 });
    for (const value of [0, -1, 1.5, "1", null]) {
      expect(LegionCompleteStepRequest.safeParse({ ...reported, [field]: value }).success).toBeFalse();
    }
  }
  for (const verdict of [undefined, "pass"]) {
    expect(LegionCompleteStepRequest.safeParse({ ...required, verdict, returnTo: 1 }).success).toBeFalse();
  }
  const retro = { ...required, step: 0, planRating: 3, planReason: "The plan covered the work." };
  expect(LegionCompleteStepRequest.parse(retro)).toEqual(retro);
  for (const planRating of [LEGION_PLAN_RATING_LEAST, LEGION_PLAN_RATING_MOST]) {
    expect(LegionCompleteStepRequest.parse({ ...retro, planRating })).toEqual({ ...retro, planRating });
  }
  for (const planRating of [LEGION_PLAN_RATING_LEAST - 1, LEGION_PLAN_RATING_MOST + 1, -1, 1.5, "3", null]) {
    expect(LegionCompleteStepRequest.safeParse({ ...retro, planRating }).success).toBeFalse();
  }
  for (const planReason of ["r", "a".repeat(LEGION_PLAN_REASON_MAX), "😀".repeat(LEGION_PLAN_REASON_MAX)]) {
    expect(LegionCompleteStepRequest.parse({ ...retro, planReason })).toEqual({ ...retro, planReason });
  }
  for (const planReason of ["", " \t\n", "a".repeat(LEGION_PLAN_REASON_MAX + 1), "😀".repeat(LEGION_PLAN_REASON_MAX + 1), 1, null]) {
    expect(LegionCompleteStepRequest.safeParse({ ...retro, planReason }).success).toBeFalse();
  }
  for (const rating of [{ planRating: 3 }, { planReason: "The plan covered the work." }]) {
    expect(LegionCompleteStepRequest.safeParse({ ...required, ...rating }).success).toBeFalse();
  }
});

test("direct review moves preserve a supplied full reviewed commit", () => {
  const head = "abcdef0123".repeat(4);
  const cases = [
    ["sign_off", LegionSignOffRequest, { grantId: "grant-208", issue: "LEGION-208" }],
    ["request_backward_move", LegionPhaseBackwardRequest, { grantId: "grant-208", to: "implementing", reason: "Needs another pass." }],
  ] as const;
  for (const [name, schema, base] of cases) {
    expect(schema.parse(base), `${name} without commit`).toEqual(base);
    for (const commit of [head, "0".repeat(40)]) {
      expect(schema.parse({ ...base, commit })).toEqual({ ...base, commit });
    }
    for (const commit of ["", head.slice(0, 12), head.slice(0, 39), head.toUpperCase(), "g".repeat(40), `${head}0`, ` ${head}`, 1, null]) {
      expect(schema.safeParse({ ...base, commit }).success).toBeFalse();
    }
  }
});
