import { readFileSync } from "node:fs";
import { join } from "node:path";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "@legion/design/checks";

const STYLES_CSS = readFileSync(join(import.meta.dir, "../styles.css"), "utf8");

export const PAGE_PALETTE = '[data-palette="page"]';

export function rolesSetBy(prelude: string): string[] {
  const block = topLevelBlocks(withoutComments(STYLES_CSS)).find(
    (rule) => rule.prelude === prelude
  );
  if (block === undefined) throw new Error(`styles.css has no rule ${prelude}`);
  return ruleDeclarations(block.body).map(({ property }) => property.replace("--color-", ""));
}
