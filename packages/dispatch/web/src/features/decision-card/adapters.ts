import type { Actor, Artifact, DecisionEntry, DisplayTree } from "@legion/contracts";
import { isPersonDecision } from "../issue/decision-entries";
import { decisionHeading } from "../issue/decision-heading";
import { blocksBelowHeading, holdsUnsureParagraph, pieceMarkdown } from "../issue/decision-text";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath } from "../refs/page-routes";
import { documentItemPath, parseDispatchReference, referenceHref } from "../refs/routes";
import { decisionContent } from "./change-anchor";
import type { CardDecision, CardLink, CardPaths, DecisionText } from "./DecisionCard";

export type StatementWords = Pick<CardLink, "text" | "text_tree">;

function deciderOf(decider: NonNullable<DecisionEntry["decided_by"]>): Actor {
  if (decider.kind === "person") return { id: decider.id, kind: "user" };
  return decider.title === undefined
    ? { id: decider.id, kind: decider.kind }
    : { id: decider.id, kind: decider.kind, origin: { session_title: decider.title } };
}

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
    links: (entry.shaped ?? []).flatMap(({ changed_since_tie, created_at, stale, to }) =>
      to.block_id === undefined && to.ref === undefined
        ? []
        : [
            {
              ...(to.block_id === undefined ? {} : { block_id: to.block_id }),
              changed_since_tie,
              created_at,
              ...(to.deleted_at === undefined && to.state !== "gone" ? {} : { deleted: true }),
              ref: to.ref,
              stale,
              text: to.text,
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

export function textBelowHeading(
  { markdown, tree, wholeText }: DecisionText,
  name: string | undefined
): DecisionText {
  if (tree === undefined) {
    return {
      markdown: pieceMarkdown(blocksBelowHeading(markdown, name, { wholeText }).join("\n\n")),
    };
  }
  const content = tree.content;
  if (!Array.isArray(content)) return { markdown, tree, wholeText };
  return {
    markdown,
    tree: { ...tree, content: blocksBelowHeading(content as DisplayTree[], name) },
    wholeText,
  };
}

export function specBlockPath(
  issueKey: string,
  spec: Artifact | undefined,
  blockId: string
): string {
  return spec === undefined
    ? `${buildIssuePath({ key: issueKey, kind: "spec" })}${blockFragment(blockId)}`
    : documentItemPath(spec, { blockID: blockId, id: blockId, kind: "comment" });
}

export function cardPaths(issueKey: string, spec: Artifact | undefined): CardPaths {
  return {
    ask: (id) => buildIssuePath({ id, key: issueKey, kind: "ask" }),
    statement: (link) => {
      const route = link.ref === undefined ? undefined : parseDispatchReference(link.ref);
      if (link.block_id === undefined) {
        return (
          (route === undefined ? undefined : referenceHref(route)) ??
          buildIssuePath({ key: issueKey, kind: "issue" })
        );
      }
      const href =
        route?.kind === "artifact" && route.block !== undefined ? referenceHref(route) : undefined;
      return href ?? specBlockPath(issueKey, spec, link.block_id);
    },
  };
}
