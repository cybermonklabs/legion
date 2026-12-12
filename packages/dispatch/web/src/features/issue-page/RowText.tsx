import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { KEPT_SCROLLER, observeScrollers, type RowFocus } from "../../components/scroll-box-names";
import { closedDirective } from "../doc/document-blocks";
import { useAgentText } from "../refs/AgentName";
import { registerCopiedReferences } from "../refs/copy-references";
import { loadedEngine } from "../refs/engine-state";
import { MarkdownBody } from "../refs/MarkdownBody";
import { TextAskCard } from "../refs/markdown-cards";
import type { MarkdownEngine } from "../refs/markdown-engine";
import { useLoadedEngine } from "../refs/parsed-references";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { useReferenceNames } from "../refs/plain-text";
import { WordedLinksMarked } from "../refs/RefLink";
import { useKnownReferences } from "../refs/reference-names";
import { issueOfRoute, parseNodeReference } from "../refs/routes";
import { type SyntaxNode, syntaxRoot, walkSyntax } from "../refs/syntax-tree";
import type { TextSource } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "../refs/WorkspaceLink";
import { joinSplitLinks } from "./joined-links";
import { documentWord } from "./node-row-chip";
import { authorText } from "./page-structure";
import {
  drawnRowReferences,
  knownIssueKeys,
  linkRowReferences,
  type RowReferenceNaming,
  rowReferenceNames,
  rowReferences,
  rowReferenceWords,
} from "./row-references";
import { titleReading } from "./statement-rules";

/**
 * A node's own text, as its row in the outline draws it (R16, R20, R34), and the words of the
 * answer an ask's row carries (`NodeRow.tsx`'s `AskAnswer`), in the size and the colour of the
 * words it is drawn among.
 *
 * A text whose read sent the server's reading of it (`tree`) is drawn from that reading, with
 * the renderer every other surface draws a stored text with (`MarkdownBody`): a heading, bold
 * words, a list and a code span are drawn as what they are, never as the `#`, `**`, `-` and
 * backticks the author typed, and the browser parses nothing to draw them.
 *
 * Either way a reference in the words - a `dispatch://` reference, a dashboard address, the key
 * of an issue that exists - is a link to its target, and a person words with no link (R5), named
 * by the one rule every plain line of a record names a reference by (`useRowNames`): from the
 * page's one batched read of what its references point at, which the page publishes
 * (`refs/reference-names.tsx`), and a party by its own read. An issue reads as its status mark
 * and its key, its title in its accessible name, since a row opens no peek, and a block or a
 * document as a chip in place, named as a tie's chip is, in the plain
 * words the shared projection reads a name to (`target-naming.ts`'s `treeContext`, part G's R4),
 * so a numbered step keeps its number (decisions 66 and 88). A short reference that two or more
 * targets answer to names no one of them: the page publishes it as ambiguous, apart from the
 * names (`KnownReferences.ambiguous`), and it is drawn as its author wrote it, with no link
 * (decisions 62 and 89). A reference with no name yet - one the read has not answered, a gone
 * one - keeps its link and reads as the words its author wrote (R8, issue page decision 350).
 * The row asks the server nothing for a reference the page reads (R21), so the body's own link
 * pass, which reads one target for each reference, is given nothing to link.
 *
 * A reference to a post - a comment, an ask, a part of an ask, a message, or a block of a comment
 * or a message - reads as its citation, as a link to it does (`refs/post-citation.ts`'s
 * `postCitation`): its issue's key or its project document's name, its kind, and its author,
 * named as the page names an author (`AgentText.author`) from what the page's read answered of
 * it (`KnownReferences.cited`), never as the published name holds them. One its author corrected
 * reads as the page published it: a post its author edited by its citation, then ` · edited`
 * (`rowReferenceWords`, `KnownReferences.edited`); one its author deleted by its citation and the
 * deleted line without its time, in the deleted line's italic as a link to it is (`RefLink`), its
 * actor named as the page names an author, as the row's own deleted line names it
 * (`node-line.tsx`'s `DeletedLine`), by issue page decision 342, and not as the published name
 * holds it (`KnownReferences.deleted`).
 *
 * A copy of a selection that holds a reference the row's pass drew writes the reference's
 * address in place of the name it is drawn as, as a copy of a bare reference in a body does, and
 * keeps its link in the rich text: the text hands what its pass drew to the page's one copy
 * handler (`copy-references.ts`), which reads it at the copy.
 *
 * The words are a reading of the text: an `ask` block in a document is a node of the tree of its
 * own, where a reader answers it, so the text draws its question and options rather than a
 * second card to answer it in (`TextAskCard`). Whatever the reading draws that takes the focus -
 * a link, a reference, a picture's control - is out of the tab order, as every other control
 * inside a row is: the tree is one tab stop, and a key reaches a row's links instead (R9,
 * `useTreeKeymap.ts`'s `rowStops`). A view that no tree's keys reach - part V's Verification
 * view and part J's Spec view - passes `tabStops`, which keeps them in the tab order, the links
 * a later pass makes included.
 */
