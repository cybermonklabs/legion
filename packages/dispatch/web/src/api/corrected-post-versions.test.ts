import { expect, test } from "bun:test";

import { correction, readAroundAFailedRefetch } from "../__tests__/correction-feed";
import { documentRow, issueSummary } from "../features/refs/reference-fixture";
import type { ArtifactVersionText, DispatchEvent, Version } from "./types";

// The architect's ruling of 2026-11-20 09:18Z on dispatch://INFRA-1523: an accept names the
// document version it makes after the comment's body, and the comment's delete renames that
// version on the server (`renameAcceptedVersion` in `api/comment_delete.go`). Every cached answer
// that holds the version's name draws it - the document's list of versions
// (`["artifact", id, "versions"]`) and each read of that version alone - and none shows an error
// when its refetch fails, so each kept the comment's words as the version's name. The delete's
// event names the version and the name it took (`renamed_version`), and the feed writes that name
// into each (`markCorrectedPost`). A document's own read, a project document's read by its slug
// and the issue's details carry no version's name on `/api/v2`, so the feed leaves them as they
// are.

const COMMENT = "6f7a8b9c-0d1e-4f2a-8b3c-4d5e6f7a8b9c";
const DOCUMENT = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d";
/** The comment's words, which the accept of its suggestion named version 2 after. */
const WORDS = "zarquonversionbody";
const NAMED_AFTER_THE_BODY = `Say it slower, ${WORDS}.`;
/** The name the delete gave version 2: the accepted suggestion's quote and replacement. */
const RENAMED = 'Accepted suggestion: "quick" → "slow"';

/** The document's versions as the list answers them before the delete: version 2, the accept's,
 *  named after the comment's body. */
function versionList(): Version[] {
  return [
    { authors: [], created_at: "2026-11-19T00:00:00Z", named: false, number: 1, summary: null },
    {
      authors: [],
      created_at: "2026-11-19T01:00:00Z",
      named: true,
      number: 2,
      summary: NAMED_AFTER_THE_BODY,
    },
  ];
}

/** The comment's delete as the feed carries it: the comment anchored on the document, and the
 *  version the delete renamed. */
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

test("a version a comment's delete renamed takes its new name in the document's list of versions, whose refetch fails", async () => {
  const read = await readAroundAFailedRefetch(
    ["artifact", DOCUMENT, "versions"],
    versionList(),
    deleteEvent(),
    (cached) => cached?.map((version) => version.summary)
  );
  expect({ after: read.after, before: read.before }).toEqual({
    after: [null, RENAMED],
    before: [null, NAMED_AFTER_THE_BODY],
  });
  expect(read.kept).not.toContain(WORDS);
});

// The reads that list no version - the document's own, a project document's by its slug, and the
// issue's details with its documents - carry the newest version's number and no name, so a delete
// that renamed a version has nothing to write into them, and a refetch that fails leaves each as
// the read answered it.
test("a version a comment's delete renamed leaves the reads that list no version as they were, whose refetch fails", async () => {
  const document = documentRow({
    id: DOCUMENT,
    issue_key: "CORE-1",
    name: "spec.md",
    primary: true,
    ref_key: "CORE-1/spec",
    slug: "spec",
    version_count: 2,
  });
  const project = documentRow({
    id: DOCUMENT,
    name: "notes.md",
    ref_key: "CORE/notes",
    slug: "notes",
    version_count: 2,
  });
  const issue = issueSummary({ artifacts: [document], key: "CORE-1", title: "Core" });
  const projectEvent = {
    ...deleteEvent({ artifact_id: DOCUMENT, issue_key: null }),
    artifact_id: DOCUMENT,
    issue_key: null,
  } as unknown as DispatchEvent;
  const reads: [readonly unknown[], unknown, DispatchEvent][] = [
    [["artifact", DOCUMENT], document, deleteEvent()],
    [["artifact-ref", "CORE/notes"], project, projectEvent],
    [["issue", "CORE-1"], issue, deleteEvent()],
  ];
  for (const [queryKey, answer, event] of reads) {
    const read = await readAroundAFailedRefetch(queryKey, answer, event, (cached) => cached);
    expect({ after: read.after, queryKey }).toEqual({ after: answer, queryKey });
    // The cache still holds the answer exactly as the read gave it: no field of it was written.
    expect(read.kept).toBe(JSON.stringify(answer));
  }
});

// A read of one version - the version view's and the compare's (`["artifact", id, "version", n]`),
// and a reference's pinned version (`artifactTextQuery`, `["artifact", id, n]`) - carries that
// version's name beside its text.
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
