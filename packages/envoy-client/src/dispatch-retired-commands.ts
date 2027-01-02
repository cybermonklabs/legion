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

interface RetiredCommandCall {
  readonly tool: string;
  readonly args: Readonly<Record<string, unknown>>;
  readonly does: string;
}

interface RetiredForCommand extends RetiredCommandCall {
  readonly name: string;
  readonly path?: undefined;
  readonly method?: undefined;
  readonly rule: string;
}

export type RetiredCommand = RetiredRead | RetiredWrite | RetiredForCommand;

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
  {
    name: "spec-source",
    rule: "No project has a spec source.",
    tool: "dispatch_architecture_source",
    args: { action: "list", project: "DSP" },
    does: "this command lists the repositories whose architecture files Dispatch reads",
  },
];

export function retiredCommand(name: string): RetiredCommand | undefined {
  return RETIRED_COMMANDS.find((command) => command.name === name);
}

export function retiredCommandCall(
  command: RetiredCommand,
  session: string | undefined
): RetiredCommandCall {
  if (command.path === undefined) return command;
  const { path, method } = command;
  const api = { tool: "dispatch_api", does: "this call does the job" };
  if (method === undefined) return { ...api, args: { path } };
  const actor = session === undefined ? {} : { actor: { kind: "session", id: session } };
  return {
    ...api,
    args: { path, method, body: JSON.stringify({ ...command.body, ...actor }) },
  };
}
