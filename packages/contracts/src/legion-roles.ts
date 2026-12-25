import { ROLE_TOPIC_PREFIX } from "./subject";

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

export type LegionStepRole = string;

export const DESIGN_GATE_STEPS = ["criteria", "spec"] as const;

// kept for one release: contract-read-side
export const GATED_STEPS = ["decisions", ...DESIGN_GATE_STEPS] as const;

export const LEGION_PLAN_RATING_LEAST = 1;
export const LEGION_PLAN_RATING_MOST = 5;

export const LEGION_PLAN_REASON_MAX = 2000;

export interface ParsedRoleToken {
  project: string;
  issue: IssueKey;
  role: LegionStepRole;
}

const ENVOY_ROLE_TOKEN = /^[a-z0-9][a-z0-9_-]*$/;
const PROJECT_TOKEN = /^[a-z0-9]+$/;
export const DISPATCH_KEY_PATTERN = /^([A-Z][A-Z0-9]*)-([0-9]+)$/;
const DISPATCH_ROLE_PART = /^([a-z][a-z0-9]*)-([0-9]+)-(.+)$/;
export const STEP_ROLE_PATTERN = /^[a-z][a-z0-9-]{0,31}$/;

export function isLegionRole(role: string): role is LegionRole {
  return LEGION_ROLES.some((candidate) => candidate === role);
}

const POD_NAMES: readonly string[] = [
  "launcher",
  "legion-testpg",
  "panic",
  "runtime",
  "testpg",
  "workload-identity",
  "session-writer",
];

export function isStepRole(role: string): boolean {
  return role !== "controller" && !POD_NAMES.includes(role) && STEP_ROLE_PATTERN.test(role);
}

export function isLegionProjectToken(project: string): boolean {
  return PROJECT_TOKEN.test(project);
}

export function isEnvoyRoleToken(token: string): boolean {
  return ENVOY_ROLE_TOKEN.test(token);
}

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

const SUB_OWNER = "sub-owner";

export function tokenAgent(token: string): string | undefined {
  const rest = /^legion-[a-z0-9]+-(.+)$/.exec(token)?.[1];
  const agent = rest === undefined ? undefined : DISPATCH_ROLE_PART.exec(rest)?.[3];
  return agent !== undefined && agent !== SUB_OWNER && isStepRole(agent) ? agent : undefined;
}
