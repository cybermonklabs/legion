import { expect, test } from "bun:test";
import { issueDocuments } from "../features/issue/issue-documents";
import {
  artifact,
  issueDetails,
  READER_ACTOR,
} from "../features/issue-page/decisions-filter/decisions-fixtures";
import type { IssueRoute } from "../features/refs/page-routes";
import { versionsNewestFirst } from "./artifact-version";
import { documentsRead, pageIssueRead } from "./queries";
import type { Artifact, IssueDetails, Version } from "./types";

function version(number: number): Version {
  return {
    authors: [READER_ACTOR],
    created_at: `2026-11-0${number}T00:00:00Z`,
    named: false,
    number,
    summary: null,
  };
}

function withVersions(read: Artifact, numbers: readonly number[]): Artifact {
  return { ...read, versions: numbers.map(version) };
}

const SPEC = withVersions(artifact("artifact-spec", "spec", true), [1, 2]);
const VERIFICATION = withVersions(artifact("artifact-verification", "verification"), [1]);
const PLAN = withVersions(artifact("artifact-plan", "plan"), [1, 2, 3]);
const PICTURE: Artifact = {
  ...withVersions(artifact("artifact-picture", "picture-png"), [1]),
  kind: "image",
  name: "picture.png",
};

function wholeAnswer(): IssueDetails {
  return {
    ...issueDetails(),
    artifacts: [SPEC, PICTURE, VERIFICATION, PLAN],
    plan_artifact_id: PLAN.id,
    primary_artifact_id: SPEC.id,
    verification_artifact_id: VERIFICATION.id,
  };
}

const ISSUE_ROUTE: IssueRoute = { key: "CORE-1", kind: "issue" };

test("from the read with every file, Spec, Verification and Plan take their documents at the newest version, and no file stands among the documents", () => {
  const read = documentsRead(wholeAnswer());
  const { drawn } = issueDocuments(ISSUE_ROUTE, read);
  expect(drawn.spec?.id).toBe(SPEC.id);
  expect(drawn.verification?.id).toBe(VERIFICATION.id);
  expect(drawn.plan?.id).toBe(PLAN.id);
  expect(versionsNewestFirst(drawn.spec?.versions ?? null)[0]?.number).toBe(2);
  expect(versionsNewestFirst(drawn.plan?.versions ?? null)[0]?.number).toBe(3);
  expect(read.artifacts?.map(({ kind }) => kind)).toEqual(["doc", "doc", "doc"]);
  expect(read.artifacts?.map(({ version_count }) => version_count)).toEqual([2, 1, 3]);
  expect(read.artifact_count).toBe(4);
});

test("the page's one read is the read with every file, and each part sees its documents through it", () => {
  const whole = wholeAnswer();
  const options = pageIssueRead("CORE-1", true, (issue) => issue.artifacts?.map(({ id }) => id));
  expect([...options.queryKey]).toEqual(["issue", "CORE-1", "full"]);
  expect(options.select?.(whole)).toEqual([SPEC.id, VERIFICATION.id, PLAN.id]);
});

test("outside the page's one read a part reads the documents alone, as it did", () => {
  const narrow: IssueDetails = {
    ...wholeAnswer(),
    artifact_count: 4,
    artifacts: [SPEC, VERIFICATION, PLAN].map((read) => ({
      ...read,
      version_count: read.versions?.length ?? 0,
      versions: versionsNewestFirst(read.versions).slice(0, 1),
    })),
  };
  const options = pageIssueRead("CORE-1", false, (issue) => issue);
  expect([...options.queryKey]).toEqual(["issue", "CORE-1"]);
  expect(options.select?.(narrow)).toBe(narrow);
  expect(documentsRead(narrow)).toEqual(narrow);
});

test("one answer gives one view of its documents, so a part drawn again is given the same one", () => {
  const whole = wholeAnswer();
  expect(documentsRead(whole)).toBe(documentsRead(whole));
});
