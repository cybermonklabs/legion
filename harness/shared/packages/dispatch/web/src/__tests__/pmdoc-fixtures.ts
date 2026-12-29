import { readFileSync } from "node:fs";
import { fileURLToPath, pathToFileURL } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { DocumentReading } from "@legion/proof-editor/reading";

export interface PmdocFixture {
  readonly name: string;
  readonly markdown: string;
  readonly pm_json: DocumentJSON;
  readonly yjs_update_v1_b64: string;
  readonly rendered_by_milkdown: string;
  readonly reading: DocumentReading;
}

const TABLE_PATH = fileURLToPath(
  new URL("../../../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url)
);

export const pmdocFixtures: readonly PmdocFixture[] = JSON.parse(readFileSync(TABLE_PATH, "utf8"));

const byName = new Map(pmdocFixtures.map((entry) => [entry.name, entry]));

export function fixture(name: string): PmdocFixture {
  const entry = byName.get(name);
  if (entry === undefined) {
    throw new Error(
      `no fixture named "${name}" in ${TABLE_PATH}: write ` +
        `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/${name}.md and regenerate the ` +
        `table with \`bun run gen\` in packages/envoy/internal/dispatch/pmdoc/gen`
    );
  }
  return entry;
}

export type TaskFormNearFixture = Pick<
  PmdocFixture,
  "name" | "markdown" | "pm_json" | "rendered_by_milkdown" | "yjs_update_v1_b64"
>;

export function taskFormNearFixtures(): readonly TaskFormNearFixture[] {
  return JSON.parse(
    readFileSync(new URL("task-form-near.json", pathToFileURL(TABLE_PATH)), "utf8")
  );
}

export interface TaskFormPasteDifference {
  readonly transform: string;
  readonly path: string;
  readonly before: unknown;
  readonly after: unknown;
}

export interface TaskFormLiveFixture {
  readonly name: string;
  readonly live_pm_json: DocumentJSON;
}

export interface TaskFormPasteFixture {
  readonly name: string;
  readonly differences: readonly TaskFormPasteDifference[];
}

export function taskFormPasteOracles(): {
  readonly live: readonly TaskFormLiveFixture[];
  readonly paste: readonly TaskFormPasteFixture[];
} {
  const live: { fixtures: TaskFormLiveFixture[] } = JSON.parse(
    readFileSync(new URL("task-form-live.json", pathToFileURL(TABLE_PATH)), "utf8")
  );
  const paste: { fixtures: TaskFormPasteFixture[] } = JSON.parse(
    readFileSync(new URL("task-form-paste.json", pathToFileURL(TABLE_PATH)), "utf8")
  );
  return { live: live.fixtures, paste: paste.fixtures };
}
