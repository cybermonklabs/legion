import { readFileSync } from "node:fs";
import { join } from "node:path";

export const refusalCorpus: readonly string[] = JSON.parse(
  readFileSync(
    join(import.meta.dir, "../../envoy/internal/cipher/oauth/testdata/refusal-descriptions.json"),
    "utf8"
  )
);

export function sentAs(hint: string): string {
  const found = refusalCorpus.filter((one) => one.endsWith(hint));
  if (found.length !== 1) {
    throw new Error(`the refusal corpus holds ${found.length} refusals ending "${hint}"`);
  }
  return found[0] as string;
}

export function sentWithCode(code: string): string {
  const found = refusalCorpus.filter((one) => one.startsWith(`${code}:`));
  if (found.length !== 1) {
    throw new Error(`the refusal corpus holds ${found.length} refusals with code "${code}"`);
  }
  return found[0] as string;
}
