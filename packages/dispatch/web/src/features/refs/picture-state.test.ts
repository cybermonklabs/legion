import { expect, test } from "bun:test";

import { ApiError } from "../../api/client";
import type { ReferenceTarget } from "../../api/types";
import {
  holdsBack,
  type PictureReads,
  pictureNamesAddress,
  pictureState,
  summaryAnswersDeleted,
  type WatchedPicture,
} from "./picture-state";
import type { DispatchReferenceRoute, ReferencedArtifact } from "./routes";

const IMAGE = { kind: "image", latest_version: 3, name: "shot.png" } as const;
const FILE = { kind: "file", latest_version: 3, name: "notes.pdf" } as const;
const DOCUMENT = { kind: "doc", latest_version: 3, name: "notes.md" } as const;

const UNPINNED: ReferencedArtifact = {
  owner: { issue: "CORE-1" },
  slug: "shot-png",
  version: undefined,
};
const PINNED: ReferencedArtifact = { ...UNPINNED, version: 1 };
const PROJECT: ReferencedArtifact = {
  owner: { project: "CORE" },
  slug: "shot-png",
  version: undefined,
};
const CONVERSATION: ReferencedArtifact = {
  owner: { session: "ses-1" },
  slug: "face-png",
  version: 2,
};

/** The names read's member for an address whose artifact and version stand. */
const STANDING: ReferenceTarget = {
  gone: false,
  kind: "artifact",
  name: "shot.png",
  ref: "dispatch://CORE-1/artifact/shot-png@v1",
};

/** The names read's member for a deleted artifact, or a deleted version of a live one. */
const DELETED: ReferenceTarget = {
  deleted_at: "2026-12-01T10:00:00Z",
  deleted_by: { id: "alice", kind: "user" },
  gone: true,
  kind: "artifact",
  name: "shot.png",
  ref: "dispatch://CORE-1/artifact/shot-png@v1",
};

/** What a picture reads before any read has answered. */
const UNREAD = {
  embedded: false,
  held: false,
  summary: undefined,
  summaryDeleted: false,
  target: undefined,
} as const;

const DELETED_LINE: WatchedPicture = {
  deleted: { at: "2026-12-01T10:00:00Z", by: { id: "alice", kind: "user" } },
  label: "Deleted by alice",
  src: undefined,
};

/** No picture, and its link named by `label`. */
function none(label?: string): WatchedPicture {
  return { deleted: null, label, src: undefined };
}

/** The picture of `src`, its link named by `label`. */
function drawn(src: string, label?: string): WatchedPicture {
  return { deleted: null, label, src };
}

const V1 = "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1";
const V3 = "/api/v1/issues/CORE-1/artifacts/shot-png/versions/3";

