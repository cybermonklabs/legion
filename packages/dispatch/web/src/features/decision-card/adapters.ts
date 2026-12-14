import type { Actor, Artifact, DecisionEntry, DisplayTree } from "../../api/types";
import { isPersonDecision } from "../issue/decision-entries";
import { decisionHeading } from "../issue/decision-heading";
import { blocksBelowHeading, holdsUnsureParagraph, pieceMarkdown } from "../issue/decision-text";
import { blockFragment } from "../refs/block-reference";
import { EMPTY_READING, storedTextChoice } from "../refs/display-reading";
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
 * twice: the entry's own text is read for that paragraph with its extent, an ask's question whole
 * and a decision block's markdown as a piece (`holdsUnsureParagraph`). A Keep names its person by
 * login. Only a tie to a block is a statement it shaped, and whether its statement changed since
 * the tie is the read's own word (`changed_since_tie`). An ask's text, its answer or the labels
 * chosen, is read as a whole stored text, as the server reads an ask's parts, and an agent's
 * decision's own content as a piece cut from inside its document (`whole_text`).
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
    ...(reason === "" || holdsUnsureParagraph(entry.text_tree, entry.text, { wholeText: ask })
      ? {}
      : { uncertainty_reason: reason }),
    unsure: entry.uncertainty === "high",
    waiting_review: entry.waiting_review,
    whole_text: ask,
  };
}

/** `card` with each statement it shaped read from the caller's one batched read of the
 *  statements' names (`statementOf`: `useStatementExcerpts`, or Dashboard's names read): the
 *  decisions read gives a statement's stored text but never the server's reading of it, so the
 *  reading always comes from the names read, and the words too where the decisions read held
 *  none. That read gives nothing until it answers for one, so the card reads no statement of its
 *  own and draws the card's word for a statement it shaped (`DECISION_LINK_WORDS.statement`)
 *  until then. */
export function withStatementTexts(
  card: CardDecision,
  statementOf: (reference: string) => StatementWords
): CardDecision {
  return {
    ...card,
    links: card.links.map((link) => {
      if (link.ref === undefined || link.text_tree !== undefined) return link;
      const named = statementOf(link.ref);
      if (link.text === undefined) return { ...link, ...named };
      return named.text_tree === undefined ? link : { ...link, text_tree: named.text_tree };
    }),
  };
}

/** A decision's text as a card's host draws it below the heading the card draws (R21): its
 *  top-level blocks by the rule the Decisions tab draws them by (`blocksBelowHeading`), over its
 *  reading, or over its markdown, as the reading module chooses between the two
 *  (`features/refs/display-reading.ts`'s `storedTextChoice`): a reading with no `content` is no
 *  reading, and an empty text holds no block. The margin and the Dashboard read it, so a
 *  decision's name is drawn once, in the card's own heading. Below a reading the text keeps its
 *  whole markdown, which its references are read from, and its extent (`wholeText`). Read from
 *  its markdown it is the blocks kept of the markdown read with that extent, joined, each a
 *  piece of the text, since a whole text's one leading byte order mark is dropped before the
 *  split: so the joined blocks are a piece too, and carry no `wholeText`. A host parses that
 *  markdown to draw it, and the parse reads a whole text, so the joined blocks are spelled as the
 *  piece they are (`pieceMarkdown`), which keeps a U+FEFF they start with as their first
 *  character. */
export function textBelowHeading(
  { markdown, tree, wholeText }: DecisionText,
  name: string | undefined
): DecisionText {
  const choice = storedTextChoice(markdown, tree);
  if ("markdown" in choice) {
    return {
      markdown: pieceMarkdown(
        blocksBelowHeading(choice.markdown, name, { wholeText }).join("\n\n")
      ),
    };
  }
  if ("none" in choice || choice.tree === EMPTY_READING) return { markdown: "" };
  return {
    markdown,
    tree: {
      ...choice.tree,
      content: blocksBelowHeading(choice.tree.content as DisplayTree[], name),
    },
    wholeText,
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
