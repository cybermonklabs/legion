import type ts from "typescript";
import type { CssDeclaration, CssStatement } from "./css";
import type { Hidden } from "./style-writes";
import type { ThemeTokens } from "./theme-tokens";

export interface RuleDeclaration extends Pick<CssDeclaration, "property" | "value" | "context"> {
  readonly className: string | undefined;
  readonly source: "class" | "stylesheet" | "theme";
}

interface ScriptFinding {
  readonly at: ts.Node;
  readonly text: string;
}

export interface DesignRule {
  readonly says: string;
  readonly declaration?: (declaration: RuleDeclaration, tokens: ThemeTokens) => boolean;
  readonly statement?: (statement: CssStatement) => boolean;
  readonly script?: (node: ts.Node) => readonly ScriptFinding[];
  readonly typedScript?: (
    source: ts.SourceFile,
    checker: ts.TypeChecker
  ) => Iterable<ScriptFinding>;
  readonly styleWrite?: (key: string, sets: readonly string[] | Hidden, design: boolean) => boolean;
}
