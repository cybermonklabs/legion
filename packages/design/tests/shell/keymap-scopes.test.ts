import type { KeymapScope } from "@legion/design/shell/keymap";

declare module "@legion/design/shell/keymap" {
  interface KeymapScopes {
    "sample-app": true;
  }
}

// The owning TypeScript program checks both assignments; Bun cannot prove this contract.
const valid: KeymapScope[] = ["global", "dialog", "sample-app"];
// @ts-expect-error An app must declare a scope before it binds that scope.
const undeclared: KeymapScope = "scope-not-declared-by-an-app";
void valid;
void undeclared;
