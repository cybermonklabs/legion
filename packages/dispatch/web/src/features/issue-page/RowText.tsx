import { replaceEqualDeep } from "@tanstack/react-query";
import {
  type FocusEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";

import type { DisplayTree } from "../../api/types";
import { useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { TextAskCard } from "../refs/markdown-cards";
import { drawsWithoutTheEngineNow, loadedEngine } from "../refs/markdown-engine";
import { useOwnerAgentText } from "../refs/owner-agent-text";
import { type LoadedEngine, useLoadedEngine } from "../refs/parsed-references";
import { isPlainClick } from "../refs/picture-lightbox";
import { useReferenceNamesWhereUnread } from "../refs/plain-text";
import { useKnownReferences } from "../refs/reference-names";
import { parseNodeReference } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import type { TextSource } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { ELEMENT_TIMING, markFirstLine } from "../refs/useRenderedMarkdown";
import { heldLineWords, useHeldChipLines } from "./held-lines";
import { placedStorePath, placeStoreLinks } from "./lenses/store-link";
import { documentWord } from "./node-row-chip";
import { authorText } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { readsOnlyWhereNamed } from "./row-body";
import {
  knownIssueKeys,
  linkRowReferences,
  rowReferenceNames,
  rowReferences,
  rowReferenceWords,
} from "./row-references";
import { titleReading } from "./statement-rules";
import { tabOrderObserver } from "./tree-tab-order";
import { useLinkFollow, ViewFollow, type ViewFollowing } from "./view-follow";

/** The Element Timing identifier (`elementtiming`) every row of the issue page gives the element
 *  that paints the start of its first line, by which the load rows read when the row was first
 *  painted (`e2e/load-instruments.ts`). A row whose first line is its node's words hands it to
 *  `RowText` (`elementTiming`), with `trailFollows` where its trail follows them; a row that
 *  draws that line itself spreads `rowTiming` on the element that paints it. Today's Dashboard
 *  names it nowhere. */
export const ROW_TIMING = "issue-page-row";

/** `ROW_TIMING` as the attribute a row spreads on the element that paints the start of its first
 *  line, `<p {...rowTiming}>`, so the attribute is spelled once (`ELEMENT_TIMING`). */
export const rowTiming: Readonly<Record<string, string>> = Object.freeze({
  [ELEMENT_TIMING]: ROW_TIMING,
});

/** The mark of the element `MarkdownBody` paints a text into (`markdown-engine.ts`'s
 *  `markdownClassName`), the one `styles.css` lays out inline before a row's trail. */
const BODY = ".dispatch-markdown";

/** Gives `identifier` to the element that paints the first line of the text drawn in `box`, a
 *  `DrawnText`'s own box (`markFirstLine`): an element of the body `box` holds, or where
 *  `trailFollows` holds, the words' box `box` stands in for a line the body's element or its
 *  last paragraph holds, since `styles.css` lays `box`, the body and that paragraph out inline
 *  there. It reads no style and no layout. Nothing where `identifier` is undefined. */
function markTextLine(
  box: HTMLElement,
  identifier: string | undefined,
  trailFollows: boolean
): void {
  if (identifier === undefined) return;
  const body = box.querySelector<HTMLElement>(`:scope > ${BODY}`);
  if (body !== null) markFirstLine(body, identifier, trailFollows ? box.parentElement : null);
}

/**
 * A node's own text, as its row in the outline draws it (R16, R20, R34), and the words of the
 * answer an ask's row carries (`NodeRow.tsx`'s `AskAnswer`), in the size and the colour of the
 * words it is drawn among.
 *
 * A text whose read sent the server's reading of it (`tree`) is drawn from that reading, with
 * the renderer every other surface draws a stored text with (`MarkdownBody`): a heading, bold
 * words, a list and a code span are drawn as what they are, never as the `#`, `**`, `-` and
 * backticks the author typed, and the browser parses nothing to draw them. A text whose read
 * sent none - a server of the build before, during a rolling deploy - is parsed on the page by
 * the shared engine and drawn the same way from that parse (`ParsedText`), as the renderer's
 * other callers draw a text a Dispatch from before trees sent bare, so a row reads the same
 * whether or not its read sent a reading.
 *
 * Either way a reference in the words - a `dispatch://` reference, a dashboard address, the key
 * of an issue that exists - is a link to its target, and a person words with no link (R5), named
 * by the one rule every plain line of a record names a reference by (`useRowNames`): from the
 * page's one batched read of what its references point at, which the page publishes
 * (`refs/reference-names.tsx`), and a party by its own read. An issue reads as its key and
 * title, and a block or a document as a chip in place, named as a tie's chip is, in the plain
 * words the shared projection reads a name to (`tree-drafts.ts`'s `treeContext`, part G's R4),
 * so a numbered step keeps its number (decisions 66 and 88). A short reference that two or more
 * targets answer to names no one of them: the page publishes it as ambiguous, apart from the
 * names (`KnownReferences.ambiguous`), and it is drawn as its author wrote it, with no link
 * (decisions 62 and 89). A reference with no name yet - one the read has not answered, a gone
 * one - keeps its link and reads as the words its author wrote (R8, issue page decision 350).
 * The row asks the server nothing for a reference the page reads (R21), so the body's own link
 * pass, which reads one target for each reference, is given nothing to link.
 *
 * A reference to a post its author corrected reads as the page published it (INFRA-1523, R2 and
 * R3): a post its author edited by its words, cut, then ` · edited` (`rowReferenceWords`,
 * `KnownReferences.edited`); one its author deleted by the deleted line without its time, in
 * the deleted line's italic as a link to it is (`RefLink`), its actor named as the page names an
 * author (`AgentText.author`), as the row's own deleted line names it (`node-line.tsx`'s
 * `DeletedLine`), by issue page decision 342, and not as the published name holds it
 * (`KnownReferences.deleted`).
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
  elementTiming,
  focused = false,
  markdown,
  onRedrawn,
  source,
  tabStops = false,
  trailFollows = false,
  tree,
}: {
  /** The Element Timing identifier of the element that paints the text's first line
   *  (`MarkdownBody`'s `elementTiming`): `ROW_TIMING` where the text is the start of a row's
   *  first line on the issue page, and none for every other text. */
  elementTiming?: string;
  /** Whether the row drawing the text holds the focus: out of the tab order, its scrollers keep
   *  their tab stop, named, so the keyboard can scroll them (decision 317, `useOutOfTabOrder`'s
   *  `keepScrollers`). */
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
  /** Whether the row's trail follows the text in the words' box that holds it, which `styles.css`
   *  then lays the text's element, its body and its last paragraph out inline in: that box paints
   *  a first line either of them holds, and carries `elementTiming` in their place. */
  trailFollows?: boolean;
  /** The server's reading of `markdown`, where its read sent one. */
  tree?: DisplayTree;
}): ReactNode {
  // `DrawnText` is called rather than drawn, so its hooks and its box are this component's own:
  // one fiber a text where there were two. Where no reading came, the text is parsed here, in the
  // render that draws it, by the shared engine once it has loaded; until it has, `ParsedText`,
  // its child, waits for its load and hands it back (`landed`), as `useLoadedEngine` reads it.
  const [landed, setLanded] = useState<LoadedEngine | undefined>(undefined);
  const engine = tree === undefined ? (landed?.engine ?? loadedEngine()) : undefined;
  // Where the page has stopped waiting for a load still out, the text is drawn without the
  // engine until it lands, as `useLoadedEngine` reads it (`drawsWithoutTheEngineNow`).
  const failed =
    tree === undefined &&
    engine === undefined &&
    (landed?.failed === true || drawsWithoutTheEngineNow());
  const reading = useMemo(() => {
    if (tree !== undefined) return tree;
    if (engine === undefined) return failed ? titleReading(markdown) : undefined;
    return (engine.parse(markdown)?.toJSON() as DisplayTree | undefined) ?? titleReading(markdown);
  }, [engine, failed, markdown, tree]);
  return DrawnText({
    elementTiming,
    focused,
    markdown,
    onRedrawn,
    source,
    tabStops,
    trailFollows,
    tree: reading,
    waiting:
      tree === undefined && engine === undefined ? <ParsedText onLanded={setLanded} /> : null,
  });
}

