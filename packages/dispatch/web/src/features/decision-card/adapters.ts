import type { Artifact, Decision, DisplayTree } from "../../api/types";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath } from "../refs/page-routes";
import { documentItemPath, parseDispatchReference, referenceHref } from "../refs/routes";
import type { CardDecision, CardLink, CardPaths } from "./DecisionCard";

/** A statement's words, as the caller's batched read of the statements' names gives them: the
 *  words and the server's reading of them, or no words until the read answers for it. */
export type StatementWords = Pick<CardLink, "text" | "text_tree">;

/**
 * A decision of the bare `decisions` member of `GET /api/v1/issues/{key}/decisions`
 * (`model.Decision`) as the card draws it (R20): its `unsure` is the level, and the read holds no
 * author, no level and no reason apart from the text. Only a tie to a block is a statement it
 * shaped, as the tab and the margin read the ties on `main`. A Keep names its person by login.
 */
export function fromDecision(decision: Decision): CardDecision {
  return {
    asks: decision.asks ?? [],
    changed_at: decision.changed_at,
    heading: decision.heading,
    kept_by: decision.kept === null ? undefined : { id: decision.kept.kept_by, kind: "user" },
    kind: decision.kind === "person" ? "person" : "agent",
    links: (decision.links ?? []).flatMap((link) =>
      link.to.block_id === undefined
        ? []
        : [
            {
              block_id: link.to.block_id,
              changed_at: link.to.changed_at,
              created_at: link.created_at,
              ref: link.to.ref,
              stale: link.stale,
              text: link.to.text,
            },
          ]
    ),
    replaced: decision.replaced,
    text: decision.text,
    text_tree: decision.text_tree,
    unsure: decision.unsure,
    waiting_review: decision.waiting_review,
  };
}

/** `card` with the words of each statement it shaped that the decision's read holds none for -
 *  the bare read sends none today - from the caller's one batched read of the statements' names
 *  (`statementOf`: `useStatementExcerpts`, or Dashboard's names read), which gives none until it
 *  answers for one, so the card reads no statement of its own and draws the card's word for a
 *  statement it shaped (`DECISION_LINK_WORDS.statement`) until then. */
export function withStatementTexts(
  card: CardDecision,
  statementOf: (reference: string) => StatementWords
): CardDecision {
  return {
    ...card,
    links: card.links.map((link) =>
      link.text !== undefined || link.ref === undefined
        ? link
        : { ...link, ...statementOf(link.ref) }
    ),
  };
}

/** A directive's own opening line, `:::plan_task{#t1 serves="…"}`, and its closing fence. */
const DIRECTIVE_OPENER = /^:{3,}[a-z_]/;
const DIRECTIVE_FENCE = /^:{3,}\s*$/;

/**
 * The words of the name the batched reference read gives a target (`ReferenceTarget.name`).
 * The read names a document's block by its stored excerpt, which is the block's source: a typed
 * block is a directive, so its excerpt opens on the directive's line - its type and its
 * attributes - and, where the excerpt holds the whole block, ends on its closing fence. Both are
 * markup and no word of the block (R21), so they are left out. Any other name is left as the
 * read gives it. The page names a target by it (`issue-page/target-naming.ts`), and a card's
 * statement line reads it (`useStatementExcerpts`).
 */
export function blockWords(name: string): string {
  const lines = name.trimEnd().split("\n");
  if (!DIRECTIVE_OPENER.test(lines[0] ?? "")) return name;
  lines.shift();
  if (DIRECTIVE_FENCE.test(lines.at(-1) ?? "")) lines.pop();
  return lines.join("\n").trim();
}

/** How many runes the server cuts a stored excerpt at (`ReferenceTarget.name`;
 *  `issue-page/target-naming.ts`). An excerpt as long as that was cut there, in the middle of
 *  whatever word stood at the cap. */
const EXCERPT_RUNES = 480;

/**
 * The words of a stored excerpt as a reader reads a cut: an excerpt the server cut at its cap
 * ends after a whole word, with "…" (the design's Part 5, 21.2 rule 4, "it ends in '…' after
 * whole words where it can"; the triage's item 18, a Dashboard statement drawn as "…three
 * routes o"). An excerpt shorter than the cap is whole and is given back as it stands, and one
 * holding no space is cut at the cap, since there is no whole word to end on.
 */
