/** The block kinds a browser row edits one by one, and the document each kind is edited in: plain
 *  blocks and every typed kind the shipped manifest reads, each seeded from a file of pmdoc's
 *  corpus, and the issue created to hold it (`kindIssue`). `e2e/capture-editor-frames.e2e.ts`
 *  records the mounted editor's frames over them, and
 *  `e2e/ordinary-edits-checked.multiprocess.e2e.ts` edits them on two processes. */
import { readFileSync } from "node:fs";
import type { BlockSchema } from "@legion/contracts/generated/block-schema";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue } from "./api";
import {
  builtSchemaVersion,
  makeStagedTypeCreatable,
  restoreStagedType,
  shippedStagedCreatableSince,
} from "./block-schema";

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

/** One fresh document per kind, each a file of pmdoc's corpus, `editor-frames-<kind>.md`: the
 *  kind in a parent that admits it, holding the paragraph `Edit the <kind> body.`, and the
 *  paragraphs `Before insertion.`, `Insertion slot.` and `After insertion.`, the second in a parent
 *  that admits the kind, for the retype that inserts one. A kind the editor creates is read from
 *  the generated fixture table; one this build reads and does not create, which no writer stores,
 *  from `testdata/corpus-display`. A reading stands at the end of a decision: in an ask, the server
 *  takes a reading only once a person answered the ask. */
export const SEEDS: Readonly<Record<string, string>> = Object.fromEntries(
  kinds.map((kind) => {
    const name = `editor-frames-${kind}`;
    if (!editorCreates(kind)) {
      const display = new URL(
        `../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/${name}.md`,
        import.meta.url
      );
      return [kind, readFileSync(display, "utf8")];
    }
    return [kind, fixture(name).markdown];
  })
);

/** Creates the issue of `kind`'s corpus document in `project`, titled `title`. A kind this build
 *  reads and does not create (plan_role) is in a document a later build wrote: the store creates
 *  it for the seed's write alone, and `served` waits for the server to serve the staged type's
 *  creatable_since it is handed, this build's version before the write and the shipped one after
 *  it, so the shipped schema is back before any page opens and nothing a page sends is judged
 *  under the staged one. */
export async function kindIssue(
  kind: string,
  { project, title }: { readonly project: string; readonly title: string },
  served: (since: number) => Promise<unknown>
) {
  const seed = SEEDS[kind];
  if (seed === undefined) throw new Error(`no seed for ${kind}`);
  const creatable = editorCreates(kind);
  if (!creatable) await makeStagedTypeCreatable();
  try {
    if (!creatable) await served(builtSchemaVersion);
    return await createIssue({ project, spec: seed, title });
  } finally {
    if (!creatable) {
      await restoreStagedType();
      await served(shippedStagedCreatableSince());
    }
  }
}

/** The clipboard the paste sequence pastes: two paragraphs, one with two marks. */
export const PASTED = {
  html: "<p>Pasted <strong>bold</strong> and <em>italic</em> words.</p><p>A second pasted paragraph.</p>",
  text: "Pasted bold and italic words.\n\nA second pasted paragraph.",
};
