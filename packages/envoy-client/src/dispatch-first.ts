import { readFileSync } from "node:fs";
import { join } from "node:path";
import { messageFor } from "./errors";

export const DISPATCH_FIRST_MARKER = "<dispatch-first-skill>";

export function dispatchFirstSkillFile(skillsDirectory: string): string {
  return join(skillsDirectory, "dispatch-first", "SKILL.md");
}

export function dispatchFirstContext(skill: string): string {
  const body = skill.replace(/^---\n[\s\S]*?\n---\n/, "").trim();
  return [
    DISPATCH_FIRST_MARKER,
    "This session has Dispatch, so the dispatch-first skill is loaded for it. Follow it.",
    "",
    body,
    "</dispatch-first-skill>",
  ].join("\n");
}

export function readDispatchFirstContext(skillFile: string): string {
  let skill: string;
  try {
    skill = readFileSync(skillFile, "utf8");
  } catch (error) {
    throw new Error(
      `the dispatch-first skill ${skillFile} could not be read: ${messageFor(error)}`
    );
  }
  return dispatchFirstContext(skill);
}
