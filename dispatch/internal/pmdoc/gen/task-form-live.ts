import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { BlockSchema } from "@legion/proof-editor";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { LiveReading } from "../../../../packages/proof-editor/tests/live-paste.ts";

export const MAIN = "f6e969538d9747d457ad3cf40e39593b7e7e07c6";

export const MAIN_FILE_SCHEMA = "pmdoc/task-form-live-main/v1";

const RAW_CAPTURE = "task-form-live-main.json: pinned-main captures without live-policy derivation";

export const LIVE_ALIGNMENT_POLICY = {
  rule: 'table_cell/table_header alignment null -> "none"; preserve explicit left/center/right and every other field',
  implementation: "packages/proof-editor/src/table-cell-alignment.ts#withNullAlignmentsAsNone",
  pull_request: "https://github.com/cybermonklabs/legion/pull/8501",
  commit: "48cd1b3b8b52de45347581d332d277f31ba66537",
  raw_capture: RAW_CAPTURE,
} as const;

const MAIN_BLOCK_SCHEMA_VERSION = 15;

interface LiveSchemaDefaults {
  readonly byType: ReadonlyMap<string, ReadonlySet<string>>;
  readonly policy: {
    readonly rule: string;
    readonly implementation: string;
    readonly raw_capture: string;
  };
}

export function liveSchemaDefaults(schema: BlockSchema): LiveSchemaDefaults {
  const byType = new Map<string, ReadonlySet<string>>();
  for (const type of schema.types) {
    const names = new Set<string>();
    for (const [name, attribute] of Object.entries(type.attributes)) {
      if ((attribute.since ?? 1) > MAIN_BLOCK_SCHEMA_VERSION) names.add(name);
    }
    if (names.size !== 0) byType.set(type.name, names);
  }
  const names = [...byType]
    .map(([node, attributes]) => `${node} ${[...attributes].join("/")}`)
    .join(" and ");
  return {
    byType,
    policy: {
      rule: `${names} absent -> null; preserve every other attribute, text, mark and node`,
      implementation: "packages/proof-editor/src/document-json.ts#documentFromJSON",
      raw_capture: RAW_CAPTURE,
    },
  };
}

const CORRECTED: ReadonlySet<string> = new Set([
  "task-after-empty-browser-code",
  "task-after-empty-browser-heading",
  "task-after-empty-browser-table",
  "task-after-empty-in-quote",
  "task-after-empty-ordered",
  "task-after-empty-second-item",
  "task-after-empty-tab",
  "task-after-empty-unchecked",
  "task-after-empty-upper",
  "task-after-empty-words",
  "task-emptied-browser",
]);

const PLAN_ROLE = 'this editor cannot create typed block "plan_role" yet';

const CREATED: ReadonlyMap<string, string> = new Map([
  ["task-form-typed-plan_role", PLAN_ROLE],
  ["plan-role-outside-task", PLAN_ROLE],
]);

type TaskFormSet = "corpus" | "near";

interface TaskFormInput {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly markdown: string;
}

export function taskFormInputs(testdata: string): TaskFormInput[] {
  const read = (set: TaskFormSet, directory: string, prefix: string): TaskFormInput[] =>
    readdirSync(join(testdata, directory))
      .filter((file) => file.endsWith(".md") && file.startsWith(prefix))
      .sort()
      .map((file) => ({
        name: file.replace(/\.md$/, ""),
        set,
        markdown: readFileSync(join(testdata, directory, file), "utf8"),
      }));
  return [...read("corpus", "corpus", "task-"), ...read("near", "task-form-near", "")];
}

function markdownSha256(markdown: string): string {
  return createHash("sha256").update(markdown).digest("hex");
}

interface MainReading {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly markdown_sha256: string;
  readonly live_pm_json?: DocumentJSON;
  readonly live_err?: string;
}

export interface MainReadings {
  readonly schema: string;
  readonly main: string;
  readonly soft_breaks: string;
  readonly fixtures: readonly MainReading[];
}

