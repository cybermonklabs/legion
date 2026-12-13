import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  LegionIssueRecordResponse,
  LegionOperatorClaimResponse,
  LegionStateResponse,
} from "./legion-api";

const fixture = (name: string): unknown =>
  JSON.parse(readFileSync(path.join(import.meta.dir, "..", "fixtures", "daemon-api", name), "utf8"));

const mark = { since: "2026-11-12T15:45:00Z", lastSeen: "2026-11-12T15:44:00Z" };

test("envoy unreachable survives each nested claim and controller reader", () => {
  const state = LegionStateResponse.parse(fixture("state.json"));
  const issue = state.issues["LEGION-208"];
  const implementer = issue?.workers?.implementer?.claim;
  if (issue?.architect === undefined || implementer === undefined || state.controllerLocator === undefined) {
    throw new Error("state.json lost the claims and controller this test marks");
  }
  issue.architect.envoyUnreachable = mark;
  implementer.envoyUnreachable = mark;
  state.controllerLocator.envoyUnreachable = mark;

  const parsed = LegionStateResponse.parse(JSON.parse(JSON.stringify(state)));
  expect(parsed.issues["LEGION-208"]?.architect?.envoyUnreachable).toEqual(mark);
  expect(parsed.issues["LEGION-208"]?.workers?.implementer?.claim?.envoyUnreachable).toEqual(mark);
  expect(parsed.controllerLocator?.envoyUnreachable).toEqual(mark);
  const record = LegionIssueRecordResponse.parse(JSON.parse(JSON.stringify(issue)));
  expect(record.architect?.envoyUnreachable).toEqual(mark);
  expect(record.workers?.implementer?.claim?.envoyUnreachable).toEqual(mark);

  const operator = LegionOperatorClaimResponse.parse(fixture("operator-claim.json"));
  expect(LegionOperatorClaimResponse.parse({ ...operator, envoyUnreachable: mark }).envoyUnreachable).toEqual(mark);
});

test("envoy unreachable is optional but a present mark needs a real count origin", () => {
  const { envoyUnreachable: _, ...operator } = LegionOperatorClaimResponse.parse(fixture("operator-claim.json"));
  expect(LegionOperatorClaimResponse.safeParse(operator).success).toBeTrue();
  expect(
    LegionOperatorClaimResponse.parse({ ...operator, envoyUnreachable: { since: mark.since } }).envoyUnreachable
  ).toEqual({ since: mark.since });
  const invalid: unknown[] = [{}, { since: "not-a-time" }, { since: mark.since, lastSeen: "not-a-time" }];
  for (const envoyUnreachable of invalid) {
    expect(LegionOperatorClaimResponse.safeParse({ ...operator, envoyUnreachable }).success).toBeFalse();
  }
});

