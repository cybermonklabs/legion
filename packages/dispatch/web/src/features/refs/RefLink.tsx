import {
  mentionDrawn,
  type ReferenceReading,
  referenceReading,
  type WordsFormatting,
  type WordsPiece,
  wordsAreAddress,
  wordsFormatting,
} from "@legion/contracts/dispatch-mentions";
import { createContext, type ReactNode, useContext, useLayoutEffect, useState } from "react";

import { dispatchOrigins, hereHref } from "../../api/origins";
import { StatusGlyph } from "../../components/StatusGlyph";
import { borderDefault } from "../../theme/shell-classes";
import { isDocumentBlock } from "./block-reference";
import type { TextExtent } from "./code-ranges";
import { issueReferenceName } from "./issue-reference-name";
import { isPartyRoute } from "./party-references";
import {
  type ReferenceLabel,
  type ReferenceTarget,
  useReferenceHref,
  useReferenceLabel,
  useReferenceTarget,
} from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  nodeRouteFromHref,
  referenceHref,
  referenceRouteFromHref,
  shortForm,
} from "./routes";
import {
  SEARCH_HIGHLIGHT_ATTRIBUTE,
  SEARCH_HIGHLIGHT_SELECTOR,
  SearchHighlightClassName,
} from "./search-highlight";
import { readTextReferences, type TextReference, type TextReferenceFacts } from "./text-references";

/** A stretch of a reference's words, as UTF-16 offsets into them: `text.slice(start, end)`. */
export interface WordStretch {
  readonly start: number;
  readonly end: number;
}

/** A reference whose words hold no search mark of their own. */
const NO_STRETCHES: readonly WordStretch[] = [];

/** Whether a link to an issue whose words its author wrote draws the issue's status mark before
 *  those words: true in a rendered body, the default, and false where a surface keeps such a
 *  link exactly as its author wrote it - the new issue page's rows, which draw the mark only on
 *  the references they name themselves (`row-references.ts`), as the document editor does. */
export const WordedLinksMarked = createContext(true);

export interface ReferenceAnchor {
  /** The element that is the reference's link: the `<a>` itself, or whatever a surface put in
   *  its place (a host that is one control keeps no link inside its link, and a person, whom no
   *  page shows, is a `<span>` from the start). `RefLink` sets its href, and takes the link off
   *  it where the target does not exist. */
  readonly anchor: HTMLElement;
  /** The element the `RefLink` portal renders into (`portalHost`): `anchor` itself, the
   *  formatting all of its words are under, or an empty span that opens `anchor` where its words
   *  stay as the paint drew them (`wordsKept`). */
  readonly host: HTMLElement;
  readonly key: string;
  readonly route: DispatchReferenceRoute;
  /** The words the anchor showed as the paint drew it: a bare reference's `dispatch://…`, or the
   *  text a Markdown link gave it. */
  readonly text: string;
  /** What the anchor's words read as (`@legion/contracts`'s `ReferenceReading`). */
  readonly reads: ReferenceReading;
  /** Whether the words are an address of the target - a `dispatch://` address or a dashboard
   *  URL, standing on its own or as a link's own words - rather than a bare key or a `#id`
   *  (`TextReferenceForm`): only a post's address reads as its citation (`useReferenceLabel`). */
  readonly address: boolean;
  /** The stretches of `text` the server marked as matching a search, in order and apart, each
   *  under a mark inside the anchor (`collectReferenceAnchors`); none where the anchor's words
   *  held no mark. */
  readonly marked: readonly WordStretch[];
  /** Whether the anchor keeps the words the paint drew, with their formatting and search marks,
   *  so the portal draws none of them: words formatted in part (`portalHost`). */
  readonly wordsKept: boolean;
}

/** The 40 px square a picture shows as beside its title, wherever a line holds it: the Artifacts
 *  tab's thumbnail. `not-prose` keeps Markdown's figure margins off it. */
export const pictureThumbnailClassName = `not-prose inline-block h-10 w-10 shrink-0 rounded border object-cover align-middle ${borderDefault}`;

/** What a rendered body's text may be linked to: what is already known about the body
 * (`TextReferenceFacts`, the issue keys that exist, its document's question map and the items
 * its id prefixes resolved to) and the references its own source cites. A candidate the rendered
 * text holds but the source does not - the `#q2` of an escaped `\#q2`, whose backslash markdown
 * drops, or the `&#35;q2` a numeric reference writes - names nothing, so the set is what the
 * link pass is held to. */
export interface ReferenceLinking {
  readonly facts: TextReferenceFacts;
  readonly cited: ReadonlySet<string>;
}

/** The name a host holds for a reference its words cite (`HeldReferenceNames`): the words drawn
 *  in place of the reference's, whether its post is deleted, which draws them in the deleted
 *  line's italic, whether Dispatch holds a record of the party it names (`known`), which a
 *  mention of draws as the mention sign and the party's short form where it holds no words for
 *  it (`mentionDrawn`), and, for an issue, its status and its title, which the link draws as the
 *  status mark and the key with the title in its accessible name (`issueReferenceName`). A name
 *  holds words, a record of a party, an issue's status and title, or none of them. */
export interface HeldReferenceName {
  readonly deleted: boolean;
  readonly known?: boolean;
  readonly status?: string;
  readonly title?: string;
  readonly words: string | undefined;
}

/** How a host whose words already name every reference they cite names the one `route` names:
 *  undefined where it holds no name for it. */
type HeldReferenceNaming = (route: DispatchReferenceRoute) => HeldReferenceName | undefined;

