import type {
  ReferenceTarget as EditorReferenceTarget,
  ReferenceTitles,
} from "@legion/proof-editor/reference-titles";

import type { ReferenceTarget } from "../../api/types";
import { statusGlyphElement } from "../../components/list/status-glyph";
import {
  drawnTarget,
  type ReferenceName,
  type ReferenceSeed,
  scanReferences,
} from "../doc/drawn-titles";
import type { ReferenceName as PlainReferenceName } from "../refs/markdown-engine";
import type { SeededNames } from "../refs/plain-text";
import { type CitedPost, citedPostName, citesPost } from "../refs/post-citation";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { NAMES_TEXT } from "../refs/reference-names";
import { type DispatchReferenceRoute, issueOfRoute, referencedArtifact } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { readTextCandidates, readTextReferences } from "../refs/text-references";

/** A name `seededName` leaves to the editor's own reads: a kind of target whose title the read of
 *  references does not answer as the editor's reads would. */
const UNSEEDED = "unseeded";

/**
 * The name the editor's reads would answer for `route` (`ReferenceTitle`, `useReferenceLabel`),
 * from `member`, the read of references' answer for it: an issue's title and status; a post
 * written as its address by its citation (`citedPostName`), its author and the actor of its delete
 * named as the names store names them (`NAMES_TEXT`), ` · edited` where its author edited it and
 * the deleted line where they deleted it, and none for a block of a deleted post; a whole
 * document by its name, or by the deleted line where a delete marked it. Undefined for a target
 * the read answered gone or ambiguous, which draws as its words, as the editor's reads leave one
 * Dispatch answered does not exist; `UNSEEDED` for a post pointed at by other words than its
 * address, a block of a document, a component and a party, whose titles the editor reads itself.
 */
function seededName(
  route: DispatchReferenceRoute,
  address: boolean,
  member: ReferenceTarget
): ReferenceName | undefined | typeof UNSEEDED {
  if (member.gone || member.ambiguous === true) return undefined;
  const named = (title: string | undefined): ReferenceName => ({
    known: false,
    pointer: title,
    status: member.status,
    title,
  });
  if (issueOfRoute(route) !== undefined) {
    return member.kind === "issue" ? named(member.name === "" ? undefined : member.name) : UNSEEDED;
  }
  const deleted = postDeletion(member);
  if (citesPost(route)) {
    if (!address) return UNSEEDED;
    if (deleted !== null && referenceTargetKind(route) === "block") return undefined;
    const cited: CitedPost = {
      ...(member.author === undefined ? {} : { author: member.author }),
      ...(member.ask_part === undefined ? {} : { askPart: member.ask_part }),
      ...(member.document_name === undefined || member.document_name === ""
        ? {}
        : { documentName: member.document_name }),
    };
    return named(
      citedPostName(route, cited, NAMES_TEXT, {
        deleted,
        edited: (member.edited_at ?? null) !== null,
      })
    );
  }
  if (referencedArtifact(route) !== undefined) {
    return named(
      deleted !== null
        ? deletedLineText(deleted, NAMES_TEXT)
        : member.name === ""
          ? undefined
          : member.name
    );
  }
  return UNSEEDED;
}

/** The answer for no key at all: every candidate draws as its words. */
const NO_ANSWERS: ReferenceTitles["mentions"] = { get: () => undefined };

/**
 * What the editor draws over each reference of a text whose references a page's read already
 * answered, each member as GET /api/v1/reference-targets answers one (the priorities read's
 * `description_references`). A candidate is read as the editor's host reads it
 * (`DocumentReferences`): its words on their own by the one reader (`readTextCandidates`), with
 * each issue key the read answered taken as an issue's (the fact the editor's own summary read
 * would answer), and matched to the member whose reference reads the same. Its title is then the
 * one the editor's reads would draw (`seededName`, `drawnTarget`), so nothing the editor draws over
 * the text changes once it is built; and since the read answered it, the editor reads it no more.
 * Undefined where the read answered no reference.
 */
export function referenceSeed(
  members: readonly ReferenceTarget[] | undefined
): ReferenceSeed | undefined {
  if (members === undefined || members.length === 0) return undefined;
  const byReference = new Map<string, ReferenceTarget>();
  const issues: string[] = [];
  for (const member of members) {
    const [read] = readTextReferences(member.ref).references;
    if (read?.reference === undefined || read.route === undefined) continue;
    byReference.set(read.reference, member);
    const key = member.kind === "issue" ? issueOfRoute(read.route) : undefined;
    if (key !== undefined) issues.push(key);
  }
  const answered = new Map<string, EditorReferenceTarget | null | undefined>();
  const answer = (key: string): EditorReferenceTarget | null | undefined => {
    if (answered.has(key)) return answered.get(key);
    const [reference] = readTextCandidates([key], { issues }).references;
    let target: EditorReferenceTarget | null | undefined;
    if (reference?.reference === undefined || reference.route === undefined) {
      target = undefined;
    } else {
      const member = byReference.get(reference.reference);
      const address = reference.form === "address";
      const name = member === undefined ? UNSEEDED : seededName(reference.route, address, member);
      target =
        name === UNSEEDED
          ? undefined
          : (drawnTarget(
              {
                address,
                length: reference.named,
                mention: false,
                reference: reference.reference,
                route: reference.route,
                words: reference.text,
              },
              name
            ) ?? null);
    }
    answered.set(key, target);
    return target;
  };
  return {
    answer,
    titles: {
      mentions: NO_ANSWERS,
      scan: scanReferences,
      statusMark: statusGlyphElement,
      targets: { get: answer },
    },
  };
}

/**
 * What a one-line excerpt of a text reads each of its references by where a page's read already
 * answered them (`PlainText`'s `names`), each member as GET /api/v1/reference-targets answers one
 * (the priorities read's `description_references`): the name the editor's seed draws for it
 * (`seededName`), by the member's own reference, which is an address, so a post reads as its
 * citation; `null` for one the read answered gone, ambiguous or with no name, which reads as the
 * words its author wrote. A kind the seed leaves to the editor's own reads is left out, and the
 * line reads it itself. Undefined where the read answered no reference.
 */
export function plainReferenceNames(
  members: readonly ReferenceTarget[] | undefined
): SeededNames | undefined {
  if (members === undefined || members.length === 0) return undefined;
  const names = new Map<string, PlainReferenceName | null>();
  for (const member of members) {
    const [read] = readTextReferences(member.ref).references;
    if (read?.reference === undefined || read.route === undefined) continue;
    const name = seededName(read.route, true, member);
    if (name === UNSEEDED) continue;
    names.set(
      read.reference,
      name?.title === undefined
        ? null
        : {
            mention: undefined,
            name: name.title,
            pointer: name.pointer,
            ...(name.status === undefined ? {} : { status: name.status }),
          }
    );
  }
  return names;
}
