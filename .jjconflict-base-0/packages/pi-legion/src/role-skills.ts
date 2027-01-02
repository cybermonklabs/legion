import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { isLegionRole } from "@legion/contracts";
import {
  allowModelInvocation,
  COMMUNITY_PACKAGES,
  everyRowSkills,
  modelInvoked,
  type RoleSkillRow,
  type RoleSkills,
  roleSkills,
  SKILL_SOURCES,
  type SkillSource,
} from "@legion/pi-shared/role-skills";
import type { LegionSessionKind } from "./classify";

export interface SessionSkills {
  readonly key: string;
  readonly skills: RoleSkills;
}

function legionOnly(legion: readonly string[]): RoleSkills {
  const none = Object.fromEntries(COMMUNITY_PACKAGES.map((source) => [source, []]));
  return { legion, ...none } as RoleSkills;
}

const STEP_TYPE_ROWS: Readonly<Record<string, RoleSkillRow>> = {
  planning: "planner",
  implementation: "implementer",
  testing: "tester",
  review: "reviewer",
};

export function sessionSkills(kind: LegionSessionKind): SessionSkills {
  switch (kind.kind) {
    case "controller":
      return { key: "controller", skills: roleSkills("controller") };
    case "root-architect":
      return { key: "architect", skills: roleSkills("architect") };
    case "phase-worker": {
      if (isLegionRole(kind.role)) return { key: kind.role, skills: roleSkills(kind.role) };
      const typed =
        kind.type !== undefined && Object.hasOwn(STEP_TYPE_ROWS, kind.type)
          ? STEP_TYPE_ROWS[kind.type]
          : undefined;
      if (typed !== undefined) {
        const skills = roleSkills(typed);
        if (kind.generatedRetro) {
          return {
            key: "generated-retro",
            skills: { ...skills, legion: [...skills.legion, "legion-retro"] },
          };
        }
        return { key: typed, skills };
      }
      return { key: "generic-step", skills: legionOnly(roleSkills("implementer").legion) };
    }
    case "not-legion":
      return { key: "session", skills: legionOnly(everyRowSkills().legion) };
  }
}

export function legionSkillsRoot(pluginRoot: string): string {
  const staged = path.join(pluginRoot, "dist", "skills");
  return existsSync(staged) ? staged : path.resolve(pluginRoot, "..", "..", "skills");
}

export interface SkillDirectory {
  readonly name: string;
  readonly source: SkillSource;
  readonly dir: string;
}

export function skillDirectories(pluginRoot: string, skills: RoleSkills): SkillDirectory[] {
  const found: SkillDirectory[] = [];
  for (const source of SKILL_SOURCES) {
    const root =
      source === "legion"
        ? legionSkillsRoot(pluginRoot)
        : path.join(pluginRoot, "node_modules", source, "skills");
    for (const name of skills[source]) {
      const dir = path.join(root, name);
      const file = path.join(dir, "SKILL.md");
      if (!existsSync(file)) {
        throw new Error(
          `${source} skill "${name}" is not at ${file}; the role skill table names it, and this plugin must ship it`
        );
      }
      found.push({ name, source, dir });
    }
  }
  return found;
}

export class SkillCollections {
  readonly #pluginRoot: string;
  readonly #parent: string;
  #root: string | undefined;
  readonly #made = new Map<string, string>();

  constructor(pluginRoot: string, parent: string = tmpdir()) {
    this.#pluginRoot = pluginRoot;
    this.#parent = parent;
  }

  collection(key: string, skills: RoleSkills): string {
    const made = this.#made.get(key);
    if (made !== undefined) return made;
    const sources = new Map<string, SkillSource>();
    for (const source of SKILL_SOURCES) {
      for (const name of skills[source]) {
        const first = sources.get(name);
        if (first !== undefined) {
          throw new Error(
            `the row "${key}" names the skill "${name}" twice, from ${first} and from ${source}`
          );
        }
        sources.set(name, source);
      }
    }
    const directories = skillDirectories(this.#pluginRoot, skills);
    const invoked = new Map<string, string>();
    for (const { name, source, dir } of directories) {
      if (!modelInvoked(source, name)) continue;
      const file = path.join(dir, "SKILL.md");
      invoked.set(name, allowModelInvocation(file, readFileSync(file, "utf8")));
    }
    if (this.#root === undefined) {
      mkdirSync(this.#parent, { recursive: true });
      this.#root = mkdtempSync(path.join(this.#parent, "legion-role-skills-"));
    }
    const collection = path.join(this.#root, key);
    mkdirSync(collection);
    for (const { name, dir } of directories) {
      const entry = path.join(collection, name);
      const text = invoked.get(name);
      if (text === undefined) {
        symlinkSync(dir, entry, "dir");
        continue;
      }
      mkdirSync(entry);
      writeFileSync(path.join(entry, "SKILL.md"), text);
      for (const child of readdirSync(dir)) {
        if (child !== "SKILL.md") symlinkSync(path.join(dir, child), path.join(entry, child));
      }
    }
    this.#made.set(key, collection);
    return collection;
  }

  dispose(): void {
    if (this.#root !== undefined) rmSync(this.#root, { recursive: true, force: true });
    this.#root = undefined;
    this.#made.clear();
  }
}
