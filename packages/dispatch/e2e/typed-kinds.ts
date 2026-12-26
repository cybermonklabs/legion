import { readFileSync } from "node:fs";
import type { BlockSchema } from "@legion/contracts";
import type { Browser } from "@playwright/test";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue } from "./api";
import { whileKindCreatable } from "./block-schema";

export const manifest = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
) as BlockSchema;

export const kinds = [
  "plain",
  ...manifest.types
    .filter((type) => (type.since ?? 1) <= manifest.version)
    .map((type) => type.name),
];

export function editorCreates(kind: string): boolean {
  const declared = manifest.types.find((type) => type.name === kind);
  return (declared?.creatable_since ?? 1) <= manifest.version;
}

function seedOf(kind: string): string {
  if (editorCreates(kind)) return fixture(`editor-frames-${kind}`).markdown;
  return `:::${kind}{#frames-${kind}}\nEdit the ${kind} body.\n:::\n\nBefore insertion.\n\nInsertion slot.\n\nAfter insertion.\n`;
}

export const SEEDS: Readonly<Record<string, string>> = Object.fromEntries(
  kinds.map((kind) => [kind, seedOf(kind)])
);

/**
 * Creates an issue whose spec holds a block of `kind`. For a kind the editor cannot create yet, it
 * switches the installed block schema and back, and each switch closes every open document socket
 * of both processes: call it while no other document page is under test.
 */
export async function kindIssue(
  browser: Browser,
  kind: string,
  { project, title }: { readonly project: string; readonly title: string }
) {
  const seed = SEEDS[kind];
  if (seed === undefined) throw new Error(`no seed for ${kind}`);
  if (editorCreates(kind)) return createIssue({ project, spec: seed, title });
  const probed = await createIssue({ force: true, project, title: `${title}: switch probe` });
  return whileKindCreatable(browser, probed.primary_artifact_id, kind, () =>
    createIssue({ project, spec: seed, title })
  );
}

export const PASTED = {
  html: "<p>Pasted <strong>bold</strong> and <em>italic</em> words.</p><p>A second pasted paragraph.</p>",
  text: "Pasted bold and italic words.\n\nA second pasted paragraph.",
};
