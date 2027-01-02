import type { CanonicalScope, RoleScopeKind } from "@legion/contracts/envoy-native";

const MAX_BYTES = 64 * 1_024;
const HOLD_UNNAMED: readonly RoleScopeKind[] = ["all", "person", "public"];

export type ProjectRecord = string;

export interface ProjectLoss {
  readonly project?: string;
  readonly since: number;
  readonly until?: number;
  /** @internal The host has the line about this loss. */
  readonly told?: true;
  readonly [field: string]: unknown;
}

/** @internal A word of the service that a project is taken away, as long as no sign-in from after its save has settled it. */
export interface OpenWord {
  readonly id: string;
  readonly project: string;
  readonly since: number;
}

interface ClosedWord {
  readonly id: string;
  readonly closedAt: number;
}

export interface ProjectLosses {
  readonly losses: readonly ProjectLoss[];
  /** @internal The projects of the last rights, where those name them. */
  readonly projects?: readonly string[];
  readonly words?: readonly (OpenWord | ClosedWord)[];
  readonly [field: string]: unknown;
}

type Fields = Partial<
  Record<
    "since" | "project" | "until" | "losses" | "projects" | "words" | "id" | "closedAt",
    unknown
  >
>;

function isObject(value: unknown): value is Fields {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isLoss(value: unknown): value is ProjectLoss {
  return (
    isObject(value) &&
    typeof value.since === "number" &&
    (value.project === undefined || typeof value.project === "string") &&
    (value.until === undefined || typeof value.until === "number")
  );
}

const isText = (value: unknown): value is string => typeof value === "string";

function isWord(value: unknown): value is OpenWord | ClosedWord {
  return (
    isObject(value) &&
    isText(value.id) &&
    (typeof value.closedAt === "number" ||
      (isText(value.project) && typeof value.since === "number"))
  );
}

const isListOf = <T>(value: unknown, is: (one: unknown) => one is T): value is readonly T[] =>
  Array.isArray(value) && value.every(is);

function fits(text: string): boolean {
  return new TextEncoder().encode(text).length <= MAX_BYTES;
}

export function decodeProjectRecord(text: ProjectRecord): ProjectLosses | "lost" {
  if (!fits(text)) return "lost";
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return "lost";
  }
  if (!isObject(value)) return "lost";
  const { losses, projects = [], words = [] } = value;
  return isListOf(losses, isLoss) && isListOf(projects, isText) && isListOf(words, isWord)
    ? { ...(value as Omit<ProjectLosses, "losses">), losses }
    : "lost";
}

export const openWords = ({ words = [] }: ProjectLosses): readonly OpenWord[] =>
  words.filter((word): word is OpenWord => !("closedAt" in word));

/** @internal A record that `fitted` has bounded. */
export const encodeProjectRecord = (record: ProjectLosses): ProjectRecord => JSON.stringify(record);

export function fitted(record: ProjectLosses): ProjectLosses {
  const open = record.losses.filter(({ until }) => until === undefined);
  const words = openWords(record);
  const nameless = (of: readonly { readonly since: number }[]): readonly ProjectLoss[] =>
    of.length === 0 ? [] : [{ since: Math.min(...of.map(({ since }) => since)) }];
  const unnamed = { losses: nameless(open), ...(words.length === 0 ? {} : { words }) };
  return (
    [record, { ...record, losses: open }, { ...record, ...unnamed }, unnamed].find((one) =>
      fits(JSON.stringify(one))
    ) ?? { losses: nameless([...open, ...words]) }
  );
}

export const namesProjects = ({ scope }: CanonicalScope): boolean => !HOLD_UNNAMED.includes(scope);

export const holds = (rights: CanonicalScope, project: string): boolean =>
  !namesProjects(rights) || rights.projects.includes(project);

export const isOpenLossOf =
  (project: string) =>
  (loss: ProjectLoss): boolean =>
    loss.project === project && loss.until === undefined;

const savedProjects = (saved: ProjectRecord | undefined) => {
  const record = saved === undefined ? "lost" : decodeProjectRecord(saved);
  return record === "lost" ? undefined : record;
};

/** @internal Whether the session of this record had the project by its name, also where it has lost it. */
export function hadByName(saved: ProjectRecord | undefined, project: string): boolean {
  const record = savedProjects(saved);
  if (record === undefined) return false;
  return record.projects?.includes(project) === true || record.losses.some(isOpenLossOf(project));
}

/** @internal Whether a session has lost this project since its record was saved, or since an earlier session had it by name. */
export function hasLost(
  saved: ProjectRecord | undefined,
  rights: CanonicalScope | undefined,
  project: string,
  wasNamed: boolean
): boolean {
  if (rights !== undefined && namesProjects(rights))
    return !holds(rights, project) && (wasNamed || hadByName(saved, project));
  const record = savedProjects(saved);
  if (record === undefined) return false;
  const isOpen = record.losses.some(isOpenLossOf(project));
  return isOpen || (wasNamed && record.projects?.includes(project) === false);
}