// One row per state of a picture and what it reads, each as a thumbnail beside a link and as a
// picture a text embeds where the two draw differently.
const ROWS: Record<string, { readonly reads: PictureReads; readonly shows: WatchedPicture }> = {
  "an unpinned picture whose image stands draws the latest version its summary lists": {
    reads: { ...UNREAD, named: UNPINNED, summary: IMAGE },
    shows: drawn(V3, "shot.png"),
  },
  "an unpinned picture embedded in a text draws the same latest version": {
    reads: { ...UNREAD, embedded: true, named: UNPINNED, summary: IMAGE },
    shows: drawn(V3, "shot.png"),
  },
  "an unpinned picture whose image is deleted draws the deleted line": {
    reads: { ...UNREAD, named: UNPINNED, summaryDeleted: true, target: DELETED },
    shows: DELETED_LINE,
  },
  "an unpinned picture whose summary leaves the image out draws nothing before its mark is read": {
    reads: { ...UNREAD, named: UNPINNED, summaryDeleted: true },
    shows: none(),
  },
  "a pinned picture whose version stands draws that version": {
    reads: { ...UNREAD, named: PINNED, summary: IMAGE, target: STANDING },
    shows: drawn(V1, "shot.png"),
  },
  "a pinned picture embedded in a text, which reads no summary, draws its standing version, its link named by the names read":
    {
      reads: { ...UNREAD, embedded: true, named: PINNED, target: STANDING },
      shows: drawn(V1, "shot.png"),
    },
  "a pinned picture whose version is deleted draws the deleted line": {
    reads: { ...UNREAD, embedded: true, named: PINNED, summary: IMAGE, target: DELETED },
    shows: DELETED_LINE,
  },
  "a pinned picture whose version the names read answers gone with no mark draws nothing": {
    reads: { ...UNREAD, named: PINNED, summary: IMAGE, target: { ...STANDING, gone: true } },
    shows: none("shot.png"),
  },
  "a picture of a file deleted whole draws nothing while its summary answers it deleted over the answer it kept":
    {
      reads: { ...UNREAD, named: PROJECT, summary: IMAGE, summaryDeleted: true },
      shows: none("shot.png"),
    },
  "an unpinned picture draws nothing while its summary is unread": {
    reads: { ...UNREAD, embedded: true, named: UNPINNED },
    shows: none(),
  },
  "a pinned picture draws nothing while its names read is unread": {
    reads: { ...UNREAD, embedded: true, named: PINNED, summary: IMAGE },
    shows: none("shot.png"),
  },
  "an unpinned picture whose summary is held draws nothing": {
    reads: { ...UNREAD, held: true, named: UNPINNED, summary: IMAGE },
    shows: none("shot.png"),
  },
  "a pinned picture whose names read is held draws nothing, though it answered the version standing":
    {
      reads: { ...UNREAD, embedded: true, held: true, named: PINNED, target: STANDING },
      shows: none("shot.png"),
    },
  "a thumbnail of a version that is no picture draws none": {
    reads: { ...UNREAD, named: PINNED, summary: FILE, target: STANDING },
    shows: none("notes.pdf"),
  },
  "an embedded picture of a version that is no picture draws its bytes, which fail to load": {
    reads: { ...UNREAD, embedded: true, named: PINNED, summary: FILE, target: STANDING },
    shows: drawn(V1, "notes.pdf"),
  },
  "an unpinned picture of a file or a document draws none, embedded or not": {
    reads: { ...UNREAD, embedded: true, named: UNPINNED, summary: DOCUMENT },
    shows: none("notes.md"),
  },
  "an unpinned picture of another file draws none": {
    reads: { ...UNREAD, named: UNPINNED, summary: FILE },
    shows: none("notes.pdf"),
  },
  "a conversation's picture embedded in a text draws its version at once, with no read": {
    reads: { ...UNREAD, embedded: true, named: CONVERSATION },
    shows: drawn("/api/v1/agents/ses-1/artifacts/face-png/versions/2"),
  },
  "no read holds a conversation's picture back, since no delete marks it": {
    reads: { ...UNREAD, embedded: true, held: true, named: CONVERSATION },
    shows: drawn("/api/v1/agents/ses-1/artifacts/face-png/versions/2"),
  },
  "a conversation's thumbnail draws nothing while its read is unread": {
    reads: { ...UNREAD, named: CONVERSATION },
    shows: none(),
  },
  "a conversation's thumbnail of a listed image draws its version": {
    reads: { ...UNREAD, named: CONVERSATION, summary: { ...IMAGE, name: "face.png" } },
    shows: drawn("/api/v1/agents/ses-1/artifacts/face-png/versions/2", "face.png"),
  },
};

test.each(Object.entries(ROWS))("%s", (_name, row) => {
  expect(pictureState(row.reads)).toEqual(row.shows);
});

// A read that was stale when the picture first looked at it holds the picture back until a fetch
// of it since has succeeded. TanStack counts a failed fetch as one after the mount too
// (`isFetchedAfterMount`), and the failure keeps the answer it would have replaced, which may be
// from before a delete.
const HOLDS: Record<
  string,
  {
    readonly before: boolean;
    readonly read: { readonly isFetchedAfterMount: boolean; readonly isSuccess: boolean };
    readonly held: boolean;
  }
