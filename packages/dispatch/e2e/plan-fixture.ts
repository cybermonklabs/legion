import { readFileSync } from "node:fs";

const CORPUS_KEYS = ["CORE-1", "CORE-2"] as const;

export interface PlanFixtureTask {
  readonly id: string;
  readonly needs: readonly string[];
}

export interface PlanFixture {
  readonly markdown: string;
  readonly tasks: readonly PlanFixtureTask[];
}

const PLANS_PATH = new URL("./fixtures/timeline-plans.json", import.meta.url);

const PLANS: Readonly<Record<string, PlanFixture>> = JSON.parse(readFileSync(PLANS_PATH, "utf8"));

export function planFixture(name: string, ...keys: readonly string[]): PlanFixture {
  const entry = PLANS[name];
  if (entry === undefined) throw new Error(`no plan named "${name}" in ${PLANS_PATH.pathname}`);
  let markdown = entry.markdown;
  keys.forEach((key, at) => {
    const held = CORPUS_KEYS[at];
    if (held === undefined) throw new Error(`the fixture plans hold no issue key ${at + 1}`);
    markdown = markdown.replaceAll(held, key);
  });
  return { markdown, tasks: entry.tasks };
}