/** The naming of the host a body is drawn in, where that host names every reference its words
 *  cite by a read of its own: a row of the issue page (`issue-page/RowText.tsx`, `useRowNames`).
 *  Each reference link the body's paint drew (`collectReferenceAnchors`) is then named by it and
 *  reads no target of its own (`RefLink`'s `held`). Undefined everywhere else. */
export const HeldReferenceNames = createContext<HeldReferenceNaming | undefined>(undefined);

/** What the reads of one link answer (`useLinkReads`). */
interface LinkReads {
  readonly href: string | undefined;
  readonly label: ReferenceLabel;
  readonly target: ReferenceTarget;
}

/** Whether the link to `route` whose words read as `reads` reads the label the naming rule draws
 *  (`useReferenceLabel`): every link does but one whose words its author wrote, which keeps them,
 *  and even that one where it names a block of a document, whose deletion it draws beside them. */
export function linkReadsLabel(reads: ReferenceReading, route: DispatchReferenceRoute): boolean {
  return reads !== "words" || isDocumentBlock(route);
}

/**
 * The reads the link to `route` makes (`RefLink`): its target, for no text of its own
 * (`useReferenceTarget`); where it is `labelled` (`linkReadsLabel`), the label the naming rule
 * draws (`useReferenceLabel`), a post as its citation only where the words are its `address`; and
 * its href (`useReferenceHref`). Under a host that names the link (`held`) nothing is read for it
 * but its href. The names a body reads before the engine draws its links are read through this
 * one hook too (`early-name-reads.tsx`), so each is read under the link's own keys and options,
 * and the link finds it answered or still out.
 */
export function useLinkReads(
  route: DispatchReferenceRoute,
  { address, held, labelled }: { address: boolean; held: boolean; labelled: boolean }
): LinkReads {
  const target = useReferenceTarget(held ? undefined : route, { text: false });
  const label = useReferenceLabel(labelled && !held ? route : undefined, target, address);
  // A reference opening no page of this dashboard - a person, whom nothing shows (R5), and any
  // path the gate refuses - gets no href: its element stays no link.
  const href = useReferenceHref(route);
  return { href, label, target };
}

/** Portal content for an inline reference anchor.
 *
 * One rule says what it reads as, the same rule in a document, a comment, an ask, a message and
 * every other record (`reads`): an address standing on its own, and a link whose words are that
 * same address, read as the target's current name once `useReferenceTarget` has it - its label
 * (`useReferenceLabel`: the title, ` · edited` after an edited post's, the deleted line for a
 * deleted post); a party's
 * mention reads as the mention sign and that name, so a session renamed since the mention was
 * written reads as it is called now (R4), and as the sign and the session's short form where
 * Dispatch holds a record of the session with no title, so the words its writer chose never
 * pass for a current name (`@legion/contracts`'s `mentionDrawn`); a link whose words its author
 * wrote another way keeps those words, since the author already said what the reference is
 * there to say. A reference the reader may not see is the same case as the words themselves:
 * the words the writer wrote, with no title drawn over them. A reference whose target Dispatch
 * answered does not exist is its words with no link at all (R8), as the document editor draws
 * it: the element that is its link (`anchor`) stops being one (`unlinkMissingReference`). Under a
 * host that names every reference its words cite (`held`), the name is the host's, by the same
 * rule of what the words read as: the link reads no target of its own and draws no picture, and
 * keeps the words its author wrote where the host holds no name.
 *
 * An issue is named by its status mark and its key, on one line, and never by its title: the
 * title is in the peek that opens on the link (`RefPreview`) and in the accessible name its link
 * (`anchor`) carries, the key, the status's words and the title (`issueReferenceName`). A link
 * to an issue whose words its author wrote draws the mark before those words, and its name is
 * the mark's and the words'. The mark comes with the issue's summary, so until that is read, and
 * for an issue that does not exist, the words the writer wrote stand with no mark; it follows
 * the status as an event reads the summary again.
 *
 * A search hit's marks follow the same rule (`marked`). Wherever the words are drawn, the server's
 * marks stay on them exactly as it sent them; only a name drawn in their place is marked, whole,
 * since none of its characters is one the server matched. A late answer moves them either way:
 * the words keep their marks while the name loads, the name is marked whole once it comes, and
 * the words have their marks back when the target turns out not to exist. Words formatted in part
 * are their author's and stay in the anchor as the paint drew them, with their formatting and the
 * server's marks (`wordsKept`), so it draws none of them, only an issue's mark before them.
 *
 * Before the words goes the picture's thumbnail when the reference names an image artifact. It
 * shows no document text, so it reads none. A thumbnail the browser cannot draw (a pinned
 * version the server does not serve) is dropped, leaving the title alone, so a stale or
 * hand-written reference never shows a broken-image glyph. When its element (`anchor`) is a
 * link, its href follows `useReferenceHref`, which a pinned block of a spec resolves only once
 * its issue's summary is read. */