export function RowText({
  focused,
  markdown,
  onRedrawn,
  source,
  tabStops = false,
  tree,
}: {
  /** Whether the row drawing the text holds the focus: out of the tab order, its scrollers keep
   *  their tab stop, named, so the keyboard can scroll them (decision 317, `useOutOfTabOrder`'s
   *  `rowFocus`, which this gives as `"held"` or `"elsewhere"`). A row whose keys bring the
   *  focus to these words passes it, true or false; a text drawn with no such row leaves it
   *  out, and its scrollers are out of the tab order with nothing to bring them back. */
  focused?: boolean;
  /** The text as stored: parsed on the page where `tree` is absent. */
  markdown: string;
  /** Called once the words the text draws change after they were first drawn - a reference
   *  takes the name that came to it - so the row measures its cut again, as it does for words of
   *  another value (`NodeRow.tsx`'s `useClamp`). */
  onRedrawn?: () => void;
  /** The record the text is (`MarkdownBody`'s `source`). */
  source?: TextSource;
  /** Whether the controls inside the text keep their place in the tab order: false in the
   *  outline, whose keys reach them, and true for a view that no tree's keys reach. */
  tabStops?: boolean;
  /** The authoritative whole-row reading, where available; for block callers this can hold more
   *  text, markup, and links than the `markdown` fallback. */
  tree?: DisplayTree;
}): ReactNode {
  // What the reading's words cite, read from the reading itself: a block's stored text is an
  // excerpt, or plain words with its link targets left out (`TreeNode.text`).
  const treeWords = useMemo(() => (tree === undefined ? undefined : wordsOf(tree)), [tree]);
  // A reading that paints a colon line needs the parse to tell a typed block's source line from
  // words (`drawnDirectiveLines`).
  const { engine, failed } = useLoadedEngine(treeWords?.includes(":::") ?? true);
  const parsed = useMemo(() => {
    if (tree !== undefined) return undefined;
    if (engine === undefined) return failed ? titleReading(markdown) : undefined;
    return (engine.parse(markdown)?.toJSON() as DisplayTree | undefined) ?? titleReading(markdown);
  }, [engine, failed, markdown, tree]);
  const reading = tree ?? parsed;
  const words = useMemo(
    () => treeWords ?? (parsed === undefined ? undefined : wordsOf(parsed)),
    [parsed, treeWords]
  );
  // Such a reading is drawn once the parser can say which of its lines are source, so none shows
  // meanwhile, or as it is where the parser's load failed.
  if (reading === undefined || words === undefined) return null;
  if (engine === undefined && !failed && words.includes(":::")) return null;
  return (
    <DrawnText
      engine={engine}
      focused={focused}
      markdown={markdown}
      onRedrawn={onRedrawn}
      source={source}
      tabStops={tabStops}
      tree={reading}
      words={words}
    />
  );
}

/** What a row draws the references of its words by (`useRowNames`): what it names them by, which
 *  its link pass reads whole (`linkRowReferences`), and what it draws beside them. */
interface RowNames extends RowReferenceNaming {
  /** The references among `names` whose post its author deleted, which a row draws in the
   *  deleted line's italic (`KnownReferences.deleted`). */
  readonly deleted: ReadonlySet<string>;
  /** The words each reference is drawn in, as one key, which changes only where one of them
   *  does. */
  readonly drawn: string;
  /** The reads of the references the page reads no name for, which draw nothing. */
  readonly reads: ReactNode;
}

