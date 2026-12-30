import { commandLine } from "./dispatch-command";

export interface ChangedNodeFields {
  readonly address?: string | undefined;
  readonly kind?: string | undefined;
  readonly text?: string | undefined;
  readonly text_cut?: boolean | undefined;
  readonly under?: string | undefined;
  readonly act?: string | undefined;
  readonly author?: { readonly kind: string; readonly id: string } | undefined;
  readonly author_session?: string | undefined;
  readonly fields?: Readonly<Record<string, string>> | undefined;
  readonly fields_cut?: boolean | undefined;
  readonly serves?: readonly string[] | undefined;
}

function wroteIt(node: ChangedNodeFields, sessionID: string): boolean {
  if (node.author_session !== undefined) return node.author_session === sessionID;
  return node.author?.kind === "session" && node.author.id === sessionID;
}

function changedLine(node: ChangedNodeFields, read: string): string | undefined {
  const parts = Object.entries(node.fields ?? {}).map(
    ([name, value]) => `${name} ${JSON.stringify(value)}`
  );
  if (node.serves !== undefined) parts.push(`serves ${JSON.stringify(node.serves)}`);
  if (parts.length === 0) return undefined;
  return `Changed: ${parts.join("; ")}${node.fields_cut === true ? ` (cut; the whole: ${read})` : ""}`;
}

const ACT_VERBS: Readonly<Record<string, string>> = {
  accepted: "accepted",
  edited: "edited",
  rejected: "rejected",
  withdrawn: "withdrew",
  restored: "restored",
  moved: "moved",
};

function nodeAct(actor: string, node: ChangedNodeFields, whose: string, address: string): string {
  const kind = node.kind ?? "node";
  const under = node.under === undefined || node.under === "" ? "" : ` under ${node.under}`;
  const act = node.act ?? "changed";
  if (act === "proposed") {
    return `${actor} made ${whose} ${kind} ${address}${under} a proposal again.`;
  }
  return `${actor} ${ACT_VERBS[act] ?? act} ${whose} ${kind} ${address}${under}.`;
}

function proposeAgain(issue: string, kind: string | undefined, under: string): string {
  return kind === "check"
    ? `dispatch check --issue ${issue} --serves ... --under ${under} --text ... --negative-control ...`
    : `dispatch requirement --issue ${issue} --under ${under} --text ...`;
}

function nodeAnswer(issue: string, node: ChangedNodeFields, address: string): string {
  switch (node.act) {
    case "rejected":
      return `Answer under the reason: ${proposeAgain(issue, node.kind, "<the reason's address>")}`;
    case "withdrawn":
      return `Answer: ${proposeAgain(issue, node.kind, node.under ?? "")}`;
    default:
      return `Answer: ${commandLine("dispatch_comment", { issue, body: "...", under: address })}`;
  }
}

export function nodeChangeLines(
  issue: string,
  actor: string,
  node: ChangedNodeFields,
  sessionID: string
): readonly string[] {
  const address = node.address ?? "?";
  const yours = wroteIt(node, sessionID);
  const read = commandLine("dispatch_read", { ref: address });
  const words = `Words: ${JSON.stringify(node.text ?? "")}${node.text_cut === true ? ` (cut; the whole: ${read})` : ""}`;
  const lines = [`On ${issue}, ${nodeAct(actor, node, yours ? "your" : "the", address)}`, words];
  const changed = changedLine(node, read);
  if (changed !== undefined) lines.push(changed);
  if (node.act === "rejected") {
    const tree = commandLine("dispatch_read", { issue, view: "conversation" });
    lines.push(`The reason, if there is one, stands under the node: ${tree}`);
  }
  lines.push(nodeAnswer(issue, node, address));
  return lines;
}

export function nodeChangeHead(node: ChangedNodeFields): string {
  return `${node.act ?? "changed"} ${node.kind ?? "node"} ${node.address ?? "?"}`;
}
