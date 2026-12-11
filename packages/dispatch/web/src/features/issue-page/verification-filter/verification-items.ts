import type { Actor, CheckBlock, CheckResult, DisplayTree } from "../../../api/types";
import { newestTimeFirst } from "../../../lib/timestamps";
import { buildIssuePath } from "../../refs/page-routes";
import { resultFacts } from "../check-node-facts";
import type { NodeFact, TreeNode } from "../issue-tree";
import { namedNodeLine } from "../outline/conversation-model";
import { outlineKind } from "../outline/node-kind-tables";
import {
  type NeutralKindMark,
  type NodeMark,
  neutralKindMark,
  resolveNodeMarks,
} from "../outline/node-marks";
import {
  nextChildrenWindow,
  type OutlineNode,
  type OutlineSource,
} from "../outline/outline-source";
import {
  CHECK_WHEN_WORDS,
  type CheckState,
  type NodeType,
  type StatementState,
} from "../page-words";
import { withoutDirectiveLines } from "../RowText";
import {
  checkStanding,
  namedCommit,
  standsAsEvidence,
  standsAtBasis,
  stateAtCommit,
  statementState,
} from "../statement-rules";
import type { CheckReading, VerificationReading } from "./statement-state";

export type VerificationStatementKind = "requirement" | "criterion";

export interface VerificationParent {
  readonly nodeId: string;
  readonly name: string;
}

export interface VerificationResultItem {
  readonly nodeId: string;
  readonly node: OutlineNode;
  readonly record: CheckResult | undefined;
}

/** A placement has its own key; the node, its results and its issue keep their stored identity. */
export interface VerificationCheckItem {
  readonly placementKey: string;
  readonly nodeId: string;
  readonly parentId: string | null;
  readonly node: OutlineNode;
  readonly kindMark: NeutralKindMark;
  readonly marks: readonly NodeMark[];
  readonly issueKey: string;
  readonly childIssue: { readonly issueKey: string; readonly href: string } | undefined;
  readonly otherParents: readonly VerificationParent[];
  readonly results: readonly VerificationResultItem[];
  /** Undefined until this read included the check's results, never a client-invented pass. */
  readonly state: CheckState | undefined;
  readonly atCommit: CheckState | undefined;
  readonly standsOn: string | undefined;
}

export interface VerificationStatementItem {
  readonly nodeId: string;
  readonly node: OutlineNode;
  readonly kind: VerificationStatementKind;
  readonly kindMark: NeutralKindMark;
  readonly marks: readonly NodeMark[];
  readonly checks: readonly VerificationCheckItem[];
  readonly checkCount: number;
  readonly state: StatementState;
}

export interface VerificationItemsModel {
  readonly issueKey: string | undefined;
  readonly commit: string | undefined;
  readonly statements: readonly VerificationStatementItem[];
  readonly loose: readonly VerificationCheckItem[];
  /** Distinct stored checks, not their placements or just checks owned by this issue. */
  readonly checkCount: number;
  readonly covered: number;
}

/** Paging applies equally to checks and results: first 50, then 50, with the exact loaded rest.
 * A source's wire remaining counts other kinds too and is never used as a per-parent total. */
export const verificationWindow = nextChildrenWindow;

/** The result record stays the server's object, including its standing and retraction fields. */
export function verificationResultRecord(node: OutlineNode): CheckResult | undefined {
  const value = node.result;
  if (value === null || typeof value !== "object") return undefined;
  if (
    !("id" in value) ||
    typeof value.id !== "string" ||
    !("created_at" in value) ||
    typeof value.created_at !== "string" ||
    !("commit_sha" in value) ||
    typeof value.commit_sha !== "string" ||
    !("verdict" in value) ||
    typeof value.verdict !== "string"
  )
    return undefined;
  return value as CheckResult;
}

function passStanding(node: OutlineNode): CheckBlock["pass_stands"] | undefined {
  const check = node.check;
  if (check === null || typeof check !== "object" || !("pass_stands" in check)) return undefined;
  const value = check.pass_stands;
  if (
    value === null ||
    typeof value !== "object" ||
    !("answer" in value) ||
    !["yes", "no", "unknown"].includes(String(value.answer))
  )
    return undefined;
  return value as CheckBlock["pass_stands"];
}

/** What a check runs when, as its node's attributes say it, and before the merge where they say
 * nothing: the server declares `when` for every check, and `checkStanding` reads it with
 * `subject` to tell a check of the live deploy from a check of the code. */
function checkWhen(node: OutlineNode): string {
  const when = node.attributes.when;
  return typeof when === "string" ? when : "before_merge";
}

function checkSubject(node: OutlineNode): CheckBlock["subject"] {
  const subject = node.attributes.subject;
  return subject === "code" || subject === "production" || subject === "graph"
    ? subject
    : undefined;
}

