import {
  HARD_BREAK_PIECE,
  mentionDrawn,
  referenceReading,
  type WordsPiece,
  wordsFormatting,
  wordsPieceUnder,
} from "@legion/contracts/dispatch-mentions";
import type {
  EditorReferences,
  OfferedReference,
  ReferenceCandidate,
  ReferenceTarget,
} from "@legion/proof-editor";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import { liveTextQueryOptions } from "../../api/queries";
import type { DisplayTree } from "../../api/types";
import { isPartyRoute } from "../refs/party-references";
import {
  fetchReferenceHref,
  needsSpecSlug,
  useReferenceLabel,
  useReferenceTarget,
} from "../refs/reference-target";
import { RecordIssue } from "../refs/role-holders";
import {
  type DispatchReferenceRoute,
  parseNodeReference,
  referenceHref,
  shortForm,
} from "../refs/routes";
import { readTextReferences, type TextSource } from "../refs/text-references";
import { useTextReferences } from "../refs/useTextReferences";
import type { EditorHandle } from "./editor";

/**
 * What a document editor shows for the references its own text holds, and what a click on one
 * opens. The live editor and a past version both draw them, and both read them the one way the
 * dashboard reads what a text cites (`features/refs/text-references.ts`), so a bare issue key, a
 * `#id`, a bare `dispatch://` reference and a link whose text is its own address resolve under
 * exactly the rules a rendered body resolves them under. A party's mention - a link whose words
 * open with the mention sign and whose address names a party (`@legion/contracts`'s
 * `referenceReading`) - reads as that sign and the party's current name (`mentionDrawn`), as it
 * does in a rendered body (`RefLink`); a link whose text its author wrote another way keeps
 * those words.
 *
 * The editor owns the positions and this owns the grammar: the plugin hands each text block's own
 * text to `scan`, which is the one reader, and offers the distinct references it found, each a
 * key and whether a mention names it (`OfferedReference`), and this resolves them - their
 * existence, their document's question map, the whole id of a prefix, whether a mention's
 * address names a party - and hands back a title for each: a plain candidate's in `targets` and
 * a mention's in `mentions`. The document's stored text never changes (`@legion/proof-editor`'s
 * `src/reference-decorations.ts`).
 *
 * Until the editor has offered anything, the candidates are read from the document's live text
 * the page already holds (`liveTextQueryOptions`, which the landing seeds and the editor's own
 * admission read writes), by the editor's own walk over the server's reading of that text
 * (`treeOffers`): the editor exists only once that admission read and its sync have answered,
 * and every name its text cites would otherwise be read only after them. The editor's offer
 * replaces those candidates the moment it comes, since its text is the one the author edits.
 */

/** The blocks whose text is code, which the editor reads no reference in: the node types Proof's
 *  schema marks `code` - a fenced or indented code block and the document's front matter. */
const CODE_BLOCKS: ReadonlySet<string> = new Set(["code_block", "frontmatter"]);
/** The mark Proof's schema marks `code`, whose characters the editor reads no reference in. */
const CODE_MARK = "inlineCode";
/** Stand in for a link's own text and an inline node other than a hard break, and for code's
 *  characters, as the editor masks each (`@legion/proof-editor`'s `src/reference-decorations.ts`),
 *  so the one reader reads the same text either way. */
const LINK_MASK = "<";
const CODE_MASK = "`";

/** The empty answers, shared so an editor whose text cites nothing keeps one identity across
 *  renders and never hands the plugin a fresh value that says the same thing. */
const NO_OFFERS: readonly OfferedReference[] = [];
const NO_NAMES: Readonly<Record<string, ReferenceName>> = {};

