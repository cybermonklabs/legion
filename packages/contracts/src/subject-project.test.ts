import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  canonicalRole,
  canonicalTopic,
  claimProject,
  dispatchRecordSubjectParts,
  issueEventKey,
  issueProject,
  legacyTwin,
  parseRoleClaimKey,
  publicForm,
  roleClaimKey,
  roleProject,
  subjectProject,
  topicForms,
} from "./subject-project";

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/subject-project.json"), "utf8")
) as {
  issueProject: { key: string; project: string; ok: boolean }[];
  roleProject: { role: string; project: string }[];
  subjectProject: { subject: string; project: string; repo: string; ok: boolean }[];
  canonicalTopic: { topic: string; canonical: string; legacy: boolean }[];
  legacyTwin: { canonical: string; twin: string | null }[];
  canonicalRole: { role: string; project: string; name: string; legacy: boolean }[];
  topicForms: { topic: string; forms: string[] }[];
  roleClaimKey: { project: string; role: string; key: string }[];
  issueEventKey: { subject: string; key: string; legacy: boolean; ok: boolean }[];
  claimProject: { role: string; requested: string; project?: string; error?: boolean }[];
};

test("an issue key names its project, and nothing else does", () => {
  for (const row of fixture.issueProject) {
    expect(issueProject(row.key), row.key).toBe(row.ok ? row.project : undefined);
  }
});

test("a Legion role names the project of its token, every other role none", () => {
  for (const row of fixture.roleProject) {
    expect(roleProject(row.role), row.role).toBe(row.project);
  }
});

test("each family's message name is read for its project", () => {
  for (const row of fixture.subjectProject) {
    expect(subjectProject(row.subject), row.subject).toEqual({
      project: row.project,
      repo: row.repo,
      ok: row.ok,
    });
  }
});

test("an old-form topic reads as its new form, and every other topic as itself", () => {
  for (const row of fixture.canonicalTopic) {
    expect(canonicalTopic(row.topic), row.topic).toEqual({
      canonical: row.canonical,
      legacy: row.legacy,
    });
  }
});

test("a new-form topic names its old form while the old form is read", () => {
  for (const row of fixture.legacyTwin) {
    expect(legacyTwin(row.canonical), row.canonical).toBe(row.twin ?? undefined);
  }
});

test("each old-form topic and its new form are each other's twins", () => {
  for (const row of fixture.canonicalTopic.filter((candidate) => candidate.legacy)) {
    expect(legacyTwin(row.canonical), row.topic).toBe(row.topic);
  }
});

test("a claimed role reads in either form", () => {
  for (const row of fixture.canonicalRole) {
    expect(canonicalRole(row.role), row.role).toEqual({
      project: row.project,
      name: row.name,
      legacy: row.legacy,
    });
  }
});

test("a topic's forms are itself and the other form of its name", () => {
  for (const row of fixture.topicForms) {
    expect(topicForms(row.topic), row.topic).toEqual(row.forms);
  }
});

test("a role claim is keyed by its bare name unless its project differs, and reads back", () => {
  for (const row of fixture.roleClaimKey) {
    expect(roleClaimKey(row.project, row.role), `${row.project} ${row.role}`).toBe(row.key);
    expect(parseRoleClaimKey(row.key), row.key).toEqual({ project: row.project, role: row.role });
  }
});

test("an issue event's name carries its key in either form, and any other name none", () => {
  for (const row of fixture.issueEventKey) {
    expect(issueEventKey(row.subject), row.subject).toEqual(
      row.ok ? { key: row.key, legacy: row.legacy } : undefined
    );
  }
});

test("a claim's project is its role's, or the one it asks for when the name has none", () => {
  for (const row of fixture.claimProject) {
    const answer = claimProject(row.role, row.requested);
    if (row.error === true) {
      expect(answer, `${row.role} asking for ${row.requested}`).toBeInstanceOf(Error);
      continue;
    }
    expect(answer, `${row.role} asking for ${row.requested}`).toBe(row.project as string);
  }
});

test("a private name's public form is the name its wrapper holds, and every other name is its own", () => {
  const issue = "notifications.dispatch.issue.PRIV.PRIV-7.comment.created";
  expect(publicForm(`private.PRIV.${issue}`)).toBe(issue);
  for (const name of [
    issue,
    "envoy.private.direct_send.ses_a",
    `private.*.${issue}`,
    `private.priv.${issue}`,
    "private.PRIV.notifications.",
    "private.PRIV.other.PRIV",
    "private.PRIV",
  ]) {
    expect(publicForm(name)).toBe(name);
  }
});

test("a record's subject names its project, issue and type, privately only under that project", () => {
  const record = "notifications.dispatch.record.PRIV.OTHER-7.step.recorded";
  const parts = { project: "PRIV", issueKey: "OTHER-7", eventType: "step.recorded" };
  expect(dispatchRecordSubjectParts(record)).toEqual(parts);
  expect(dispatchRecordSubjectParts(`private.PRIV.${record}`)).toEqual(parts);
  for (const subject of [
    `private.OTHER.${record}`,
    `private.*.${record}`,
    `private.PRIV.${record}.extra`,
    "private.PRIV.notifications.dispatch.record.PRIV.*.step.recorded",
    "private.PRIV.notifications.dispatch.record.PRIV.PRIV-7.issue.updated",
    "private.PRIV.notifications.dispatch.issue.PRIV.PRIV-7.step.recorded",
  ]) {
    expect(dispatchRecordSubjectParts(subject), subject).toBeUndefined();
  }
});
