import { z } from "zod";
import {
  LegionAgentActionResponse,
  LegionClaimTaskResponse,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  LegionDefectReportResponse,
  LegionDefectWithdrawResponse,
  LegionEmptyResponse,
  LegionErrorResponse,
  LegionGrantResponse,
  LegionHandoffCompleteResponse,
  LegionHealthResponse,
  LegionIntakeDiscardResponse,
  LegionIntakeReplayResponse,
  LegionIssueRecordResponse,
  LegionOwedResponse,
  LegionP0BoundResponse,
  LegionPauseFailureResponse,
  LegionPlanRegisterResponse,
  LegionPodReleaseRecordsResponse,
  LegionPodUpdateResponse,
  LegionProjectPauseResponse,
  LegionProjectResumeResponse,
  LegionRegisterResponse,
  LegionReleaseRecordsResponse,
  LegionReviewSubmitResponse,
  LegionStateResponse,
  LegionTurnOutcomeResponse,
  LegionWaitNewsResponse,
  LegionWaitResponse,
  LegionWaveReleaseResponse,
} from "./legion-api";
import { LegionCompactResponse, LegionFreshSessionResponse } from "./legion-claim-recovery";

export type SchemaStep =
  | { readonly kind: "key"; readonly key: string }
  | { readonly kind: "element" }
  | { readonly kind: "value" }
  | { readonly kind: "option"; readonly index: number };

export function censusPath(steps: readonly SchemaStep[]): string {
  return steps
    .map((step) => {
      if (step.kind === "key") return `.${step.key}`;
      if (step.kind === "option") return `|${step.index}`;
      return step.kind === "element" ? "[]" : "{}";
    })
    .join("");
}

export function recordKeyPath(steps: readonly SchemaStep[]): string {
  return steps
    .flatMap((step) => {
      if (step.kind === "key") return [step.key];
      return step.kind === "option" ? [] : ["*"];
    })
    .join(".");
}

const CENSUS_LEAF_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
  unknown: true,
};

/** walkSchema visits each node of a schema, with the steps that reach it and whether a body can
 * leave the node's own key out: a key wrapped in `z.optional()` may be absent, and one wrapped in
 * `z.nullable()` alone must be present and may be null. */
export function walkSchema(
  root: string,
  node: z.core.$ZodType,
  visit: (node: z.core.$ZodType, steps: readonly SchemaStep[], mayBeAbsent: boolean) => void,
  steps: readonly SchemaStep[] = [],
  mayBeAbsent = false
): void {
  if (node instanceof z.ZodOptional || node instanceof z.ZodNullable) {
    walkSchema(
      root,
      node.def.innerType,
      visit,
      steps,
      mayBeAbsent || node instanceof z.ZodOptional
    );
    return;
  }
  visit(node, steps, mayBeAbsent);
  if (node instanceof z.ZodObject) {
    for (const [key, value] of Object.entries(node.def.shape)) {
      walkSchema(root, value, visit, [...steps, { kind: "key", key }]);
    }
    return;
  }
  if (node instanceof z.ZodArray) {
    walkSchema(root, node.def.element, visit, [...steps, { kind: "element" }]);
    return;
  }
  if (node instanceof z.ZodRecord) {
    walkSchema(root, node.def.valueType, visit, [...steps, { kind: "value" }]);
    return;
  }
  if (node instanceof z.ZodUnion) {
    for (const [index, option] of node.def.options.entries()) {
      walkSchema(root, option, visit, [...steps, { kind: "option", index }]);
    }
    return;
  }
  const kind = node._zod.def.type;
  if (CENSUS_LEAF_KINDS[kind] !== true) {
    throw new Error(
      `the census reached a ${kind} node it does not walk, at ${root}${censusPath(steps)}`
    );
  }
}

export const ANSWER_SCHEMAS: Record<string, z.ZodType> = {
  state: LegionStateResponse,
  "issue-record": LegionIssueRecordResponse,
  register: LegionRegisterResponse,
  "intake-replay": LegionIntakeReplayResponse,
  "agent-action": LegionAgentActionResponse,
};

/** RECORD_SCHEMAS reads each answer of the daemon's records: the schemas a client installs to read
 * the bodies of that answer. An answer read by more than one schema holds them all. */
export const RECORD_SCHEMAS: Record<string, readonly z.ZodType[]> = {
  ...Object.fromEntries(Object.entries(ANSWER_SCHEMAS).map(([id, schema]) => [id, [schema]])),
  health: [LegionHealthResponse],
  "register-controller": [LegionControllerRegisterResponse],
  "controller-notice": [LegionControllerNoticeResponse],
  "release-records": [LegionReleaseRecordsResponse],
  grant: [LegionGrantResponse],
  "handoff-complete": [LegionHandoffCompleteResponse],
  "review-submit": [LegionReviewSubmitResponse],
  "empty-object": [LegionEmptyResponse],
  "fresh-session": [LegionFreshSessionResponse],
  compact: [LegionCompactResponse],
  "turn-outcome": [LegionTurnOutcomeResponse],
  "wave-release": [LegionWaveReleaseResponse],
  refusal: [LegionErrorResponse, LegionPauseFailureResponse],
  "project-pause": [LegionProjectPauseResponse],
  "project-resume": [LegionProjectResumeResponse],
  "plan-register": [LegionPlanRegisterResponse],
  "intake-discard": [LegionIntakeDiscardResponse],
  "p0-bound": [LegionP0BoundResponse],
  "pod-update": [LegionPodUpdateResponse],
  "defect-report": [LegionDefectReportResponse],
  "defect-withdraw": [LegionDefectWithdrawResponse],
  "pod-release-records": [LegionPodReleaseRecordsResponse],
  owed: [LegionOwedResponse],
  "claim-task": [LegionClaimTaskResponse],
  wait: [LegionWaitResponse],
  "wait-news": [LegionWaitNewsResponse],
};

/** requiredKeyPaths reads, for each answer of RECORD_SCHEMAS, the key paths a body must carry for
 * an installed reader of that answer to parse it. A key whose own node is wrapped in
 * `z.optional()` is left out, and so is a key path a schema does not name at all, since a body
 * without it parses either way. A key one schema of the answer requires is required: a body
 * reaches each reader the answer has, and only one of them has to refuse it. A map's key and a
 * list's index are `*`, as the daemon's records write them, and such a step is required of no
 * body: an empty map and an empty list parse. */
export function requiredKeyPaths(): Record<string, string[]> {
  const required: Record<string, string[]> = {};
  for (const [answer, schemas] of Object.entries(RECORD_SCHEMAS)) {
    const paths = new Set<string>();
    for (const schema of schemas) {
      walkSchema(answer, schema, (_node, steps, mayBeAbsent) => {
        if (mayBeAbsent || steps.length === 0) return;
        if (steps[steps.length - 1]?.kind !== "key") return;
        paths.add(recordKeyPath(steps));
      });
    }
    required[answer] = [...paths].sort();
  }
  return required;
}
