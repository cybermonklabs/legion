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
import { type Kept, PositionalSlots, TextLeaf, useKept } from "../../components/kept";
import { StatusGlyph } from "../../components/StatusGlyph";
import { type StatusGlyphText, statusGlyph } from "../../components/status-glyph";
import { borderDefault } from "../../theme/shell-classes";
import { issueReferenceName } from "./issue-reference-name";
import { isPartyRoute } from "./party-references";
import { useReferenceHref, useReferenceLabel, useReferenceTarget } from "./reference-target";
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

/** A picture's thumbnail (`pictureThumbnailClassName`) and the space after it, kept on the page
 *  (`components/kept.tsx`): `kept` holds the address it draws and whether it is hidden. The
 *  picture carries `hidden` itself as well as its span, so a rule that asks for a shown picture
 *  (`img:not([hidden])`, a node row's picture box) passes over a kept one. `children` follow the
 *  space: an inline picture's caption. */
export function KeptThumbnail({
  children,
  kept,
  onError,
}: {
  children?: ReactNode;
  kept: Kept<string>;
  onError: () => void;
}): ReactNode {
  return (
    <span className="contents" hidden={kept.hidden}>
      <img
        alt=""
        className={pictureThumbnailClassName}
        hidden={kept.hidden}
        loading="lazy"
        onError={onError}
        src={kept.value}
      />{" "}
      {children}
    </span>
  );
}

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
 * it: the element that is its link (`anchor`) stops being one (`unlinkMissingReference`).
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
 * its issue's summary is read.
 *
 * Each part it draws stays on the page once it is drawn, hidden or emptied while it shows nothing
 * (`components/kept.tsx`): the thumbnail, the mark of each of a status's three shapes and the
 * space after it (`MarkAndWords`), the span that holds a bare issue reference's mark and key on
 * one line, and each run of the words (`wordRuns`). So a target's answer, a status that changes, a
 * thumbnail the browser cannot draw, a target found missing and another reference at a draft's
 * pill (`conversation/draft-pills.tsx`) change what the parts show, for a box beside it whose
 * reader may be typing. */