export function mainReading(input: TaskFormInput, reading: LiveReading): MainReading {
  const { name, set, markdown } = input;
  const named = { name, set, markdown_sha256: markdownSha256(markdown) };
  return "tree" in reading
    ? { ...named, live_pm_json: reading.tree }
    : { ...named, live_err: reading.err };
}

function identity(fixture: { readonly set: TaskFormSet; readonly name: string }, sha256: string) {
  return `${fixture.set}/${fixture.name} ${sha256}`;
}

export function mainReadings(path: string, inputs: readonly TaskFormInput[]): MainReading[] {
  const again = `capture them again, from pmdoc: bun run gen/capture-main-live.ts --main <a checkout of ${MAIN}>`;
  if (!existsSync(path)) throw new Error(`${path} is missing; ${again}`);
  const file: MainReadings = JSON.parse(readFileSync(path, "utf8"));
  if (file.schema !== MAIN_FILE_SCHEMA || file.main !== MAIN || file.soft_breaks !== "inline") {
    throw new Error(`${path} holds no readings of ${MAIN}'s live editor (${file.main}); ${again}`);
  }
  const now = inputs.map((input) => identity(input, markdownSha256(input.markdown)));
  const then = file.fixtures.map((reading) => identity(reading, reading.markdown_sha256));
  if (now.join("\n") !== then.join("\n")) {
    const unread = now.filter((line) => !then.includes(line));
    const gone = then.filter((line) => !now.includes(line));
    throw new Error(
      `${path} does not hold ${MAIN}'s reading of each fixture as it is now (unread: ${unread.join(", ") || "none"}; no fixture now: ${gone.join(", ") || "none"}); ${again}`
    );
  }
  return [...file.fixtures];
}

function softBreaksAsSpaces(tree: DocumentJSON): DocumentJSON {
  if (tree.content === undefined) return tree;
  const content: DocumentJSON[] = [];
  for (const child of tree.content) {
    const next: DocumentJSON =
      child.type === "hardbreak" && child.attrs?.isInline === true
        ? { type: "text", text: " " }
        : softBreaksAsSpaces(child);
    const last = content.at(-1);
    if (
      last?.type === "text" &&
      next.type === "text" &&
      Bun.deepEquals(last.marks ?? [], next.marks ?? [])
    ) {
      content[content.length - 1] = { ...last, text: `${last.text ?? ""}${next.text ?? ""}` };
    } else {
      content.push(next);
    }
  }
  return { ...tree, content };
}

function tiesToPmJson(live: DocumentJSON, pm: DocumentJSON): boolean {
  const asStored = (tree: DocumentJSON): unknown => JSON.parse(JSON.stringify(tree));
  return Bun.deepEquals(asStored(softBreaksAsSpaces(live)), asStored(pm), true);
}

