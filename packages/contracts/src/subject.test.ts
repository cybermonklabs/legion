import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { roleTopic } from "./legion-roles";
import {
  agentSubject,
  dispatchDocumentSubject,
  dispatchIssueSubject,
  dispatchProjectSubject,
  dispatchRecordSubject,
  githubCIRepairSubject,
  githubFilter,
  keptRoleSubject,
  legacyAgentSubject,
  legacyDispatchIssueSubject,
  legionControllerNoticeSubject,
  legionStateSubject,
  legionWakeSubject,
  legionWorkerSubject,
  mergeBotRunSubject,
  roleSubject,
} from "./subject";

test("builds the controller notice topic a Go daemon of an earlier release publishes to", () => {
  expect(legionControllerNoticeSubject("legion")).toBe("notifications.legion.legion.controller");
});

interface BuilderCase {
  readonly fn: string;
  readonly args: readonly string[];
  readonly want: string;
}

const builders: Record<string, (...args: string[]) => string> = {
  dispatchIssueSubject: (project = "", key = "", type = "") =>
    dispatchIssueSubject(project, key, type),
  dispatchDocumentSubject: (project = "", slug = "", type = "") =>
    dispatchDocumentSubject(project, slug, type),
  dispatchProjectSubject: (project = "", type = "") => dispatchProjectSubject(project, type),
  keptRoleSubject: (role = "") => keptRoleSubject(role),
  githubCIRepairSubject: (owner = "", repo = "") => githubCIRepairSubject(owner, repo),
  githubFilter: (pattern = "") => githubFilter(pattern),
  dispatchRecordSubject: (project = "", key = "", type = "") =>
    dispatchRecordSubject(project, key, type),
  agentSubject: (project = "", session = "") => agentSubject(project, session),
  legacyAgentSubject: (session = "") => legacyAgentSubject(session),
  roleSubject: (project = "", role = "") => roleSubject(project, role),
  roleTopic: (token = "") => roleTopic(token),
  legionWakeSubject: (token = "") => legionWakeSubject(token),
  legionStateSubject: (token = "") => legionStateSubject(token),
  legionWorkerSubject: (token = "") => legionWorkerSubject(token),
  mergeBotRunSubject: (token = "", event = "") => mergeBotRunSubject(token, event),
};

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/subject-project.json"), "utf8")
) as { builders: BuilderCase[] };

test("each builder of a project's message names writes the shared fixture's name", () => {
  for (const row of fixture.builders) {
    const build = builders[row.fn];
    expect(build, `the fixture names a builder, ${row.fn}, this test does not know`).toBeDefined();
    expect(build?.(...row.args)).toBe(row.want);
  }
});

test("the old issue form names the key alone, the new one its project first", () => {
  expect(legacyDispatchIssueSubject("INFRA-12", ">")).toBe(
    "notifications.dispatch.issue.INFRA-12.>"
  );
  expect(dispatchIssueSubject("INFRA", "INFRA-12", ">")).toBe(
    "notifications.dispatch.issue.INFRA.INFRA-12.>"
  );
});
