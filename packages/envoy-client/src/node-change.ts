import { commandLine } from "./dispatch-command";

export interface ChangedNodeFields {
  readonly address?: string | undefined;
  readonly kind?: string | undefined;
  readonly text?: string | undefined;
  readonly text_cut?: boolean | undefined;
  readonly under?: string | undefined;
  readonly state_before?: string | null | undefined;
  readonly state_after?: string | undefined;
  readonly act?: string | undefined;
  readonly author?:
    | { readonly kind: string; readonly id: string; readonly act?: unknown }
    | undefined;
  readonly fields?: Readonly<Record<string, string>> | undefined;
  readonly fields_cut?: boolean | undefined;
  readonly serves?: readonly string[] | undefined;
}

function actingSession(author: ChangedNodeFields["author"]): string | undefined {
  if (author === undefined) return undefined;
  if (author.kind === "session") return author.id;
  const act = author.act;
  return typeof act === "object" &&
    act !== null &&
    "session" in act &&
    typeof act.session === "string"
    ? act.session
    : undefined;
}

function wroteIt(node: ChangedNodeFields, sessionID: string): boolean {
  return sessionID !== "" && actingSession(node.author) === sessionID;
}

const ACT_VERBS: Readonly<Record<string, string>> = {
  accepted: "accepted",
  edited: "edited",
  rejected: "rejected",
  withdrawn: "withdrew",
  restored: "restored",
  moved: "moved",
};

function stateChange(node: ChangedNodeFields): string {
  switch (node.act) {
    case "edited":
    case "moved":
      return node.state_before === "settled" && node.state_after === "proposed"
        ? ": it is no longer accepted"
        : "";
    case "restored":
      if (node.state_after === "settled") return ": it is accepted again";
      return node.state_after === "proposed" ? ": it is a proposal again" : "";
    default:
      return "";
  }
}

function headLine(actor: string, node: ChangedNodeFields, whose: string, address: string): string {
  const kind = node.kind ?? "node";
  const under = node.under === undefined || node.under === "" ? "" : ` under ${node.under}`;
  if (node.act === "proposed") {
    return node.state_before == null
      ? `${actor} proposed the ${kind} ${address}${under}.`
      : `${actor} made ${whose} ${kind} ${address}${under} a proposal again: it is no longer accepted.`;
  }
  return `${actor} ${ACT_VERBS[node.act ?? ""] ?? node.act ?? "changed"} ${whose} ${kind} ${address}${under}${stateChange(node)}.`;
}

function changedLine(node: ChangedNodeFields, whole: string): string | undefined {
  const parts = Object.entries(node.fields ?? {}).map(
    ([name, value]) => `${name} ${JSON.stringify(value)}`
  );
  if (node.serves !== undefined) parts.push(`serves ${JSON.stringify(node.serves)}`);
  if (parts.length === 0) return undefined;
  return `Changed: ${parts.join("; ")}${node.fields_cut === true ? whole : ""}`;
}

function proposeAgain(issue: string, node: ChangedNodeFields): string {
  const above = node.under ?? "";
  if (node.kind === "requirement" && /^dispatch:\/\/requirement\/|#b-/.test(above)) {
    return `To propose it again: dispatch requirement --issue ${issue} --under ${above} --text ...`;
  }
  return `To propose it again, write under the reason: ${underTheReason(issue, node)}`;
}

function underTheReason(issue: string, node: ChangedNodeFields): string {
  const under = "--under <the reason's address>";
  if (node.kind !== "check") return `dispatch requirement --issue ${issue} ${under} --text ...`;
  const serves =
    node.serves === undefined || node.serves.length === 0
      ? "--serves <the requirement's address>"
      : node.serves.map((served) => `--serves ${served}`).join(" ");
  return `dispatch check --issue ${issue} ${serves} ${under} --text ... --negative-control ...`;
}

