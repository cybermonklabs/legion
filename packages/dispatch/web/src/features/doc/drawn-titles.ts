import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import type {
  ReferenceTarget as EditorReferenceTarget,
  ReferenceCandidate,
  ReferenceTitles,
} from "@legion/proof-editor/reference-titles";

import type { ReferenceTarget } from "../../api/types";
import { statusGlyphElement } from "../../components/list/status-glyph";
import { issueReferenceName } from "../refs/issue-reference-name";
import type { ReferenceName as PlainReferenceName } from "../refs/markdown-engine";
import type { SeededNames } from "../refs/plain-text";
import { type CitedPost, citedPostName, citesPost } from "../refs/post-citation";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { NAMES_TEXT } from "../refs/reference-names";
import {
  type DispatchReferenceRoute,
  issueOfRoute,
  referencedArtifact,
  shortForm,
} from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { readTextCandidates, readTextReferences } from "../refs/text-references";

/**
 * What the documents' editor draws over each reference its text holds (`DocumentReferences`), as
 * pure functions of what was read of the references, so a text whose references a page's own
 * read already answered draws each one's title from that read, before its editor is built and in
 * the editor alike (`referenceSeed`), with no read of its own.
 */

/** One reference the editor's text holds, as the host resolved it. */
export interface ResolvedReference {
  /** The key the editor offered it by. */
  readonly words: string;
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly length: number | undefined;
  /** Whether the editor offered it as a party's mention, which reads as the mention sign and the
   *  party's name and is answered in `EditorReferences.mentions`. */
  readonly mention: boolean;
  /** Whether its words are an address of its target, rather than a bare key or a `#id`
   *  (`TextReferenceForm`): only an address reads a post as its citation (`useReferenceLabel`). */
  readonly address: boolean;
}

/** What one reference's target answered: its current name where its words are its address
 *  (`title`), where they point at it by other words, a bare key or a `#id` (`pointer`), an
 *  issue's status, and whether Dispatch answered that it exists with no name of its own - a
 *  session it holds a record of that the registry does not name. */
export interface ReferenceName {
  readonly title: string | undefined;
  readonly pointer: string | undefined;
  readonly status: string | undefined;
  readonly known: boolean;
}

/** What the editor draws over `resolved`, or undefined while it draws nothing. An issue - its
 *  own address or a tab of its page (`issueOfRoute`) - reads as its status mark and its key, as a
 *  rendered body draws it (`RefLink`), with its key, its status's words and its title as its
 *  accessible name (`issueReferenceName`), and a mention as a rendered body draws one
 *  (`@legion/contracts`'s `mentionDrawn`): the mention sign and the party's name. A target Dispatch
 *  answered exists with no title of its own - a session it holds a record of that the registry does
 *  not name - is drawn as a link in the words of its reference, as a comment draws it, and its
 *  mention as the sign and the session's short form, so its author's words never pass for a current
 *  name; every other target is drawn once its title answers, and never without one. */
export function drawnTitle(
  { address, mention, reference, route }: ResolvedReference,
  name: ReferenceName | undefined
): Pick<EditorReferenceTarget, "label" | "status" | "title"> | undefined {
  const title = name?.title;
  if (mention) {
    const drawn = name === undefined ? undefined : mentionDrawn(name, shortForm(route));
    return drawn === undefined ? undefined : { title: drawn };
  }
  const key = issueOfRoute(route);
  if (key !== undefined) {
    const status = name?.status;
    return title === undefined || status === undefined
      ? undefined
      : { label: issueReferenceName(key, status, title), status, title: key };
  }
  const drawn = address ? title : name?.pointer;
  if (drawn !== undefined) {
    return { title: drawn };
  }
  return name?.known === true ? { title: reference } : undefined;
}

/** The title the editor draws over `resolved` (`drawnTitle`), with the address it opens - none
 *  for a person, who opens no page (R5) - and how many of its characters it stands for; undefined
 *  while it draws none. */
export function drawnTarget(
  resolved: ResolvedReference,
  name: ReferenceName | undefined
): EditorReferenceTarget | undefined {
  const drawn = drawnTitle(resolved, name);
  return drawn === undefined
    ? undefined
    : {
        ...drawn,
        href: resolved.route.kind === "person" ? undefined : resolved.reference,
        length: resolved.length,
      };
}

/** The one reader's candidates in one text block's text, as the editor's plugin asks for them
 *  (`EditorReferences.scan`): every candidate it finds, resolved or not, keyed by its words, so
 *  facts the editor never sees cannot change where a candidate is. One function, so every host
 *  hands the editor the same reader and a text drawn before its editor is built finds the same
 *  candidates. */
export function scanReferences(text: string): readonly ReferenceCandidate[] {
  return readTextReferences(text).references.map((reference) => ({
    end: reference.end,
    key: reference.text,
    start: reference.start,
  }));
}

/** What a page's read answered for a text's references (`referenceSeed`): the title the editor
 *  draws over each candidate it answers, before its editor is built and in the editor alike. */
export interface ReferenceSeed {
  /** What the editor draws over the candidate whose words are `key` (`scanReferences`), where the
   *  read answered it: its title, or `null` for a reference it answered that draws as its words -
   *  one nothing answers to, or one with no title - and undefined for one it did not answer, which
   *  the editor reads itself. A mention is never answered: its party is named from the agent
   *  registry and the people the page holds. */
  readonly answer: (key: string) => EditorReferenceTarget | null | undefined;
  /** The same answers as a text drawn before its editor is built takes them
   *  (`@legion/proof-editor/reference-titles`'s `serializeWithTitles`). */
  readonly titles: ReferenceTitles;
}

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