/**
 * What a row draws each reference in `words` as, by the one rule every plain line of a record
 * names a reference by (`useReferenceNames`), so a node's one line and its row draw one
 * reference in the same words: the name the page published from its batched read, and a party's
 * own read, by the issue the record is on (`issue`), where a role is read. The page's names are
 * read once for each of its answers and shared by every row. An issue's name is its title, which
 * a row draws in its accessible name beside its status's words, and its status, which the page's
 * batched read answers beside the name, or the issue's own read where the page read none, is
 * drawn as its mark before its key. A block and a whole document are drawn as chips in place,
 * named as a tie's chip names them, by the line the page's store projects beside the name
 * (`KnownReferences.lines`): a block by the first block of its words that holds any, and a
 * document by the page's word for it alone, since a chip never draws a document's name, which a
 * link and every plain line read it by (decision 39). Until the store has that line, a document
 * is drawn by the word the store's rule gives it by its address and `issue`
 * (`rowReferenceWords`).
 */
function useRowNames(words: string, issue: string | undefined): RowNames {
  const {
    ambiguous,
    cited,
    deleted: deletions,
    edited,
    lines,
    names: known,
  } = useKnownReferences();
  const { author } = useAgentText();
  const issues = useMemo(() => knownIssueKeys(known), [known]);
  const found = useMemo(() => rowReferences(words, issues, ambiguous), [ambiguous, issues, words]);
  // A document's own read would answer only the name its chip never draws.
  const addresses = useMemo(
    () => [
      ...new Set(
        found
          .filter((one) => documentWord(one.route, issue) === undefined)
          .map((one) => one.reference)
      ),
    ],
    [found, issue]
  );
  const { names: named, reads } = useReferenceNames(addresses, issue);
  // A post is named by its citation, its author and, where the page read it as deleted, the
  // actor of its delete named by the page's rule for an author, in place of the published name,
  // which names them as no registry knows them (`rowReferenceNames`).
  const names = useMemo(
    () =>
      rowReferenceNames(
        found,
        { cited, deleted: deletions, lines },
        (reference) => named.get(reference)?.name,
        issue,
        author
      ),
    [author, cited, deletions, found, issue, lines, named]
  );
  // Each issue's status, as the same names answer it beside the name (`ReferenceName.status`).
  const statuses = useMemo(() => {
    const byStatus = new Map<string, string>();
    for (const reference of addresses) {
      const status = named.get(reference)?.status;
      if (status !== undefined) byStatus.set(reference, status);
    }
    return byStatus;
  }, [addresses, named]);
  const deleted = useMemo(
    () => new Set(found.map((one) => one.reference).filter((one) => deletions.has(one))),
    [deletions, found]
  );
  const drawn = useMemo(
    () =>
      found
        .map((one) => {
          const drawn = rowReferenceWords(one, { edited, names, statuses }, issue);
          return drawn.key === undefined
            ? ` ${drawn.words}`
            : `${drawn.key} ${drawn.status} ${drawn.title}`;
        })
        .join("\n"),
    [edited, found, issue, names, statuses]
  );
  // One value for as long as every field holds, so the row's link pass runs again only when one
  // of them changes.
  return useMemo(
    () => ({ ambiguous, deleted, drawn, edited, issues, names, reads, statuses }),
    [ambiguous, deleted, drawn, edited, issues, names, reads, statuses]
  );
}

/** Calls `onRedrawn` after each commit, past the first, in which `drawn`, the words a row's
 *  references are drawn in (`RowNames.drawn`), changed: a reference took the name that came to
 *  it. Words drawn again as they were - a later read's names in new objects - call nothing, so a
 *  row held whole in view keeps its length (decision 261). */
function useRedrawn(drawn: string, onRedrawn: (() => void) | undefined): void {
  const first = useRef(true);
  const called = useRef(onRedrawn);
  called.current = onRedrawn;
  // biome-ignore lint/correctness/useExhaustiveDependencies: what changed is `drawn`, and `onRedrawn` is read from its ref.
  useLayoutEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    called.current?.();
  }, [drawn]);
}

/** The mark a reference in a node's words carries where it is drawn as a chip (`styles.css`). */
const ROW_CHIP = "data-row-chip";

/** The mark the deleted line carries wherever it is drawn (`DeletedBody`, `RefLink`). */
const POST_DELETED = "data-post-deleted";

/** A line ending as the parser ends lines, which `split` keeps. */
const LINE_ENDING = /(\r\n|\r|\n)/u;