function answerLines(issue: string, node: ChangedNodeFields, address: string): string[] {
  const comment = commandLine("dispatch_comment", { issue, under: address, body: "..." });
  switch (node.act) {
    case "rejected":
      return [
        `The reason, if one was given, stands under the node: ${commandLine("dispatch_read", { issue, view: "conversation" })}`,
        proposeAgain(issue, node),
      ];
    case "edited":
      return [`The words above are now the node's. To answer the edit: ${comment}`];
    case "proposed":
      return node.state_before == null ? [] : [`To answer: ${comment}`];
    default:
      return [];
  }
}

function markedBranch(node: ChangedNodeFields): string {
  return `${node.fields?.of === "answer" ? "the answer to " : ""}${node.under ?? "?"}`;
}

function markHeadLine(actor: string, node: ChangedNodeFields, whose: string): string {
  const mark = `mark ${node.address ?? "?"}`;
  const branch = `the branch at ${markedBranch(node)}`;
  const superseded = node.state_after === "settled";
  if (node.state_before == null) {
    return `${actor} marked ${branch} as superseded${superseded ? " and agreed to it" : ""}: the ${mark}.`;
  }
  switch (node.act) {
    case "accepted":
      return `${actor} agreed to ${whose} ${mark}: ${branch} is superseded.`;
    case "proposed":
      return `${actor} took back the agreement to ${whose} ${mark} on ${branch}.`;
    case "rejected":
    case "withdrawn":
      return `${actor} ${ACT_VERBS[node.act]} ${whose} ${mark}: it does not supersede ${branch}.`;
    default:
      return `${actor} ${ACT_VERBS[node.act ?? ""] ?? "changed"} ${whose} ${mark}${superseded ? `: ${branch} is superseded` : ` on ${branch}`}.`;
  }
}

function markLines(
  issue: string,
  actor: string,
  node: ChangedNodeFields,
  whose: string
): readonly string[] {
  const head = `On ${issue}, ${markHeadLine(actor, node, whose)}`;
  const answer = `To answer, while that node is there: ${commandLine("dispatch_comment", { issue, under: node.under ?? "?", body: "..." })}`;
  if (node.act === "rejected") return [head, answer];
  if (node.state_after === "gone") return [head];
  return [
    head,
    `The branch is that ${node.fields?.of === "answer" ? "answer" : "node"} with everything under it and the later posts that respond to it.`,
    node.state_after === "settled"
      ? "Its requirements and checks are out of the spec: build on what takes its place, not on the branch."
      : "It is superseded now, unless a requirement stands in it: then the mark waits until a person agrees.",
    node.state_before === "settled"
      ? answer
      : `To find what takes its place: ${commandLine("dispatch_read", { issue, view: "conversation" })}`,
  ];
}

export function nodeChangeLines(
  issue: string,
  actor: string,
  node: ChangedNodeFields,
  sessionID: string
): readonly string[] {
  const address = node.address ?? "?";
  const whose = wroteIt(node, sessionID) ? "your" : "the";
  if (node.kind === "supersession") return markLines(issue, actor, node, whose);
  const whole = ` (cut; the whole stands in ${commandLine("dispatch_read", { issue, view: "conversation" })})`;
  const lines = [
    `On ${issue}, ${headLine(actor, node, whose, address)}`,
    `Words: ${JSON.stringify(node.text ?? "")}${node.text_cut === true ? whole : ""}`,
  ];
  const changed = node.state_before == null ? undefined : changedLine(node, whole);
  if (changed !== undefined) lines.push(changed);
  lines.push(...answerLines(issue, node, address));
  return lines;
}

export function nodeChangeHead(node: ChangedNodeFields): string {
  if (node.kind === "supersession") {
    return `${node.act ?? "changed"} supersession of ${markedBranch(node)}`;
  }
  return `${node.act ?? "changed"} ${node.kind ?? "node"} ${node.address ?? "?"}`;
}
