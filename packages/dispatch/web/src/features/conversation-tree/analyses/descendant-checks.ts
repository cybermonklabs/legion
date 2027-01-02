import type { DisplayTree } from "@legion/contracts";
import {
  type ConversationNode,
  type IssueTreeServingCheck,
  nodeAddress,
  type ServedStatement,
} from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { documentReference } from "../tree-reference";

export interface Descendant {
  readonly address: string;
  readonly document: boolean;
  readonly issue: string;
  readonly row: string;
  readonly named: Readonly<Record<string, ServedStatement>>;
  readonly others: readonly string[];
}

interface DescendantNode extends ConversationNode {
  readonly descendant: Descendant;
}

type Given = { readonly [Field in keyof IssueTreeServingCheck]?: unknown };

const SCHEME = "dispatch://";

const CHECK = `${SCHEME}check/`;

const DOCUMENT = /^dispatch:\/\/[A-Z][A-Z0-9]*-\d+\/artifact\/[^#/\s]+#b-\S+$/u;

function isDescendantNode(node: ConversationNode): node is DescendantNode {
  return "descendant" in node && typeof node.descendant === "object" && node.descendant !== null;
}

export function descendantOf(node: ConversationNode): Descendant | undefined {
  return isDescendantNode(node) ? node.descendant : undefined;
}

function isString(value: unknown): value is string {
  return typeof value === "string";
}

function statementAddress(node: ConversationNode): string | undefined {
  if (node.kind === "requirement") return nodeAddress(node);
  return node.kind === "block" && node.supertag === "requirement"
    ? documentReference(node.id)
    : undefined;
}

function namedOf(given: unknown): Readonly<Record<string, ServedStatement>> {
  if (!Array.isArray(given)) return {};
  const named: Record<string, ServedStatement> = {};
  for (const each of given) {
    if (typeof each !== "object" || each === null) continue;
    const { address, text, text_tree } = each as { [Field in keyof ServedStatement]?: unknown };
    if (!isString(address) || !isString(text) || text.trim() === "") continue;
    named[address] =
      typeof text_tree === "object" && text_tree !== null
        ? { address, text, text_tree: text_tree as DisplayTree }
        : { address, text };
  }
  return named;
}

function placed(
  given: unknown,
  statement: ConversationNode,
  here: string,
  first: boolean
): DescendantNode | undefined {
  if (typeof given !== "object" || given === null) return undefined;
  const { address, attributes, author, issue, lenses, made_at, revision, serves, state } =
    given as Given;
  const { serves_statements, text, text_tree, visibility } = given as Given;
  const document = isString(address) && DOCUMENT.test(address);
  const id = !isString(address)
    ? ""
    : document
      ? address.slice(SCHEME.length)
      : address.startsWith(CHECK)
        ? address.slice(CHECK.length)
        : "";
  if (id === "" || !isString(issue) || issue === "" || !isString(text)) return undefined;
  if (state !== "proposed" && state !== "settled" && !(document && state === "live")) {
    return undefined;
  }
  const listed = Array.isArray(serves) ? serves.filter(isString) : [];
  return {
    attributes: attributes as ConversationNode["attributes"],
    author: Array.isArray(author) ? author : [],
    child_count: 0,
    descendant: {
      address: isString(address) ? address : "",
      document,
      issue,
      named: namedOf(serves_statements),
      others: [...new Set(listed)].filter((each) => each !== here),
      row: `${rowIdOf("check", id)}/${rowIdOf(statement.kind, statement.id)}`,
    },
    id,
    issue,
    ...(first && !document && Array.isArray(lenses)
      ? { lenses: lenses as ConversationNode["lenses"] }
      : {}),
    kind: "check",
    made_at: isString(made_at) ? made_at : null,
    parent: {
      first_line: statement.text.split("\n")[0] ?? "",
      id: statement.id,
      kind: statement.kind,
      supertag: statement.supertag,
    },
    rank: null,
    ...(isString(revision) ? { revision } : {}),
    role: "tree",
    serves: [here],
    state,
    supertag: "check",
    text,
    ...(typeof text_tree === "object" && text_tree !== null
      ? { text_tree: text_tree as DisplayTree }
      : {}),
    visibility: visibility === "author" ? "author" : "project",
  };
}

export function withDescendantChecks(
  nodes: readonly ConversationNode[]
): readonly ConversationNode[] {
  const made: DescendantNode[] = [];
  const rows = new Set<string>();
  const lensed = new Set<string>();
  for (const node of nodes) {
    const listed: unknown = node.served_by_descendants;
    const here = statementAddress(node);
    if (here === undefined || !Array.isArray(listed)) continue;
    for (const given of listed) {
      const check = placed(given, node, here, false);
      if (check === undefined || rows.has(check.descendant.row)) continue;
      rows.add(check.descendant.row);
      const first = !lensed.has(check.id);
      lensed.add(check.id);
      made.push(first ? (placed(given, node, here, true) ?? check) : check);
    }
  }
  return made.length === 0 ? nodes : [...nodes, ...made];
}
