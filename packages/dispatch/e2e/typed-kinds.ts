/** The block kinds a browser row edits one by one, and the document each kind is edited in: plain
 *  blocks and every typed kind the shipped manifest reads, each seeded from a file of pmdoc's
 *  corpus, and the issue created to hold it (`kindIssue`). `e2e/capture-editor-frames.e2e.ts`
 *  records the mounted editor's frames over them, and
 *  `e2e/ordinary-edits-checked.multiprocess.e2e.ts` edits them on two processes. */
import { readFileSync } from "node:fs";
import type { BlockSchema } from "@legion/contracts/generated/block-schema";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue } from "./api";

/** The manifest this build ships (`pmdoc/schema/blocks.json`). */
export const manifest = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
) as BlockSchema;

/** Plain blocks and every typed kind the shipped manifest reads. */
export const kinds = [
  "plain",
  ...manifest.types
    .filter((type) => (type.since ?? 1) <= manifest.version)
    .map((type) => type.name),
];

/** Whether this build's editor creates `kind`: plain blocks always, a typed kind from its
 *  `creatable_since` on. */
export function editorCreates(kind: string): boolean {
  const declared = manifest.types.find((type) => type.name === kind);
  return (declared?.creatable_since ?? 1) <= manifest.version;
}

/** One fresh document per kind, the generated fixture of pmdoc's corpus file
 *  `editor-frames-<kind>.md`: the kind in a parent that admits it, holding the paragraph
 *  `Edit the <kind> body.`, and the paragraphs `Before insertion.`, `Insertion slot.` and
 *  `After insertion.`, the second in a parent that admits the kind, for the retype that inserts
 *  one. A reading stands at the end of a decision: in an ask, the server takes a reading only once
 *  a person answered the ask. */
export const SEEDS: Readonly<Record<string, string>> = Object.fromEntries(
  kinds.map((kind) => [kind, fixture(`editor-frames-${kind}`).markdown])
);

/** Creates the issue of `kind`'s corpus document in `project`, titled `title`. */
export async function kindIssue(
  kind: string,
  { project, title }: { readonly project: string; readonly title: string }
) {
  const seed = SEEDS[kind];
  if (seed === undefined) throw new Error(`no seed for ${kind}`);
  return createIssue({ project, spec: seed, title });
}

/** The clipboard the paste sequence pastes: two paragraphs, one with two marks. */
export const PASTED = {
  html: "<p>Pasted <strong>bold</strong> and <em>italic</em> words.</p><p>A second pasted paragraph.</p>",
  text: "Pasted bold and italic words.\n\nA second pasted paragraph.",
};
