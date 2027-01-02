import { expect, test } from "bun:test";
import { readTreeTexts } from "./answers";
import type { TreeRecords } from "./collect";
import type { IssueRecord } from "./dispatch";

const at = "2026-01-01T00:00:00Z";
const origin = "https://dispatch.example.test";

function issue(key: string): IssueRecord {
  return {
    key,
    title: `Title of ${key}`,
    parent: null,
    assignee: null,
    status: "in_progress",
    createdAt: Date.parse(at),
    ref: { label: key, href: `${origin}/issues/${key}` },
    closes: [],
    statusChanges: [],
    asks: [],
    versions: [],
    approvals: [],
    comments: [],
    assignees: [],
    work: [],
    pulls: [],
    children: [],
    sessions: [],
    claims: [],
    repository: "acme/app",
  };
}

const records = (...keys: string[]): TreeRecords => ({
  issues: new Map(keys.map((key) => [key, issue(key)])),
  pulls: new Map(),
  unknowns: [],
});

const comment = (key: string) => ({
  id: `c-${key}`,
  issue_key: key,
  author: { kind: "session", id: "session-1" },
  body: "#7 waits for its base to merge.",
  created_at: at,
  deleted_at: null,
  ask_id: null,
  reply_to: null,
});

// Fails if an issue whose comments could not be read counts as one without comments, or a bare
// `#n` is not read as the issue's own repository's pull request.
test("each issue's comments are read; one that could not be read is an unknown, not an issue without comments", async () => {
  const asked: string[] = [];
  const read = await readTreeTexts(
    records("DEMO-1", "DEMO-2"),
    async (path) => {
      asked.push(path);
      if (path === "/api/v1/issues/DEMO-1/comments") return [comment("DEMO-1")];
      throw new Error("Dispatch refused /api/v1/issues/DEMO-2/comments");
    },
    origin,
    new AbortController().signal,
    () => undefined
  );
  expect(asked.sort()).toEqual([
    "/api/v1/issues/DEMO-1/comments",
    "/api/v1/issues/DEMO-2/comments",
  ]);
  expect(read.texts.map((text) => [text.issue, text.pulls])).toEqual([["DEMO-1", ["acme/app#7"]]]);
  expect([...read.unread.keys()]).toEqual(["DEMO-2"]);
});