export function RefLink({
  address,
  anchor,
  held,
  marked = NO_STRETCHES,
  reads,
  route,
  text,
  wordsKept = false,
}: {
  /** Whether `text` is an address of the target (`ReferenceAnchor.address`). */
  address: boolean;
  anchor?: HTMLElement;
  /** How the host the link is drawn in names it (`HeldReferenceNames`); undefined where the
   *  link reads its own target. */
  held?: HeldReferenceNaming;
  /** The stretches of `text` a search marked (`ReferenceAnchor.marked`); none by default. */
  marked?: readonly WordStretch[];
  /** What the words the anchor showed read as (`ReferenceAnchor.reads`). */
  reads: ReferenceReading;
  route: DispatchReferenceRoute;
  /** The words the anchor showed as the paint drew it: the reference as the author wrote it, or
   *  a Markdown link's own text. */
  text: string;
  /** Whether the anchor keeps the words the paint drew (`ReferenceAnchor.wordsKept`), so this
   *  draws none of them, only a picture's thumbnail before them; false by default. Only words
   *  formatted in part are kept, and they read as `words`, so no name is drawn beside them. */
  wordsKept?: boolean;
}): ReactNode {
  // A link whose words its author wrote keeps them, so it reads no label and makes none of the
  // reads a citation names a post by, but for a block of a document, whose deletion it shows
  // beside those words (`linkReadsLabel`); every other reads by the naming rule.
  const documentBlock = isDocumentBlock(route);
  const { href, label, target } = useLinkReads(route, {
    address,
    held: held !== undefined,
    labelled: linkReadsLabel(reads, route),
  });
  const { missing, picture } = target;
  // A host that names the link names it in place of the label, and gives in place of the
  // target's read whether it holds a record of the party and an issue's status and title. A link
  // whose words its author wrote is named by neither, but for a block of a document, which the
  // host tells whether it is deleted.
  const hostName = reads === "words" && !documentBlock ? undefined : held?.(route);
  const words = held === undefined ? label.text : hostName?.words;
  const deleted = held === undefined ? label.deleted : hostName?.deleted === true;
  const known = held === undefined ? target.known : hostName?.known === true;
  const status = held === undefined ? target.status : hostName?.status;
  const title = held === undefined ? target.title : hostName?.title;
  useLayoutEffect(() => {
    if (anchor instanceof HTMLAnchorElement && href !== undefined && !missing) {
      anchor.setAttribute("href", href);
    }
  }, [anchor, href, missing]);
  useLayoutEffect(() => {
    if (anchor === undefined || !missing) {
      return;
    }
    return unlinkMissingReference(anchor);
  }, [anchor, missing]);
  // The address that failed, not a flag: a plain reference names the latest version, so a version
  // uploaded since gets its own load instead of inheriting the last one's failure.
  const [failedPicture, setFailedPicture] = useState<string>();
  // Until the target answers, for an issue the reader cannot read, for a target that does not
  // exist, for one its host holds no name for and for a link whose words its author wrote, the
  // words the author wrote stand. An issue is the issue's own address or a tab of its page
  // (`issueOfRoute`); a link to it whose words its author wrote draws its mark only where the
  // surface marks such a link.
  const wordedMarked = useContext(WordedLinksMarked);
  const issueKey = issueOfRoute(route);
  const issue: IssueMark | undefined =
    issueKey === undefined ||
    missing ||
    title === undefined ||
    status === undefined ||
    (reads === "words" && !wordedMarked)
      ? undefined
      : {
          key: issueKey,
          // A bare issue reference draws its title nowhere, so its element carries it in its
          // name.
          label: reads === "words" ? undefined : issueReferenceName(issueKey, status, title),
          status,
        };
  const named =
    reads === "words" || missing
      ? undefined
      : reads === "mention"
        ? mentionDrawn({ known, title: words }, shortForm(route))
        : issueKey !== undefined
          ? issue?.key
          : words === undefined
            ? undefined
            : drawnName(words, deleted);
  const issueLabel = issue?.label;
  useLayoutEffect(() => {
    if (anchor === undefined || issueLabel === undefined) {
      return;
    }
    anchor.setAttribute("aria-label", issueLabel);
    return () => anchor.removeAttribute("aria-label");
  }, [anchor, issueLabel]);
  return (
    <>
      {picture === undefined || picture === failedPicture ? null : (
        <>
          <img
            alt=""
            className={pictureThumbnailClassName}
            loading="lazy"
            onError={() => setFailedPicture(picture)}
            src={picture}
          />{" "}
        </>
      )}
      {reads === "words" && documentBlock && !missing && deleted && words !== undefined ? (
        <>
          {drawnName(words, true)}
          {" · "}
        </>
      ) : null}
      <IssueMarked issue={issue}>
        {wordsKept ? null : named === undefined ? (
          markedWords(text, marked)
        ) : marked.length > 0 ? (
          <SearchMark>{named}</SearchMark>
        ) : (
          named
        )}
      </IssueMarked>
    </>
  );
}

/** An issue reference whose status mark `RefLink` draws: the issue's key, which is the name a
 *  bare reference draws; its status; and, only where the drawn name is the key, the accessible
 *  name its element carries (`issueReferenceName`), since its title is drawn nowhere. A link
 *  whose words its author wrote has no `label`: its name is the mark's and the words'. */
interface IssueMark {
  readonly key: string;
  readonly label: string | undefined;
  readonly status: string;
}

/** A reference's words or name (`children`), after the status mark of `issue` where there is
 *  one: a bare reference's mark and key held on one line, and a worded link's mark before its
 *  words, which break as words do. */
function IssueMarked({
  children,
  issue,
}: {
  children: ReactNode;
  issue: IssueMark | undefined;
}): ReactNode {
  if (issue === undefined) {
    return children;
  }
  const mark = <StatusGlyph status={issue.status} />;
  return issue.label === undefined ? (
    <>
      {mark} {children}
    </>
  ) : (
    <span className="whitespace-nowrap">
      {mark} {children}
    </span>
  );
}