/** `text` without the opening and closing lines of each typed block the one parser reads in it,
 *  and with no blank line left where one stood: the rule every view that draws a node's words
 *  leaves those lines out by (decision 94). The parse takes no typed-block step, so every
 *  container directive stays one, typed or not (`MarkdownEngine.syntax`), and a colon line in
 *  code, or one no block opens or closes, stays. `text` as it is where `engine` has not loaded,
 *  or refuses it. */
export function withoutDirectiveLines(text: string, engine = loadedEngine()): string {
  const tree = text.includes(":::")
    ? engine?.syntax(text, undefined, undefined, "none")
    : undefined;
  if (tree === undefined) return text;
  const lines = new Set<number>();
  walkSyntax(syntaxRoot(tree), (node) => {
    const at = node.type === "containerDirective" ? node.position : undefined;
    if (at !== undefined) {
      lines.add(at.start.line);
      if (closedDirective(node)) lines.add(at.end.line);
    }
    return true;
  });
  if (lines.size === 0) return text;
  const pieces = text.split(LINE_ENDING);
  let kept = "";
  for (let at = 0; at < pieces.length; at += 2) {
    if (!lines.has(at / 2 + 1)) kept += `${pieces[at]}${pieces[at + 1] ?? ""}`;
  }
  return kept;
}

/** The end of the line `from` stands on in `source`: its `\r` or `\n`, or the end of `source`. */
function lineEnd(source: string, from: number): number {
  let end = from;
  while (end < source.length && source[end] !== "\n" && source[end] !== "\r") end += 1;
  return end;
}

/** The colons of the closing fence that ends at `end` of `source`. */
function closingColons(source: string, end: number): string {
  let last = end;
  while (last > 0 && source[last - 1] !== ":") last -= 1;
  let first = last;
  while (first > 0 && source[first - 1] === ":") first -= 1;
  return source.slice(first, last);
}

/**
 * The lines a reading of `markdown` draws for the typed blocks it does not keep, in document
 * order: the read-only parse draws such a container directive as its opening line, its content
 * and, where a fence closes it, the fence's colons, each line a paragraph of its own
 * (`typed-block-drawing.ts`'s `drawDirective`). The directives `markdown` holds are read from its
 * syntax with no typed-block step, and the typed blocks among them from the syntax of the parse
 * that draws it.
 */
function drawnDirectiveLines(engine: MarkdownEngine, markdown: string): string[] {
  const every = engine.syntax(markdown, undefined, undefined, "none");
  const read = engine.syntax(markdown);
  if (every === undefined || read === undefined) return [];
  const typed = new Set<number | undefined>();
  walkSyntax(syntaxRoot(read), (node) => {
    if (node.type === "containerDirective") typed.add(node.position?.start.offset);
    return true;
  });
  const source = markdown.startsWith("\ufeff") ? markdown.slice(1) : markdown;
  const lines: string[] = [];
  const visit = (node: SyntaxNode): void => {
    for (const child of node.children ?? []) {
      const start = child.type === "containerDirective" ? child.position?.start.offset : undefined;
      const end = child.position?.end.offset;
      if (start === undefined || end === undefined || typed.has(start)) {
        visit(child);
        continue;
      }
      lines.push(source.slice(start, lineEnd(source, start)));
      visit(child);
      if (closedDirective(child)) lines.push(closingColons(source, end));
    }
  };
  visit(syntaxRoot(every));
  return lines;
}

/** The mark a paragraph of a painted reading carries once the row has taken it out as a typed
 *  block's source line: the line it held, which a pass after a repaint matches again. */
const SOURCE_LINE = "data-source-line";

/** Takes `lines`, the source lines a reading drew for its typed blocks (`drawnDirectiveLines`),
 *  out of the words it painted into `root`: each paragraph that holds the next of them, in
 *  document order, is emptied and drawn as none. Run again after every paint; it finds nothing
 *  to do twice. */
function dropDirectiveLines(root: HTMLElement, lines: readonly string[]): void {
  let next = 0;
  for (const paragraph of root.querySelectorAll("p")) {
    if (next === lines.length) return;
    const held = paragraph.getAttribute(SOURCE_LINE) ?? paragraph.textContent;
    if (held !== lines[next]) continue;
    next += 1;
    if (paragraph.hasAttribute(SOURCE_LINE)) continue;
    paragraph.setAttribute(SOURCE_LINE, held);
    paragraph.textContent = "";
    paragraph.hidden = true;
  }
}