/** A text whose read sent no reading of it is parsed on the page by the shared engine
 *  (`MarkdownEngine.parse`) into the document the server's reading of it would be, and drawn
 *  from that parse as a text with a reading is (`RowText`). It is parsed in the render that
 *  draws it, however long it is, so it is drawn in the commit that mounts it, as a reading is.
 *  Nothing is drawn while the engine loads, so no mark the author typed shows raw meanwhile:
 *  meanwhile this child of the text asks for the load and hands `onLanded` the engine once it
 *  lands, or once its load has failed, in the layout phase, before the commit is painted
 *  (`useLoadedEngine`), and draws nothing. A text the parser refuses is drawn as one run of its
 *  characters (`titleReading`), and so is every text once the engine's load has failed, which
 *  the renderer then draws as it draws any reading with no engine: as the text's own characters
 *  (`MarkdownBody`). So no row's words are lost from the page. */
function ParsedText({ onLanded }: { readonly onLanded: (loaded: LoadedEngine) => void }): null {
  const { engine, failed } = useLoadedEngine();
  useLayoutEffect(() => {
    if (engine !== undefined || failed) onLanded({ engine, failed });
  }, [engine, failed, onLanded]);
  return null;
}

/** What a row draws the references of its words by (`useRowNames`). */
interface RowNames {
  readonly ambiguous: ReadonlySet<string>;
  /** The references among `names` whose post its author deleted, which a row draws in the
   *  deleted line's italic (`KnownReferences.deleted`). */
  readonly deleted: ReadonlySet<string>;
  /** The words each reference is drawn in, as one key, which changes only where one of them
   *  does. */
  readonly drawn: string;
  /** The references whose post its author edited, which a row marks ` · edited` after the cut
   *  (`KnownReferences.edited`). */
  readonly edited: ReadonlySet<string>;
  /** The keys the page's batched read named an issue for: a row links one where it stands bare. */
  readonly issues: readonly string[];
  /** The name each reference is drawn by, an issue's title apart from its key, and a block's
   *  first block of words, which a chip in place names it by (`rowReferenceWords`). */
  readonly names: ReadonlyMap<string, string>;
  /** The reads of the references the page reads no name for, which draw nothing. */
  readonly reads: ReactNode;
}