/** The name a reference standing as its own words, other than an issue, draws in place of them
 *  once its label resolved: a deleted post's line in the deleted line's italic (`DeletedBody`),
 *  inside the anchor, so the link stays visible, hoverable and clickable; anything else as its
 *  label. */
function drawnName(label: string, deleted: boolean): ReactNode {
  return deleted ? (
    <span className="italic" data-post-deleted="">
      {label}
    </span>
  ) : (
    label
  );
}

/** A search mark React draws: the element the serializer draws over a run the server marked
 *  (`SEARCH_HIGHLIGHT_SELECTOR`), with the class the surface styles its marks with
 *  (`SearchHighlightClassName`). */
function SearchMark({ children }: { children: ReactNode }): ReactNode {
  const className = useContext(SearchHighlightClassName);
  return (
    <mark
      {...{ [SEARCH_HIGHLIGHT_ATTRIBUTE]: "" }}
      className={className === "" ? undefined : className}
    >
      {children}
    </mark>
  );
}

/** `text` with each of the `marked` stretches under a search mark of its own. */
function markedWords(text: string, marked: readonly WordStretch[]): ReactNode {
  if (marked.length === 0) {
    return text;
  }
  const drawn: ReactNode[] = [];
  let from = 0;
  for (const { end, start } of marked) {
    if (from < start) {
      drawn.push(text.slice(from, start));
    }
    drawn.push(<SearchMark key={start}>{text.slice(start, end)}</SearchMark>);
    from = end;
  }
  if (from < text.length) {
    drawn.push(text.slice(from));
  }
  return drawn;
}

/** What makes a reference element a link, or a link-styled span a reader and the hover card take
 *  for one (`useRenderedMarkdown`'s `inertLinks`, `RefPreview`'s trigger). */
const LINK_ATTRIBUTES = ["href", "data-dispatch-ref", "data-dispatch-href", "data-markdown-link"];

/** Takes from `anchor` everything that makes it a link, and marks it as a reference whose target
 *  does not exist (`data-dispatch-missing`, holding the reference, which the stylesheet draws as
 *  plain words); answers the function that puts it all back, for a target that comes to exist
 *  while the page is open - an issue created after the comment that named it. */
function unlinkMissingReference(anchor: HTMLElement): () => void {
  const saved = LINK_ATTRIBUTES.flatMap((name) => {
    const value = anchor.getAttribute(name);
    return value === null ? [] : [[name, value] as const];
  });
  const reference =
    anchor.getAttribute("data-dispatch-ref") ?? anchor.getAttribute("data-dispatch-href") ?? "";
  for (const name of LINK_ATTRIBUTES) {
    anchor.removeAttribute(name);
  }
  anchor.setAttribute("data-dispatch-missing", reference);
  return () => {
    anchor.removeAttribute("data-dispatch-missing");
    for (const [name, value] of saved) {
      anchor.setAttribute(name, value);
    }
  };
}

const excludedRefAncestorTags: Record<string, true> = { A: true, CODE: true, PRE: true };

/** Whether the link pass reads what `node` holds: no link, code span or code block of `root`
 *  holds it, `node` itself included. A text node is read where this answers for it. */
function linkPassReads(node: Node, root: Node): boolean {
  for (let current: Node | null = node; current !== null && current !== root; ) {
    if (current instanceof HTMLElement && excludedRefAncestorTags[current.tagName] === true) {
      return false;
    }
    current = current.parentNode;
  }
  return true;
}

/** Whether a reference that opens no page of this dashboard is still drawn by name: a person,
 *  whom no page shows yet, reads as their login wherever Dispatch knows it, with no link (R5).
 *  Its element is a `<span>` (`collectReferenceAnchors`), never a link. */
function namedWithoutPage(route: DispatchReferenceRoute): boolean {
  return route.kind === "person";
}

/** What the link pass reads a link as (`linkReading`): the reference it names and what its words
 *  read as. */
export interface LinkReading {
  readonly reads: ReferenceReading;
  readonly route: DispatchReferenceRoute;
}

/**
 * What `collectReferenceAnchors` reads the link to `href` whose words are `text` as, or undefined
 * where the href names no reference. Words that are the href itself - a URL its author left as
 * text, and the form a document stores an autolink in (`wordsAreAddress`) - read it as text
 * cites it (`referenceRouteFromHref`); any other words read it as a request names it, whatever the
 * length of its names (`nodeRouteFromHref`). The words read by the one rule
 * (`referenceReading`), formatted as `formatting` says; a `bare` link is an address standing on
 * its own that the link pass wrapped (`linkifyDispatchRefs`), whose words are no author's, and
 * reads as the target's name. The names a body reads before the engine draws its links read each
 * link by this same function (`early-name-reads.tsx`).
 */
export function linkReading(
  href: string,
  text: string,
  {
    bare,
    formatting,
    origins = dispatchOrigins(),
  }: { bare: boolean; formatting: WordsFormatting; origins?: readonly string[] }
): LinkReading | undefined {
  const route = wordsAreAddress(text, href)
    ? referenceRouteFromHref(href, origins)
    : nodeRouteFromHref(href, origins);
  if (route === undefined) {
    return undefined;
  }
  const reads = referenceReading({
    address: href,
    party: isPartyRoute(route),
    words: bare ? undefined : text,
    wordsFormatting: formatting,
  });
  return { reads, route };
}