function assertLiveDerivation(
  name: string,
  raw: DocumentJSON,
  derived: DocumentJSON,
  defaults: LiveSchemaDefaults
): void {
  const refuse = (path: string, before: unknown, after: unknown): never => {
    throw new Error(
      `${name}: live-policy derivation changes ${path}: ${JSON.stringify(before) ?? "absent"} -> ${JSON.stringify(after) ?? "absent"}; allowed changes: ${defaults.policy.rule}; ${LIVE_ALIGNMENT_POLICY.rule}`
    );
  };
  const compare = (before: unknown, after: unknown, path: string): void => {
    if (Object.is(before, after)) return;
    if (Array.isArray(before) && Array.isArray(after)) {
      if (before.length !== after.length) refuse(`${path}.length`, before.length, after.length);
      for (const [index, value] of before.entries())
        compare(value, after[index], `${path}[${index}]`);
      return;
    }
    if (
      before === null ||
      after === null ||
      typeof before !== "object" ||
      typeof after !== "object" ||
      Array.isArray(before) ||
      Array.isArray(after)
    ) {
      refuse(path, before, after);
    }
    const left = before as Record<string, unknown>;
    const right = after as Record<string, unknown>;
    for (const key of new Set([...Object.keys(left), ...Object.keys(right)])) {
      const field = `${path}.${key}`;
      if (key !== "attrs" || typeof left.type !== "string" || left.type !== right.type) {
        if (Object.hasOwn(left, key) !== Object.hasOwn(right, key)) {
          refuse(field, left[key], right[key]);
        }
        compare(left[key], right[key], field);
        continue;
      }
      const beforeAttrs = left.attrs as Record<string, unknown> | undefined;
      const afterAttrs = right.attrs as Record<string, unknown> | undefined;
      const attributes = new Set([
        ...Object.keys(beforeAttrs ?? {}),
        ...Object.keys(afterAttrs ?? {}),
      ]);
      if (attributes.size === 0) {
        compare(left.attrs, right.attrs, field);
        continue;
      }
      for (const attribute of attributes) {
        const wasPresent = Object.hasOwn(beforeAttrs ?? {}, attribute);
        const isPresent = Object.hasOwn(afterAttrs ?? {}, attribute);
        const was = beforeAttrs?.[attribute];
        const now = afterAttrs?.[attribute];
        if (
          typeof left.type === "string" &&
          defaults.byType.get(left.type)?.has(attribute) &&
          !wasPresent &&
          isPresent &&
          now === null
        ) {
          continue;
        }
        if (
          (left.type === "table_cell" || left.type === "table_header") &&
          attribute === "alignment" &&
          was === null &&
          now === "none"
        ) {
          continue;
        }
        if (wasPresent !== isPresent) refuse(`${field}.${attribute}`, was, now);
        compare(was, now, `${field}.${attribute}`);
      }
    }
  };
  compare(JSON.parse(JSON.stringify(raw)), JSON.parse(JSON.stringify(derived)), "root");
}

interface LiveFixture {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly parser: "main" | "head";
  readonly live_pm_json: DocumentJSON;
}

export function liveFixtures(
  inputs: readonly TaskFormInput[],
  main: readonly MainReading[],
  pmJson: ReadonlyMap<string, DocumentJSON>,
  readAtHead: (markdown: string) => LiveReading,
  deriveLiveTree: (tree: DocumentJSON) => DocumentJSON,
  defaults: LiveSchemaDefaults
): LiveFixture[] {
  for (const name of [...CORRECTED, ...CREATED.keys()]) {
    if (!inputs.some((input) => input.name === name)) {
      throw new Error(`${name}, named in gen/task-form-live.ts, is no fixture of the task form`);
    }
  }
  return inputs.map(({ name, set, markdown }, index): LiveFixture => {
    const reading = main[index];
    const pm = pmJson.get(name);
    if (pm === undefined) {
      throw new Error(`${name}: the headless engine reads no pm_json to tie a live tree to`);
    }
    const expected = deriveLiveTree(pm);
    assertLiveDerivation(name, pm, expected, defaults);
    const readsAtHead = (): LiveFixture => {
      const head = readAtHead(markdown);
      if (!("tree" in head) || !tiesToPmJson(head.tree, expected)) {
        throw new Error(
          `${name}: the head's live tree does not tie to pm_json: ${JSON.stringify(head)}`
        );
      }
      return { name, set, parser: "head", live_pm_json: head.tree };
    };
    const refusal = CREATED.get(name);
    if (refusal !== undefined) {
      if (reading.live_err?.includes(refusal) !== true) {
        throw new Error(`${name}: ${MAIN}'s live editor does not refuse it with "${refusal}"`);
      }
      return readsAtHead();
    }
    const tree = reading.live_pm_json;
    if (tree === undefined) {
      throw new Error(
        `${name}: ${MAIN}'s live editor refuses it (${reading.live_err}), and CREATED does not name it`
      );
    }
    const derived = deriveLiveTree(tree);
    assertLiveDerivation(name, tree, derived, defaults);
    if (!CORRECTED.has(name)) {
      if (!tiesToPmJson(derived, expected)) {
        throw new Error(
          `${name}: ${MAIN}'s live tree does not tie to pm_json; a reading the head changes on purpose is named in CORRECTED`
        );
      }
      return { name, set, parser: "main", live_pm_json: derived };
    }
    if (tiesToPmJson(derived, expected)) {
      throw new Error(`${name} is named in CORRECTED, but ${MAIN}'s live tree ties to pm_json`);
    }
    return readsAtHead();
  });
}
