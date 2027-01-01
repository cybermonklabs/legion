import { fixture } from "../web/src/__tests__/pmdoc-fixtures";

const CORPUS_KEYS = ["CORE-1", "CORE-2"] as const;

export interface PlanFixtureTask {
  readonly id: string;
  readonly needs: readonly string[];
}

export interface PlanFixture {
  readonly markdown: string;
  readonly tasks: readonly PlanFixtureTask[];
}

export function planFixture(name: string, ...keys: readonly string[]): PlanFixture {
  const entry = fixture(name);
  let markdown = entry.markdown;
  keys.forEach((key, at) => {
    const held = CORPUS_KEYS[at];
    if (held === undefined) throw new Error(`the corpus plans hold no issue key ${at + 1}`);
    markdown = markdown.replaceAll(held, key);
  });
  const own = `dispatch://${CORPUS_KEYS[0]}/artifact/plan-md#b-`;
  const tasks = (entry.pm_json.content ?? []).flatMap((node) => {
    if (node.type !== "plan_task") return [];
    const attrs = node.attrs ?? {};
    const needs = Array.isArray(attrs.needs) ? attrs.needs : [];
    return [
      {
        id: String(attrs.blockId),
        needs: needs.flatMap((need) =>
          typeof need === "string" && need.startsWith(own) ? [need.slice(own.length)] : []
        ),
      },
    ];
  });
  return { markdown, tasks };
}
