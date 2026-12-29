import { commandLine } from "./dispatch-command";

export interface ChangedNodeFields {
  readonly address?: string | undefined;
  readonly kind?: string | undefined;
  readonly text?: string | undefined;
  readonly text_cut?: boolean | undefined;
  readonly under?: string | undefined;
  readonly act?: string | undefined;
  readonly author?: { readonly kind: string; readonly id: string } | undefined;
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

function nodeAnswer(issue: string, node: ChangedNodeFields, address: string): string {
  if (node.act === "rejected" || node.act === "withdrawn") {
    const under = node.under ?? "";
    return node.kind === "check"
      ? `Answer: dispatch check --issue ${issue} --under ${under} --serves ... --text ... --negative-control ...`
      : `Answer: dispatch requirement --issue ${issue} --under ${under} --text ...`;
  }
  return `Answer: ${commandLine("dispatch_comment", { issue, body: "...", under: address })}`;
}

export function nodeChangeLines(
  issue: string,
  actor: string,
  node: ChangedNodeFields,
  sessionID: string
): readonly string[] {
  const address = node.address ?? "?";
  const yours = node.author?.kind === "session" && node.author.id === sessionID;
  const read = commandLine("dispatch_read", { ref: address });
  const words = `Words: ${JSON.stringify(node.text ?? "")}${node.text_cut === true ? ` (cut; the whole: ${read})` : ""}`;
  const lines = [`On ${issue}, ${nodeAct(actor, node, yours ? "your" : "the", address)}`, words];
  if (node.act === "rejected") {
    lines.push(`The reason, if there is one, stands under the node: ${read}`);
  }
  lines.push(nodeAnswer(issue, node, address));
  return lines;
}

export function nodeChangeHead(node: ChangedNodeFields): string {
  return `${node.act ?? "changed"} ${node.kind ?? "node"} ${node.address ?? "?"}`;
}
