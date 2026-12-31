import type { Actor, IssueTreeNode, IssueTreeRead } from "@legion/contracts/dispatch-api-v2";
import { actorText } from "../actor-text";
import { type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { dispatchChildRef, dispatchIssueRef, ITEM_KINDS } from "../dispatch-owner";
import { jsonEscape } from "../runner-log";
import type { DispatchToolResult } from "./context";
import { oneLineJson } from "./one-line-json";

const READS = 3;
const QUOTE = "|";
const LINE_BREAK = /\r\n|[\n\r\v\f\u0085\u2028\u2029]/u;
const UNPRINTED = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu;
const UNPRINTED_IN_LINE = /(?!\t)[\p{Cc}\p{Cf}]/gu;

const NODE_STATES: Readonly<Record<string, string>> = {
  proposed: "proposed",
  settled: "accepted",
  rejected: "rejected",
  withdrawn: "withdrawn",
  gone: "deleted",
  overtaken: "overtaken",
};

function nodeAddress(issue: string, kind: string, id: string): string {
  if (kind === "issue") return dispatchIssueRef(issue);
  const item = ITEM_KINDS.find((each) => each === kind);
  return item === undefined
    ? `dispatch://${kind}/${id}`
    : dispatchChildRef(dispatchIssueRef(issue), item, id);
}

function inline(text: string): string {
  return text.replace(UNPRINTED, jsonEscape);
}

function writer(actor: Actor | undefined): string {
  if (actor === undefined) return "an unknown writer";
  const act = actor.kind === "user" ? actor.act : undefined;
  if (act?.session) return inline(`session ${act.session}`);
  if (actor.kind === "user" && !act?.agent) return inline(`person ${actor.id}`);
  return inline(actorText(actor));
}

function atTime(at: string | null | undefined): string {
  return at == null ? "" : ` at ${inline(at)}`;
}

function stateOf(node: IssueTreeNode): string {
  if (node.kind === "ask") {
    if (node.answer !== undefined) return "answered";
    return node.resolution === undefined ? "open" : "closed";
  }
  if (node.accepted !== undefined) return "accepted, a change waits";
  return NODE_STATES[node.state] ?? "";
}

function partLines(
  serves: readonly string[] | undefined,
  attributes: Readonly<Record<string, string>>,
  pad: string
): string[] {
  return [
    ...(serves === undefined || serves.length === 0
      ? []
      : [`${pad}serves ${serves.map(inline).join(", ")}`]),
    ...Object.entries(attributes)
      .sort(([a], [b]) => a.localeCompare(b))
      .flatMap(([name, value]) => [`${pad}${inline(name)}:`, ...quotedLines(value, pad)]),
  ];
}

function sameServes(a: readonly string[] = [], b: readonly string[] = []): boolean {
  return a.length === b.length && a.every((address) => b.includes(address));
}

function waitingLines(
  issue: string,
  node: IssueTreeNode,
  accepted: NonNullable<IssueTreeNode["accepted"]>,
  pad: string
): string[] {
  const placed = accepted.parent;
  const under = node.parent;
  const moved =
    placed !== undefined &&
    under != null &&
    (placed.kind !== under.kind || placed.id !== under.id);
  const names = new Set([...Object.keys(node.attributes), ...Object.keys(accepted.attributes)]);
  const attributes = Object.fromEntries(
    [...names]
      .filter((name) => node.attributes[name] !== accepted.attributes[name])
      .map((name) => [name, node.attributes[name] ?? ""])
  );
  const parts = [
    ...(node.text === accepted.text ? [] : quotedLines(node.text, `${pad}  `)),
    ...(moved ? [`${pad}  under ${inline(nodeAddress(issue, under.kind, under.id))}`] : []),
    ...partLines(
      sameServes(node.serves, accepted.serves) ? undefined : node.serves,
      attributes,
      `${pad}  `
    ),
  ];
  return [
    ...(moved ? [`${pad}accepted under ${inline(nodeAddress(issue, placed.kind, placed.id))}`] : []),
    `${pad}a change waits:${parts.length === 0 ? " its place in the tree" : ""}`,
    ...parts,
  ];
}

function quotedLines(text: string | null | undefined, pad: string): string[] {
  const lines = (text ?? "").split(LINE_BREAK).map((line) => line.trimEnd());
  while (lines.at(-1) === "") lines.pop();
  return lines
    .slice(lines.findIndex((line) => line !== ""))
    .map((line) => line.replace(UNPRINTED_IN_LINE, jsonEscape))
    .map((line) => (line === "" ? `${pad}${QUOTE}` : `${pad}${QUOTE} ${line}`));
}

function nodeLines(issue: string, node: IssueTreeNode, depth: number): string[] {
  const pad = "  ".repeat(depth);
  const state = stateOf(node);
  const revision = node.revision === undefined ? "" : ` · revision ${inline(node.revision)}`;
  const lines = [
    `${pad}- [${inline(node.kind)}${state === "" ? "" : `, ${state}`}] ${inline(nodeAddress(issue, node.kind, node.id))} by ${writer(node.author[0])}${revision}`,
    ...quotedLines(node.accepted?.text ?? node.text, `${pad}  `),
  ];
  if (node.state === "rejected" && node.rejected_by !== undefined) {
    lines.push(`${pad}  rejected by ${writer(node.rejected_by)}${atTime(node.rejected_at)}`);
  }
  if (node.state === "withdrawn" && node.withdrawn_by !== undefined) {
    lines.push(`${pad}  withdrawn by ${writer(node.withdrawn_by)}${atTime(node.withdrawn_at)}`);
  }
  if (node.under !== undefined) lines.push(`${pad}  under ${inline(node.under)}`);
  if (node.responds_to !== undefined) {
    lines.push(`${pad}  responds to ${inline(node.responds_to)}`);
  }
  if (node.on?.quote !== undefined) {
    const slug = node.on.slug === undefined ? "a document" : inline(node.on.slug);
    lines.push(`${pad}  on ${slug}: ${oneLineJson(node.on.quote)}`);
  }
  const spec = node.kind === "requirement" || node.kind === "check";
  const held = node.accepted ?? node;
  lines.push(...partLines(held.serves, {}, `${pad}  `));
  if (node.informed_by !== undefined && node.informed_by.length > 0) {
    lines.push(`${pad}  informed by ${node.informed_by.map(inline).join(", ")}`);
  }
  if (spec) lines.push(...partLines(undefined, held.attributes, `${pad}  `));
  if (node.accepted !== undefined) {
    lines.push(...waitingLines(issue, node, node.accepted, `${pad}  `));
  }
  if (node.answer !== undefined) {
    const chose = node.answer.selected.map(oneLineJson).join(", ");
    lines.push(
      `${pad}  answer by ${writer(node.answer.by)} at ${inline(node.answer.at)}${chose === "" ? "" : `, chose ${chose}`}`,
      ...quotedLines(node.answer.text, `${pad}    `)
    );
  }
  if (node.resolution !== undefined) {
    lines.push(
      `${pad}  closed, ${inline(node.resolution.kind)}, by ${writer(node.resolution.by)} at ${inline(node.resolution.at)}`,
      ...quotedLines(node.resolution.reason, `${pad}    `)
    );
  }
  return lines;
}

function outline(issue: string, nodes: readonly IssueTreeNode[]): string[] {
  const depths = new Map<string, number>([[`issue/${issue}`, 0]]);
  return nodes.flatMap((node) => {
    const above =
      node.parent == null ? undefined : depths.get(`${node.parent.kind}/${node.parent.id}`);
    const depth = (above ?? 0) + 1;
    depths.set(`${node.kind}/${node.id}`, depth);
    return nodeLines(issue, node, depth);
  });
}

async function readPages(client: DispatchClient, issueKey: string): Promise<IssueTreeRead[]> {
  for (let attempt = 1; ; attempt += 1) {
    const pages: IssueTreeRead[] = [];
    let cursor: string | undefined;
    try {
      do {
        const page = await client.issueTreeViewPage(issueKey, "conversation", cursor);
        pages.push(page);
        cursor = page.cursor ?? undefined;
      } while (cursor !== undefined);
      return pages;
    } catch (error) {
      const stale =
        cursor !== undefined &&
        error instanceof DispatchServiceError &&
        error.code === "INVALID_QUERY";
      if (!stale) throw error;
      if (attempt === READS) {
        throw new Error(
          `The conversation tree of ${issueKey} changed while it was read, ${READS} times. Run \`dispatch read --issue ${issueKey} --view conversation\` again.`
        );
      }
    }
  }
}

export async function conversationViewRead(
  client: DispatchClient,
  issueKey: string
): Promise<DispatchToolResult> {
  const pages = await readPages(client, issueKey);
  const nodes = pages.flatMap((page) => page.nodes);
  const lines = [
    `Conversation tree of ${issueKey}: ${nodes.length} node${nodes.length === 1 ? "" : "s"}, read in ${pages.length} page${pages.length === 1 ? "" : "s"}.`,
    "Each node shows its kind, state, address and writer, and stands under the node it answers or is placed under. A proposed requirement or check waits for a person to accept it in the issue's Conversation tab; a rejected one names the person who turned it down, and a withdrawn one the writer who took it back. Where `a change waits`, the words above that line are the accepted ones and stay in force, and the parts under it are the change, which waits for a person.",
    "An ask is open only while nobody has answered it and nobody has closed it: an answered one carries its answer, and a closed one the kind of close, its writer and the reason, so count your open questions from the open ones alone.",
    `A line whose first sign after its indentation is \`${QUOTE}\` quotes what a writer wrote: the words of a node or an answer, or the value of a check's field. This command starts no line of its own with \`${QUOTE}\`, so such a line is never a state, a writer or a node of the tree. Chosen options and quotes from a document stand in double quotes.`,
    "`under` is the address a post was placed under, and `responds to` the earlier ask or comment beside it that the post responds to.",
    "`informed by` lists what informed a requirement beside its source; an edit of that list replaces it, so name again each address to keep, and give the node's revision from this read.",
    ...(pages[0]?.may_write === false
      ? [
          "You may not write here: the issue is closed, or your credential may not write in its project.",
        ]
      : []),
    dispatchIssueRef(issueKey),
    ...outline(issueKey, nodes),
  ];
  return {
    text: lines.join("\n"),
    details: { issue: issueKey, view: "conversation", nodes: nodes.length, pages: pages.length },
  };
}