/** Whether the link pass keeps the anchor of a link to `route` whose words read as `reads`,
 *  rather than drawing the link as its words: a reference that opens a page of this dashboard,
 *  and a person, whom nothing shows, where the words are not the author's own
 *  (`namedWithoutPage`). The one gate `collectReferenceAnchors` keeps an anchor behind - as a
 *  link where `referenceHref` names a page, and otherwise as a `<span>` - `linksReference` links
 *  a reference standing on its own behind, and the names a body reads before the engine draws its
 *  links are read behind (`early-name-reads.tsx`). */
export function keepsLink(route: DispatchReferenceRoute, reads: ReferenceReading): boolean {
  return referenceHref(route) !== undefined || (reads !== "words" && namedWithoutPage(route));
}

/** Whether the link pass links `reference`: the one filter both its passes read, and the names a
 *  body reads before the engine draws its links (`early-name-reads.tsx`). */
export function linksReference(reference: TextReference, cited: ReadonlySet<string>): boolean {
  return (
    reference.reference !== undefined &&
    cited.has(reference.reference) &&
    // A reference that opens no page of this dashboard stays the words its author wrote: there
    // would be nothing behind the link. A person is the one such reference still read, for the
    // name it is drawn by. Standing on its own, it reads as its name.
    (reference.route === undefined || keepsLink(reference.route, "name"))
  );
}

/** One node of a run of words a search mark can cut: a text node, or a search mark holding
 *  nothing but text, which is how the serializer draws the highlight over a run (it is the
 *  schema's last mark, so its element is the innermost over the words). */
interface RunPiece {
  readonly node: ChildNode;
  readonly text: string;
  readonly marked: boolean;
}

function runPiece(node: ChildNode): RunPiece | undefined {
  if (node instanceof Text) {
    return { marked: false, node, text: node.data };
  }
  if (
    node instanceof HTMLElement &&
    node.matches(SEARCH_HIGHLIGHT_SELECTOR) &&
    Array.from(node.childNodes).every((child) => child instanceof Text)
  ) {
    return { marked: true, node, text: node.textContent ?? "" };
  }
  return undefined;
}

/** The link the link pass wraps `reference` in, holding `words`. Its href is the reference as
 *  resolved, so a prefix links to the whole id it names. */
function referenceLink(reference: TextReference, ...words: Node[]): HTMLAnchorElement {
  const anchor = document.createElement("a");
  anchor.setAttribute("href", reference.reference ?? "");
  // The reference stands on its own here, whatever it was written as: a `dispatch://` address,
  // an issue key, or a `#` and a question block's id. Each reads as the target's current name,
  // which `collectReferenceAnchors` cannot tell from the href alone - a key and its address are
  // not the same characters - and the attribute holds how it was written (`TextReferenceForm`),
  // since only an address reads a post as its citation (`ReferenceAnchor.address`).
  anchor.setAttribute("data-dispatch-bare", reference.form);
  anchor.append(...words);
  return anchor;
}

/**
 * Links each reference the link pass links where a search mark falls in it, with the server's
 * marks inside the link where the server put them. Postgres's `ts_headline` marks the words it
 * matched, and it cuts an address or a key into its own words to do so: a search for `CORE-1`
 * answers `dispatch://<b>CORE</b><b>-1</b>` and `<b>CORE</b><b>-1</b>`, and one for `CORE`
 * answers `<b>CORE</b>-1` (measured against the pod's Postgres, 2026-11-13). The
 * snippet's tree then holds the reference in more than one text node, and the link pass reads one
 * text node at a time, so it would find no reference there and the hit would show the raw address.
 *
 * So each run of adjacent text nodes and search marks the link pass reads is read as the one
 * text it is, with the link pass's own reader, facts and filter (`linksReference`). A reference
 * it would link that holds a marked character becomes the link the link pass makes of one
 * (`referenceLink`), holding the server's own pieces of it - its text nodes and its marks, cut
 * where the reference starts and ends - and the rest of the run stays the server's pieces too;
 * the link pass then leaves those links alone, as it leaves every link. No mark grows: which
 * characters read as marked is `RefLink`'s to draw, from the marks `collectReferenceAnchors`
 * finds inside the link, and it keeps them on the words wherever it draws the words, marking
 * only a title drawn in their place whole. A mark over a word the link pass does not link -
 * `SHA-256`, `UTF-8`, `#general`, `#1234`, the key of an issue that does not exist - stays exactly
 * where the server put it, and a run whose marks touch no linked reference, or a body with no
 * search mark at all, is left as it was.
 */
function linkMarkedReferences(root: HTMLElement, linking: ReferenceLinking): void {
  if (root.querySelector(SEARCH_HIGHLIGHT_SELECTOR) === null) {
    return;
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT);
  const containers: HTMLElement[] = [root];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof HTMLElement && linkPassReads(node, root)) {
      containers.push(node);
    }
  }
  for (const container of containers) {
    let run: RunPiece[] = [];
    for (const child of Array.from(container.childNodes)) {
      const piece = runPiece(child);
      if (piece === undefined) {
        linkRunReferences(container, run, child, linking);
        run = [];
      } else {
        run.push(piece);
      }
    }
    linkRunReferences(container, run, null, linking);
  }
}

/** `linkMarkedReferences` over one run of `container`'s children, the run ending before `next`
 *  (`null` at the container's end). */