/** The agent text a row's words name an author by: the one the view's owner reads for every row
 *  (`row-reads.tsx`), and where no owner stands above, the row's own read, as before. */
function useRowWordsAgentText() {
  return useOwnerAgentText(useAgentText);
}

/**
 * What a row draws each reference in `words` as, by the one rule every plain line of a record
 * names a reference by (`useReferenceNames`), so a node's one line and its row draw one
 * reference in the same words: the name the page published from its batched read, and a party's
 * own read, by the issue the record is on (`issue`), where a role is read. The page's names are
 * read once for each of its answers and shared by every row. An issue's name is its title, which
 * a row draws apart from its key. A block and a whole document are drawn as chips in place,
 * named as a tie's chip names them, by the line the page's store projects beside the name
 * (`KnownReferences.lines`): a block by the first block of its words that holds any, and a
 * document by the page's word for it alone, since a chip never draws a document's name, which a
 * link and every plain line read it by (decision 39). Until the store has that line, a document
 * is drawn by the word the store's rule gives it by its address and `issue`
 * (`rowReferenceWords`).
 * Until the store has the line of a block the tree holds words of, the block is drawn by the
 * words of the line the tree holds for it (`useHeldKnownReferences`).
 */
function useRowNames(words: string, issue: string | undefined): RowNames {
  // The page's names with the words of the line the tree holds joined into `lines` for each block
  // these words cite that the names read has not named yet (`useHeldKnownReferences`), read under
  // the name the line below calls, which this file keeps as it stands: its changes are added lines
  // only (`c-rowtext-ruling`). With no owner of the tree above - today's Dashboard - it returns
  // the store's value unchanged.
  const useKnownReferences = () => useHeldKnownReferences(words);
  const { ambiguous, deleted: deletions, edited, lines, names: known } = useKnownReferences();
  // The agent text the view's owner reads once for every row (`useRowWordsAgentText`), read under
  // the name the line below calls, as `useKnownReferences` is above.
  const useAgentText = useRowWordsAgentText;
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
  const { names: named, reads } = useReferenceNamesWhereUnread(addresses, issue);
  // A post the page read as deleted is named by its deleted line, the actor named by the page's
  // rule for an author, in place of the published name, which names the actor as no registry
  // knows it (`rowReferenceNames`).
  const names = useMemo(
    () =>
      rowReferenceNames(
        found,
        { deleted: deletions, lines },
        (reference) => named.get(reference)?.name,
        issue,
        author
      ),
    [author, deletions, found, issue, lines, named]
  );
  const deleted = useMemo(
    () => new Set(found.map((one) => one.reference).filter((one) => deletions.has(one))),
    [deletions, found]
  );
  const drawn = useMemo(
    () =>
      found
        .map((one) => {
          const { key, words: name } = rowReferenceWords(one, names, issue, edited);
          return `${key ?? ""} ${name}`;
        })
        .join("\n"),
    [edited, found, issue, names]
  );
  return { ambiguous, deleted, drawn, edited, issues, names, reads };
}

/**
 * The page's names as a row's words read them (`useKnownReferences`), with the words of the line
 * the tree holds (`held-lines.ts`' `heldLineWords`) joined into `lines` for each block `words`
 * cite that the store holds nothing for yet: no line, no name, not gone and not answered with no
 * words. Those are the words the store projects for that block once the names read answers, read
 * by the same rule, so its chip in place is drawn from the row's first drawing in the words the
 * read names it by, and the read's answer writes nothing over them. Drawn by its address until
 * then, as its author wrote it, the chip took other words as the names came, and the words after
 * it in its line moved to the next one: at 390 px, 25 px down, about 1.9 s into a load (R3). The
 * names read stays the authority: once the store holds a block's line, that line is drawn, as
 * the base draws it, whatever the tree held. Where no owner of the tree holds lines - today's
 * Dashboard - or the names read stands refused, it is the store's value itself, and so it is for a
 * block whose line the engine cannot read yet, as the row renders: the chip is drawn by its
 * address until the store names it, as before. It asks for no render of its own when the engine
 * loads - the outline draws its rows once the engine the page started has loaded - so a row draws
 * no more often than it did. The references are found as `useRowNames` finds them, from the same
 * cached reading of the words (`rowReferences`).
 */
