import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { IDCandidate } from "../../api/types";
import { pageHairBorder, pageLabelChip, pageRowBorder } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import type { ItemRoute } from "../issue/useItemLanding";
import { EditedMark } from "../refs/PostMarks";
import { PlainText } from "../refs/plain-text";
import { postDeletion } from "../refs/post-marks";
import { parseDispatchReference, referenceHref, shortForm } from "../refs/routes";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { DeletedLine } from "./node-line";
import { authorText, pageChrome } from "./page-structure";
import { ITEM_MATCH_WORDS } from "./page-words";

/** What each kind of match is called (`ITEM_MATCH_WORDS.kinds`), one word for every kind. */
const NOUNS: Readonly<Record<IDCandidate["kind"], string>> = ITEM_MATCH_WORDS.kinds;

/** Copied from `issue/ItemMatchList.tsx`'s `ownerOf`, which that file keeps to itself.
 *
 *  Where the match stands: the issue that owns it, or the project document it is written on,
 *  read from that document's own reference (`CORE/design-notes`). A match with neither - a
 *  direct message - stands nowhere a reader can be sent, and names none. */
function ownerOf(candidate: IDCandidate): string | undefined {
  if (candidate.issue_key !== undefined && candidate.issue_key !== "") {
    return candidate.issue_key;
  }
  if (candidate.document === undefined || candidate.document === "") {
    return undefined;
  }
  const route = parseDispatchReference(candidate.document);
  return route === undefined ? candidate.document : shortForm(route);
}

/**
 * The new issue page's list of the items an id written short names, as the server listed them in
 * its refusal (`ID_AMBIGUOUS`), for an address the reader followed (part N's R6): where the
 * outline would be (`slots/body.tsx`'s `MatchList`), and over the document a `?mark=` opens
 * (`stage-landing.tsx`'s `OpenedDocumentSlot`). It lists what today's list does
 * (`issue/ItemMatchList.tsx`, which today's pages keep): each match's kind, where it stands, its
 * edited mark, and a link to its whole address worded with its first line, or with the deleted
 * line where its author deleted it; a match the server gave no address for is listed as its kind
 * alone. It is drawn as the page draws its own lists (`DocumentsList.tsx`): its heading at the
 * page's second level, under the issue title's, and in the page's colours (R13). Its own words are
 * marked as the page's, and each match's words, the id, the count and the issue's key as their
 * authors' (R9). Its words are `ITEM_MATCH_WORDS`: the heading, the line that names the id, the
 * count and the issue, and each kind's noun. It draws no sentence that tells the reader what to do,
 * which is helper text (R22), and no link back to the issue, since the page's header and view row
 * stand above it and reach every place that link would.
 */
export function ItemMatches({
  candidates,
  route,
}: {
  candidates: readonly IDCandidate[];
  route: ItemRoute;
}): ReactNode {
  return (
    <section>
      <h2 className={`mb-2 text-2xl font-semibold ${pageInkText}`} {...pageChrome}>
        {ITEM_MATCH_WORDS.matched}
      </h2>
      <p className={pageMutedText} {...pageChrome}>
        <code {...authorText}>{route.id}</code>
        {ITEM_MATCH_WORDS.line.before_count}
        <span {...authorText}>{candidates.length}</span>
        {ITEM_MATCH_WORDS.line.before_key}
        <span {...authorText}>{route.key}</span>
      </p>
      <ul className={`mt-4 min-w-0 border-t text-sm ${pageHairBorder}`}>
        {candidates.map((candidate) => (
          <ItemMatch candidate={candidate} key={`${candidate.kind}:${candidate.id}`} />
        ))}
      </ul>
    </section>
  );
}

function ItemMatch({ candidate }: { candidate: IDCandidate }): ReactNode {
  const reference = candidate.ref === "" ? undefined : parseDispatchReference(candidate.ref);
  // An item of an issue always has a page; a reference that names none - a person (R5) - is
  // listed without a link rather than with one that opens nothing.
  const href = reference === undefined ? undefined : referenceHref(reference);
  const owner = ownerOf(candidate);
  const deleted = postDeletion(candidate);
  // The first line tells two matches apart; where the server gave none, the whole id does, so
  // the link always has words of its own. A document's first line is its file's name, which is
  // drawn as the characters it is, so `*draft*.md` reads as written. Every other first line is
  // the head of the item's text, which the server cuts and reads into a tree, and a link's words
  // hold no markup, so it is read as its plain words.
  return (
    <li className={`flex min-w-0 flex-col gap-1 border-b py-2 ${pageRowBorder}`}>
      <div
        className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs ${pageQuietText}`}
      >
        <span
          className={`rounded-full border px-2 font-semibold leading-5 ${pageLabelChip}`}
          {...pageChrome}
        >
          {NOUNS[candidate.kind]}
        </span>
        {owner === undefined ? null : (
          <span className="min-w-0 [overflow-wrap:anywhere]" {...authorText}>
            {owner}
          </span>
        )}
        <EditedMark at={candidate.edited_at} deleted={deleted} marks={pageChrome} />
      </div>
      {href === undefined ? null : (
        <Link
          className={`min-w-0 self-start font-medium [overflow-wrap:anywhere] hover:underline ${pageInkText} ${focusVisibleRing}`}
          to={href}
        >
          {deleted !== null ? (
            <DeletedLine deleted={deleted} />
          ) : candidate.kind === "artifact" ? (
            // A file's name, as the reading list's `issue-page-item-match-first-line` says.
            <span {...authorText}>{candidate.first_line || candidate.id}</span>
          ) : (
            <span {...authorText}>
              <PlainText
                markdown={candidate.first_line}
                source={textSourceOf(
                  textSourceKind(candidate.kind),
                  candidate.id,
                  candidate.issue_key
                )}
                surface="issue-page-item-match-first-line"
                tree={candidate.first_line_tree}
              >
                {/* The candidate is the record the line is the head of, though a block of a
                    document names no record by its own id. The first line is drawn from the
                    server's reading of it as its plain words, and as written until the engine
                    has answered: the reading list's `issue-page-item-match-first-line`. */}
                {(line) => (line ?? candidate.first_line) || candidate.id}
              </PlainText>
            </span>
          )}
        </Link>
      )}
    </li>
  );
}