> = {
  "a read stale at the mount holds the picture back while its refetch is out": {
    before: true,
    held: true,
    read: { isFetchedAfterMount: false, isSuccess: true },
  },
  "a read stale at the mount still holds the picture back after its refetch failed": {
    before: true,
    held: true,
    read: { isFetchedAfterMount: true, isSuccess: false },
  },
  "a read stale at the mount lets the picture go once a refetch succeeded": {
    before: true,
    held: false,
    read: { isFetchedAfterMount: true, isSuccess: true },
  },
  "a read let go holds nothing back when a later refetch fails": {
    before: false,
    held: false,
    read: { isFetchedAfterMount: true, isSuccess: false },
  },
  "a read fresh at the mount holds nothing back": {
    before: false,
    held: false,
    read: { isFetchedAfterMount: false, isSuccess: true },
  },
};

test.each(Object.entries(HOLDS))("%s", (_name, row) => {
  expect(holdsBack(row.before, row.read)).toBe(row.held);
});

const SHOT = { kind: "image", latest_version: 3, name: "shot.png" };
const ARTIFACT_DELETED = new ApiError(410, { code: "ARTIFACT_DELETED", error: "deleted" });
const UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "try again" });

const SUMMARIES: Record<
  string,
  {
    readonly read: { readonly data: unknown; readonly error: unknown } | undefined;
    readonly listed: typeof SHOT | undefined;
    readonly deleted: boolean;
  }
> = {
  "an issue's summary that answered with no artifact at the address answers it deleted": {
    deleted: true,
    listed: undefined,
    read: { data: { documents: [] }, error: null },
  },
  "a summary that lists the artifact answers it standing": {
    deleted: false,
    listed: SHOT,
    read: { data: SHOT, error: null },
  },
  "a project document's summary refused 410 ARTIFACT_DELETED over the answer it kept answers it deleted":
    { deleted: true, listed: SHOT, read: { data: SHOT, error: ARTIFACT_DELETED } },
  "a summary whose refetch failed otherwise answers what it kept": {
    deleted: false,
    listed: SHOT,
    read: { data: SHOT, error: UNAVAILABLE },
  },
  "a summary that has not answered answers nothing": {
    deleted: false,
    listed: undefined,
    read: { data: undefined, error: null },
  },
  "a picture that reads no summary reads no delete in it": {
    deleted: false,
    listed: undefined,
    read: undefined,
  },
};

test.each(Object.entries(SUMMARIES))("%s", (_name, row) => {
  expect(summaryAnswersDeleted(row.read, row.listed)).toBe(row.deleted);
});

const ISSUE_SHOT: DispatchReferenceRoute = { key: "CORE-1", kind: "artifact", slug: "shot-png" };

const ADDRESSES: Record<
  string,
  {
    readonly route: DispatchReferenceRoute;
    readonly summaryDeleted: boolean;
    readonly address: string | undefined;
  }
> = {
  "a pinned picture reads the names of its address with its version": {
    address: "dispatch://CORE-1/artifact/shot-png@v1",
    route: { ...ISSUE_SHOT, version: 1 },
    summaryDeleted: false,
  },
  "an unpinned picture whose summary lists the artifact reads no names": {
    address: undefined,
    route: ISSUE_SHOT,
    summaryDeleted: false,
  },
  "an unpinned picture whose summary answers the artifact deleted reads its mark": {
    address: "dispatch://CORE-1/artifact/shot-png",
    route: ISSUE_SHOT,
    summaryDeleted: true,
  },
  "a project document's pinned picture reads its address with its version": {
    address: "dispatch://CORE/artifact/plan-png@v3",
    route: { kind: "document", project: "CORE", slug: "plan-png", version: 3 },
    summaryDeleted: false,
  },
  "a conversation's picture reads no names, since no delete marks it": {
    address: undefined,
    route: { kind: "agent-artifact", session: "ses-1", slug: "face-png", version: 2 },
    summaryDeleted: false,
  },
  "a reference to no artifact reads no names": {
    address: undefined,
    route: { id: "ask-1", key: "CORE-1", kind: "ask" },
    summaryDeleted: false,
  },
};

test.each(Object.entries(ADDRESSES))("%s", (_name, row) => {
  expect(pictureNamesAddress(row.route, row.summaryDeleted)).toBe(row.address);
});