function useHeldKnownReferences(words: string) {
  const known = useKnownReferences();
  const held = useHeldChipLines();
  const { ambiguous, gone, lines, names, unnamed } = known;
  const issues = useMemo(() => knownIssueKeys(names), [names]);
  const found = useMemo(() => rowReferences(words, issues, ambiguous), [ambiguous, issues, words]);
  return useMemo(() => {
    if (held === undefined) return known;
    let joined: Map<string, string> | undefined;
    for (const { reference, route } of found) {
      if (
        referenceTargetKind(route) !== "block" ||
        lines.has(reference) ||
        names.has(reference) ||
        gone.has(reference) ||
        unnamed.has(reference)
      ) {
        continue;
      }
      const line = held.get(reference);
      const lineWords = line === undefined ? undefined : heldLineWords(line);
      if (lineWords === undefined) continue;
      joined ??= new Map(lines);
      joined.set(reference, lineWords);
    }
    return joined === undefined ? known : { ...known, lines: joined };
  }, [found, gone, held, known, lines, names, unnamed]);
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

/** A typed block's source line in a node's words: its opening `:::requirement{#r1}`, or its
 *  closing `:::`. It is markup and no word of the node (part G's R4, the tester's F20): a
 *  decision's text holds the lines of a typed block inside its own `decision` block, and both
 *  its stored text and its reading carry them as they stand. */
const DIRECTIVE_LINE = /^[ \t]*:{3,}(?:[a-z_][^\n]*)?[ \t]*$\n?/gmu;

/** `text` without a typed block's source lines, and with no blank line left where one stood:
 *  the rule every view that draws a node's words leaves those lines out by (decision 94). The
 *  pattern stays in this file, since its `g` flag carries `lastIndex` from one `test` or `exec`
 *  to the next; `replace` starts from the beginning each time. */
export function withoutDirectiveLines(text: string): string {
  return text.includes(":::") ? text.replace(DIRECTIVE_LINE, "") : text;
}

/** Takes a typed block's source lines out of the words a reading painted into `root`, as the
 *  row's link pass edits them (`linkRowReferences`): every text outside code, and a paragraph
 *  that held nothing else is drawn as none. Run again after every paint; it finds nothing to do
 *  twice. */
function dropDirectiveLines(root: HTMLElement): void {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (
      node instanceof Text &&
      node.data.includes(":::") &&
      node.parentElement?.closest("code, pre") == null
    ) {
      texts.push(node);
    }
  }
  for (const text of texts) {
    const kept = withoutDirectiveLines(text.data);
    if (kept === text.data) continue;
    text.data = kept;
    const block = text.parentElement?.closest("p");
    if (block instanceof HTMLElement && (block.textContent ?? "").trim() === "")
      block.hidden = true;
  }
}

/**
 * Follows an address of this application in a node's words in place, on a plain click, as a link
 * the router draws does: the words are drawn as HTML (`MarkdownBody`, `linkRowReferences`), and
 * their links would load the whole page again. A click with a key held or with another button, a
 * link to a download, to another window, to another origin or to a path the server answers
 * itself (`SERVER_ROOT`), and a click a picture already answered (`DispatchPicture`) are the
 * browser's. A link to the address the reader is at replaces it, as the router's `Link` does, so
 * Back leaves the page as it does from a tie's chip to that address.
 */