/**
 * Follows an address of this application in a node's words in place, on a plain click, as a link
 * the router draws does: the words are drawn as HTML (`MarkdownBody`, `linkRowReferences`), and
 * their links would load the whole page again. An address at any origin of this Dispatch
 * (`dispatchOrigins`) is followed on the page's own, where the reader holds a session. A click
 * with a key held or with another button, a link to a download, to another window, to an origin
 * Dispatch does not name or to a path the server answers itself (`SERVER_ROOT`), and a click a
 * picture already answered (`DispatchPicture`) are the browser's. A link to the address the
 * reader is at replaces it, as the router's `Link` does, so Back leaves the page as it does from a
 * tie's chip to that address.
 */
function useFollowInPlace(): (event: MouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const here = useLocation();
  const workspace = useContext(AgentWorkspaceNavigation);
  const current = `${here.pathname}${here.search}${here.hash}`;
  return useCallback(
    (event: MouseEvent<HTMLElement>) => {
      if (event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (!(anchor instanceof HTMLAnchorElement) || !event.currentTarget.contains(anchor)) return;
      if (!opensInThisTab(anchor)) return;
      const url = new URL(anchor.href, window.location.href);
      if (!dispatchOrigins().includes(url.origin) || SERVER_ROOT.test(url.pathname)) return;
      event.preventDefault();
      if (openStandaloneAgentPath(workspace, anchor, url.pathname, url.search, url.hash)) return;
      const path = `${url.pathname}${url.search}${url.hash}`;
      navigate(path, { replace: path === current });
    },
    [current, navigate, workspace]
  );
}

/** The path roots the server answers itself and the page has no route for: its API, sign-in,
 *  sockets, health and built assets (`serverRoots` and `assetRoots` of
 *  `packages/envoy/internal/dispatch/routes/router.go`). */
const SERVER_ROOT = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;

/** What takes the focus in a drawn text: every control a reading can hold. */
export const FOCUSABLE = "a[href], area[href], button, input, select, textarea, iframe, [tabindex]";

/**
 * Keeps every control inside `box` out of the tab order while `out` holds: the ones it is drawn
 * with, and the ones that arrive after - a reference's link once its target answers, a picture
 * once it loads - as they arrive. An element that scrolls its own content is one too, since
 * Firefox gives it a tab stop of its own, and Chromium does while it holds no control in the tab
 * order (`observeScrollers` in `components/scroll-box-names.ts` finds each). The outline is one
 * tab stop and its keys reach a row's controls (R9); a view that no tree's keys reach passes
 * `out` false, leaving every control's tab index untouched while still naming overflowing
 * scrollers by the shared rule (`observeScrollers`).
 *
 * `rowFocus` says how the focus of the row that draws `box` stands. `"held"`: the row holds
 * it, and every scroller whose content runs past its box keeps its tab stop, named by what it
 * scrolls (`scrollerName` in `components/scroll-box-names.ts`), so a reader on the keyboard can
 * scroll it sideways. While it keeps its tab stop, a scroller carries `data-kept-scroller`
 * (`KEPT_SCROLLER`); it loses the mark and gets back its own name and role whenever its content
 * fits, `rowFocus` leaves `"held"`, or the hook lets it go. `"elsewhere"`: the row's keys bring
 * the focus to the words but the row does not hold it now, so each scroller is out of the tab
 * order and carries `data-parked-scroller` (`PARKED_SCROLLER`) until the row holds the focus or
 * the hook lets it go. Left out: no row's focus is wired to `box`, so a scroller is out of the
 * tab order and carries no mark, for nothing brings it back.
 */
export function useOutOfTabOrder(
  box: RefObject<HTMLElement | null>,
  out: boolean,
  { rowFocus }: { readonly rowFocus?: RowFocus } = {}
): void {
  // `rowFocus` matters only while `out` holds, so a view with tab stops, which draws every
  // row with `out` false, does not rebuild its watcher at each move of the focus between rows.
  const focus = out ? rowFocus : undefined;
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    if (!out) {
      return observeScrollers(element, { mode: "name-only" });
    }
    return observeScrollers(element, {
      mode: "out-of-tab-order",
      onControls: (kept) => {
        for (const control of element.querySelectorAll<HTMLElement>(FOCUSABLE)) {
          if (
            !kept.has(control) &&
            !control.hasAttribute(KEPT_SCROLLER) &&
            control.tabIndex !== -1
          ) {
            control.tabIndex = -1;
          }
        }
      },
      rowFocus: focus,
    });
  }, [box, focus, out]);
}

