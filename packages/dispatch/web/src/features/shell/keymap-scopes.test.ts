import type { KeymapScope } from "@legion/design/shell/keymap";
import "./keymap-scopes";

// Compiled by the test program alongside the app's scope augmentation.
const scopes: KeymapScope[] = [
  "global",
  "dialog",
  "inbox",
  "project",
  "architecture",
  "board",
  "delivery",
  "issue",
  "document",
  "agents",
  "agent-live",
  "answers",
  "ask",
];
// @ts-expect-error Dispatch has not declared this scope.
const undeclared: KeymapScope = "undeclared-dispatch-scope";
void scopes;
void undeclared;
