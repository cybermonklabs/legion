import type {
  Actor,
  CheckBlock,
  DecisionEntry,
  DisplayTree,
  IssueDecisions,
} from "../../../api/types";
import { decisionContent } from "../../decision-card/change-anchor";
import { storedReading } from "../../decision-card/stored-reading";
import { isDecisionEntry, personDecisionAsk } from "../../issue/decision-entries";
import type { TextSource } from "../../refs/text-references";
import { askIdOf } from "../decisions-filter/decisions-parts";
import { drawnLine, firstLineOf, firstSentenceLength } from "../first-line";
import { firstBlockWordsRaw, isStatement, lineWordsRaw, type TreeNode } from "../issue-tree";
import { chipWords } from "../node-row-chip";
import { type LineNames, referenceStandIns } from "../one-line";
import { isReader, type NodeState, type NodeType, type StatementState } from "../page-words";
import { nodesInOrder } from "../tree-keys";
import { statementStandings } from "../verification-filter/statement-state";

export type SpecSaid = "agent" | "person" | "you";

export type SpecMark = StatementState | "no_check";

export interface SpecDecision {
  readonly at?: string;
  readonly by?: Actor;
  readonly chip: string;
  readonly chose: readonly string[];
  readonly id: string;
  readonly node?: string;
  readonly question?: string;
  readonly quote: string;
  readonly reference?: string;
  readonly said: SpecSaid;
  readonly state?: NodeState;
  readonly type: NodeType;
  readonly unsure: boolean;
  readonly whole?: string;
  readonly words?: {
    readonly markdown: string;
    readonly source?: TextSource;
    readonly tree?: DisplayTree;
  };
}

export interface SpecStatement {
  readonly alsoShapedBy: readonly SpecDecision[];
  readonly changedSince: boolean;
  readonly mark: SpecMark;
  readonly node: TreeNode;
}

export interface SpecRun {
  readonly decision?: SpecDecision;
  readonly statements: readonly SpecStatement[];
}

interface Tie {
  readonly changed?: boolean;
  readonly decision?: SpecDecision;
  readonly key: string;
}

export interface SpecParent {
  readonly at?: string;
  readonly by?: Actor;
  readonly id: string;
  readonly line: string;
  readonly type: NodeType;
}

export interface SpecGroup {
  readonly parent?: SpecParent;
  readonly runs: readonly SpecRun[];
}

export interface SpecReading {
  readonly groups: readonly SpecGroup[];
  readonly others: readonly TreeNode[];
}

export function specDecidedBy({
  asksHeld,
  checks,
  decisions,
  lineNames,
  nodeIdOf,
  reader,
  root,
  view,
}: {
  readonly asksHeld: boolean;
  readonly checks: readonly CheckBlock[];
  readonly decisions: IssueDecisions | undefined;
  readonly lineNames: LineNames;
  readonly nodeIdOf: (reference: string) => string | undefined;
  readonly reader: string | undefined;
  readonly root: TreeNode;
  readonly view: TreeNode;
}): SpecReading {
  const nodes = nodesById(root);
  const asks = asksById(nodes);
  const answered = new Set(
    [...asks].flatMap(([id, ask]) => (ask.answer === undefined ? [] : [id]))
  );
  const shaped = shapedBy({
    answered,
    asks,
    asksHeld,
    decisions,
    lineNames,
    nodeIdOf,
    nodes,
    reader,
  });
  const standings = statementStandings(root, checks);
  const groups: {
    parent?: SpecParent;
    runs: { decision?: SpecDecision; statements: SpecStatement[] }[];
  }[] = [];
  let runKey: string | undefined;
  const rows = nodesInOrder(view).slice(1);
  for (const node of rows.filter(isStatement)) {
    const parent = parentOf(node, nodes, lineNames);
    const under = answerUnder(parent, nodes, reader, lineNames);
    const ties: readonly Tie[] = [
      ...(under === undefined ? [] : [tieOf(under)]),
      ...(shaped.get(node.id) ?? []).filter((tie) => tie.key !== under?.id),
    ];
    const head = ties.at(0);
    const standing = standings.get(node.id);
    const statement: SpecStatement = {
      alsoShapedBy: ties
        .slice(1)
        .flatMap((tie) => (tie.decision === undefined ? [] : [tie.decision])),
      changedSince: head?.decision !== undefined && head.changed === true,
      mark:
        node.gaps.includes("no_check") || standing === undefined || !standing.covered
          ? "no_check"
          : standing.state,
      node,
    };
    const fresh = {
      ...(head?.decision === undefined ? {} : { decision: head.decision }),
      statements: [statement],
    };
    const group = groups.at(-1);
    const run = group?.runs.at(-1);
    if (group === undefined || group.parent?.id !== parent?.id) {
      groups.push({ ...(parent === undefined ? {} : { parent }), runs: [fresh] });
    } else if (run === undefined || runKey !== head?.key) {
      group.runs.push(fresh);
    } else {
      run.statements.push(statement);
    }
    runKey = head?.key;
  }
  return { groups, others: rows.filter((row) => !isStatement(row)) };
}