/** Verification's statements, checks and immutable results over the canonical source. The
 * source already owns serves placement and deduplication. A child check is admitted only under
 * this issue's served statements, never under its returned child-issue parent. No Spec shaping
 * provenance or Conversation result row is introduced here. */
export function projectVerificationItems(source: OutlineSource): VerificationItemsModel {
  const issueKey = source.pages[0]?.issue;
  const statementNodes = [...source.nodes.values()].filter((node) => {
    const kind = outlineKind(node);
    return (
      (kind === "requirement" || kind === "criterion") &&
      (node.issue ?? issueKey) === issueKey &&
      !source.noRowNodes.has(node.id)
    );
  });
  const statementIds = new Set(statementNodes.map((node) => node.id));
  const resultsRead =
    source.nextCursor === null &&
    source.pages.some(
      (page) =>
        page.view === "verification" ||
        page.view === "graph" ||
        page.nodes.some((node) => outlineKind(node) === "result")
    );
  const resultsByCheck = new Map<string, readonly VerificationResultItem[]>();
  for (const [check, results] of source.resultsByTarget) {
    resultsByCheck.set(
      check,
      results
        .map((node) => ({
          node,
          nodeId: node.id,
          record: verificationResultRecord(node),
        }))
        .sort((a, b) =>
          newestTimeFirst(
            a.record?.created_at ?? a.node.made_at ?? "",
            b.record?.created_at ?? b.node.made_at ?? ""
          )
        )
    );
  }
  const reads = new Map(
    [...source.nodes.values()]
      .filter((node) => outlineKind(node) === "check")
      .map((node) => [
        node.id,
        {
          results: (resultsByCheck.get(node.id) ?? []).flatMap((result) =>
            result.record === undefined ? [] : [result.record]
          ),
          pass_stands: passStanding(node),
          subject: checkSubject(node),
          when: checkWhen(node),
        },
      ])
  );
  // D4 names a commit from this issue's results, as main's results read does. A descendant's
  // own comparison basis does not replace the parent's named-commit context.
  const commit = resultsRead
    ? namedCommit(
        [...reads].flatMap(([id, read]) =>
          (source.nodes.get(id)?.issue ?? issueKey) === issueKey ? [read] : []
        )
      )
    : undefined;
  const parentsByCheck = new Map<string, Set<string>>();
  for (const placement of source.placements) {
    if (outlineKind(placement.node) !== "check" || !statementIds.has(placement.parentId ?? ""))
      continue;
    const held = parentsByCheck.get(placement.nodeId);
    if (held === undefined)
      parentsByCheck.set(placement.nodeId, new Set([placement.parentId as string]));
    else held.add(placement.parentId as string);
  }
  const checkOf = (node: OutlineNode, parentId: string | null): VerificationCheckItem => {
    const ownIssue = node.issue ?? issueKey ?? "";
    const child = ownIssue !== issueKey;
    const results = resultsByCheck.get(node.id) ?? [];
    const read = reads.get(node.id);
    const complete = resultsRead && results.every((result) => result.record !== undefined);
    const standing = complete && read !== undefined ? checkStanding(read) : undefined;
    const parents = new Set(parentsByCheck.get(node.id));
    for (const tuple of source.tuples) {
      if (tuple.kind === "serves" && tuple.from.id === node.id) parents.add(tuple.to.id);
    }
    // The returned child parent is retained as a fact, not drawn again as an outline placement.
    if (node.parent !== null && node.parent.id !== issueKey) parents.add(node.parent.id);
    if (parentId !== null) parents.delete(parentId);
    return {
      atCommit: standing === undefined ? undefined : stateAtCommit(standing, commit),
      childIssue: child
        ? { issueKey: ownIssue, href: buildIssuePath({ key: ownIssue, kind: "issue" }) }
        : undefined,
      issueKey: ownIssue,
      kindMark: neutralKindMark("check"),
      marks: resolveNodeMarks(node.state, node.visibility),
      node,
      nodeId: node.id,
      otherParents: [...parents].map((id) => ({
        nodeId: id,
        name: source.nodes.has(id)
          ? namedNodeLine(source.nodes.get(id) as OutlineNode)
          : node.parent?.id === id && typeof node.parent.first_line === "string"
            ? node.parent.first_line
            : id,
      })),
      parentId,
      placementKey: JSON.stringify([parentId, node.id]),
      results,
      standsOn: standing?.stands?.id,
      state: standing?.state,
    };
  };
  const statements = statementNodes.map((node): VerificationStatementItem => {
    const checks = (source.childrenByParent.get(node.id) ?? []).flatMap((placement) =>
      outlineKind(placement.node) === "check" ? [checkOf(placement.node, node.id)] : []
    );
    const kind = outlineKind(node) as VerificationStatementKind;
    return {
      checkCount: checks.length,
      checks,
      kind,
      kindMark: neutralKindMark(kind),
      marks: resolveNodeMarks(node.state, node.visibility),
      node,
      nodeId: node.id,
      state: statementState(checks),
    };
  });
  const loose = [...source.nodes.values()].flatMap((node) =>
    outlineKind(node) === "check" &&
    (node.issue ?? issueKey) === issueKey &&
    !source.noRowNodes.has(node.id) &&
    !parentsByCheck.has(node.id)
      ? [checkOf(node, null)]
      : []
  );
  return {
    checkCount: new Set(
      [...statements.flatMap((statement) => statement.checks), ...loose].map(
        (check) => check.nodeId
      )
    ).size,
    commit,
    covered: statements.filter((statement) => statement.checkCount > 0).length,
    issueKey,
    loose,
    statements,
  };
}

