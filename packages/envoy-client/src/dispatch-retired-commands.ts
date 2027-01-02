import type { DispatchApiMethod } from "@legion/contracts";

interface RetiredRead {
  readonly name: string;
  readonly path: string;
  readonly method?: undefined;
  readonly rule?: undefined;
}

interface RetiredWrite {
  readonly name: string;
  readonly path: string;
  readonly method: DispatchApiMethod;
  readonly body: Readonly<Record<string, unknown>>;
  readonly comment?: string;
  readonly rule?: string;
}

interface ReplacedCommand {
  readonly name: string;
  readonly method?: undefined;
  readonly instead: string;
}

export type RetiredCall = RetiredRead | RetiredWrite;

export type RetiredCommand = RetiredCall | ReplacedCommand;

const ISSUE = "/api/v2/issues/DSP-1";
const SPEC = "dispatch://DSP-1/spec";
const LENS = "dispatch://lens/01234567-0000-4000-8000-000000000001";

function nodePath(address: string): string {
  return `${ISSUE}/nodes/${encodeURIComponent(address)}`;
}

const COST = "A second region doubles the cost of the write path.";
const LOCK = "The migration locks the table for minutes.";

const MOVE_RULE =
  "Only a person or the node's author can move a node into or out of proposed or settled.";

const GONE_RULE =
  "Only a person can move a lens, finding, risk or constraint to gone; its author can mark it overtaken instead.";

const RETIRED_COMMANDS: readonly RetiredCommand[] = [
  {
    name: "message",
    instead:
      "dispatch comment --issue <KEY> --note --body <text> for everyone on the issue, or dispatch comment --issue <KEY> --mention-person <login> to reach a person, or dispatch comment --reply-to <id> to answer",
  },
  {
    name: "send-to-agent",
    instead:
      "dispatch comment --session <id>, which needs the person scope; without it, use envoy_send or comment on the issue",
  },
  { name: "edit-message", instead: "dispatch edit-comment --comment <id>" },
  { name: "delete-message", instead: "dispatch delete-comment --comment <id>" },
  {
    name: "lens",
    method: "POST",
    path: `${ISSUE}/lenses`,
    body: { on: SPEC, kind: "trade-off", findings: [COST] },
    comment: `Trade-off of ${SPEC}: ${COST}`,
  },
  { name: "lenses", path: `/api/v2/lenses?on=${encodeURIComponent(SPEC)}` },
  {
    name: "finding",
    method: "POST",
    path: `${nodePath(LENS)}/findings`,
    body: { text: COST },
    comment: COST,
  },
  {
    name: "risk",
    method: "POST",
    path: `${ISSUE}/risks`,
    body: {
      lens: LENS,
      heading: LOCK,
      early_warning: "Writes queue behind the lock.",
      prevention: "Build the index concurrently.",
    },
    comment: `Risk: ${LOCK} Early warning: writes queue behind the lock. Prevention: build the index concurrently.`,
  },
  {
    name: "constraint",
    method: "POST",
    path: `${ISSUE}/constraints`,
    body: { standard: "RFC 9110", reference: "section 9.2.2, idempotent methods" },
    comment: "Constraint: RFC 9110, section 9.2.2, idempotent methods.",
  },
  { name: "constraints", path: `${ISSUE}/constraints` },
  {
    name: "pointer",
    method: "POST",
    path: `${nodePath(LENS)}/pointers`,
    body: { kind: "has_kind", action: "retarget", from: "trade-off", to: "botec" },
  },
  {
    name: "state",
    method: "PUT",
    path: `${nodePath(`${SPEC}#b-r-cache`)}/state`,
    body: { state: "proposed" },
    rule: `${MOVE_RULE} ${GONE_RULE}`,
  },
  {
    name: "settle",
    method: "PUT",
    path: `${nodePath(`${SPEC}#b-r-cache`)}/state`,
    body: { state: "settled" },
    rule: MOVE_RULE,
  },
  { name: "proposed", path: `${ISSUE}/nodes?state=proposed` },
  {
    name: "premortem-convert",
    method: "POST",
    path: "/api/v1/issues/DSP-1/artifacts/premortem-md/premortem-convert",
    body: {
      prevented_by: [
        {
          risk: 1,
          checks: ["dispatch://DSP-1/artifact/verification-md#b-k1"],
          reason: "k1 fails a slice that ships nothing a user sees.",
        },
      ],
      dry_run: false,
    },
  },
];

export function retiredCommand(name: string): RetiredCommand | undefined {
  return RETIRED_COMMANDS.find((command) => command.name === name);
}

export function retiredCommandCall(
  command: RetiredCall,
  session: string | undefined
): Record<string, unknown> {
  const { path, method } = command;
  if (method === undefined) return { path };
  const actor = session === undefined ? {} : { actor: { kind: "session", id: session } };
  return { path, method, body: JSON.stringify({ ...command.body, ...actor }) };
}
