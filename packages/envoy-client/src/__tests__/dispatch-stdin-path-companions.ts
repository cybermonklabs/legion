export type ValueShape =
  | "text"
  | "list"
  | "option"
  | "mention-person"
  | "mention-role"
  | "number"
  | "number-list"
  | "json"
  | "text-file"
  | "json-file";

export type CompanionFlag =
  | { readonly arity: "value"; readonly field: string; readonly shape: ValueShape }
  | { readonly arity: "switch"; readonly field: string; readonly value: unknown }
  | { readonly arity: "help" | "dry-run" };

type ValueRows = readonly (readonly [flag: string, field: string, tools: string])[];

const listFields: ValueRows = [
  ["advance", "advances", "issue issue_update"],
  ["blocked-by", "blocked_by", "issue issue_blocker_add issue_blocker_remove"],
  ["exclude-issue", "exclude_issues", "related"],
  ["external-link", "external_links", "issue_update"],
  ["image", "images", "ask comment message"],
  ["informed-by", "informed_by", "requirement"],
  ["kind", "kind", "search"],
  ["label", "labels", "issue issue_update"],
  ["labels-add", "labels_add", "issue_update"],
  ["mention", "mentions", "comment"],
  ["option", "options", "answer"],
  ["project", "project", "priorities"],
  ["screenshot", "screenshots", "result"],
  ["serves", "serves", "check"],
];

const numberFields = [
  ["advances_revision", "issue_update"],
  ["delete_count", "edit_ask doc_edit artifact"],
  ["events", "read"],
  ["excluded", "result"],
  ["expected_sequence", "issue_update"],
  ["failed", "result"],
  ["limit", "search issues"],
  ["occurrence", "comment suggest"],
  ["offset", "read search issues"],
  ["priority", "issue issue_update"],
  ["skipped", "result"],
  ["spec_version", "parent_approve"],
  ["verification_version", "parent_approve"],
  ["version", "doc_read spec_form plan_approve review handoff_read"],
] as const;

const jsonFields = [
  ["anchor", "ask"],
  ["body", "delivery_rank"],
  ["carries", "parent_approve"],
  ["components", "issue issue_update"],
  ["divides", "parent_approve"],
  ["ops", "doc_edit"],
  ["precondition", "doc_edit artifact"],
] as const;

const booleans = [
  ["all", "issues"],
  ["all_events", "read"],
  ["blocks", "doc_read"],
  ["brief", "results"],
  ["check_removes", "requirement"],
  ["delete", "requirement check"],
  ["ended", "issue_update"],
  ["force", "issue artifact"],
  ["history", "read"],
  ["include_children", "issue_update"],
  ["include_verification", "request_approval"],
  ["json", "deploy deploys merge_bot_shadow merge_bot_staging results next_issue issues"],
  ["keywords_only", "related"],
  ["multiple", "ask edit_ask"],
  ["ran", "result"],
  ["reads", "results"],
  ["release", "claim"],
  ["removes", "check"],
  ["terms", "spec_form"],
  ["unlink_children", "issue_update"],
] as const;

const clears = [
  ["advances", [], "issue issue_update"],
  ["assignee", null, "issue_update"],
  ["blocked_by", [], "issue"],
  ["due_date", null, "issue issue_update"],
  ["exclude_issues", [], "related"],
  ["external_links", [], "issue_update"],
  ["informed_by", [], "requirement"],
  ["labels", [], "issue issue_update"],
  ["labels_add", [], "issue_update"],
  ["mentions", [], "comment"],
  ["options", [], "ask edit_ask answer"],
  ["parent", null, "issue_update"],
  ["priority", null, "issue_update"],
  ["project", [], "priorities"],
  ["screenshots", [], "result"],
] as const;

const contracts = new Map<string, Map<string, CompanionFlag>>();
function register(tools: string, flag: string, contract: CompanionFlag) {
  for (const command of tools.split(" ")) {
    const tool = `dispatch_${command}`;
    let flags = contracts.get(tool);
    if (!flags) {
      flags = new Map();
      contracts.set(tool, flags);
    }
    if (flags.has(flag)) throw new Error(`Duplicate expected flag ${tool} --${flag}`);
    flags.set(flag, contract);
  }
}