/** The existing text/facts renderer accepts the same reading for legacy and canonical inputs.
 * This adapter changes no source placement or identity and keeps child metadata on the reading.
 * A canonical source replaces, rather than merges with, the legacy tree. */
export function verificationItemsReading(model: VerificationItemsModel): VerificationReading {
  const check = (item: VerificationCheckItem): CheckReading => {
    const results = item.results.map((result) =>
      canonicalNode(
        result.node,
        "result",
        result.record === undefined ? [] : resultFacts(result.record)
      )
    );
    const records = new Map(
      item.results.flatMap((result) =>
        result.record === undefined ? [] : [[result.nodeId, result.record] as const]
      )
    );
    const eligible = item.results.find(
      (result) => result.record !== undefined && standsAsEvidence(result.record)
    );
    const latest = results.find((node) => node.id === eligible?.nodeId) ?? results[0];
    const attrs = item.node.attributes;
    const attribute = (name: string): string =>
      typeof attrs[name] === "string" ? (attrs[name] as string) : "";
    const when = attribute("when");
    const facts: NodeFact[] = [
      {
        draw: "word",
        name: "when",
        value: CHECK_WHEN_WORDS[when as keyof typeof CHECK_WHEN_WORDS] ?? "",
      },
      { draw: "text", name: "surface", value: attribute("surface") },
      { draw: "command", name: "run", value: attribute("run") },
      { draw: "text", name: "negative_control", value: attribute("negative_control") },
    ];
    const node = { ...canonicalNode(item.node, "check", facts), children: results };
    const stands = item.standsOn === undefined ? undefined : records.get(item.standsOn);
    return {
      atBasis: stands !== undefined && standsAtBasis(stands),
      ...(item.atCommit === undefined ? {} : { atCommit: item.atCommit }),
      canonical: item,
      earlier: results.filter((node) => node.id !== latest?.id),
      ...(latest === undefined ? {} : { latest }),
      node,
      records,
      results,
      ...(item.standsOn === undefined ? {} : { standsOn: item.standsOn }),
      ...(item.state === undefined ? {} : { state: item.state }),
    };
  };
  return {
    ...(model.commit === undefined ? {} : { commit: model.commit }),
    covered: model.covered,
    loose: model.loose.map(check),
    others: [],
    statements: model.statements.map((item) => ({
      canonicalKind: item.kind,
      checks: item.checks.map(check),
      node: {
        // The legacy tree types a criterion as a requirement; `canonicalKind` keeps it distinct.
        ...canonicalNode(item.node, item.kind === "criterion" ? "requirement" : item.kind),
        counts: { checks: item.checkCount, planTasks: 0 },
        statement: true,
      },
      state: item.state,
    })),
  };
}

function canonicalNode(
  node: OutlineNode,
  type: NodeType,
  facts: readonly NodeFact[] = []
): TreeNode {
  const author = node.author[0];
  const actor =
    author !== undefined && (author.kind === "user" || author.kind === "session")
      ? (author as unknown as Actor)
      : undefined;
  const document = node.document;
  const slug =
    document !== null && typeof document === "object" && "slug" in document
      ? document.slug
      : undefined;
  const blockId = node.block_id;
  const issue = node.issue ?? node.id.split("/")[0];
  const reference =
    typeof slug === "string" && typeof blockId === "string"
      ? `dispatch://${issue}/${slug === "spec" ? "spec" : `artifact/${slug}`}#b-${blockId}`
      : undefined;
  return {
    alsoUnder: [],
    ...(node.made_at === null ? {} : { at: node.made_at }),
    ...(actor === undefined ? {} : { author: actor }),
    children: [],
    chips: [],
    facts,
    gaps: [],
    held: 0,
    id: node.id,
    question: false,
    ...(reference === undefined ? {} : { reference }),
    replaced: false,
    text: withoutDirectiveLines(node.text),
    transcluded: false,
    type,
    waiting: false,
    ...(node.text_tree === undefined ? {} : { tree: node.text_tree as DisplayTree }),
  };
}
