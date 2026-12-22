import type ts from "typescript";
import type { CssDeclaration, CssStatement } from "./css";
import type { Hidden } from "./style-writes";
import type { ThemeTokens } from "./theme-tokens";

/** A declaration a rule reads: one a class compiles to, a stylesheet's own, or the theme's. */
export interface RuleDeclaration extends Pick<CssDeclaration, "property" | "value" | "context"> {
  /** The class it compiles from, variants included; undefined for a stylesheet's own. A class's
   *  value has its theme fallbacks taken out (`withoutFallbacks`), unless the class writes an
   *  arbitrary value or property, whose text is the class's own. */
  readonly className: string | undefined;
  /** `theme` for a declaration of a stylesheet that defines the theme's tokens, which a rule may
   *  read as a definition rather than a use. */
  readonly source: "class" | "stylesheet" | "theme";
}

/** What a script rule refuses: the node it stands at, and the text the finding names. */
interface ScriptFinding {
  readonly at: ts.Node;
  readonly text: string;
}

/** The default export of a rule file `rules/<name>.ts`, whose name is the rule's. Each hook the
 *  rule has reads one kind of source; the engine calls it on every item of that kind. */
export interface DesignRule {
  /** What the rule asks for, printed with each of its findings. */
  readonly says: string;
  /** Whether a compiled class's declaration, or a stylesheet's, breaks the rule. */
  readonly declaration?: (declaration: RuleDeclaration, tokens: ThemeTokens) => boolean;
  /** Whether a stylesheet's at-rule that ends in `;` breaks the rule. */
  readonly statement?: (statement: CssStatement) => boolean;
  /** What a script's node breaks of the rule. */
  readonly script?: (node: ts.Node) => readonly ScriptFinding[];
  /** What a script breaks after TypeScript resolves its imports. Findings refer to `source`. */
  readonly typedScript?: (
    source: ts.SourceFile,
    checker: ts.TypeChecker
  ) => Iterable<ScriptFinding>;
  /** Whether a style write breaks the rule: a key with the CSS properties it may set, or how the
   *  write hides them (`style-writes.ts`), and whether its value is a design value rather than a
   *  reading of the page (`design-value.ts`). */
  readonly styleWrite?: (key: string, sets: readonly string[] | Hidden, design: boolean) => boolean;
}