/** One reference the editor's text holds, as the host resolved it. */
interface ResolvedReference {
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
 *  (`title`), where they point at it by other words, a bare key or a `#id` (`pointer`), and
 *  whether Dispatch answered that it exists with no name of its own - a session it holds a
 *  record of that the registry does not name. */
interface ReferenceName {
  readonly title: string | undefined;
  readonly pointer: string | undefined;
  readonly known: boolean;
}

/** One resolved reference's name, reported upward as its queries answer. The queries are the
 *  ones every other surface reads a reference's title through, so a title the hover card has
 *  already read costs the editor nothing, and the words are the label every link to a reference
 *  shows (`useReferenceLabel`): a post's citation where its address is written, and its title
 *  where a `#id` names it; a deleted post's deleted line, an edited post's ` · edited`. */
function ReferenceTitle({
  onName,
  reference,
  route,
}: {
  onName(reference: string, name: ReferenceName | undefined): void;
  reference: string;
  route: DispatchReferenceRoute;
}): null {
  const target = useReferenceTarget(route, { text: false });
  const { known } = target;
  // The editor titles a reference standing as its own words alone, which reads by the naming
  // rule (`useReferenceLabel`), by whether those words are its address.
  const { text: title } = useReferenceLabel(route, target, true);
  const { text: pointer } = useReferenceLabel(route, target, false);
  useEffect(() => {
    onName(
      reference,
      title === undefined && pointer === undefined && !known ? undefined : { known, pointer, title }
    );
  }, [known, onName, pointer, reference, title]);
  // A reference the text no longer holds takes its name with it.
  useEffect(() => () => onName(reference, undefined), [onName, reference]);
  return null;
}

/** The title the editor draws over `resolved`, or undefined while it draws none. An issue reads
 *  as its key and title, and a mention as a rendered body draws one (`@legion/contracts`'s
 *  `mentionDrawn`): the mention sign and the party's name. A target Dispatch answered exists
 *  with no title of its own - a session it holds a record of that the registry does not name -
 *  is drawn as a link in the words of its reference, as a comment draws it, and its mention as
 *  the sign and the session's short form, so its author's words never pass for a current name;
 *  every other target is drawn once its title answers, and never without one. */
function drawnTitle(
  { address, mention, reference, route }: ResolvedReference,
  name: ReferenceName | undefined
): string | undefined {
  const title = name?.title;
  if (mention) {
    return name === undefined ? undefined : mentionDrawn(name, shortForm(route));
  }
  const drawn = address ? title : name?.pointer;
  if (drawn !== undefined) {
    return route.kind === "issue" ? `${route.key} ${drawn}` : drawn;
  }
  return name?.known === true ? reference : undefined;
}

/**
 * Feeds `editor` the references its text holds and their titles, and renders nothing of its own.
 * `source` is the record the text is - the document itself - whose question map the server
 * answers for, so a `#id` in the editor resolves exactly as it does in a rendered body
 * (`useTextReferences`). Text of no record resolves no `#id`.
 */
export function DocumentReferences({
  editor,
  source,
}: {
  editor: EditorHandle | undefined;
  source: TextSource | undefined;
}): ReactNode {
  // The references the editor last offered: every candidate its reader found in the document,
  // which is what this resolves; undefined while it has offered none, when the candidates are
  // read from the live text the page holds (`treeOffers`).
  const [offered, setOffered] = useState<readonly OfferedReference[]>();
  const [names, setNames] = useState<Readonly<Record<string, ReferenceName>>>(NO_NAMES);

  const onKeys = useCallback((keys: readonly OfferedReference[]) => {
    setOffered((current) =>
      current !== undefined &&
      current.length === keys.length &&
      current.every(
        (one, index) => one.key === keys[index]?.key && one.mention === keys[index]?.mention
      )
        ? current
        : [...keys]
    );
  }, []);
  const onName = useCallback((reference: string, name: ReferenceName | undefined) => {
    setNames((current) => {
      const now = current[reference];
      if (
        now?.title === name?.title &&
        now?.pointer === name?.pointer &&
        now?.known === name?.known
      ) {
        return current;
      }
      const next = { ...current };
      if (name === undefined) {
        delete next[reference];
      } else {
        next[reference] = name;
      }
      return next;
    });
  }, []);
  // Every candidate the one reader finds, resolved or not: what a candidate resolves to is the
  // host's answer below, so facts the editor never sees cannot change where a candidate is.
  const scan = useCallback(
    (text: string) =>
      readTextReferences(text).references.map((reference) => ({
        end: reference.end,
        key: reference.text,
        start: reference.start,
      })),
    []
  );
  // The document's live text as the page holds it, watched by an observer that sends no read of
  // its own (`enabled: false`): what the editor will hold, read before it exists.
  const held = useQuery({
    ...liveTextQueryOptions(source?.kind === "artifact" ? source.id : ""),
    enabled: false,
  });
  const reading = held.data?.markdown_tree;
  // Read only while the editor has offered none: its own candidates stand from its first offer,
  // and a change of the held text after it scans nothing.
  const offeredNone = offered === undefined;
  const heldOffers = useMemo(
    () => (!offeredNone || reading === undefined ? NO_OFFERS : treeOffers(reading, scan)),
    [offeredNone, reading, scan]
  );
  const candidates = offered ?? heldOffers;

  // A mention's key is its link's whole address, which needs no fact to read and is a mention
  // only where it names a party; every other key is read by the one reader with its facts.
  const { mentioned, readable } = useMemo(() => {
    const mentions: ResolvedReference[] = [];
    const others: string[] = [];
    for (const { key, mention } of candidates) {
      if (!mention) {
        others.push(key);
        continue;
      }
      const [found] = readTextReferences(key).references;
      if (
        found?.reference !== undefined &&
        found.route !== undefined &&
        isPartyRoute(found.route)
      ) {
        mentions.push({
          address: true,
          length: undefined,
          mention: true,
          reference: found.reference,
          route: found.route,
          words: key,
        });
      }
    }
    return { mentioned: mentions, readable: others };
  }, [candidates]);

  // Each candidate is read as the whole mention it was, on its own: the editor's words never
  // become one text, so nothing another word holds can end this one (`readTextCandidates`).
  const { reading: named } = useTextReferences(readable, source);
  const resolved = useMemo(() => {
    const found: ResolvedReference[] = [...mentioned];
    for (const reference of named.references) {
      if (reference.reference === undefined || reference.route === undefined) {
        continue;
      }
      found.push({
        address: reference.form === "address",
        length: reference.named,
        mention: false,
        reference: reference.reference,
        route: reference.route,
        words: reference.text,
      });
    }
    return found;
  }, [mentioned, named]);

  const { mentions, targets } = useMemo(() => {
    const answers = {
      mentions: new Map<string, ReferenceTarget | null>(),
      targets: new Map<string, ReferenceTarget | null>(),
    };
    for (const { key, mention } of candidates) {
      (mention ? answers.mentions : answers.targets).set(key, null);
    }
    for (const one of resolved) {
      const title = drawnTitle(one, names[one.reference]);
      if (title === undefined) {
        continue;
      }
      const { length, reference, route } = one;
      (one.mention ? answers.mentions : answers.targets).set(one.words, {
        // A person opens no page, so their name is drawn as words and no link (R5).
        href: route.kind === "person" ? undefined : reference,
        length,
        title,
        titleKey: route.kind === "issue" ? route.key : undefined,
      });
    }
    return answers;
  }, [candidates, names, resolved]);

  const references: EditorReferences = useMemo(
    () => ({ mentions, onKeys, scan, targets }),
    [mentions, onKeys, scan, targets]
  );
  useEffect(() => {
    editor?.setReferences(references);
    return () => editor?.setReferences(null);
  }, [editor, references]);

  // One mount per reference, since a title is a query of its own; a reference two candidates
  // write differently is read once.
  const read = useMemo(() => {
    const distinct = new Map<string, DispatchReferenceRoute>();
    for (const { reference, route } of resolved) {
      if (!distinct.has(reference)) {
        distinct.set(reference, route);
      }
    }
    return [...distinct];
  }, [resolved]);
  // Each title reads its role by the issue the document is on, as a rendered body of the same
  // text does (`RecordIssue`).
  return (
    <RecordIssue.Provider value={source?.issue}>
      {read.map(([reference, route]) => (
        <ReferenceTitle key={reference} onName={onName} reference={reference} route={route} />
      ))}
    </RecordIssue.Provider>
  );
}

/** A link mark of the server's reading, as the editor reads one: its address and title, which two
 *  runs of text must share to be one link (`Mark.eq`). */
interface TreeLink {
  readonly href: unknown;
  readonly title: unknown;
}

/** A run of text one link covers in a block of the server's reading, as the editor gathers one:
 *  where it ends in the block's text, its words, and the formatting over each piece of them. */
interface TreeLinkRun {
  readonly link: TreeLink;
  readonly pieces: WordsPiece[];
  end: number;
  words: string;
}

/** The names of the marks over a node of the server's reading, and the link among them. */
function treeMarks(node: DisplayTree): { names: readonly string[]; link: TreeLink | undefined } {
  const names: string[] = [];
  let link: TreeLink | undefined;
  for (const mark of Array.isArray(node.marks) ? (node.marks as unknown[]) : []) {
    if (typeof mark !== "object" || mark === null) continue;
    const { attrs, type } = mark as { attrs?: { href?: unknown; title?: unknown }; type?: unknown };
    if (typeof type !== "string") continue;
    names.push(type);
    if (type === "link") link = { href: attrs?.href, title: attrs?.title };
  }
  return { link, names };
}

/** The formatting over a text node whose marks are `names` (`wordsPieceUnder`), read by Proof's
 *  schema, where `inlineCode` is the one mark that is code. */
function treePiece(names: readonly string[]): WordsPiece {
  return wordsPieceUnder(
    names.map((name) => ({ type: { name, spec: { code: name === CODE_MARK } } }))
  );
}

/**
 * What the editor would offer for a document whose reading the server sent (`markdown_tree`), by
 * the editor's own walk (`blockCandidates` in `@legion/proof-editor`'s
 * `src/reference-decorations.ts`) over the same tree, so a block's attributes - a task's
 * `serves=`, a block's id - are never read as a citation: every text block but a code block, its
 * text with code and each link's own text masked, read by `scan`, and each link read by the rule
 * every reader of a record reads one by (`referenceReading`) - one whose words are its own
 * address is a candidate of that address, one whose words are a mention a mention of it, and one
 * whose words its author wrote is none. The keys are distinct and sorted as the editor reports
 * them (`EditorReferences.onKeys`): by key, a key's plain candidate before its mention.
 */
function treeOffers(
  tree: DisplayTree,
  scan: (text: string) => readonly ReferenceCandidate[]
): readonly OfferedReference[] {
  const offers = new Map<string, OfferedReference>();
  const offer = (key: string, mention: boolean): void => {
    const id = `${mention ? 1 : 0}${key}`;
    if (!offers.has(id)) offers.set(id, { key, mention });
  };
  const readBlock = (children: readonly DisplayTree[]): void => {
    let text = "";
    const runs: TreeLinkRun[] = [];
    for (const [index, child] of children.entries()) {
      if (child.type !== "text" || typeof child.text !== "string") {
        // A hard break is the line feed its type reads as, and joins the link whose words it
        // cuts, which the text on both sides of it carries; every other inline node stands as
        // one masked character, as no reference runs through it.
        const last = runs.at(-1);
        const next = children[index + 1];
        const after = next?.type === "text" ? treeMarks(next).link : undefined;
        if (
          child.type === "hardbreak" &&
          last !== undefined &&
          last.end === text.length &&
          after !== undefined &&
          after.href === last.link.href &&
          after.title === last.link.title
        ) {
          last.end += 1;
          last.words += " ";
          last.pieces.push(HARD_BREAK_PIECE);
        }
        text += child.type === "hardbreak" ? "\n" : LINK_MASK;
        continue;
      }
      const words = child.text;
      const { link, names } = treeMarks(child);
      if (link !== undefined) {
        const last = runs.at(-1);
        if (
          last !== undefined &&
          last.end === text.length &&
          last.link.href === link.href &&
          last.link.title === link.title
        ) {
          last.end += words.length;
          last.words += words;
          last.pieces.push(treePiece(names));
        } else {
          runs.push({ end: text.length + words.length, link, pieces: [treePiece(names)], words });
        }
        text += LINK_MASK.repeat(words.length);
        continue;
      }
      text += names.includes(CODE_MARK) ? CODE_MASK.repeat(words.length) : words;
    }
    let reached = 0;
    for (const candidate of scan(text)) {
      if (
        candidate.start < reached ||
        candidate.end <= candidate.start ||
        candidate.end > text.length
      ) {
        continue;
      }
      reached = candidate.end;
      offer(candidate.key, false);
    }
    for (const run of runs) {
      const { href } = run.link;
      if (typeof href !== "string") continue;
      const reads = referenceReading({
        address: href,
        party: true,
        words: run.words,
        wordsFormatting: wordsFormatting(run.pieces),
      });
      if (reads === "words") continue;
      // The whole address and nothing else: the reader must read the link's destination as one
      // reference running end to end.
      const [only, ...others] = scan(href);
      if (
        only !== undefined &&
        others.length === 0 &&
        only.start === 0 &&
        only.end === href.length
      ) {
        offer(only.key, reads === "mention");
      }
    }
  };
  const walk = (node: DisplayTree): void => {
    const children = Array.isArray(node.content) ? (node.content as DisplayTree[]) : [];
    // A text block holds its text as its own children; every other block holds blocks.
    if (children.some((child) => child.type === "text")) {
      if (!CODE_BLOCKS.has(node.type)) readBlock(children);
      return;
    }
    for (const child of children) walk(child);
  };
  walk(tree);
  return [...offers.values()].sort((left, right) =>
    left.key === right.key
      ? Number(left.mention) - Number(right.mention)
      : left.key < right.key
        ? -1
        : 1
  );
}

/** A rendered link mark's `dispatch://` target, if any. `@legion/proof-editor`'s Markdown
 * serializer sanitizes a `dispatch://` href to `""` (Milkdown's link sanitizer only allows
 * http/https/mailto/tel/ftp — a document strangers can edit should never render an
 * attacker-chosen non-http scheme as a clickable href) and tags the anchor with
 * `data-dispatch-href` carrying the original target instead; a title the editor draws over a
 * reference carries the same attribute. */
function dispatchHrefOf(anchor: Element): string | null {
  const href = anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href");
  return href?.startsWith("dispatch://") ? href : null;
}

/**
 * What a click inside a document's container does with a `dispatch://` link: the editor's own
 * link marks and the titles it draws over the references in its text both carry their target in
 * `data-dispatch-href`, and both open it in the dashboard. A past version's container takes the
 * same handler as the live editor's, so a reference in a version a reader is reading opens what
 * it names.
 */
export function useReferenceClick(): (event: ReactMouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  return useCallback(
    (event: ReactMouseEvent<HTMLElement>) => {
      // A modifier click (open in new tab/window) or a drag-selection that happens to end
      // on the link should reach the browser/editor's own handling, not steal the click.
      const modified = event.ctrlKey || event.metaKey || event.shiftKey || event.altKey;
      if (event.button !== 0 || modified) {
        return;
      }
      const selection = window.getSelection();
      if (selection !== null && !selection.isCollapsed) {
        return;
      }
      const anchor = (event.target as HTMLElement).closest<HTMLAnchorElement>("a");
      // The link's target is a node its author named, and opening it is a read, so it is read
      // as a node's reference, whatever the length of its name.
      const target = anchor === null ? null : dispatchHrefOf(anchor);
      const route = target === null ? undefined : parseNodeReference(target);
      if (route === undefined) {
        return;
      }
      event.preventDefault();
      // A block of a spec pinned to a version opens that version under the spec's slug, which
      // only the issue names; every other reference's href is known at once. A reference that
      // opens no page of this dashboard - a person, whom nothing shows (R5) - goes nowhere:
      // the click is taken all the same and stops here, rather than navigating to the empty
      // path, which React Router reads as this page without the version and the block the
      // reader is on.
      if (needsSpecSlug(route)) {
        void fetchReferenceHref(queryClient, route).then((href) => {
          if (href !== undefined) navigate(href);
        });
        return;
      }
      const href = referenceHref(route);
      if (href !== undefined) {
        navigate(href);
      }
    },
    [navigate, queryClient]
  );
}
