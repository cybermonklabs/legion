import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import type {
  ReferenceTarget as EditorReferenceTarget,
  ReferenceCandidate,
  ReferenceTitles,
} from "@legion/proof-editor/reference-titles";

import { issueReferenceName } from "../refs/issue-reference-name";
import { type DispatchReferenceRoute, issueOfRoute, shortForm } from "../refs/routes";
import { readTextReferences } from "../refs/text-references";

/**
 * What a document editor draws over each reference its text holds (`DocumentReferences`).
 * These functions also draw titles already answered by a priority's description read.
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
