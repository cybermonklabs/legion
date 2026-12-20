/** The expected editor state after each step of "Drawing transitions", kept in
 *  `transitions-hiding-off.json` beside this file: what each key and input-method step does to the
 *  document and the selection when the task form's comment is shown.
 *
 *  It is captured from this tree with comment hiding switched off, in the browser and the server
 *  (`hiding-off.patch`, the patch the hiding-off control applied), by
 *  `capture-transitions-hiding-off.sh`. A step's entry is the document after the step, made comparable to
 *  the fixture (its block ids kept, the ids of blocks a step made renamed by order: `comparable`),
 *  the editor's selection, and whether each html node was drawn shown, which the capture asserts
 *  for every node of every step. The head hides the comment, and its transition rows hold each
 *  step's document and selection to the entry, so hiding the comment changes nothing a key does. */

import { readFileSync, writeFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { EditorState } from "./surfaces";

/** What a step's entry holds: the comparable document after the step, the editor's selection,
 *  and, as captured with hiding off, whether each html node was drawn shown (all true). */
export interface StepSnapshot {
  readonly tree: DocumentJSON;
  readonly selection: EditorState["selection"];
  readonly shown: readonly boolean[];
}

const SNAPSHOT_PATH = new URL("transitions-hiding-off.json", import.meta.url);

/** Whether this run records the snapshot instead of asserting it, set by the capture. */
export const capturingTransitions = process.env.DISPATCH_E2E_CAPTURE_TRANSITIONS === "1";

const captured: Record<string, StepSnapshot> = {};
let loaded: Record<string, StepSnapshot> | null = null;

function snapshot(): Record<string, StepSnapshot> {
  if (loaded === null) {
    loaded = JSON.parse(readFileSync(SNAPSHOT_PATH, "utf8")) as Record<string, StepSnapshot>;
  }
  return loaded;
}

/** The expected state after the step `key` names (`<form>/<row>/<step index>:<step name>`), or an
 *  error when the snapshot has no entry, so a new step cannot pass without a captured expectation. */
export function expectationFor(key: string): StepSnapshot {
  const entry = snapshot()[key];
  if (entry === undefined) {
    throw new Error(
      `transitions-hiding-off.json has no entry for ${key}; re-record with the capture`
    );
  }
  return entry;
}

/** Records the state after the step `key` names, for the capture to write. A key recorded twice
 *  fails the capture: two steps sharing one entry would hold one of them to the other's state. */
export function recordStep(key: string, value: StepSnapshot): void {
  if (Object.hasOwn(captured, key)) {
    throw new Error(`the capture recorded ${key} twice; every step's key must be unique`);
  }
  captured[key] = value;
}

/** Writes every recorded step to the snapshot file, in key order. */
export function writeCapturedTransitions(): void {
  const ordered = Object.fromEntries(
    Object.entries(captured).sort(([a], [b]) => a.localeCompare(b))
  );
  writeFileSync(SNAPSHOT_PATH, `${JSON.stringify(ordered, null, 2)}\n`);
}
