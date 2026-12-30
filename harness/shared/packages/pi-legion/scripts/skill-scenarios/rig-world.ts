import { readFileSync } from "node:fs";
import path from "node:path";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";

const World = z.strictObject({
  repository: z.string().regex(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/),
  defaultBranch: z.string().min(1),
  project: z.strictObject({ key: z.string().regex(PROJECT_KEY_PATTERN), name: z.string().min(1) }),
  botLogin: z.string().regex(/^[A-Za-z0-9-]+\[bot\]$/),
});

export const RIG_WORLD_FILE = path.join(import.meta.dir, "rig-world.json");

export const RIG_WORLD = World.parse(JSON.parse(readFileSync(RIG_WORLD_FILE, "utf8")));

export const WORLD_PROJECT = RIG_WORLD.project;

export const worldIssueKey = (n: number) => `${WORLD_PROJECT.key}-${n}`;

export const RIG_OWNER = RIG_WORLD.repository.split("/")[0] ?? "";
