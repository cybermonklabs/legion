import type { ReferenceTarget } from "@legion/contracts";
import type {
  ReferenceTarget as EditorReferenceTarget,
  ReferenceTitles,
} from "@legion/proof-editor/reference-titles";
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

const UNSEEDED = "unseeded";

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

const NO_ANSWERS: ReferenceTitles["mentions"] = { get: () => undefined };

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
