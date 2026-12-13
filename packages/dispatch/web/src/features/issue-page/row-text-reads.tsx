import { type ReactNode, useMemo } from "react";

import type { DisplayTree } from "../../api/types";
import { useAgentText } from "../refs/AgentName";
import { useLoadedEngine } from "../refs/parsed-references";
import { isPartyRoute } from "../refs/party-references";
import { useReferenceNames } from "../refs/plain-text";
import { useKnownReferences } from "../refs/reference-names";
import { useEarlyRoleRecords } from "../refs/reference-target";
import type { DispatchReferenceRoute } from "../refs/routes";
import type { TextSource } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { documentWord } from "./node-row-chip";
import {
  knownIssueKeys,
  type RowReferenceNaming,
  rowReferenceNames,
  rowReferences,
  rowReferenceWords,
} from "./row-references";
import { titleReading } from "./statement-rules";

/** The reading's own words and link addresses, shared by RowText and its early reader. */
export function useTreeRowNames(tree: DisplayTree | undefined, source: TextSource | undefined) {
  const words = useMemo(() => (tree === undefined ? "" : wordsOf(tree)), [tree]);
  const linked = useMemo(() => (tree === undefined ? "" : linkAddresses(tree)), [tree]);
  return useRowNames(words, linked, source?.issue);
}

/**
 * The reading a row draws `markdown` by (`RowText`) and its early reader reads
 * it by (`RowTextReads`), one rule so the two cannot drift: `tree`, where the read sent one; else
 * the loaded engine's parse of the text, one run of its characters (`titleReading`) where the
 * parser refuses it or the engine's load failed, and undefined while the engine loads.
 */
export function useRowReading(markdown: string, tree?: DisplayTree): DisplayTree | undefined {
  const { engine, failed } = useLoadedEngine();
  return useMemo(() => {
    if (tree !== undefined) return tree;
    if (engine === undefined) return failed ? titleReading(markdown) : undefined;
    return (engine.parse(markdown)?.toJSON() as DisplayTree | undefined) ?? titleReading(markdown);
  }, [engine, failed, markdown, tree]);
}

/** The same stored or locally parsed reading as RowText, without importing its renderer. A role
 *  its words name starts its record's stored roles, by the early registration rule
 *  (`useEarlyRoleRecords`). */
export function RowTextReads({
  markdown,
  source,
  tree,
}: {
  readonly markdown: string;
  readonly source?: TextSource;
  readonly tree?: DisplayTree;
}): ReactNode {
  const reading = useRowReading(markdown, tree);
  const { reads, routes } = useTreeRowNames(reading, source);
  useEarlyRoleRecords(routes, source?.issue);
  return reads;
}

/** What a row draws the references of its words by (`useRowNames`): what it names them by, which
 *  its link pass reads whole (`linkRowReferences`), and what it draws beside them. */
interface RowNames extends RowReferenceNaming {
  /** The references to a party Dispatch holds a record of, whether or not it has a name: a
   *  mention of one the registry lists with no title draws as the mention sign and its short
   *  form (`HeldReferenceName.known`). */
  readonly answered: ReadonlySet<string>;
  /** The references among `names` whose post its author deleted, which a row draws in the
   *  deleted line's italic (`KnownReferences.deleted`). */
  readonly deleted: ReadonlySet<string>;
  /** The words each reference is drawn in, and whether it is a party Dispatch holds a record of,
   *  as one key, which changes only where one of them does. */
  readonly drawn: string;
  /** The reads of the references the page reads no name for, which draw nothing. */
  readonly reads: ReactNode;
  /** The route of each reference the words and their links cite. */
  readonly routes: readonly DispatchReferenceRoute[];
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
 * (`rowReferenceWords`). A party a link of the words names by its address alone, as a mention
 * does, is named the same way, from `linked`, the addresses of the words' links one to a line
 * (`linkAddresses`).
 */
function useRowNames(words: string, linked: string, issue: string | undefined): RowNames {
  const {
    ambiguous,
    cited,
    deleted: deletions,
    edited,
    lines,
    names: known,
  } = useKnownReferences();
  const { author } = useAgentText(words, issue, cited, deletions);
  const issues = useMemo(() => knownIssueKeys(known), [known]);
  // A mention is a link whose words are the mention sign and a name, so its party is cited by
  // the link's address and by none of the words: the row reads it from there, by its own read as
  // a party its words write, and the body's link draws the mention by that name
  // (`HeldReferenceNames`).
  const found = useMemo(
    () => [
      ...rowReferences(words, issues, ambiguous),
      ...rowReferences(linked, NO_KEYS, ambiguous).filter((one) => isPartyRoute(one.route)),
    ],
    [ambiguous, issues, linked, words]
  );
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
  const answered = useMemo(
    () =>
      new Set(
        found
          .map((one) => one.reference)
          .filter((reference) => named.get(reference)?.mention !== undefined)
      ),
    [found, named]
  );
  const drawn = useMemo(
    () =>
      found
        .map((one) => {
          const drawn = rowReferenceWords(one, { edited, names, statuses }, issue);
          return drawn.key === undefined
            ? ` ${drawn.words} ${answered.has(one.reference)}`
            : `${drawn.key} ${drawn.status} ${drawn.title}`;
        })
        .join("\n"),
    [answered, edited, found, issue, names, statuses]
  );
  const routes = useMemo(() => found.map((one) => one.route), [found]);
  // One value for as long as every field holds, so the row's link pass runs again only when one
  // of them changes.
  return useMemo(
    () => ({ ambiguous, answered, deleted, drawn, edited, issues, names, reads, routes, statuses }),
    [ambiguous, answered, deleted, drawn, edited, issues, names, reads, routes, statuses]
  );
}

/** No issue keys: a link's address names no bare key. */
const NO_KEYS: readonly string[] = [];

/** The address of each link `tree` holds, once, one to a line. */
function linkAddresses(tree: DisplayTree): string {
  const addresses = new Set<string>();
  const read = (node: DisplayTree): void => {
    for (const mark of Array.isArray(node.marks) ? (node.marks as readonly DisplayTree[]) : []) {
      const href = (mark.attrs as { readonly href?: unknown } | undefined)?.href;
      if (mark.type === "link" && typeof href === "string") addresses.add(href);
    }
    if (Array.isArray(node.content)) {
      for (const child of node.content as readonly DisplayTree[]) read(child);
    }
  };
  read(tree);
  return [...addresses].join("\n");
}

/** A typed block's source line in a node's words: its opening `:::requirement{#r1}`, or its
 *  closing `:::`. It is markup and no word of the node: a decision's text holds the lines of a
 *  typed block inside its own `decision` block, and both its stored text and its reading carry
 *  them as they stand. */
const DIRECTIVE_LINE = /^[ \t]*:{3,}(?:[a-z_][^\n]*)?[ \t]*$\n?/gmu;

/** `text` without a typed block's source lines, and with no blank line left where one stood:
 *  the rule every view that draws a node's words leaves those lines out by (decision 94). The
 *  pattern stays in this file, since its `g` flag carries `lastIndex` from one `test` or `exec`
 *  to the next; `replace` starts from the beginning each time. */
export function withoutDirectiveLines(text: string): string {
  return text.includes(":::") ? text.replace(DIRECTIVE_LINE, "") : text;
}
