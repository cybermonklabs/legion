/**
 * The skills of the controller's project's default repository, which a role on a checkout finds
 * where its harness finds them (`.omp/skills/` and `.claude/skills/`) and the controller, which
 * works no checkout, is given by the daemon: the files the daemon read with the controller's
 * repository role file, at the same commit, and answered its own controller's registration with
 * (`repositorySkills`, contract entry 20261205222410). The controller's session writes them here,
 * into a private directory laid out as the repository holds them, and the extension's
 * `resources_discover` hook returns that directory's two skill directories, so Oh My Pi offers
 * each skill with every file of its directory, the references its SKILL.md names among them.
 */
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { LegionControllerRegistration } from "@legion/contracts/legion-api";

/** One file of a repository skill as the registration carries it: its path in the repository, its
 *  content in base64, and whether git holds it executable. */
export type RepositorySkillFile = NonNullable<
  LegionControllerRegistration["repositorySkills"]
>[number];

/** The directories of a repository, with `/` between their elements, under which Oh My Pi finds
 *  the repository's skills: its own and Claude Code's. */
const REPOSITORY_SKILL_DIRS = [".omp/skills", ".claude/skills"] as const;

const NO_FILES: readonly RepositorySkillFile[] = [];

/** The skill directory `file` is under, or undefined for a path under neither or not in its clean
 *  form (`..`, `.`, an empty element, a leading `/`), which no checkout's skill has. */
function skillDirOf(file: string): string | undefined {
  if (path.posix.normalize(file) !== file || path.posix.isAbsolute(file)) return undefined;
  return REPOSITORY_SKILL_DIRS.find(
    (dir) => file.startsWith(`${dir}/`) && file.length > dir.length + 1
  );
}

/** Whether `a` and `b` hold the same files in the same order, each of the same path, content and
 *  mode. */
function sameFiles(a: readonly RepositorySkillFile[], b: readonly RepositorySkillFile[]): boolean {
  if (a.length !== b.length) return false;
  return a.every((file, i) => {
    const other = b[i];
    return (
      other !== undefined &&
      file.path === other.path &&
      file.content === other.content &&
      (file.executable === true) === (other.executable === true)
    );
  });
}

/**
 * The repository skills of one process: a `write` of files other than the last write's lays them
 * out in a private directory of its own below `parent` (the system's temporary directory), and
 * `paths` names the skill directories of the last one; a write of the same files keeps them where
 * they are. An earlier write's directory stays until `dispose`, since a session offered its skills
 * may still read them; the extension calls `dispose` as the process exits.
 */
export class RepositorySkills {
  readonly #parent: string;
  readonly #made: string[] = [];
  #paths: readonly string[] = [];
  #written: readonly RepositorySkillFile[] | undefined;

  constructor(parent: string = tmpdir()) {
    this.#parent = parent;
  }

  /** Writes `registration.repositorySkills`, each file at its path under a new private directory,
   *  its content decoded, 0700 where git holds it executable and 0600 otherwise, and makes that
   *  directory's skill directories the ones `paths` names. An absent or empty field names none.
   *  A path under neither of `REPOSITORY_SKILL_DIRS`, or not in its clean form, is refused, naming
   *  it, before anything is written, and `paths` names what it named before. A write of the files
   *  the last write wrote, with no `dispose` between them, writes nothing, and `paths` names what
   *  it named before. */
  write(registration: { readonly repositorySkills?: readonly RepositorySkillFile[] }): void {
    const files = registration.repositorySkills ?? NO_FILES;
    const dirs = new Set<string>();
    // The pi-shared declared-read census binds `file` one level deep from a direct property read.
    for (const file of registration.repositorySkills ?? NO_FILES) {
      const dir = skillDirOf(file.path);
      if (dir === undefined) {
        throw new Error(
          `the daemon answered a repository skill file at ${JSON.stringify(file.path)}, which is no clean path under ${REPOSITORY_SKILL_DIRS.join(" or ")}`
        );
      }
      dirs.add(dir);
    }
    if (this.#written !== undefined && sameFiles(files, this.#written)) return;
    if (files.length === 0) {
      this.#paths = [];
      this.#written = files;
      return;
    }
    mkdirSync(this.#parent, { recursive: true });
    const root = mkdtempSync(path.join(this.#parent, "legion-repository-skills-"));
    this.#made.push(root);
    for (const file of files) {
      const target = path.join(root, ...file.path.split("/"));
      mkdirSync(path.dirname(target), { recursive: true, mode: 0o700 });
      writeFileSync(target, Buffer.from(file.content, "base64"), {
        mode: file.executable === true ? 0o700 : 0o600,
      });
    }
    this.#paths = REPOSITORY_SKILL_DIRS.filter((dir) => dirs.has(dir)).map((dir) =>
      path.join(root, ...dir.split("/"))
    );
    this.#written = files;
  }

  /** The skill directories of the last write, each holding one directory per skill: what the
   *  extension's `resources_discover` hook returns for the controller. */
  paths(): readonly string[] {
    return this.#paths;
  }

  /** Removes every directory a write made, so a later write writes its files again. */
  dispose(): void {
    for (const root of this.#made) rmSync(root, { recursive: true, force: true });
    this.#made.length = 0;
    this.#paths = [];
    this.#written = undefined;
  }
}