export function RefLink({
  address,
  anchor,
  marked = NO_STRETCHES,
  reads,
  route,
  text,
  wordsKept = false,
}: {
  /** Whether `text` is an address of the target (`ReferenceAnchor.address`). */
  address: boolean;
  anchor?: HTMLElement;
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
  const target = useReferenceTarget(route, { text: false });
  const { known, missing, picture, status, title } = target;
  // A link whose words its author wrote keeps them, so it reads no label and makes none of the
  // reads a citation names a post by; every other reads by the naming rule (`useReferenceLabel`),
  // a post as its citation only where its words are its address.
  const label = useReferenceLabel(reads === "words" ? undefined : route, target, address);
  // A reference opening no page of this dashboard - a person, whom nothing shows (R5), and any
  // path the gate refuses - gets no href: its element stays no link.
  const href = useReferenceHref(route);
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
  // exist and for a link whose words its author wrote, the words the author wrote stand. An
  // issue is the issue's own address or a tab of its page (`issueOfRoute`); a link to it whose
  // words its author wrote draws its mark only where the surface marks such a link.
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
  const name =
    reads === "words" || missing
      ? undefined
      : reads === "mention"
        ? mentionDrawn({ known, title: label.text }, shortForm(route))
        : issueKey !== undefined
          ? issue?.key
          : label.text;
  // A post's own name is the one that can be its deleted line, in that line's italic
  // (`DeletedBody`), inside the anchor, so the link stays visible, hoverable and clickable.
  const deleted = reads !== "mention" && issueKey === undefined && label.deleted;
  const issueLabel = issue?.label;
  useLayoutEffect(() => {
    if (anchor === undefined || issueLabel === undefined) {
      return;
    }
    anchor.setAttribute("aria-label", issueLabel);
    return () => anchor.removeAttribute("aria-label");
  }, [anchor, issueLabel]);
  const thumbnail = useKept(picture === failedPicture ? undefined : picture);
  // A bare reference to an issue holds its mark and its key on one line, in a span of their own;
  // a worded link's mark goes before its words, which break as words do. A draft's pill draws one
  // reference after another, so it can come to need the other (`held` and `loose`).
  const held = issueKey !== undefined && reads !== "words";
  const heldSpan = useKept(held ? true : undefined);
  const loose = useKept(held ? undefined : true);
  const runs = wordsKept ? NO_RUNS : wordRuns(text, marked, name, deleted);
  return (
    <>
      {thumbnail === undefined ? null : (
        <KeptThumbnail kept={thumbnail} onError={() => setFailedPicture(thumbnail.value)} />
      )}
      {heldSpan === undefined ? null : (
        <span
          className={!heldSpan.hidden && issue !== undefined ? "whitespace-nowrap" : undefined}
          hidden={heldSpan.hidden}
        >
          <MarkAndWords
            runs={heldSpan.hidden ? NO_RUNS : runs}
            status={heldSpan.hidden ? undefined : issue?.status}
          />
        </span>
      )}
      {loose === undefined ? null : (
        <MarkAndWords
          runs={loose.hidden ? NO_RUNS : runs}
          status={loose.hidden ? undefined : issue?.status}
        />
      )}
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

/** The three shapes of a status mark (`statusGlyph`), in the order `MarkAndWords` keeps them. */
const STATUS_SHAPES: readonly StatusGlyphText[] = ["○", "◐", "✓"];

/**
 * A reference's words, or the name drawn in their place (`runs`), after the status mark of the
 * issue whose status is `status`, where there is one. Each part stays once it is drawn: the mark
 * of each shape (`KeptStatusGlyph`), the space after the mark, and each run of the words
 * (`KeptWordRun`). So a status that comes, goes or takes another shape, and a name drawn in
 * place of the words, change what the parts show and take none of them out.
 */
function MarkAndWords({
  runs,
  status,
}: {
  runs: readonly WordRun[];
  status: string | undefined;
}): ReactNode {
  const shape = status === undefined ? undefined : statusGlyph(status);
  const spaced = useKept(status === undefined ? undefined : true);
  return (
    <>
      {/* The marks are drawn from the first status, as the space after them is. */}
      {spaced === undefined
        ? null
        : STATUS_SHAPES.map((glyph) => (
            <KeptStatusGlyph key={glyph} status={glyph === shape ? status : undefined} />
          ))}
      {spaced === undefined ? null : <TextLeaf text={spaced.hidden ? "" : " "} />}
      <PositionalSlots
        count={runs.length}
        slot={(index) => {
          const run: WordRun | undefined = runs[index];
          return <KeptWordRun run={run} />;
        }}
      />
    </>
  );
}

/** The mark of one of a status's shapes: `status` while the issue's status takes that shape, else
 *  undefined. It is drawn with the first such status and stays, hidden while the status takes
 *  another shape or there is none, with the last status it drew: a mark's shapes are its shape's
 *  alone (`StatusGlyph`), so a status of the same shape changes only its name and its colour. */
function KeptStatusGlyph({ status }: { status: string | undefined }): ReactNode {
  const kept = useKept(status);
  return kept === undefined ? null : <StatusGlyph hidden={kept.hidden} status={kept.value} />;
}

/** One run of a reference's words as `RefLink` draws them (`wordRuns`). */
interface WordRun {
  /** Whether the run holds a deleted post's line, drawn in that line's italic. */
  readonly deleted: boolean;
  /** Whether a search marked the run. */
  readonly marked: boolean;
  readonly text: string;
}

/** The runs of a reference that draws no words of its own (`wordsKept`), or that draws its words
 *  elsewhere. */
const NO_RUNS: readonly WordRun[] = [];

/**
 * The runs a reference's words are drawn in: `text` cut at each stretch a search `marked`, each
 * stretch a run marked whole. With a `name` drawn in place of the words, the runs keep their
 * places and their marks: the first marked run holds the whole name, since none of its
 * characters is one the server matched, or the one run where no search marked any, and every
 * other run is empty. So the answer that names the target, and a target found missing after it,
 * change only what the runs say.
 */
function wordRuns(
  text: string,
  marked: readonly WordStretch[],
  name: string | undefined,
  deleted: boolean
): readonly WordRun[] {
  if (marked.length === 0) {
    return [{ deleted: name !== undefined && deleted, marked: false, text: name ?? text }];
  }
  const runs: WordRun[] = [];
  let from = 0;
  for (const { end, start } of marked) {
    if (from < start) {
      runs.push({ deleted: false, marked: false, text: text.slice(from, start) });
    }
    runs.push({ deleted: false, marked: true, text: text.slice(start, end) });
    from = end;
  }
  if (from < text.length) {
    runs.push({ deleted: false, marked: false, text: text.slice(from) });
  }
  if (name === undefined) {
    return runs;
  }
  const named = runs.findIndex((run) => run.marked);
  return runs.map((run, index) => ({
    deleted: index === named && deleted,
    marked: run.marked,
    text: index === named ? name : "",
  }));
}

/**
 * One run of a reference's words (`wordRuns`) at its place among them (`PositionalSlots`): a
 * stretch a search marked, under a search mark, or one it did not, as its words' one Text node
 * (`TextLeaf`), in the deleted line's italic while it holds a deleted post's line. It is drawn the
 * first time its run holds words, and stays, empty, while it holds none.
 */
function KeptWordRun({ run }: { run: WordRun | undefined }): ReactNode {
  const text = run?.text ?? "";
  const marked = useKept(text === "" ? undefined : run?.marked);
  if (marked === undefined) {
    return null;
  }
  const deleted = text !== "" && run?.deleted === true;
  const words = (
    <TextLeaf
      className={deleted ? "italic" : undefined}
      data-post-deleted={deleted ? "" : undefined}
      text={text}
    />
  );
  return marked.value ? <SearchMark holds={text !== ""}>{words}</SearchMark> : words;
}

/** A search mark React draws: the element the serializer draws over a run the server marked
 *  (`SEARCH_HIGHLIGHT_SELECTOR`), with the class the surface styles its marks with
 *  (`SearchHighlightClassName`), while it `holds` words. One kept with none is no search mark. */
function SearchMark({ children, holds }: { children: ReactNode; holds: boolean }): ReactNode {
  const className = useContext(SearchHighlightClassName);
  return (
    <mark
      {...(holds ? { [SEARCH_HIGHLIGHT_ATTRIBUTE]: "" } : {})}
      className={holds && className !== "" ? className : undefined}
    >
      {children}
    </mark>
  );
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

/** Whether the link pass links `reference`: the one filter both its passes read. */
function linksReference(reference: TextReference, cited: ReadonlySet<string>): boolean {
  return (
    reference.reference !== undefined &&
    cited.has(reference.reference) &&
    // A reference that opens no page of this dashboard stays the words its author wrote: there
    // would be nothing behind the link. A person is the one such reference still read, for the
    // name it is drawn by. The same gate `collectReferenceAnchors` writes the href behind, so
    // the two agree.
    (reference.route === undefined ||
      referenceHref(reference.route) !== undefined ||
      namedWithoutPage(reference.route))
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
 */
export function linkifyDispatchRefs(root: HTMLElement, linking: ReferenceLinking): void {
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
    const found = readTextReferences(value, facts).references.filter((reference) =>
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
    // What the anchor's words read as, by the one rule (`@legion/contracts`'s
    // `referenceReading`): an address standing on its own, which the link pass marks as it wraps
    // one (`data-dispatch-bare`), and a link whose words are its own address, read as the
    // target's current name; a party's mention, whose words hold no code and no formatting over
    // a part of them (`anchorFormatting`), as the mention sign and that name; and a link whose
    // words its author wrote another way as those words.
    const textUrl = wordsAreAddress(text, href);
    const route = textUrl
      ? referenceRouteFromHref(href, appOrigins)
      : nodeRouteFromHref(href, appOrigins);
    if (route === undefined) {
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
    const reads = referenceReading({
      address: href,
      party: isPartyRoute(route),
      words: bare === null ? text : undefined,
      wordsFormatting: formatting[position],
    });
    const reference = buildDispatchReference(route);
    const marked = markedStretches(anchor);
    // A reference that opens no page of this dashboard is its words, as one that cites nothing
    // is: anything that does not resolve to this origin, which no route writes today and none
    // may start writing unnoticed, and a person, whom nothing in Dispatch shows (R5).
    const path = referenceHref(route);
    if (path === undefined && (reads === "words" || !namedWithoutPage(route))) {
      anchor.replaceWith(...anchor.childNodes);
      continue;
    }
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
