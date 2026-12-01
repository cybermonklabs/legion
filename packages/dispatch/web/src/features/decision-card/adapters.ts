import type { Actor, Artifact, DecisionEntry, DisplayTree } from "../../api/types";
import { isPersonDecision } from "../issue/decision-entries";
import { decisionHeading } from "../issue/decision-heading";
import {
  holdsUnsureParagraph,
  isPlainTitleBlock,
  isPlainTitleMarkdown,
  nameBlock,
} from "../issue/decision-text";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath } from "../refs/page-routes";
import { documentItemPath, parseDispatchReference, referenceHref } from "../refs/routes";
import { decisionContent } from "./change-anchor";
import type { CardDecision, CardLink, CardPaths, DecisionText } from "./DecisionCard";

/** A statement's words, as the caller's batched read of the statements' names gives them: the
 *  words and the server's reading of them, or no words until the read answers for it. */
export type StatementWords = Pick<CardLink, "text" | "text_tree">;

/** Who decided, as the card names an author: a person by login, as every view names one, and a
 *  session by its id with the title it stamps, which is the name the page draws it by. */
function deciderOf(decider: NonNullable<DecisionEntry["decided_by"]>): Actor {
  if (decider.kind === "person") return { id: decider.id, kind: "user" };
  return decider.title === undefined
    ? { id: decider.id, kind: decider.kind }
    : { id: decider.id, kind: decider.kind, origin: { session_title: decider.title } };
}

/**
 * An entry of the Decisions read (`GET /api/v1/issues/{key}/decisions`'s `entries`,
 * `DecisionEntry`) as the card draws it (R20). An agent's decision is a `decision` block of one of
 * the issue's documents: it is drawn by its own content, the block's with the lines that open and
 * close it left out (`decisionContent`), named by its first block that holds words
 * (`decisionHeading`), with the asks its `from_ask` settles. A person's answered ask is drawn by
 * its question, with the person's answer as its text and the server's reading of that answer as
 * its tree (`answer_tree`), or the labels they chose where they wrote no words of their own, and it
 * answers itself. A decision is a person's where a person made it (`isPersonDecision`): an
 * answered ask, or a `decision` block whose `decided_by` names a person. Its author, its level and
 * its reason are its node's (`decided_by`, `uncertainty`, `uncertainty_reason`), and the reason is
 * left to the text where the text still holds its `Unsure:` paragraph, so a doubt is never drawn
 * twice. A Keep names its person by login. Only a tie to a block is a statement it shaped, and
 * whether its statement changed since the tie is the read's own word (`changed_since_tie`).
 */
export function fromEntry(entry: DecisionEntry): CardDecision {
  const ask = entry.node.kind === "ask";
  const own = decisionContent(entry);
  const text = ask ? (entry.answer ?? (entry.selected ?? []).join(", ")) : own.text;
  const tree = ask ? entry.answer_tree : own.tree;
  const reason = entry.uncertainty_reason ?? "";
  return {
    asks: ask ? [entry.node.id] : (entry.from_ask ?? []),
    changed_at: entry.changed_at,
    ...(entry.decided_by === null ? {} : { decided_by: deciderOf(entry.decided_by) }),
    heading: decisionHeading(entry),
    ...(entry.kept_by === null ? {} : { kept_by: { id: entry.kept_by, kind: "user" } }),
    kind: isPersonDecision(entry) ? "person" : "agent",
    links: (entry.shaped ?? []).flatMap((link) =>
      link.to.block_id === undefined
        ? []
        : [
            {
              block_id: link.to.block_id,
              changed_since_tie: link.changed_since_tie,
              created_at: link.created_at,
              ref: link.to.ref,
              stale: link.stale,
              text: link.to.text,
            },
          ]
    ),
    replaced: entry.replaced,
    text,
    ...(tree === undefined ? {} : { text_tree: tree }),
    ...(entry.uncertainty === null ? {} : { uncertainty: entry.uncertainty }),
    ...(reason === "" || holdsUnsureParagraph(entry.text_tree, entry.text)
      ? {}
      : { uncertainty_reason: reason }),
    unsure: entry.uncertainty === "high",
    waiting_review: entry.waiting_review,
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

/** A decision's text as a card's host draws it below the heading the card draws (R21), by the
 *  Decisions tab's rule (`DecisionsPanel`'s `readDecisionBlocks`): its reading without its
 *  headings, and, where the card is named by the decision's own words (`name`, undefined for an
 *  ask's question), without the block that names it (`nameBlock`) where the plain heading shows
 *  all of it (`isPlainTitleBlock`), as a converted section's plain first paragraph is. Where the
 *  answer carried no reading - a pod of the build before this one serves none during a rolling
 *  deploy - its markdown's blocks by the same rule (`isPlainTitleMarkdown`).
 *  The margin and the Dashboard read it, so a decision's name is drawn once, in the card's own
 *  heading. */
export function textBelowHeading(
  { markdown, tree }: DecisionText,
  name: string | undefined
): DecisionText {
  if (tree === undefined) {
    const blocks = markdown
      .split(/\n\s*\n/)
      .map((block) => block.trim())
      .filter((block) => block !== "");
    const named = name !== undefined && blocks[0] === name && isPlainTitleMarkdown(blocks[0]);
    return {
      markdown: (named ? blocks.slice(1) : blocks)
        .filter((block) => !block.startsWith("#"))
        .join("\n\n"),
    };
  }
  const content = tree.content;
  if (!Array.isArray(content)) return { markdown, tree };
  const nodes = content as DisplayTree[];
  const naming = name === undefined ? undefined : nameBlock(nodes);
  const hidden = naming !== undefined && isPlainTitleBlock(naming) ? naming : undefined;
  return {
    markdown,
    tree: { ...tree, content: nodes.filter((node) => node.type !== "heading" && node !== hidden) },
  };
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
 *  and a statement it shaped to its block: a block of another of the issue's documents, a plan's
 *  task among them (`decisionread` answers a `shaped` target in any document of the issue), by
 *  its own address, never the spec at that document's block id, and a block of the spec by
 *  `specBlockPath`. */
export function cardPaths(issueKey: string, spec: Artifact | undefined): CardPaths {
  return {
    ask: (id) => buildIssuePath({ id, key: issueKey, kind: "ask" }),
    statement: (link) => {
      const route = link.ref === undefined ? undefined : parseDispatchReference(link.ref);
      const href =
        route?.kind === "artifact" && route.block !== undefined ? referenceHref(route) : undefined;
      return href ?? specBlockPath(issueKey, spec, link.block_id);
    },
  };
}
