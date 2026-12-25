import { ruleDeclarations, topLevelBlocks, withoutComments } from "@legion/design/checks";

export function dispatchInterUnicodeRange(css: string): string {
  for (const { body, prelude } of topLevelBlocks(withoutComments(css))) {
    if (prelude !== "@font-face") continue;
    const declarations = ruleDeclarations(body);
    const family = declarations.find(({ property }) => property === "font-family")?.value;
    if (family?.replace(/^(["'])(.*)\1$/, "$2") !== "Dispatch Inter") continue;
    const range = declarations.find(({ property }) => property === "unicode-range")?.value.trim();
    if (!range) throw new Error("The Dispatch Inter face has no unicode-range");
    return range.split(/\s*,\s*/).join(",");
  }
  throw new Error("The stylesheet has no Dispatch Inter face");
}

if (import.meta.main) {
  console.log(dispatchInterUnicodeRange(await Bun.stdin.text()));
}