export function firstSentenceOf(text: string): string {
  const whole = text.replace(/\s+/gu, " ").trim();
  const length = firstSentenceLength(whole);
  return length === undefined ? whole : whole.slice(0, length);
}

function nodesById(root: TreeNode): ReadonlyMap<string, TreeNode> {
  const nodes = new Map<string, TreeNode>();
  const walk = (node: TreeNode): void => {
    if (!nodes.has(node.id)) nodes.set(node.id, node);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return nodes;
}

function asksById(nodes: ReadonlyMap<string, TreeNode>): ReadonlyMap<string, TreeNode> {
  const asks = new Map<string, TreeNode>();
  for (const node of nodes.values()) {
    const id = askIdOf(node);
    if (id !== undefined) asks.set(id, node);
  }
  return asks;
}

function shapedBy({
  answered,
  asks,
  asksHeld,
  decisions,
  lineNames,
  nodeIdOf,
  nodes,
  reader,
}: {
  answered: ReadonlySet<string>;
  asks: ReadonlyMap<string, TreeNode>;
  asksHeld: boolean;
  decisions: IssueDecisions | undefined;
  lineNames: LineNames;
  nodeIdOf: (reference: string) => string | undefined;
  nodes: ReadonlyMap<string, TreeNode>;
  reader: string | undefined;
}): ReadonlyMap<string, readonly Tie[]> {
  const shaped = new Map<string, Tie[]>();
  for (const decision of (decisions?.entries ?? []).filter(isDecisionEntry)) {
    if (decision.replaced) continue;
    const links = decision.shaped ?? [];
    if (links.length === 0) continue;
    const made: Tie =
      decision.kind === "person" && !asksHeld
        ? { key: decision.ref }
        : tieOf(decisionOf(decision, { answered, asks, lineNames, nodeIdOf, nodes, reader }));
    for (const link of links) {
      const id = link.to.ref === undefined ? undefined : nodeIdOf(link.to.ref);
      if (id === undefined) continue;
      const held = shaped.get(id) ?? [];
      const changed = link.changed_since_tie;
      const at = held.findIndex((one) => one.key === made.key);
      const same = held[at];
      if (same === undefined) held.push({ ...made, changed });
      else held[at] = { ...same, changed: same.changed === true && changed };
      shaped.set(id, held);
    }
  }
  return shaped;
}

function tieOf(decision: SpecDecision): Tie {
  return { decision, key: decision.id };
}

function decisionOf(
  decision: DecisionEntry,
  {
    answered,
    asks,
    lineNames,
    nodeIdOf,
    nodes,
    reader,
  }: {
    answered: ReadonlySet<string>;
    asks: ReadonlyMap<string, TreeNode>;
    lineNames: LineNames;
    nodeIdOf: (reference: string) => string | undefined;
    nodes: ReadonlyMap<string, TreeNode>;
    reader: string | undefined;
  }
): SpecDecision {
  const node = nodes.get(nodeIdOf(decision.ref) ?? "");
  const askId = personDecisionAsk(decision);
  if (askId !== undefined && answered.has(askId)) {
    const ask = asks.get(askId);
    if (ask?.answer !== undefined) {
      return {
        ...answerDecision(ask, ask.answer, reader, lineNames),
        ...(node === undefined ? {} : { node: node.id }),
      };
    }
  }
  const own = decisionContent(decision);
  const at = node?.at ?? decision.changed_at ?? undefined;
  const tree = own.tree ?? node?.tree;
  const words = lineWordsRaw(node ?? { text: own.text, tree: own.tree });
  const references = referenceStandIns(lineNames);
  const line = drawnLine(firstLineOf(references.standIn(words)));
  return {
    ...(at === undefined ? {} : { at }),
    ...(node?.author === undefined ? {} : { by: node.author }),
    chip: references.named(chipWords(line)),
    chose: [],
    id: node?.id ?? decision.ref,
    ...(node === undefined ? {} : { node: node.id }),
    quote: references.named(line),
    reference: decision.ref,
    said: "agent",
    ...(node?.state === undefined ? {} : { state: node.state }),
    type: "decision",
    unsure: decision.uncertainty === "high",
    words: {
      markdown: own.text,
      ...(node?.source === undefined ? {} : { source: node.source }),
      ...(tree === undefined ? {} : { tree }),
    },
  };
}

function answerDecision(
  ask: TreeNode,
  answer: NonNullable<TreeNode["answer"]>,
  reader: string | undefined,
  lineNames: LineNames
): SpecDecision {
  const references = referenceStandIns(lineNames);
  const words = firstBlockWordsRaw(storedReading(answer.text, answer));
  const written = firstSentenceOf(references.standIn(words));
  const labels = answer.selected.map((label) => references.standIn(label));
  const line = written === "" ? labels.join(", ") : written;
  const quote = references.named(line);
  const stored = answer.text.trim();
  return {
    at: answer.at,
    by: answer.by,
    chip: references.named(chipWords(line)),
    chose: labels.map((label) => references.named(label)),
    id: ask.id,
    question: namedFirstSentence(lineWordsRaw(ask), lineNames),
    quote,
    ...(ask.reference === undefined ? {} : { reference: ask.reference }),
    said: isReader(answer.by, reader) ? "you" : "person",
    type: "ask",
    unsure: false,
    ...(stored === "" || stored === quote ? {} : { whole: answer.text }),
  };
}

function answerUnder(
  parent: SpecParent | undefined,
  nodes: ReadonlyMap<string, TreeNode>,
  reader: string | undefined,
  lineNames: LineNames
): SpecDecision | undefined {
  if (parent === undefined) return undefined;
  const node = nodes.get(parent.id);
  if (node === undefined || node.type !== "ask" || node.answer === undefined) return undefined;
  return answerDecision(node, node.answer, reader, lineNames);
}

function parentOf(
  node: TreeNode,
  nodes: ReadonlyMap<string, TreeNode>,
  lineNames: LineNames
): SpecParent | undefined {
  const line = node.parentLine;
  if (line === undefined) return undefined;
  const parent = nodes.get(line.id);
  const words = parent === undefined ? "" : namedFirstLine(lineWordsRaw(parent), lineNames);
  return {
    ...(parent?.at === undefined ? {} : { at: parent.at }),
    ...(parent?.author === undefined ? {} : { by: parent.author }),
    id: line.id,
    line: words,
    type: line.type,
  };
}

function namedFirstLine(words: string, lineNames: LineNames): string {
  const references = referenceStandIns(lineNames);
  return references.named(drawnLine(firstLineOf(references.standIn(words))));
}

function namedFirstSentence(words: string, lineNames: LineNames): string {
  const references = referenceStandIns(lineNames);
  return references.named(firstSentenceOf(references.standIn(words)));
}