/** `RowText`'s `focused` as the row focus its scrollers are told (`useOutOfTabOrder`): left out
 *  where no row's keys bring the focus to the words. */
function rowFocusOf(focused: boolean | undefined): RowFocus | undefined {
  if (focused === undefined) return undefined;
  return focused ? "held" : "elsewhere";
}

/** A text drawn from its reading, with every control it holds taken out of the tab order unless
 *  `tabStops` holds: the ones it is drawn with, and the ones the reading puts in after - a
 *  reference's link once its target answers, a picture once it loads - as they arrive. A
 *  reference to a corrected post carries its mark (`RowText`). */
function DrawnText({
  engine,
  focused,
  markdown,
  onRedrawn,
  source,
  tabStops,
  tree,
  words,
}: {
  engine: MarkdownEngine | undefined;
  focused: boolean | undefined;
  markdown: string;
  onRedrawn: (() => void) | undefined;
  source: TextSource | undefined;
  tabStops: boolean;
  tree: DisplayTree;
  words: string;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const directiveLines = useMemo(
    () =>
      engine === undefined || !words.includes(":::") ? [] : drawnDirectiveLines(engine, markdown),
    [engine, markdown, words]
  );
  const issue = source?.issue;
  const rowNames = useRowNames(words, issue);
  // After every paint of the reading, and again when the references take their names. The
  // row's pass takes its links out of the tab order as it makes them; a view with tab stops
  // puts them back.
  const link = useCallback(() => {
    const element = box.current;
    if (element === null) return;
    dropDirectiveLines(element, directiveLines);
    // A link whose words carry a mark is drawn as one anchor (decision 407).
    joinSplitLinks(element);
    linkRowReferences(element, rowNames, issue);
    for (const anchor of element.querySelectorAll<HTMLAnchorElement>("a[data-row-reference]")) {
      const reference = anchor.getAttribute("data-row-reference") ?? "";
      const route = parseNodeReference(reference);
      if (route !== undefined && issueOfRoute(route) === undefined) {
        anchor.setAttribute(ROW_CHIP, "");
      }
      // A deleted post's line is in the deleted line's italic, as a link to it is (`RefLink`).
      if (rowNames.deleted.has(reference)) {
        anchor.classList.add("italic");
        anchor.setAttribute(POST_DELETED, "");
      } else if (anchor.hasAttribute(POST_DELETED)) {
        anchor.classList.remove("italic");
        anchor.removeAttribute(POST_DELETED);
      }
      if (tabStops) anchor.removeAttribute("tabindex");
    }
  }, [directiveLines, issue, rowNames, tabStops]);
  useLayoutEffect(link, [link]);
  // The references the row's pass drew go to the page's one copy handler, read from the words at
  // the copy (`drawnRowReferences`), so a copy writes each one's address in place of its name.
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    return registerCopiedReferences(element, () => drawnRowReferences(element));
  }, []);
  useRedrawn(rowNames.drawn, onRedrawn);
  useOutOfTabOrder(box, !tabStops, { rowFocus: rowFocusOf(focused) });
  const follow = useFollowInPlace();
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the press is the links' own, followed in place.
    // biome-ignore lint/a11y/useKeyWithClickEvents: a link's Enter is a click, which this follows.
    <div className="min-w-0 break-words" onClick={follow} ref={box} {...authorText}>
      {rowNames.reads}
      <TextAskCard.Provider value={undefined}>
        {/* The body's own link pass is held to the references of `referenceText`: none, so it
            reads no target, and the row's pass links what the words cite (`linkRowReferences`).
            The row's `useOutOfTabOrder` names or keeps the body's scrollers, so the body names
            none of its own. A link whose words its author wrote keeps those words alone, with no
            status mark. */}
        <WordedLinksMarked.Provider value={false}>
          <MarkdownBody
            elementTiming="issue-page-row"
            markdown={markdown}
            namesScrollers={false}
            onRendered={link}
            referenceText=""
            source={source}
            surface="node-row-words"
            tree={tree}
          />
        </WordedLinksMarked.Provider>
      </TextAskCard.Provider>
    </div>
  );
}
