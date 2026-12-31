import { commandLine } from "./dispatch-command";

type NodeWriter = { readonly kind: string; readonly id: string; readonly act?: unknown };

interface NodeVersion {
  readonly text?: string | undefined;
  readonly text_cut?: boolean | undefined;
  readonly under?: string | undefined;
  readonly fields?: Readonly<Record<string, string>> | undefined;
  readonly fields_cut?: boolean | undefined;
  readonly serves?: readonly string[] | undefined;
}

export interface ChangedNodeFields {
  readonly address?: string | undefined;
  readonly kind?: string | undefined;
  readonly text?: string | undefined;
  readonly text_cut?: boolean | undefined;
  readonly under?: string | undefined;
  readonly state_before?: string | null | undefined;
  readonly state_after?: string | undefined;
  readonly act?: string | undefined;
  readonly author?: NodeWriter | undefined;
  readonly fields?: Readonly<Record<string, string>> | undefined;
  readonly fields_cut?: boolean | undefined;
  readonly serves?: readonly string[] | undefined;
  readonly accepted?: NodeVersion | undefined;
  readonly change_author?: NodeWriter | undefined;
}

function actingSession(author: NodeWriter | undefined): string | undefined {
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

function wroteIt(author: NodeWriter | undefined, sessionID: string): boolean {
  return sessionID !== "" && actingSession(author) === sessionID;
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

function changedParts(version: NodeVersion): string[] {
  const parts = Object.entries(version.fields ?? {}).map(
    ([name, value]) => `${name} ${JSON.stringify(value)}`
  );
  if (version.serves !== undefined) parts.push(`serves ${JSON.stringify(version.serves)}`);
  return parts;
}

function changedLine(node: ChangedNodeFields, whole: string): string | undefined {
  const parts = changedParts(node);
  if (parts.length === 0) return undefined;
  return `Changed: ${parts.join("; ")}${node.fields_cut === true ? whole : ""}`;
}

function proposeAgain(issue: string, node: ChangedNodeFields): string {
  const under = "--under <the reason's address>";
  if (node.kind !== "check") return `dispatch requirement --issue ${issue} ${under} --text ...`;
  const serves =
    node.serves === undefined || node.serves.length === 0
      ? "--serves <the requirement's address>"
      : node.serves.map((served) => `--serves ${served}`).join(" ");
  return `dispatch check --issue ${issue} ${serves} ${under} --text ... --negative-control ...`;
}

function reasonLine(issue: string): string {
  return `The reason, if one was given, stands under the node: ${commandLine("dispatch_read", { issue, view: "conversation" })}`;
}

function answerLines(issue: string, node: ChangedNodeFields, address: string): string[] {
  const comment = commandLine("dispatch_comment", { issue, under: address, body: "..." });
  switch (node.act) {
    case "rejected":
      return [
        reasonLine(issue),
        `To propose it again, write under the reason: ${proposeAgain(issue, node)}`,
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

function changeHeadLine(
  actor: string,
  node: ChangedNodeFields,
  accepted: NodeVersion,
  sessionID: string
): string {
  const waits = ": it waits for a person, and the accepted version stays in force";
  const own = `${node.kind ?? "node"} ${node.address ?? "?"}`;
  const under = node.act === "accepted" ? node.under : accepted.under;
  const at = under === undefined || under === "" ? own : `${own} under ${under}`;
  const whose = wroteIt(node.author, sessionID) ? "your" : "the";
  const change = wroteIt(node.change_author, sessionID)
    ? `your change to the ${at}`
    : `the change to ${whose} ${at}`;
  if (node.state_after !== "proposed") {
    return `${actor} ${ACT_VERBS[node.act ?? ""] ?? "decided"} ${change}.`;
  }
  if (node.act === "restored") return `${actor} brought back ${change}${waits}.`;
  if (node.state_before === "settled") return `${actor} changed ${whose} ${at}${waits}.`;
  return `${actor} ${ACT_VERBS[node.act ?? ""] ?? "changed"} ${change}${waits}.`;
}

function versionLine(
  label: string,
  version: NodeVersion,
  other: NodeVersion,
  whole: string
): string[] {
  const cut = version.text_cut === true || version.fields_cut === true;
  const parts = [
    ...(version.text === other.text ? [] : [`words ${JSON.stringify(version.text ?? "")}`]),
    ...(version.under === other.under ? [] : [`under ${version.under ?? "?"}`]),
    ...changedParts(version),
  ];
  return parts.length === 0 ? [] : [`${label}: ${parts.join("; ")}${cut ? whole : ""}`];
}

const CHANGE_LABELS: Readonly<Record<string, readonly [string, string]>> = {
  accepted: ["In force now", "Replaced"],
  rejected: ["Rejected", "Still in force"],
  withdrawn: ["Taken back", "Still in force"],
};

function changeLines(
  issue: string,
  actor: string,
  node: ChangedNodeFields,
  accepted: NodeVersion,
  sessionID: string,
  whole: string
): readonly string[] {
  const address = node.address ?? "?";
  const [changed, held] = CHANGE_LABELS[node.act ?? ""] ?? ["Waiting", "Still in force"];
  const answers =
    node.act === "rejected"
      ? [
          reasonLine(issue),
          `To propose it again, change the node: dispatch ${node.kind === "check" ? "check" : "requirement"} --issue ${issue} --node ${address} --revision <its revision> --text ...`,
        ]
      : node.state_after === "proposed"
        ? [`To answer: ${commandLine("dispatch_comment", { issue, under: address, body: "..." })}`]
        : [];
  return [
    `On ${issue}, ${changeHeadLine(actor, node, accepted, sessionID)}`,
    ...(node.text === accepted.text
      ? [`Words: ${JSON.stringify(node.text ?? "")}${node.text_cut === true ? whole : ""}`]
      : []),
    ...versionLine(changed, node, accepted, whole),
    ...versionLine(held, accepted, node, whole),
    ...answers,
  ];
}

export function nodeChangeLines(
  issue: string,
  actor: string,
  node: ChangedNodeFields,
  sessionID: string
): readonly string[] {
  const address = node.address ?? "?";
  const whose = wroteIt(node.author, sessionID) ? "your" : "the";
  if (node.kind === "supersession") return markLines(issue, actor, node, whose);
  const whole = ` (cut; the whole stands in ${commandLine("dispatch_read", { issue, view: "conversation" })})`;
  if (node.accepted !== undefined) {
    return changeLines(issue, actor, node, node.accepted, sessionID, whole);
  }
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
  const change = node.accepted === undefined ? "" : "change of ";
  return `${node.act ?? "changed"} ${change}${node.kind ?? "node"} ${node.address ?? "?"}`;
}
