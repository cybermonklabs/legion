import { ROLE_TOPIC_PREFIX } from "./subject";

/** A Legion issue key: a Dispatch key (`^[A-Z][A-Z0-9]*-[0-9]+$`, e.g. `LEGION-7`). Owner/repo
 * comes from `DaemonConfig`, never from this key — GitHub issues are never part of Legion's
 * lifecycle (see the T20 design). Not a template-literal union so it stays ergonomic as a plain
 * string through roles/state; every value at runtime matches `DISPATCH_KEY_PATTERN` (below). */
export type IssueKey = string;

export const LEGION_ROLES = [
  "architect",
  "planner",
  "implementer",
  "tester",
  "reviewer",
  "merger",
] as const;

export type LegionRole = (typeof LEGION_ROLES)[number];

/** A phase worker's claim role. This is a string; `isStepRole` checks the grammar at runtime. */
export type LegionStepRole = string;

/** The design-gate steps a Legion deployment gates, each naming one document of a root issue a
 * person must approve before the tree's work runs: `criteria` its Verification document, `spec`
 * its primary document. The daemon's own API (`legion-api.ts`) and pi-legion's `register_gate`
 * take this list. The `decisions` step is gone: decisions are nodes of the spec. */
export const DESIGN_GATE_STEPS = ["criteria", "spec"] as const;

/** The steps a Dispatch project row's `gated_steps` may hold as this build reads it: the
 * design-gate steps and `decisions`, which a Dispatch server of the release before still
 * answers. This build writes `decisions` nowhere.
 */
// kept for one release: contract-read-side
export const GATED_STEPS = ["decisions", ...DESIGN_GATE_STEPS] as const;

/** The scale of a plan's rating, `planRating`: the whole numbers from 1 (the plan cost the work)
 * to 5 (the plan fit the work). This is its one definition. The plugin's `plan_rating`, the
 * `dispatch_plans` description and `dispatch plans`' printer read these, and `scripts/gen-go.ts`
 * generates them into Go for Dispatch's record of the retro (`envoy/internal/contracts`) and for the
 * daemon's completion route (`github.com/sjawhar/envoy/steprecord`). They are written in this
 * module, which the dispatch command's bundle and the dashboard already load, so both read them
 * without the daemon's API module; `legion-api.ts` re-exports them. */
export const LEGION_PLAN_RATING_LEAST = 1;
export const LEGION_PLAN_RATING_MOST = 5;

/** The most characters the reason of a plan's rating holds, counted as Unicode code points as the
 * daemon and Dispatch count them, generated into Go with the scale: Dispatch's record of the retro
 * takes one to 2,000. */
export const LEGION_PLAN_REASON_MAX = 2000;

/** The most requests one report of model requests carries: `scripts/gen-go.ts` emits it into the
 * daemon as `claim.MaxModelRequests`, which its refusal of a longer report reads. It is written in
 * this module, which the generator already loads, so the generator reads it without the daemon's
 * API module; `legion-api.ts` re-exports it. */
export const LEGION_MAX_MODEL_REQUESTS = 200;

export interface ParsedRoleToken {
  project: string;
  issue: IssueKey;
  role: LegionStepRole;
}

const ENVOY_ROLE_TOKEN = /^[a-z0-9][a-z0-9_-]*$/;
const PROJECT_TOKEN = /^[a-z0-9]+$/;
/** A Dispatch issue key: uppercase project, then a numeric suffix — `IssueKey`'s sole shape. */
export const DISPATCH_KEY_PATTERN = /^([A-Z][A-Z0-9]*)-([0-9]+)$/;
/** The issue part of a claim token, `<issue project>-<number>`, and the agent's name after it, the
 * role of the agent's first step. The issue project starts with a letter (`DISPATCH_KEY_PATTERN`
 * lowercased, as the Go daemon's `agentToken` reads it), and neither part of the issue holds a `-`, so
 * the name is everything after the second one and may hold a `-` of its own (`code-checker`); `Cut`
 * reads it by the same fields. `parseRoleToken` and `tokenAgent` share it. */
const DISPATCH_ROLE_PART = /^([a-z][a-z0-9]*)-([0-9]+)-(.+)$/;
/** The role grammar of Dispatch's step record, which each of Legion's six matches; the Go daemon's
 * `claim.IsRole` reads the same. */
const STEP_ROLE = /^[a-z][a-z0-9-]{0,31}$/;

export function isLegionRole(role: string): role is LegionRole {
  return LEGION_ROLES.some((candidate) => candidate === role);
}

/** The names of the step grammar an issue pod uses for itself, which no role a deployment defines
 * may take: the launcher's own log prefix, the test database program's and the Go runtime's crash
 * lines of the launcher (`launcher`, `legion-testpg`, `panic`, `runtime`), and the pod's own
 * entries of its roles directory (`testpg`, `workload-identity`, `session-writer`). The Go daemon's
 * `claim.PodNames` is its twin, which its loader refuses as a role's name. */
const POD_NAMES: readonly string[] = [
  "launcher",
  "legion-testpg",
  "panic",
  "runtime",
  "testpg",
  "workload-identity",
  "session-writer",
];

