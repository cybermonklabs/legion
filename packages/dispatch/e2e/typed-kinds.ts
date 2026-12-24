import { readFileSync } from "node:fs";
import type { BlockSchema } from "@legion/contracts";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue } from "./api";

export const manifest = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
) as BlockSchema;

export const kinds = [
  "plain",
  ...manifest.types
    .filter((type) => (type.creatable_since ?? 1) <= manifest.version)
    .map((type) => type.name),
];

export function editorCreates(kind: string): boolean {
  const declared = manifest.types.find((type) => type.name === kind);
  return (declared?.creatable_since ?? 1) <= manifest.version;
}

export const SEEDS: Readonly<Record<string, string>> = Object.fromEntries(
  kinds.map((kind) => [kind, fixture(`editor-frames-${kind}`).markdown])
);

export async function kindIssue(
  kind: string,
  { project, title }: { readonly project: string; readonly title: string }
) {
  const seed = SEEDS[kind];
  if (seed === undefined) throw new Error(`no seed for ${kind}`);
  return createIssue({ project, spec: seed, title });
}

export const PASTED = {
  html: "<p>Pasted <strong>bold</strong> and <em>italic</em> words.</p><p>A second pasted paragraph.</p>",
  text: "Pasted bold and italic words.\n\nA second pasted paragraph.",
};