function linkRunReferences(
  container: HTMLElement,
  run: readonly RunPiece[],
  next: ChildNode | null,
  { cited, facts }: ReferenceLinking
): void {
  if (!run.some((piece) => piece.marked)) {
    return;
  }
  // Where each piece's words start and end in the run's text, in UTF-16 units, which is what a
  // reference's `start` and `end` count.
  let length = 0;
  const placed = run.map((piece) => {
    const start = length;
    length += piece.text.length;
    return { end: length, piece, start };
  });
  const text = run.map((piece) => piece.text).join("");
  const linked = readTextReferences(text, facts).references.filter(
    (reference) =>
      linksReference(reference, cited) &&
      placed.some(
        ({ end, piece, start }) => piece.marked && start < reference.end && reference.start < end
      )
  );
  if (linked.length === 0) {
    return;
  }
  /** The server's pieces of `text.slice(from, to)`: a piece that lies inside it whole is moved,
   *  and one it cuts is cut, a mark into a copy of itself holding the words it keeps. */
  const piecesOf = (from: number, to: number): Node[] =>
    placed.flatMap(({ end, piece, start }) => {
      const cutStart = Math.max(from, start);
      const cutEnd = Math.min(to, end);
      if (cutStart >= cutEnd) {
        return [];
      }
      if (cutStart === start && cutEnd === end) {
        return [piece.node];
      }
      const words = document.createTextNode(piece.text.slice(cutStart - start, cutEnd - start));
      if (!piece.marked) {
        return [words];
      }
      const mark = piece.node.cloneNode(false);
      mark.appendChild(words);
      return [mark];
    });
  const fragment = document.createDocumentFragment();
  let from = 0;
  for (const reference of linked) {
    fragment.append(
      ...piecesOf(from, reference.start),
      referenceLink(reference, ...piecesOf(reference.start, reference.end))
    );
    from = reference.end;
  }
  fragment.append(...piecesOf(from, text.length));
  // A piece moved whole has left the container already; one that was cut, or held no words, is
  // still in it.
  for (const { node } of run) {
    if (node.parentNode === container) {
      node.remove();
    }
  }
  container.insertBefore(fragment, next);
}

/**
 * Wraps every reference root's text writes into a real `<a>`, so `collectReferenceAnchors` can
 * then resolve it like any other link: a `dispatch://` reference or a dashboard address, an
 * issue key on its own, and a `#` and a question block's id. The one reader decides
 * (`text-references.ts`), and only where it says the reference resolved: an unknown key, an
 * unknown question and a prefix no item was found for stay the words the author wrote, with no
 * link to click and no hover trigger. The anchor's href is the reference as resolved, so a
 * prefix links to the whole id it names.
 *
 * Text already inside a link, inline code span, or code block is left alone (its ancestor
 * already parsed as a distinct node, so there is no need to re-tokenize raw Markdown to find
 * code/link boundaries by hand): the server indexes a key, a `#id` and a reference in code, and
 * no renderer links one there. A bare `http(s)://` dashboard URL needs no pass of its own in
 * practice - remark-gfm autolinks it into a real link mark during Markdown parsing - but is read
 * here too wherever it reaches the page as text.
 *
 * What a body's rendered text holds is not always what its source held: Markdown drops the
 * backslash of an escaped `\#q2` and resolves the `&#35;` that writes a `#`. So a candidate
 * links only while the body's own source cites it (`ReferenceLinking.cited`), which is what the
 * server indexed for the same body.
 *
 * A reference a search mark falls in is linked first (`linkMarkedReferences`), since a reference
 * a search split is no longer one text node for this pass to read; its link holds the server's
 * marks where the server put them.
 *
 * Parsed text nodes are pieces of their document. A literal paint holds the source in
 * one text node instead, so its caller supplies that source's extent: a whole source's leading
 * U+FEFF is a byte order mark, not a character against which a bare key cannot start.
 */
export function linkifyDispatchRefs(
  root: HTMLElement,
  linking: ReferenceLinking,
  extent: TextExtent = {}
): void {
  const { cited, facts } = linking;
  if (cited.size === 0) {
    return;
  }
  linkMarkedReferences(root, linking);
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const candidates: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof Text && linkPassReads(node, root)) {
      candidates.push(node);
    }
  }
  for (const textNode of candidates) {
    const value = textNode.data;
    const found = readTextReferences(value, facts, extent).references.filter((reference) =>
      linksReference(reference, cited)
    );
    if (found.length === 0) {
      continue;
    }
    const fragment = document.createDocumentFragment();
    let lastIndex = 0;
    for (const reference of found) {
      fragment.appendChild(document.createTextNode(value.slice(lastIndex, reference.start)));
      fragment.appendChild(referenceLink(reference, document.createTextNode(reference.text)));
      lastIndex = reference.end;
    }
    fragment.appendChild(document.createTextNode(value.slice(lastIndex)));
    textNode.replaceWith(fragment);
  }
}

/** The elements Proof's emphasis, strong and strikethrough marks draw as, which with `code` are
 *  what formats a link's words in a rendered body. */
const WORD_FORMATTING = "em, strong, del";
const WORD_FORMATTING_OR_CODE = `${WORD_FORMATTING}, code`;

/** The address an anchor carries, as its author wrote it (`collectReferenceAnchors`). */
function addressOf(anchor: Element): string | null {
  return anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href");
}

/**
 * Whether `anchor` stands against another anchor of its own address on one side, with nothing
 * between them but formatting and at most one hard break. Proof's schema draws emphasis, strong,
 * code and strikethrough inside a link, so a link formatted in part is one anchor; only a hard
 * break, which holds no link, draws a link as more than one anchor - `<a>@x</a><br><a>y</a>` -
 * and each of them is a part of that one link, read as the plain-text projection and the
 * document editor read it (`markdown-engine.ts`'s `linkWordsAt`).
 */
