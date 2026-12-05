import type { QueryObserverResult } from "@tanstack/react-query";

import { artifactVersionPath, isArtifactDeleted } from "../../api/client";
import type { IssueReferenceSummaryDocument, ReferenceTarget } from "../../api/types";
import { actorLabelText } from "./AgentName";
import { deletedLineText, type PostDeletion, postDeletion } from "./post-marks";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  type ReferencedArtifact,
  referencedArtifact,
} from "./routes";

/**
 * The one rule for what a picture of an artifact draws, which every surface that draws one reads
 * through: the thumbnail a link draws beside its words (`RefLink`, through `useReferenceTarget`'s
 * `picture`), the picture a rendered body embeds (`DispatchPicture`) and the one the document
 * editor embeds (its node view, `doc/picture-view.ts`, through `watchPicturePath`). Each surface
 * makes its own reads, as a hook or as an observer, and hands their answers here.
 *
 * The browser keeps a version's bytes for a year (the server's `versionCacheControl`), and draws
 * them from that copy with no request once a page sets `src` to their route, the bytes of a
 * version deleted since among them. So no `src` is set until the reads a picture rests on answer
 * that the artifact and the version stand, nor while one of them holds an answer that may be from
 * before a delete (`holdsBack`).
 */

/** An artifact as the summary that lists it answers it, as much of it as a picture reads: the
 *  issue's summary, the project document's, or a conversation's artifact read. */
export type PictureArtifact = Pick<
  IssueReferenceSummaryDocument,
  "kind" | "latest_version" | "name"
>;

/** What a picture shows (`pictureState`): the bytes route to draw (`src`), undefined while the
 *  picture waits on a read, for a deleted artifact or version, and for one that is no picture;
 *  the mark of the delete of the artifact or of the version the picture pins (`deleted`), null
 *  while no read answers one; and the words the link drawn in its place reads (`label`): the
 *  deleted line for a deleted one, else the artifact's name once its summary lists it or, for a
 *  picture that reads no summary, once the names read of its address answers it. */
export interface WatchedPicture {
  readonly src: string | undefined;
  readonly deleted: PostDeletion | null;
  readonly label?: string;
}

/** What the reads a picture rests on answer, which `pictureState` draws it by. */
export interface PictureReads {
  /** The artifact the reference names - of an issue, a project or an agent's conversation - and
   *  the version it pins, undefined for its latest. */
  readonly named: ReferencedArtifact;
  /** Whether the picture is one a text embeds (`![…](dispatch://…)`), which a rendered body and
   *  the document editor draw, rather than the thumbnail a link draws beside its words. An
   *  embedded picture pinned to a version draws that version's bytes whatever the artifact
   *  holds, since its author embedded them as a picture: bytes the browser cannot draw fail to
   *  load, and the picture then reads as its link. A thumbnail, and any picture of the latest
   *  version, draws an image's bytes alone, by its summary. */
  readonly embedded: boolean;
  /** The artifact as its summary lists it, undefined while that read has not answered, where it
   *  lists no artifact at the address, and for a picture that reads no summary. */
  readonly summary: PictureArtifact | undefined;
  /** Whether that summary answers the artifact deleted (`summaryAnswersDeleted`). */
  readonly summaryDeleted: boolean;
  /** The names read's member for the picture's address (`GET /api/v1/reference-targets`,
   *  `pictureNamesAddress` for a picture a text embeds): whether the artifact stands, and the mark
   *  of a delete of it, or of the version a pinned address names. Undefined while that read has
   *  not answered, and for a picture that makes none. */
  readonly target: ReferenceTarget | undefined;
  /** Whether a read the picture rests on holds an answer that may be from before a delete
   *  (`holdsBack`). */
  readonly held: boolean;
}

