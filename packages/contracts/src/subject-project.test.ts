import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  canonicalRole,
  canonicalTopic,
  claimProject,
  dispatchRecordSubjectParts,
  issueEventKey,
  issueProject,
  legacyTwin,
  parseRoleClaimKey,
  perSessionForm,
  publicForm,
  roleClaimKey,
  roleProject,
  splitPrivate,
  subjectProject,
  topicForms,
  underPerSessionFormPrefix,
} from "./subject-project";

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/subject-project.json"), "utf8")
) as {
  privateSubjects: { subject: string; project: string; public: string }[];
  recordSubjects: { subject: string; project: string; issue: string; type: string }[];
  issueProject: { key: string; project: string; ok: boolean }[];
  roleProject: { role: string; project: string }[];
  subjectProject: { subject: string; project: string; repo: string; ok: boolean }[];
  perSessionForm: { subject: string; prefix: boolean; kind?: string; session?: string }[];
  perSessionFormBound: {
    fill: string;
    repeat: number;
    bytes: number;
    kind?: string;
    session?: string;
  }[];
  perSessionFormSessionBound: {
    subject: string;
    fill: string;
    repeat: number;
    kind?: string;
  }[];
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

test("a per-session form names its session only when it is well formed", () => {
  const forms = fixture.perSessionForm.map(
    (row) =>
      row.kind ??
      (row.prefix ? "under a form's prefix that names no session" : "outside every form's prefix")
  );
  expect([...new Set(forms)]).toEqual(
    expect.arrayContaining([
      "dispatch",
      "merge_state",
      "broker_wake",
      "notice",
      "under a form's prefix that names no session",
      "outside every form's prefix",
    ])
  );
  expect({
    named: fixture.perSessionFormBound.some((row) => row.kind !== undefined),
    unnamed: fixture.perSessionFormBound.some((row) => row.kind === undefined),
  }).toEqual({ named: true, unnamed: true });
  for (const row of fixture.perSessionForm) {
    expect({ subject: row.subject, prefix: underPerSessionFormPrefix(row.subject) }).toEqual({
      subject: row.subject,
      prefix: row.prefix,
    });
    expect<unknown>({ subject: row.subject, form: perSessionForm(row.subject) }).toEqual({
      subject: row.subject,
      form: row.kind === undefined ? undefined : { kind: row.kind, session: row.session },
    });
  }
  for (const row of fixture.perSessionFormBound) {
    const subject = `notifications.github._._.merge_state.ses_a.acme.${row.fill.repeat(row.repeat)}.7`;
    expect(utf8Bytes(subject)).toBe(row.bytes);
    expect(underPerSessionFormPrefix(subject)).toBe(true);
    expect<unknown>(perSessionForm(subject), `${row.fill}: ${row.bytes} bytes`).toEqual(
      row.kind === undefined ? undefined : { kind: row.kind, session: row.session }
    );
    expect(subjectProject(subject)).toEqual({
      project: "",
      repo: `acme/${row.fill.repeat(row.repeat)}`,
      ok: true,
    });
  }
});

test("a per-session form names a session id up to the native bound, and none a byte past it", () => {
  const rows = fixture.perSessionFormSessionBound;
  expect({
    named: [...new Set(rows.flatMap((row) => (row.kind === undefined ? [] : [row.kind])))].sort(),
    unnamed: rows.some((row) => row.kind === undefined),
  }).toEqual({ named: ["broker_wake", "dispatch", "merge_state", "notice"], unnamed: true });
  for (const row of rows) {
    const session = row.fill.repeat(row.repeat);
    const subject = row.subject.replaceAll("{sid}", session);
    const name = `${row.subject} with a ${row.repeat}-byte session id`;
    expect(underPerSessionFormPrefix(subject), name).toBe(true);
    expect<unknown>(perSessionForm(subject), name).toEqual(
      row.kind === undefined ? undefined : { kind: row.kind, session }
    );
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

test("repeated wrappers read as one, however many there are", () => {
  const read = (wrapper: string, wraps: number, topic: string) => {
    const lead = wrapper.repeat(wraps);
    const { canonical, legacy } = canonicalTopic(lead + topic);
    const twin = legacyTwin(lead + topic);
    return {
      project: subjectProject(lead + topic),
      canonical: canonical.slice(lead.length),
      legacy,
      twin: twin?.slice(lead.length),
    };
  };
  for (const wrapper of [
    "notifications.envoy.exceptions.",
    "private.PRIV.notifications.envoy.exceptions.",
  ]) {
    for (const topic of [
      "notifications.dispatch.issue.INFRA-1.commented",
      "notifications.dispatch.issue.INFRA.INFRA-1.commented",
      "notifications.agent.ses_a",
      "notifications.role.INFRA.legion-infra-reviewer",
      "notifications.github.sjawhar.legion.pull.1",
      "notifications.envoy.kept.role.reviewer",
      "private.PRIV.notifications.dispatch.record.PRIV.PRIV-7.plan.recorded",
      "private.INFRA.notifications.dispatch.record.PRIV.PRIV-7.plan.recorded",
      "envoy.other",
      "",
    ]) {
      for (const wraps of [2, 3]) {
        expect(read(wrapper, wraps, topic), `${topic} behind ${wraps} times ${wrapper}`).toEqual(
          read(wrapper, 1, topic)
        );
      }
    }
    for (const topic of ["notifications.agent.ses_a", "notifications.agent.INFRA.ses_a"]) {
      expect(read(wrapper, 100_000, topic), `${topic} behind ${wrapper}`).toEqual(
        read(wrapper, 1, topic)
      );
    }
  }
});