export function excerptWords(name: string): string {
  // A string's UTF-16 length is never under its count of runes, so one shorter than the cap in
  // units is shorter in runes too, and whole.
  if (name.length < EXCERPT_RUNES) return name;
  const runes = [...name];
  if (runes.length < EXCERPT_RUNES) return name;
  const cut = runes.slice(0, EXCERPT_RUNES).join("");
  const lastSpace = cut.search(/\s\S*$/u);
  return `${(lastSpace > 0 ? cut.slice(0, lastSpace) : cut).trimEnd()}…`;
}

/** The blocks of a decision's text below its heading, as the browser splits a text whose answer
 *  carried no reading of it - a pod of the build before this one serves none during a rolling
 *  deploy: by its blank lines, each block trimmed, an empty one and a heading left out. The
 *  heading is the decision's own, which the card draws above the text, or one written inside
 *  it. */
export function markdownBodyBlocks(text: string): string[] {
  return text
    .split(/\n\s*\n/)
    .map((block) => block.trim())
    .filter((block) => block !== "" && !block.startsWith("#"));
}

/**
 * The decision's text below its own heading, which the card draws above it: the server's text
 * runs from the heading block to the end of the section (`api/decisions.go`'s
 * `decisionSections`), so drawing both said the title twice (the design's Part 5, 21.2 rule 8;
 * step 9's review, fix 27).
 *
 * The reading the server sent loses its first heading node; the markdown, which a reader with
 * no reading falls back to, loses its first heading line and the blank line under it. A text
 * whose first block is no heading is handed on as it stands.
 */
export function textBelowHeading(
  decision: Pick<CardDecision, "text" | "text_tree">
): Pick<CardDecision, "text" | "text_tree"> {
  const tree = decision.text_tree;
  const content = tree?.content;
  const nodes = Array.isArray(content) ? (content as DisplayTree[]) : undefined;
  const heading = nodes?.findIndex((node) => node.type === "heading") ?? -1;
  const lines = decision.text.split("\n");
  const first = lines.findIndex((line) => line.trim() !== "");
  const below =
    first !== -1 && /^#{1,6}\s/.test(lines[first] ?? "")
      ? lines
          .slice(first + 1)
          .join("\n")
          .replace(/^\n+/, "")
      : decision.text;
  return {
    text: below,
    text_tree:
      nodes === undefined || tree === undefined || heading === -1
        ? tree
        : { ...tree, content: nodes.filter((_, index) => index !== heading) },
  };
}

/** The decision's own place, which its heading links and its frame head's "⋯" menu opens (the
 *  design's Part 2, 9.7 row 1): the record it was made in, as the decision's own reference
 *  names it. None where that reference names no page this app draws - a person's decision
 *  (R5) - and the heading then stands as the caller's own words. */
export function decisionPlace(decision: Pick<Decision, "ref">): string | undefined {
  const route = parseDispatchReference(decision.ref);
  return route === undefined ? undefined : referenceHref(route);
}

/** The path that opens the issue's spec at `blockId`: through the spec's own document route when
 *  the issue's documents are loaded (`spec`), as every in-app block link is built, and else by
 *  the block's fragment on the issue's spec. */
export function specBlockPath(
  issueKey: string,
  spec: Artifact | undefined,
  blockId: string
): string {
  return spec === undefined
    ? `${buildIssuePath({ key: issueKey, kind: "spec" })}${blockFragment(blockId)}`
    : documentItemPath(spec, { blockID: blockId, id: blockId, kind: "comment" });
}

/** Where a card's links go on issue `issueKey`'s surfaces: an ask to its address on the issue,
 *  and a statement it shaped to its block of the spec (`specBlockPath`). */
export function cardPaths(issueKey: string, spec: Artifact | undefined): CardPaths {
  return {
    ask: (id) => buildIssuePath({ id, key: issueKey, kind: "ask" }),
    statement: (blockId) => specBlockPath(issueKey, spec, blockId),
  };
}
