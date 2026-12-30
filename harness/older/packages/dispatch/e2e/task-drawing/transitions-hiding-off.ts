import { readFileSync, writeFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { EditorState } from "./surfaces";

export interface StepSnapshot {
  readonly tree: DocumentJSON;
  readonly selection: EditorState["selection"];
  readonly shown: readonly boolean[];
}

const SNAPSHOT_PATH = new URL("transitions-hiding-off.json", import.meta.url);

export const capturingTransitions = process.env.DISPATCH_E2E_CAPTURE_TRANSITIONS === "1";

const captured: Record<string, StepSnapshot> = {};
let loaded: Record<string, StepSnapshot> | null = null;

function snapshot(): Record<string, StepSnapshot> {
  if (loaded === null) {
    loaded = JSON.parse(readFileSync(SNAPSHOT_PATH, "utf8")) as Record<string, StepSnapshot>;
  }
  return loaded;
}

export function expectationFor(key: string): StepSnapshot {
  const entry = snapshot()[key];
  if (entry === undefined) {
    throw new Error(
      `transitions-hiding-off.json has no entry for ${key}; re-record with the capture`
    );
  }
  return entry;
}

export function recordStep(key: string, value: StepSnapshot): void {
  if (Object.hasOwn(captured, key)) {
    throw new Error(`the capture recorded ${key} twice; every step's key must be unique`);
  }
  captured[key] = value;
}

export function writeCapturedTransitions(): void {
  const ordered = Object.fromEntries(
    Object.entries(captured).sort(([a], [b]) => a.localeCompare(b))
  );
  writeFileSync(SNAPSHOT_PATH, `${JSON.stringify(ordered, null, 2)}\n`);
}