/**
 * What a picture draws, by what the reads it rests on answer (`PictureReads`):
 *
 * - where the names read answers the mark of a delete of the artifact, or of the version the
 *   picture pins, no picture, and the deleted line for its link;
 * - a conversation's artifact, which no delete marks, is drawn at once from what its reference
 *   names, whatever its reads hold;
 * - any other artifact draws nothing while a read it rests on is held, while its summary answers
 *   it deleted, and, for a picture pinned to a version, until the names read of that version has
 *   answered it standing;
 * - the version drawn is the one the picture pins, else the latest its summary lists, and it is
 *   drawn where its bytes are a picture: a version an embedded picture pins whatever it holds,
 *   and any other only where the summary lists an image.
 *
 * Its answer is plain data, which a caller outside React compares whole with the one before
 * (`watchPicturePath`), so a field added to it is compared with the rest.
 */
export function pictureState(reads: PictureReads): WatchedPicture {
  const { embedded, named, summary, target } = reads;
  const deleted = target?.kind === "artifact" ? postDeletion(target) : null;
  if (deleted !== null) {
    return { deleted, label: deletedLineText(deleted, { label: actorLabelText }), src: undefined };
  }
  const pinned = named.version !== undefined;
  const standing =
    "session" in named.owner ||
    (!reads.held && !reads.summaryDeleted && (!pinned || (target !== undefined && !target.gone)));
  const drawable = (embedded && pinned) || summary?.kind === "image";
  const version = named.version ?? summary?.latest_version ?? undefined;
  return {
    deleted: null,
    label: summary?.name ?? target?.name,
    src:
      standing && drawable && version !== undefined
        ? artifactVersionPath(named.owner, named.slug, version)
        : undefined,
  };
}

/**
 * Whether a read a picture rests on holds the picture's bytes back after this look at the read
 * (`read`), given whether it held them before it (`held`); the picture's first look at a read
 * starts from whether the read was stale then (`isStale`). A summary or a names read is never
 * stale by its age (`EVENT_FRESH`), so only an event's refresh marks it (`refreshQueries`), an
 * `artifact.removed` among them, and one that nothing observes stays marked until a picture
 * observes it, and then hands its answer, which may be from before a delete, to the picture's
 * first renders while it reads it again. So a read that was stale when the picture first looked at
 * it holds the picture back until a fetch of it since has succeeded: a fetch that failed keeps
 * the answer it would have replaced, and TanStack counts it a fetch after the mount all the same
 * (`isFetchedAfterMount`), so the picture is still held. Once let go the read stays so: one an
 * event marks stale after that holds nothing back, so a picture already drawn stays until the
 * refetch lands, and an answer then that the image is deleted takes it down, as any other event's
 * does.
 */
export function holdsBack(
  held: boolean,
  read: Pick<QueryObserverResult, "isFetchedAfterMount" | "isSuccess">
): boolean {
  return held && !(read.isFetchedAfterMount && read.isSuccess);
}

/** Whether the summary read that lists a picture's artifact answers it deleted: it has answered
 *  and lists no artifact at the address (`listed` undefined), as an issue's summary leaves a
 *  deleted file out, or its last fetch was refused `410 ARTIFACT_DELETED`, as a project
 *  document's is, which TanStack keeps the answer before the refusal beside as the read's data.
 *  False while it has not answered, and for a picture that reads no summary. */
export function summaryAnswersDeleted(
  read: { readonly data: unknown; readonly error: unknown } | undefined,
  listed: PictureArtifact | undefined
): boolean {
  return (
    read !== undefined &&
    (isArtifactDeleted(read.error) || (read.data !== undefined && listed === undefined))
  );
}

/** The address whose names read a picture a text embeds makes (`PictureReads.target`), or
 *  undefined where it makes none: the reference as the text writes it, its version kept, for an
 *  artifact a delete can mark, where it pins a version, whose mark the read answers beside the
 *  artifact's, or where its summary answers the artifact deleted (`summaryDeleted`), whose mark
 *  the read answers in the summary's place. A conversation's artifact no delete marks, and a
 *  reference to no artifact is no picture of one. */
export function pictureNamesAddress(
  route: DispatchReferenceRoute,
  summaryDeleted: boolean
): string | undefined {
  const named = referencedArtifact(route);
  return named === undefined ||
    "session" in named.owner ||
    (named.version === undefined && !summaryDeleted)
    ? undefined
    : buildDispatchReference(route);
}