/** Whether a claim of an issue can be on `role`: each of Legion's six, and each role a deployment
 * defines, a name of `^[a-z][a-z0-9-]{0,31}$` that is none of `POD_NAMES`. The controller is none:
 * its claim holds no issue. The one definition of a role of the step grammar. It takes `sub-owner`,
 * the name the Go daemon reserves for a task's sub-owner, whose `claim.IsRole` refuses that name
 * besides the controller's and `POD_NAMES`, so the daemon builds no token of it. */
export function isStepRole(role: string): boolean {
  return role !== "controller" && !POD_NAMES.includes(role) && STEP_ROLE.test(role);
}

export function isLegionProjectToken(project: string): boolean {
  return PROJECT_TOKEN.test(project);
}

/** The one rule that turns the operator-written `project` (`legion.yaml`'s value, `LEGION_ID`,
 * `cybermonklabs/legion`) into the Legion project token every role token, secret file, and
 * `LEGION_PROJECT` carries (`cybermonklabslegion`): lowercased, every non-alphanumeric dropped — the Go
 * daemon's `claim.ProjectToken` too. The TypeScript daemon, `legion controller start`'s
 * operator-side loader and the Go controller's plugin all apply it, so an operator's copied value
 * lands on the daemon's own controller token; a value that sanitizes to nothing is refused naming
 * `field`. */
export function legionProjectToken(value: string, field: string): string {
  const project = value.toLowerCase().replace(/[^a-z0-9]/g, "");
  if (!project) throw new Error(`${field} must include at least one alphanumeric character`);
  return project;
}

export function assertLegionProjectToken(project: string): void {
  if (!isLegionProjectToken(project)) {
    throw new Error(`Invalid Legion project token: ${project}`);
  }
}

/** The claim token of the agent named for `role` on `issue`, byte for byte the Go daemon's
 * `claim.NewToken`: the role's own claim, which a step of no key runs in. A keyed agent's token
 * ends in its own name, the role of its first step, whatever role its step is on now. A role
 * outside the step grammar (`isStepRole`), the controller's among them, is refused as Go refuses
 * it. */
export function roleToken(project: string, issue: IssueKey, role: LegionStepRole): string {
  assertLegionProjectToken(project);

  const dispatchMatch = DISPATCH_KEY_PATTERN.exec(issue);
  if (!dispatchMatch) throw new Error(`Invalid IssueKey: ${issue}`);
  if (!isStepRole(role)) throw new Error(`Invalid Legion role: ${role}`);
  const [, dispatchProject, number] = dispatchMatch;
  return `legion-${project}-${dispatchProject?.toLowerCase()}-${number}-${role}`;
}

export function sanitizeToken(part: string): string {
  const token = part
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");

  return token || "x";
}

export function controllerToken(project: string): string {
  assertLegionProjectToken(project);
  return `legion-${project}-controller`;
}

export function roleTopic(token: string): string {
  return `${ROLE_TOPIC_PREFIX}${token}`;
}

/** A claim token of an issue ends `<issue project>-<number>-<agent>`; its project component is
 * already `[A-Z][A-Z0-9]*`, so lowercasing it needs no further escaping. The agent's name, which
 * the answer's `role` holds, is read by its fields (`DISPATCH_ROLE_PART`), and a name outside the
 * step grammar parses as no claim's. */
export function parseRoleToken(
  project: string,
  token: string
): ParsedRoleToken | { controller: true } | undefined {
  if (!isLegionProjectToken(project)) return undefined;

  const prefix = `legion-${project}-`;
  if (!ENVOY_ROLE_TOKEN.test(token) || !token.startsWith(prefix)) return undefined;

  const rest = token.slice(prefix.length);
  if (rest === "controller") return { controller: true };

  const dispatchMatch = DISPATCH_ROLE_PART.exec(rest);
  if (!dispatchMatch) return undefined;
  const [, dispatchProject, numberPart, role] = dispatchMatch;
  if (!dispatchProject || !numberPart || !role || !isStepRole(role)) return undefined;
  return {
    project,
    issue: `${dispatchProject.toUpperCase()}-${numberPart}`,
    role,
  };
}

/** The name the Go daemon reserves for a task's sub-owner, which `claim.IsRole` refuses, so a token
 * ends in it only by a fault; `tokenAgent` refuses it to match `claim.Token.Cut`. */
const SUB_OWNER = "sub-owner";

/** The agent a claim token names — everything after `legion-<project>-<issue project>-<number>-` — as
 * the Go daemon's `claim.Token.Cut` reads it, needing no project: `undefined` for a token of any other
 * shape (the controller's among them) and for one ending in a name no agent may take, which `Cut`
 * refuses through `claim.IsRole` — the sub-owner's and `POD_NAMES` included. It shares
 * `parseRoleToken`'s issue grammar (`DISPATCH_ROLE_PART`). The agent is the role of its first step,
 * which a keyed or numbered agent (`implementer-2`) ends in whatever role its step runs now, so a
 * reader compares it with the step's role to tell them apart. */
export function tokenAgent(token: string): string | undefined {
  const rest = /^legion-[a-z0-9]+-(.+)$/.exec(token)?.[1];
  const agent = rest === undefined ? undefined : DISPATCH_ROLE_PART.exec(rest)?.[3];
  return agent !== undefined && agent !== SUB_OWNER && isStepRole(agent) ? agent : undefined;
}