for (const [flag, field, tools] of listFields)
  register(tools, flag, { arity: "value", field, shape: "list" });
for (const [field, tools] of numberFields)
  register(tools, field.replaceAll("_", "-"), { arity: "value", field, shape: "number" });
for (const [field, tools] of jsonFields) {
  register(tools, `${field}-json`, { arity: "value", field, shape: "json" });
  register(tools, `${field}-json-file`, { arity: "value", field, shape: "json-file" });
}
for (const [field, tools] of booleans) {
  const flag = field.replaceAll("_", "-");
  register(tools, flag, { arity: "switch", field, value: true });
  register(tools, `no-${flag}`, { arity: "switch", field, value: false });
}
for (const [field, value, tools] of clears)
  register(tools, `clear-${field.replaceAll("_", "-")}`, { arity: "switch", field, value });
register("artifact", "path", { arity: "value", field: "path", shape: "text" });
register("artifact", "path-file", { arity: "value", field: "path", shape: "text-file" });
register("ask edit_ask", "option", { arity: "value", field: "options", shape: "option" });
register("ask edit_ask", "options-json", { arity: "value", field: "options", shape: "json" });
register("comment", "mention-person", {
  arity: "value",
  field: "mentions",
  shape: "mention-person",
});
register("comment", "mention-role", { arity: "value", field: "mentions", shape: "mention-role" });
register("config", "project", { arity: "value", field: "project", shape: "text" });
register("issues", "priority", { arity: "value", field: "priority", shape: "number-list" });

export function companionFlag(tool: string, flag: string): CompanionFlag | undefined {
  if (flag === "--help") return { arity: "help" };
  if (flag === "--dry-run") return { arity: "dry-run" };
  return contracts.get(tool)?.get(flag.slice(2));
}

const issueKeyCommands = new Set(
  (
    "issue_update issue_blocker_add issue_blocker_remove claim ask followers comment suggest message " +
    "doc_edit doc_read spec_form request_approval plan_approve parent_approve review result results " +
    "artifact artifact_delete artifact_restore artifact_rename read handoff_write handoff_read steps requirement check"
  )
    .split(" ")
    .map((command) => `dispatch_${command}`)
);
const references = new Set([
  "dispatch://DSP-1",
  "http://example.test/issues/DSP-1",
  "https://example.test/issues/DSP-1",
]);

export function bareField(tool: string, operand: string): "issue" | "ref" | undefined {
  if ((operand === "DSP-1" || operand === "DSP-2") && issueKeyCommands.has(tool)) return "issue";
  if ((tool === "dispatch_read" || tool === "dispatch_doc_read") && references.has(operand))
    return "ref";
}

export function badIdentifier(tool: string, field: string, operand: string): boolean {
  const blank = operand === "" || operand === " ";
  switch (field) {
    case "artifact":
    case "comment":
    case "issue":
    case "project":
    case "retract":
    case "session":
      return blank || operand === "./";
    case "at":
    case "check":
    case "commit":
      return blank;
    case "parent":
      return blank && (tool === "dispatch_issue" || tool === "dispatch_issues");
    default:
      return false;
  }
}

export const numberOperands: Readonly<Record<string, number | undefined>> = { "1": 1, "3": 3 };
export const jsonOperands: Readonly<Record<string, unknown>> = {
  "{}": {},
  "[]": [],
  '{"quote":"x"}': { quote: "x" },
  '"/dev/stdin"': "/dev/stdin",
  '"/dev/fd/0"': "/dev/fd/0",
  '"/proc/self/fd/0"': "/proc/self/fd/0",
};
export const mentionOperands: Readonly<Record<string, string | undefined>> = {
  "person:x": "person:x",
  "role:x": "role:x",
};
export const optionOperands: Readonly<
  Record<string, { readonly label: string; readonly description?: string } | undefined>
> = {
  "person:x": { label: "person:x" },
  "./": { label: "./" },
  "A: B": { label: "A", description: "B" },
};
