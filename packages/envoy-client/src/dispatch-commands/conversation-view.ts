import type { Actor, IssueTreeNode, IssueTreeRead } from "@legion/contracts/dispatch-api-v2";
import { actorText } from "../actor-text";
import { type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { dispatchChildRef, dispatchIssueRef, ITEM_KINDS } from "../dispatch-owner";
import type { DispatchToolResult } from "./context";

const READS = 3;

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

function writer(actor: Actor | undefined): string {
  if (actor === undefined) return "an unknown writer";
  const act = actor.kind === "user" ? actor.act : undefined;
  if (act?.session) return `session ${act.session}`;
  if (actor.kind === "user" && !act?.agent) return `person ${actor.id}`;
  return actorText(actor);
}

function atTime(at: string | null | undefined): string {
  return at == null ? "" : ` at ${at}`;
}

function stateOf(node: IssueTreeNode): string {
  if (node.kind === "ask") return node.answer === undefined ? "open" : "answered";
  return NODE_STATES[node.state] ?? "";
}

function wordLines(text: string | null | undefined, pad: string): string[] {
  return (text ?? "")
    .split("\n")
    .map((line) => line.trimEnd())
    .filter((line) => line.trim() !== "")
    .map((line) => `${pad}${line}`);
}

function nodeLines(issue: string, node: IssueTreeNode, depth: number): string[] {
  const pad = "  ".repeat(depth);
  const state = stateOf(node);
  const revision = node.revision === undefined ? "" : ` · revision ${node.revision}`;
  const lines = [
    `${pad}- [${node.kind}${state === "" ? "" : `, ${state}`}] ${nodeAddress(issue, node.kind, node.id)} by ${writer(node.author[0])}${revision}`,
    ...wordLines(node.text, `${pad}  `),
  ];
  if (node.state === "rejected" && node.rejected_by !== undefined) {
    lines.push(`${pad}  rejected by ${writer(node.rejected_by)}${atTime(node.rejected_at)}`);
  }
  if (node.state === "withdrawn" && node.withdrawn_by !== undefined) {
    lines.push(`${pad}  withdrawn by ${writer(node.withdrawn_by)}${atTime(node.withdrawn_at)}`);
  }
  if (node.under !== undefined) lines.push(`${pad}  under ${node.under}`);
  if (node.on?.quote !== undefined) {
    lines.push(`${pad}  on ${node.on.slug ?? "a document"}: ${JSON.stringify(node.on.quote)}`);
  }
  if (node.serves !== undefined && node.serves.length > 0) {
    lines.push(`${pad}  serves ${node.serves.join(", ")}`);
  }
  if (node.informed_by !== undefined && node.informed_by.length > 0) {
    lines.push(`${pad}  informed by ${node.informed_by.join(", ")}`);
  }
  if (node.kind === "requirement" || node.kind === "check") {
    for (const [name, value] of Object.entries(node.attributes).sort(([a], [b]) =>
      a.localeCompare(b)
    )) {
      lines.push(`${pad}  ${name}: ${value}`);
    }
  }
  if (node.answer !== undefined) {
    const chose = node.answer.selected.map((label) => JSON.stringify(label)).join(", ");
    lines.push(
      `${pad}  answer by ${writer(node.answer.by)} at ${node.answer.at}${chose === "" ? "" : `, chose ${chose}`}`,
      ...wordLines(node.answer.text, `${pad}    `)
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
    "Each node shows its kind, state, address and writer, and stands under the node it answers or is placed under. A proposed requirement or check waits for a person to accept it in the issue's Tree tab; a rejected one names the person who turned it down, and a withdrawn one the writer who took it back.",
    "`under` is the address a post was placed under. `informed by` lists what informed a requirement beside its source; an edit of that list replaces it, so name again each address to keep.",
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
