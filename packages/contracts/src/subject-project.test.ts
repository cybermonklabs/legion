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
  privateRecordFilter,
  privateSubject,
  publicForm,
  roleClaimKey,
  roleProject,
  splitPrivate,
  subjectProject,
  topicForms,
} from "./subject-project";

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/subject-project.json"), "utf8")
) as {
  privateSubjects: { subject: string; project: string; public: string }[];
  recordSubjects: { subject: string; project: string; issue: string; type: string }[];
  privateRecordFilters: { topic: string; filter: string }[];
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

test("private wrappers preserve routing identity without becoming topic twins", () => {
  for (const row of fixture.privateSubjects) {
    expect(splitPrivate(row.subject), row.subject).toEqual(
      row.project === "" ? undefined : { project: row.project, subject: row.public }
    );
    expect(publicForm(row.subject)).toBe(row.public || row.subject);
    expect(topicForms(row.subject)).toEqual([row.subject]);
    if (row.project !== "") {
      expect(privateSubject(row.project, row.public)).toBe(row.subject);
    }
  }
});

test("record subjects validate the wrapper and stored project without guessing from the issue key", () => {
  for (const row of fixture.recordSubjects) {
    expect(dispatchRecordSubjectParts(row.subject), row.subject).toEqual(
      row.project === ""
        ? undefined
        : { project: row.project, issueKey: row.issue, eventType: row.type }
    );
  }
});

test("canonical record interests cover private routing before a visibility change", () => {
  for (const row of fixture.privateRecordFilters) {
    expect(privateRecordFilter(row.topic), row.topic).toBe(row.filter || undefined);
  }
});