function adjoinsItsLink(
  anchor: HTMLAnchorElement,
  side: "nextSibling" | "previousSibling"
): boolean {
  let node: Node = anchor;
  while (node[side] === null && node.parentElement?.matches(WORD_FORMATTING_OR_CODE) === true) {
    node = node.parentElement;
  }
  let beside = node[side];
  if (beside instanceof HTMLBRElement) {
    beside = beside[side];
  }
  while (beside instanceof HTMLElement && beside.matches(WORD_FORMATTING_OR_CODE)) {
    beside = side === "nextSibling" ? beside.firstChild : beside.lastChild;
  }
  return beside instanceof HTMLAnchorElement && addressOf(beside) === addressOf(anchor);
}

/**
 * How the words of the link `anchor` draws are formatted, by the rule every reader of a record
 * applies (`@legion/contracts`'s `WordsFormatting`), read off the elements as the plain-text
 * projection and the document editor read it off the marks: code anywhere in the words, or
 * formatting over some of them, makes them their author's words, and formatting over all of them
 * leaves the link what it reads as. An anchor that is one part of a link a hard break cuts
 * (`adjoinsItsLink`) is formatted in part. A search hit's mark formats nothing.
 */
function anchorFormatting(anchor: HTMLAnchorElement, root: HTMLElement): WordsFormatting {
  if (adjoinsItsLink(anchor, "previousSibling") || adjoinsItsLink(anchor, "nextSibling")) {
    return "mixed";
  }
  const pieces: WordsPiece[] = [];
  const walker = document.createTreeWalker(anchor, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.textContent === "") {
      continue;
    }
    const formatting: string[] = [];
    let code = false;
    for (
      let holder = node.parentElement;
      holder !== null && holder !== root;
      holder = holder.parentElement
    ) {
      if (holder.tagName === "CODE") {
        code = true;
      } else if (holder.matches(WORD_FORMATTING)) {
        formatting.push(holder.tagName);
      }
    }
    pieces.push({ code, formatting: [...new Set(formatting)].sort().join(" ") });
  }
  return wordsFormatting(pieces);
}

/**
 * Where the `RefLink` portal of the reference whose link is `link` draws, and whether the words
 * the paint drew stay (`ReferenceAnchor.host`, `ReferenceAnchor.wordsKept`). Proof's schema draws
 * emphasis, strong, strikethrough and code inside a link, so `link` holds all of its words with
 * their formatting. Words that are plain, or all under one formatting (each formatting element
 * the one child of the one around it), are what the portal draws - the words while the target
 * loads, or the name drawn in their place - so the innermost formatting is emptied for it, and a
 * name keeps the formatting the words had. Words formatted in part are their author's
 * (`referenceReading`), so no name is drawn in their place: they stay as the paint drew them, each
 * formatting and search mark over its own words, and the portal draws into an empty span that
 * opens `link`, which puts a picture's thumbnail before the words.
 */
function portalHost(link: HTMLElement): { host: HTMLElement; wordsKept: boolean } {
  let reached = link;
  while (reached.childNodes.length === 1) {
    const only = reached.firstChild;
    if (!(only instanceof HTMLElement && only.matches(WORD_FORMATTING_OR_CODE))) {
      break;
    }
    reached = only;
  }
  if (reached.querySelector(WORD_FORMATTING_OR_CODE) === null) {
    reached.replaceChildren();
    return { host: reached, wordsKept: false };
  }
  const opening = document.createElement("span");
  link.prepend(opening);
  return { host: opening, wordsKept: true };
}

/**
 * Finds every already-rendered `<a>` in root whose href is a dispatch:// reference or a
 * dashboard path of any origin of this Dispatch (`dispatchOrigins`) — a link
 * `linkifyDispatchRefs` just inserted, an ordinary Markdown link a user wrote by hand, or a bare
 * `http(s)://` URL remark-gfm autolinked — rewrites its href
 * to the SPA route via `buildReferencePath`, and readies it for the `RefLink` the caller portals
 * in (`portalHost`) to render the resolved title. A URL its author left as text - what GFM
 * autolinks, a bare `https://…` (a bare `www.…`, whose target gains `http://`) or one in angle
 * brackets (`<dispatch://…>` too), the anchor `linkifyDispatchRefs` wraps around a bare
 * `dispatch://…`, and a Markdown link whose words are its own target, the form a document stores
 * an autolink in (`@legion/contracts`'s `wordsAreAddress`) - is read as the server's
 * `text.Extract` reads text (`referenceRouteFromHref`): one
 * whose block is past the bounds the index keys names its document, as the server cites it; an
 * `http(s)://` one past them stays the link it is; and a `dispatch://` one that names nothing
 * becomes its words as they were drawn, as a bare one already renders, with no link to click and
 * no hover trigger. A link its author wrote names its target explicitly, and drawing or opening it
 * is a read, so its href is read as the server reads a request (`nodeRouteFromHref`), whatever the
 * length of its names. An external link, or an author's href that fails to parse as a reference,
 * keeps its words; one to another origin of this Dispatch - a project's board, say - opens on the
 * origin the page is on (`hereHref`), where the reader holds a session, and any other is left
 * untouched. So is a picture's link (`data-dispatch-picture`, the engine's
 * `pictureSerializer`), whose content is a `DispatchPicture` rather than a title. A person's
 * reference, which opens no page, becomes a `<span>` the portal draws their login into, or its
 * words where its author wrote their own.
 *
 * Before it empties an anchor's words for the portal, it notes which of them a search mark inside
 * it covers (`ReferenceAnchor.marked`, `markedStretches`), so `RefLink` can draw the server's
 * marks again wherever it draws those words. An anchor that becomes its words, and one whose
 * words are formatted in part and stay as the paint drew them (`portalHost`), keep their own
 * nodes, and with them the marks inside them.
 *
 * `@legion/proof-editor`'s Markdown link serializer sanitizes a `dispatch://` href to `""`
 * (Milkdown's link sanitizer only allows http/https/mailto/tel/ftp — a document strangers can
 * edit should never render an attacker-chosen non-http scheme as a clickable href), but tags the
 * anchor with `data-dispatch-href` carrying the original target. `linkifyDispatchRefs`'s own
 * freshly-wrapped anchors, and a dashboard URL remark-gfm autolinked, still carry
 * their real value in `href` — `data-dispatch-href` takes priority when present.
 */
