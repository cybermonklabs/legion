import { afterAll, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

// generators/legion-skills.ts reads the files skills/*/SKILL.md names, which are the files
// //skills:skill_files globs for //docs/site:build's key, and no other file of skills/: a
// directory with no SKILL.md, a file beside the skill directories and a SKILL.md deeper down are
// no input of the page, so no change to one can move the page while the key stays as it was.
const generator = join(import.meta.dir, "..", "legion-skills.ts");
const work = mkdtempSync(join(tmpdir(), "legion-skills-"));
afterAll(() => rmSync(work, { recursive: true, force: true }));

function write(path: string, text: string): void {
  mkdirSync(dirname(join(work, path)), { recursive: true });
  writeFileSync(join(work, path), text);
}

test("the page lists each skills/*/SKILL.md by its frontmatter, and reads no other file", () => {
  write("skills/b-skill/SKILL.md", "---\nname: b-skill\ndescription: The second.\n---\nBody.\n");
  write("skills/a-skill/SKILL.md", "---\nname: a-skill\ndescription: The first <one>.\n---\n");
  write("skills/a-skill/references/SKILL.md", "no frontmatter\n");
  write("skills/no-skill/notes.md", "no frontmatter\n");
  write("skills/AGENTS.md", "no frontmatter\n");

  const run = spawnSync(process.execPath, [generator, join(work, "content")], {
    cwd: work,
    encoding: "utf8",
  });
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  const page = readFileSync(join(work, "content/legion/reference/skills.md"), "utf8");
  expect([...page.matchAll(/^## (.+)$/gm)].map(([, name]) => name)).toEqual(["a-skill", "b-skill"]);
  expect(page).toContain("The first &lt;one>.");
  expect(page).toContain("Source: [`skills/a-skill/SKILL.md`]");
  expect(page).toContain("Source: [`skills/b-skill/SKILL.md`]");
});
