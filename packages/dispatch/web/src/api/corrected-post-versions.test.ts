import { expect, test } from "bun:test";
import type { Artifact, ArtifactVersionText, DispatchEvent, IssueDetails } from "@legion/contracts";
import type { PageOfVersion } from "@legion/contracts/dispatch-api-v2";
import type { InfiniteData } from "@tanstack/react-query";
import { correction, readAroundAFailedRefetch } from "../__tests__/correction-feed";

const COMMENT = "6f7a8b9c-0d1e-4f2a-8b3c-4d5e6f7a8b9c";
const DOCUMENT = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d";
const WORDS = "zarquonversionbody";
const NAMED_AFTER_THE_BODY = `Say it slower, ${WORDS}.`;
const RENAMED = 'Accepted suggestion: "quick" → "slow"';

function documentRead(more: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-11-19T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: DOCUMENT,
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec",
    session_id: null,
    slug: "spec",
    versions: [
      { authors: [], created_at: "2026-11-19T00:00:00Z", named: false, number: 1, summary: null },
      {
        authors: [],
        created_at: "2026-11-19T01:00:00Z",
        named: true,
        number: 2,
        summary: NAMED_AFTER_THE_BODY,
      },
    ],
    ...more,
  } as Artifact;
}

function deleteEvent(payload: Record<string, unknown> = {}): DispatchEvent {
  return correction("comment", COMMENT, false, {
    anchor: {
      artifact_id: DOCUMENT,
      block_id: null,
      mark_id: COMMENT,
      orphaned: true,
      quote: "quick",
      version: 1,
    },
    renamed_version: { artifact_id: DOCUMENT, number: 2, summary: RENAMED },
    ...payload,
  });
}

const versionNames = (document: Pick<Artifact, "versions"> | undefined) =>
  document?.versions?.map((version) => version.summary);

test("a version a comment's delete renamed takes its new name in the issue's details, whose refetch fails", async () => {
  const issue = {
    artifacts: [documentRead()],
    key: "CORE-1",
    updated_at: "2026-11-19T01:00:00Z",
  } as unknown as IssueDetails;
  const read = await readAroundAFailedRefetch(["issue", "CORE-1"], issue, deleteEvent(), (cached) =>
    versionNames(cached?.artifacts?.[0])
  );
  expect({ after: read.after, before: read.before }).toEqual({
    after: [null, RENAMED],
    before: [null, NAMED_AFTER_THE_BODY],
  });
  expect(read.kept).not.toContain(WORDS);
});

test("a version a comment's delete renamed takes its new name in the document's own read, whose refetch fails", async () => {
  const read = await readAroundAFailedRefetch(
    ["artifact", DOCUMENT],
    documentRead(),
    deleteEvent(),
    versionNames
  );
  expect({ after: read.after, before: read.before }).toEqual({
    after: [null, RENAMED],
    before: [null, NAMED_AFTER_THE_BODY],
  });
  expect(read.kept).not.toContain(WORDS);
});

test("a version a comment's delete renamed takes its new name in the pages of a project document's versions, whose refetch fails", async () => {
  const versions: InfiniteData<PageOfVersion> = {
    pageParams: [0],
    pages: [{ items: documentRead().versions, limit: 50, offset: 0, total: 2 }],
  };
  const event = {
    ...deleteEvent({ artifact_id: DOCUMENT, issue_key: null }),
    artifact_id: DOCUMENT,
    issue_key: null,
  } as unknown as DispatchEvent;
  const read = await readAroundAFailedRefetch(
    ["artifact", DOCUMENT, "versions"],
    versions,
    event,
    (cached) => cached?.pages[0]?.items?.map(({ summary }) => summary)
  );
  expect({ after: read.after, before: read.before }).toEqual({
    after: [null, RENAMED],
    before: [null, NAMED_AFTER_THE_BODY],
  });
  expect(read.kept).not.toContain(WORDS);
});

test("a version a comment's delete renamed takes its new name in each read of that version alone, whose refetch fails", async () => {
  const version = {
    authors: [],
    created_at: "2026-11-19T01:00:00Z",
    markdown: "The slow brown fox\n",
    named: true,
    number: 2,
    summary: NAMED_AFTER_THE_BODY,
  } as ArtifactVersionText;
  for (const queryKey of [
    ["artifact", DOCUMENT, "version", 2],
    ["artifact", DOCUMENT, 2],
  ]) {
    const read = await readAroundAFailedRefetch(
      queryKey,
      version,
      deleteEvent(),
      (cached) => cached?.summary
    );
    expect({ after: read.after, before: read.before, queryKey }).toEqual({
      after: RENAMED,
      before: NAMED_AFTER_THE_BODY,
      queryKey,
    });
    expect(read.kept).not.toContain(WORDS);
  }
});