function useFollowInPlace(): (event: MouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const here = useLocation();
  const current = `${here.pathname}${here.search}${here.hash}`;
  return useCallback(
    (event: MouseEvent<HTMLElement>) => {
      if (event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
      const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (!(anchor instanceof HTMLAnchorElement) || !event.currentTarget.contains(anchor)) return;
      if (anchor.hasAttribute("download") || anchor.getAttribute("target") !== null) return;
      const url = new URL(anchor.href, window.location.href);
      if (url.origin !== window.location.origin || SERVER_ROOT.test(url.pathname)) return;
      event.preventDefault();
      const path = `${url.pathname}${url.search}${url.hash}`;
      navigate(path, { replace: path === current });
    },
    [current, navigate]
  );
}

/**
 * Hands `into` the handler `useFollowInPlace` makes, and draws nothing. That hook reads the
 * router's `navigate`, and so the route's context, which takes a new value each time the shell
 * draws its `<Routes>` again - a press on Details or on Keys does, as their state is the shell's
 * (`app.tsx`'s `ShellProviders`) - and each component that reads it is drawn again then. Read in
 * this child, that is the child alone, and not the row's text and its body: read in the text
 * itself, every row's text of a large issue was drawn again in such a press's task. The handler
 * goes to a link's full path, so where it is read changes nothing of where a link goes.
 */
function FollowReader({
  into,
}: {
  into: RefObject<((event: MouseEvent<HTMLElement>) => void) | null>;
}): null {
  const follow = useFollowInPlace();
  useLayoutEffect(() => {
    into.current = follow;
  }, [follow, into]);
  return null;
}

/**
 * The one follower of a view's links, which stands above the view's rows (`TreeRows`, each
 * filter's body): it reads the route once for the view (`RouteFollower`), where each row's text
 * read it for itself (`FollowReader`) and each of its router links for itself (react-router's
 * `Link`), and hands every text and link under it the one handler of each kind
 * (`ViewFollowing`). A text under it draws no follower of its own, and a row's link under it is
 * drawn as the `<a href>` its `Link` renders (`view-follow.tsx`'s `rowLink`). The handlers keep
 * their identity for the view's life, so a new route context draws the route's reader alone
 * again, as each text's own did.
 */
export function ViewFollower({ children }: { readonly children: ReactNode }): ReactNode {
  const route = useRef<ViewFollowing | null>(null);
  const following = useMemo<ViewFollowing>(
    () => ({
      link: (event) => route.current?.link(event),
      text: (event) => route.current?.text(event),
    }),
    []
  );
  return (
    <ViewFollow.Provider value={following}>
      {children}
      <RouteFollower into={route} />
    </ViewFollow.Provider>
  );
}

/** Hands `into` the view's two handlers, a text's (`useFollowInPlace`) and a link's
 *  (`useLinkFollow`), and draws nothing: the one reader of the route's context a view's rows
 *  follow their links by (`ViewFollower`), as `FollowReader` is one text's. */
function RouteFollower({ into }: { readonly into: RefObject<ViewFollowing | null> }): null {
  const text = useFollowInPlace();
  const link = useLinkFollow();
  useLayoutEffect(() => {
    into.current = { link, text };
  }, [into, link, text]);
  return null;
}

/** The path roots the server answers itself and the page has no route for: its API, sign-in,
 *  sockets, health and built assets (`serverRoots` and `assetRoots` of
 *  `packages/envoy/internal/dispatch/routes/router.go`). */
const SERVER_ROOT = /^\/(?:api|v1|auth|ws|healthz|assets)(?:\/|$)/u;

/** What takes the focus in a drawn text: every control a reading can hold. */
export const FOCUSABLE = "a[href], area[href], button, input, select, textarea, iframe, [tabindex]";

/** The class `mermaid-diagrams.ts`'s `drawBlock` gives a drawn diagram's preview, which scrolls
 *  sideways when the diagram is wider than the words (`styles.css`). */
const DIAGRAM_PREVIEW = "dispatch-mermaid-preview";

/** Every element in drawn words that can scroll its own content: the ones `styles.css` gives an
 *  `overflow-x: auto` - a code block's `pre` and a table (in a node's words, a document's reading,
 *  an ask block's footer), and a drawn diagram's preview (`DIAGRAM_PREVIEW`) - and one whose own
 *  `style` sets its overflow. A row's words hold hundreds of elements, and a style read for each
 *  of them cost seconds of a large issue's load, so `useOutOfTabOrder` reads the style only of
 *  these. */
const SCROLLABLE = `pre, table, .${DIAGRAM_PREVIEW}, [style*="overflow"]`;

/** Whether `element`'s overflow lets it scroll its own content, on either axis. Chromium makes
 *  such an element a tab stop of its own once its content runs past its box, while no control
 *  inside it is in the tab order: a wide code block's `pre`, a table's scrolling wrapper. */
function scrolls(element: Element): boolean {
  const { overflowX, overflowY } = getComputedStyle(element);
  return [overflowX, overflowY].some((overflow) => overflow === "auto" || overflow === "scroll");
}

/** The mark a scroller carries while `useOutOfTabOrder` keeps its tab stop, so that a tree's keys
 *  can tell a kept scroller from the row's other controls. Its reader is part I's tree keys,
 *  which leave a key pressed on a kept scroller, or inside one, to the browser (decision 322);
 *  nothing in part G reads it. */
const KEPT_SCROLLER = "data-kept-scroller";

/** The name a scroller carries while it keeps its tab stop, by what it scrolls: a code block; a
 *  table, itself or the one its wrapper holds; a drawn diagram; and anything else by the page's
 *  word for content. */
function scrollerName(scroller: HTMLElement): string {
  if (scroller.localName === "pre") return CONTROL_LABELS.scrolls_code;
  if (scroller.localName === "table" || scroller.querySelector(":scope > table") !== null) {
    return CONTROL_LABELS.scrolls_table;
  }
  if (scroller.classList.contains(DIAGRAM_PREVIEW)) return CONTROL_LABELS.scrolls_diagram;
  return CONTROL_LABELS.scrolls_content;
}

/**
 * Keeps every control inside `box` out of the tab order while `out` holds: the ones it is drawn
 * with, and the ones that arrive after - a reference's link once its target answers, a picture
 * once it loads - as they arrive. An element that scrolls its own content is one too, since
 * Chromium gives it a tab stop (`scrolls`). The outline is one tab stop and its keys reach a
 * row's controls (R9); a view that no tree's keys reach passes `out` false and leaves them where
 * they are.
 *
 * `keepScrollers` keeps in the tab order every scroller whose content runs past its box, named
 * by what it scrolls (`scrollerName`), so a reader on the keyboard can scroll it sideways: the
 * focused row's (decision 317). A scroller whose content fits its box - a one-line code block, a
 * narrow table - has nowhere to scroll and Chromium gives it no tab stop, so it takes none here
 * either: it leaves the tab order, as every scroller does without `keepScrollers`. Whether a
 * scroller overflows is judged again whenever a scroller's size or the box's width changes (one
 * `ResizeObserver`), which changes no child of the box, so a block that starts to overflow when
 * the window narrows gains its tab stop, and one that stops loses it. A scroller other than a
 * table takes a name only with a role (`region`); a table has its own. When it leaves the tab
 * order again - its content fits, or `keepScrollers` turns off - the name and role it was given
 * go back to what they were.
 * While it keeps its tab stop, a scroller carries `data-kept-scroller` (`KEPT_SCROLLER`); it
 * loses the mark whenever it leaves the tab order or the hook lets it go.
 */
export function useOutOfTabOrder(
  box: RefObject<HTMLElement | null>,
  out: boolean,
  { keepScrollers = false }: { readonly keepScrollers?: boolean } = {}
): void {
  useLayoutEffect(() => {
    const element = box.current;
    if (!out || element === null) return;
    // Each scroller this run named, with its own name and role as they stood before.
    const named = new Map<HTMLElement, { label: string | null; role: string | null }>();
    // Takes the mark off a scroller, and gives one this run named its own name and role back.
    const giveBack = (scroller: HTMLElement): void => {
      scroller.removeAttribute(KEPT_SCROLLER);
      const before = named.get(scroller);
      if (before === undefined) return;
      named.delete(scroller);
      for (const [attribute, value] of [
        ["aria-label", before.label],
        ["role", before.role],
      ] as const) {
        if (value === null) scroller.removeAttribute(attribute);
        else scroller.setAttribute(attribute, value);
      }
    };
    // With `keepScrollers` a scroller's tab stop rests on whether its content runs past its box,
    // which a change of its size, or of the box's width, can turn either way with no change to the
    // box's children: the pass runs again on either.
    const sized = new Set<HTMLElement>();
    const sizes =
      keepScrollers && typeof ResizeObserver !== "undefined"
        ? new ResizeObserver(() => untab())
        : undefined;
    const untab = (): void => {
      // Every style and every size is read before any tab index is written, so the reads cost
      // one style pass and one layout.
      const scrollers = [...element.querySelectorAll<HTMLElement>(SCROLLABLE)].filter(scrolls);
      const kept = new Map<HTMLElement, string>(
        keepScrollers
          ? scrollers
              .filter(
                (scroller) =>
                  scroller.scrollWidth > scroller.clientWidth ||
                  scroller.scrollHeight > scroller.clientHeight
              )
              .map((scroller) => [scroller, scrollerName(scroller)] as const)
          : []
      );
      for (const control of element.querySelectorAll<HTMLElement>(FOCUSABLE)) {
        if (!kept.has(control) && control.tabIndex !== -1) control.tabIndex = -1;
      }
      // An element that is no control reads `tabIndex` -1 with no `tabindex` of its own, and a
      // scroller can too, so a scroller is read by its attribute.
      for (const scroller of scrollers) {
        const name = kept.get(scroller);
        if (name === undefined) {
          if (scroller.getAttribute("tabindex") !== "-1") scroller.tabIndex = -1;
          giveBack(scroller);
          continue;
        }
        if (!named.has(scroller)) {
          named.set(scroller, {
            label: scroller.getAttribute("aria-label"),
            role: scroller.getAttribute("role"),
          });
        }
        if (scroller.getAttribute("tabindex") !== "0") scroller.tabIndex = 0;
        if (!scroller.hasAttribute(KEPT_SCROLLER)) scroller.setAttribute(KEPT_SCROLLER, "");
        if (scroller.getAttribute("aria-label") !== name) scroller.setAttribute("aria-label", name);
        if (scroller.localName !== "table" && scroller.getAttribute("role") !== "region") {
          scroller.setAttribute("role", "region");
        }
      }
      // Watches each scroller of the box once, since watching one again reports it again, and
      // lets go of one that has left the box.
      if (sizes === undefined) return;
      for (const scroller of sized) {
        if (element.contains(scroller)) continue;
        sizes.unobserve(scroller);
        sized.delete(scroller);
      }
      for (const scroller of scrollers) {
        if (sized.has(scroller)) continue;
        sizes.observe(scroller);
        sized.add(scroller);
      }
    };
    sizes?.observe(element);
    untab();
    // Under a tree, the tree's one observer watches the box (`tree-tab-order.ts`), made and let go
    // of under the name the lines below call; a box no tree holds keeps an observer of its own.
    const MutationObserver = tabOrderObserver(element);
    const watching = new MutationObserver(untab);
    watching.observe(element, { childList: true, subtree: true });
    return () => {
      watching.disconnect();
      sizes?.disconnect();
      for (const scroller of named.keys()) giveBack(scroller);
    };
  }, [box, keepScrollers, out]);
}

/** `value`, or the one this hook last answered while `value` holds the same values, as TanStack
 *  Query's `replaceEqualDeep` compares two answers of a read (`api/queries.ts`). A later read of
 *  the tree hands a row the same reading and record in objects of its own (`tree-nodes.ts`'s
 *  `readingOf`, `text-references.ts`'s `textSourceOf`), and the body paints again for every new
 *  reading it is handed (`useRenderedMarkdown`), which replaces the link the reader is on. */
function useSameValue<T>(value: T): T {
  const [held, hold] = useState(value);
  // `replaceEqualDeep` gives back the old value where the new one holds the same values.
  if (replaceEqualDeep(held, value) === held) return held;
  // React draws the component again at once with the state its render set, before it commits
  // anything, and that render finds the value held.
  hold(value);
  return value;
}

/** The link in `root` of the address `link` has: the reference a row's own link names, else its
 *  `href`. Undefined where `link` has no address, or `root` holds no link of it. */
function linkOfAddress(root: HTMLElement, link: HTMLAnchorElement): HTMLAnchorElement | undefined {
  const mark = link.hasAttribute("data-row-reference") ? "data-row-reference" : "href";
  const address = link.getAttribute(mark);
  if (address === null) return undefined;
  return root.querySelector<HTMLAnchorElement>(`a[${mark}="${CSS.escape(address)}"]`) ?? undefined;
}

/** The body a row's words are painted by: `MarkdownBody`, which mounts no read for words that
 *  name nothing it reads (`row-body.tsx`), as a row's words, which the row links itself, never do.
 *  A row reads it as it draws its words (`DrawnText`), so a case that records each drawing of a
 *  row's words spies it. */
export const RowWordsBody = readsOnlyWhereNamed(MarkdownBody);

/** A text drawn from its reading, with every control it holds taken out of the tab order unless
 *  `tabStops` holds: the ones it is drawn with, and the ones the reading puts in after - a
 *  reference's link once its target answers, a picture once it loads - as they arrive. A
 *  reference to a corrected post carries its mark (`RowText`). A reading that holds the same
 *  words as the one painted paints nothing again (`useSameValue`), and a paint of other words
 *  keeps the focus on the link the reader was on: the new link of its address takes it, where the
 *  new words hold one. A store address the words name by its node is a link to that node's row,
 *  written before the words are painted as a link to nothing that holds the row's path
 *  (`lenses/store-link.ts`' `placeStoreLinks`), since the body's own pass draws an address no
 *  route names as its words; the row's pass takes the path as the link's address, and the link
 *  is followed in place as every other link of the row is. The words break a word or a link that
 *  would end past their column
 *  (`overflow-wrap: anywhere`), which `break-word` does not do inside a flex or grid row: there it
 *  leaves the box as wide as its longest word, and a long address widens the page.
 *
 *  `RowText` calls it, so its hooks and its box are `RowText`'s own. Where no reading came and
 *  none is parsed yet (`tree` undefined), it draws `waiting` alone, `RowText`'s wait for the
 *  engine (`ParsedText`); where the text is drawn while the load is still out, `waiting` stands
 *  in the box, where it draws nothing. */
function DrawnText({
  elementTiming,
  focused,
  markdown,
  onRedrawn,
  source,
  tabStops,
  trailFollows,
  tree,
  waiting,
}: {
  elementTiming: string | undefined;
  focused: boolean;
  markdown: string;
  onRedrawn: (() => void) | undefined;
  source: TextSource | undefined;
  tabStops: boolean;
  trailFollows: boolean;
  tree: DisplayTree | undefined;
  waiting: ReactNode;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  // What the row's pass marks the first line by (`markTextLine`), read through a ref, as the body
  // reads its own identifier (`useRenderedMarkdown`): a change of either links nothing again, and
  // the effect after the pass marks the line for it.
  const marking = useRef({ elementTiming, trailFollows });
  marking.current = { elementTiming, trailFollows };
  // The reading and the record the body was last handed, while the new ones hold the same values.
  const reading = useSameValue(tree);
  const record = useSameValue(source);
  /** The link inside the words that took the focus last, until the focus moves to another
   *  element. */
  const focusedLink = useRef<HTMLAnchorElement | null>(null);
  // The page's address, which the store links are placed on when the reading changes: a store
  // link opens a row of the issue it names (`storeLinkPath`). It is read through a ref, so a move
  // of the page's address alone paints nothing again.
  const location = useLocation();
  const page = useRef(location);
  page.current = location;
  // What the reading's words cite, read from the reading itself: a block's stored text is an
  // excerpt, or plain words with its references left out (`TreeNode.text`).
  const words = useMemo(() => (reading === undefined ? "" : wordsOf(reading)), [reading]);
  // The reading with each store link it holds placed, which is the reading painted.
  const painted = useMemo(
    () => (reading === undefined ? undefined : placeStoreLinks(reading, page.current)),
    [reading]
  );
  const issue = record?.issue;
  const { ambiguous, deleted, drawn, edited, issues, names, reads } = useRowNames(words, issue);
  // After every paint of the reading, and again when the references take their names. The
  // row's pass takes its links out of the tab order as it makes them; a view with tab stops
  // puts them back.
  const link = useCallback(() => {
    const element = box.current;
    if (element === null) return;
    dropDirectiveLines(element);
    // The paint marked the element that paints the text's first line. This pass may have hidden
    // that element's paragraph, which held a typed block's source line alone, and the line starts
    // in the next one then; and where the row's trail follows the text, the words' box paints the
    // line. At a first paint the body's own pass ran before `box` was set, so this is where the
    // row's own facts first reach the mark.
    markTextLine(element, marking.current.elementTiming, marking.current.trailFollows);
    linkRowReferences(element, names, issues, issue, ambiguous, edited);
    for (const anchor of element.querySelectorAll<HTMLAnchorElement>("a[data-row-reference]")) {
      const reference = anchor.getAttribute("data-row-reference") ?? "";
      const route = parseNodeReference(reference);
      if (route !== undefined && route.kind !== "issue") anchor.setAttribute(ROW_CHIP, "");
      // A deleted post's line is in the deleted line's italic, as a link to it is (`RefLink`).
      if (deleted.has(reference)) {
        anchor.classList.add("italic");
        anchor.setAttribute(POST_DELETED, "");
      } else if (anchor.hasAttribute(POST_DELETED)) {
        anchor.classList.remove("italic");
        anchor.removeAttribute(POST_DELETED);
      }
      if (tabStops) anchor.removeAttribute("tabindex");
    }
    // A store address named in the words links to its node's row: the link `placeStoreLinks`
    // wrote holds the row's path in its title, and only that path is taken.
    for (const anchor of element.querySelectorAll<HTMLAnchorElement>('a[href=""][title]')) {
      const path = placedStorePath(anchor.getAttribute("title") ?? "");
      if (path === undefined) continue;
      anchor.setAttribute("href", path);
      anchor.removeAttribute("title");
    }
    // A paint of other words replaces every node of them, the link the reader was on with it,
    // and the focus falls to nothing. The new link of the same address takes it back; a reader
    // who has put the focus elsewhere since keeps it there, and a link the words no longer hold
    // takes nothing.
    const last = focusedLink.current;
    if (last !== null && !last.isConnected) {
      const active = document.activeElement;
      const again =
        active === null || active === document.body ? linkOfAddress(element, last) : undefined;
      again?.focus({ preventScroll: true });
      focusedLink.current = again ?? null;
    }
  }, [ambiguous, deleted, edited, issue, issues, names, tabStops]);
  useLayoutEffect(link, [link]);
  // A trail that comes or goes with no new paint - a chip the row's node gains - moves the line to
  // the words' box or back into the text.
  useLayoutEffect(() => {
    if (box.current !== null) markTextLine(box.current, elementTiming, trailFollows);
  }, [elementTiming, trailFollows]);
  useRedrawn(drawn, onRedrawn);
  // Out of the tab order once the box is drawn: a text that waits for the engine draws no box, so
  // the pass runs again when its words are drawn, and finds them.
  useOutOfTabOrder(box, !tabStops && painted !== undefined, { keepScrollers: focused });
  // The view's one follower, where the text stands in a view (`ViewFollower`), and where it
  // stands in none, its own, read by a child that draws nothing (`FollowReader`), so a new route
  // context draws the child alone again.
  const view = useContext(ViewFollow);
  const followed = useRef<((event: MouseEvent<HTMLElement>) => void) | null>(null);
  const follow = useCallback((event: MouseEvent<HTMLElement>) => followed.current?.(event), []);
  // An ask block in the words draws no card of its own: its question and options are drawn as
  // the reading holds them (`TextAskCard`). A card above the text is held back from its body;
  // where none stands above, the body reads none already.
  const card = useContext(TextAskCard);
  const enter = (event: FocusEvent<HTMLDivElement>): void => {
    if (event.target instanceof HTMLAnchorElement) focusedLink.current = event.target;
  };
  // A focus that goes to another element forgets the link. One that goes to nothing keeps it
  // only where the link itself is gone, as a paint removes it: a reader who puts the focus on
  // nothing - a press on the page's blank space, a move to another window - leaves the link
  // drawn, and the next paint gives them no focus they did not ask for.
  const leave = (event: FocusEvent<HTMLDivElement>): void => {
    const left: EventTarget = event.target;
    if (event.relatedTarget !== null) {
      focusedLink.current = null;
      return;
    }
    queueMicrotask(() => {
      const held = focusedLink.current;
      if (held !== null && held === left && held.isConnected) focusedLink.current = null;
    });
  };
  if (painted === undefined) return waiting;
  // The body the words are painted by (`RowWordsBody`), drawn under the name the element below
  // draws. Its own link pass is held to the references of `referenceText`: none, so it reads no
  // target, and the row's pass links what the words cite (`linkRowReferences`).
  const MarkdownBody = RowWordsBody;
  const body = (
    <MarkdownBody
      elementTiming={elementTiming}
      markdown={markdown}
      onRendered={link}
      referenceText=""
      source={record}
      surface="node-row-words"
      tree={painted}
    />
  );
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the press is the links' own, followed in place.
    // biome-ignore lint/a11y/useKeyWithClickEvents: a link's Enter is a click, which this follows.
    <div
      className="min-w-0 [overflow-wrap:anywhere]"
      onBlur={leave}
      onClick={view?.text ?? follow}
      onFocus={enter}
      ref={box}
      {...authorText}
    >
      {view === undefined ? <FollowReader into={followed} /> : null}
      {waiting}
      {reads}
      {card === undefined ? (
        body
      ) : (
        <TextAskCard.Provider value={undefined}>{body}</TextAskCard.Provider>
      )}
    </div>
  );
}
