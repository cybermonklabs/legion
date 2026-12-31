import type {
  CanonicalScope,
  SessionListBase,
  SessionListLacks,
} from "@legion/contracts/envoy-native";
import type { StoredList } from "./types";

const NAMES = 16;

function opens({ scope, projects }: CanonicalScope, project: string): boolean {
  return scope === "all" || projects.includes(project);
}

function missing(rights: CanonicalScope, held: CanonicalScope): SessionListLacks {
  return {
    projects: rights.projects.filter((project) => !opens(held, project)),
    others: rights.scope === "all" && held.scope !== "all",
  };
}

export function cameBack(
  before: StoredList | undefined,
  rights: CanonicalScope
): Pick<StoredList, "came_back"> {
  if (before === undefined) return {};
  const kept = before.came_back ?? { after: 0n, projects: [], others: false };
  const gained = missing(rights, before.scope);
  const names = [
    ...new Set([...kept.projects.filter((name) => opens(rights, name)), ...gained.projects]),
  ];
  const others = kept.others || gained.others || names.length > NAMES;
  if (names.length === 0 && !others) return {};
  return {
    came_back: {
      after: gained.projects.length > 0 || gained.others ? before.list.list_seq : kept.after,
      projects: names.slice(0, NAMES),
      others,
    },
  };
}

export function lacksOf(
  { scope, came_back }: StoredList,
  rights: CanonicalScope,
  base: SessionListBase | null
): { readonly lacks?: SessionListLacks } {
  const now = missing(rights, scope);
  const isBetween = came_back !== undefined && (base === null || base.list_seq < came_back.after);
  const earlier = isBetween ? came_back.projects.filter((name) => opens(rights, name)) : [];
  const projects = [...new Set([...now.projects, ...earlier])];
  const others = now.others || (isBetween && came_back.others);
  return projects.length === 0 && !others ? {} : { lacks: { projects, others } };
}