export function collectReferenceAnchors(root: HTMLElement): ReferenceAnchor[] {
  // One list for the whole pass: the reading below and `hereHref`'s rewrite both read
  // `dispatchOrigins`, which answers the same list while whoami names no new one.
  const appOrigins = dispatchOrigins();
  const targets: ReferenceAnchor[] = [];
  const anchors = Array.from(
    root.querySelectorAll<HTMLAnchorElement>("a:not([data-dispatch-picture])")
  );
  // Read before any anchor is rewritten below: a link a hard break cuts is told by the anchors
  // that stand against it, each still carrying the address its author wrote.
  const formatting = anchors.map((anchor) => anchorFormatting(anchor, root));
  for (const [position, anchor] of anchors.entries()) {
    const href = addressOf(anchor);
    if (href === null) {
      continue;
    }
    const text = anchor.textContent ?? "";
    // How the link pass wrote a reference that stands on its own (`referenceLink`); none for a
    // link the body itself drew.
    const bare = anchor.getAttribute("data-dispatch-bare");
    // What the anchor's words read as, by the one rule (`linkReading`): an address standing on
    // its own, which the link pass marks as it wraps one (`data-dispatch-bare`), and a link whose
    // words are its own address, read as the target's current name; a party's mention, whose
    // words hold no code and no formatting over a part of them (`anchorFormatting`), as the
    // mention sign and that name; and a link whose words its author wrote another way as those
    // words.
    const read = linkReading(href, text, {
      bare: bare !== null,
      formatting: formatting[position],
      origins: appOrigins,
    });
    if (read === undefined) {
      // A `dispatch://` address that cites nothing - past the bounds the index keys, or a name
      // no kind of node is written under - is the words the writer wrote, with no link (R8),
      // whether those words are the address itself or the author's own: a `dispatch://` href
      // opens no page in any browser, so leaving it live is a dead link in the page. A bare one
      // already renders that way (`linkifyDispatchRefs`), and Proof's serializer leaves a
      // worded one `href=""` with `data-dispatch-href`, which would click to the current page
      // and open a hover card for a reference the server never recorded.
      if (href.startsWith("dispatch://")) {
        anchor.replaceWith(...anchor.childNodes);
        continue;
      }
      const shown = anchor.getAttribute("href") ?? "";
      const here = hereHref(shown);
      if (here !== shown) {
        anchor.setAttribute("href", here);
      }
      continue;
    }
    const { reads, route } = read;
    const reference = buildDispatchReference(route);
    const marked = markedStretches(anchor);
    // A reference that opens no page of this dashboard is its words, as one that cites nothing
    // is: anything that does not resolve to this origin, which no route writes today and none
    // may start writing unnoticed, and a person, whom nothing in Dispatch shows (R5), where the
    // words are the author's own (`keepsLink`).
    if (!keepsLink(route, reads)) {
      anchor.replaceWith(...anchor.childNodes);
      continue;
    }
    const path = referenceHref(route);
    // The element that is the link: the anchor itself, or, for a person whose words are not the
    // author's own, who still reads as their login, a `<span>` in its place holding its words,
    // which is no link and opens no hover card.
    let link: HTMLElement = anchor;
    if (path === undefined) {
      link = document.createElement("span");
      link.append(...anchor.childNodes);
      anchor.replaceWith(link);
    } else {
      anchor.setAttribute("href", path);
      anchor.setAttribute("data-dispatch-ref", reference);
    }
    const { host, wordsKept } = portalHost(link);
    targets.push({
      address: bare === null || bare === "address",
      anchor: link,
      host,
      key: `${reference}:${targets.length}`,
      marked,
      reads,
      route,
      text,
      wordsKept,
    });
  }
  return targets;
}

/** The stretches of `anchor`'s words (its `textContent`) that sit under a search mark inside it,
 *  in order, with stretches that touch merged into one. */
function markedStretches(anchor: HTMLElement): readonly WordStretch[] {
  if (anchor.querySelector(SEARCH_HIGHLIGHT_SELECTOR) === null) {
    return NO_STRETCHES;
  }
  const stretches: { start: number; end: number }[] = [];
  const walker = document.createTreeWalker(anchor, NodeFilter.SHOW_TEXT);
  let offset = 0;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const start = offset;
    offset += node.textContent?.length ?? 0;
    const mark = node.parentElement?.closest(SEARCH_HIGHLIGHT_SELECTOR);
    if (offset === start || mark === null || mark === undefined) {
      continue;
    }
    const last = stretches.at(-1);
    if (last !== undefined && last.end === start) {
      last.end = offset;
    } else {
      stretches.push({ end: offset, start });
    }
  }
  return stretches;
}
