import { join } from "node:path";
import { SHELL_CLASS_FUNCTION_BRANCHES } from "@legion/design/checks/class-branches";
import type { DesignApp } from "@legion/design/checks/design-app";

const source = join(import.meta.dir, "../src");
const CHIP_EXCEPTIONS = [
  {
    file: "features/issue-page/IssueContents.tsx",
    text: "aria-pressed={focusBranch}",
    reason: "The contents panel's Focus branch switch is a switch with a knob, not a chip.",
  },
] as const;
const API_QUERY_EXCEPTIONS = [
  {
    file: "features/artifacts/ArtifactHeader.tsx",
    text: `\`\${url}?download=true\``,
    reason: "The artifact version download requests the Dispatch API, not a page.",
  },
  {
    file: "features/issue/GitHubLink.tsx",
    text: `api.githubRest(\`\${path}\${separator}per_page=\${pageSize}&page=\${page}\`)`,
    reason: "The pagination parameters belong to a GitHub API request, not a page.",
  },
  {
    file: "features/issue/GitHubLink.tsx",
    text: `\`\${repositoryPath}/actions/runs?head_sha=\${headSHA}\``,
    reason: "The workflow runs path is a GitHub API request URL, not a page.",
  },
] as const;
const ADDRESS_FEATURES = [
  "agents",
  "architecture",
  "artifacts",
  "delivery",
  "inbox",
  "priorities",
  "project",
  "search",
];
const localSwatch = (symbol: string) => ({
  file: join(source, "theme/palette.ts"),
  symbol,
  reason: "The issue page owns this swatch in both schemes.",
});
export const designApp: DesignApp = {
  sourceRoots: [source, join(import.meta.dir, "../../e2e")],
  testRoots: [join(import.meta.dir, "../../e2e")],
  stylesheet: join(source, "styles.css"),
  assetRoots: [join(import.meta.dir, "../public")],
  classModules: [
    join(source, "theme/shell-classes.ts"),
    join(source, "theme/classes.ts"),
    join(source, "features/issue-page/page-looks.ts"),
  ],
  builtDir: join(import.meta.dir, "../dist"),
  functionBranches: [SHELL_CLASS_FUNCTION_BRANCHES],
  exemptions: {
    rawColorDirectories: [join(source, "theme")],
    literalFiles: [join(source, "theme/palette.ts")],
    tokenExcludeRoots: [join(import.meta.dir, "../../e2e")],
    // checkboxAccent sets accent-color, not text. disclosureButtonText uses TEXT_DISABLED's
    // WCAG-exempt resting shade for a non-active control (SC 1.4.11).
    textIdentifiers: ["checkboxAccent", "disclosureButtonText"],
    // The asymmetric error-code-block pair reuses primary text on surface in light and danger
    // callout text in dark, so it needs no third contrast registration.
    pairs: ["errorCodeBlockText|errorCodeBlockBg"],
    chip: CHIP_EXCEPTIONS,
    apiQueries: API_QUERY_EXCEPTIONS,
    addressFeatures: ADDRESS_FEATURES,
    controlRoots: [join(source, "features")],
    swatchModules: [join(source, "theme/palette.ts")],
    structural: [
      {
        file: join(source, "features/issue/parent-status/ParentStatusDialog.tsx"),
        original: join(import.meta.dir, "../../../design/src/components/ConfirmDialog.tsx"),
        reason:
          "the parent-status dialog keeps its own markup, as every feature dialog does; it shares the confirm dialog's frame",
      },
      {
        file: join(import.meta.dir, "../../e2e/foot-probe.ts"),
        original: join(import.meta.dir, "../../../design/src/hooks/useFootInset.ts"),
        reason:
          "the browser probe repeats the foot-inset measurement inside the page, which Playwright evaluates with no import of the package",
      },
    ],
  },
  minimums: {
    rawColors: 20,
    themeTokens: 500,
    contrast: 20,
    components: 20,
    backgrounds: 15,
    texts: 30,
    registeredPairs: 20,
    controls: 200,
    classes: 50,
  },
  local: [
    localSwatch("PAGE_PAPER"),
    {
      file: join(source, "features/inbox/inbox-row.ts"),
      symbol: "ROW_SELECTOR",
      reason: "A product row selector that shares the package name, not a copy.",
    },
    {
      file: join(source, "features/issue-page/shared-controls-fixture.tsx"),
      symbol: "colourOf",
      reason: "classifies utility names in a test fixture; draws no colour",
    },
    ...[
      "PAGE_INK",
      "PAGE_WORDS",
      "PAGE_MUTED",
      "PAGE_QUIET",
      "PAGE_LINE",
      "PAGE_HAIR",
      "PAGE_PANE",
      "PAGE_MARK",
      "PAGE_GUIDE",
      "PAGE_BULLET",
      "PAGE_QUESTION",
      "PAGE_QUESTION_TINT",
      "PAGE_PERSON_TINT",
      "PAGE_DECISION",
      "PAGE_DECISION_TINT",
      "PAGE_STATEMENT",
      "PAGE_STATEMENT_TINT",
      "PAGE_CHECK",
      "PAGE_CHECK_TINT",
      "PAGE_STEP",
      "PAGE_STEP_TINT",
      "PAGE_CHILD",
      "PAGE_CHILD_TINT",
      "PAGE_LENS",
      "PAGE_LENS_TINT",
      "PAGE_AGENT",
      "PAGE_ISSUE",
      "PAGE_WAITING",
      "PAGE_WAITING_TINT",
      "PAGE_WAITING_TEXT",
      "PAGE_PASSED",
      "PAGE_FAILED",
      "PAGE_NOT_RUN",
      "PAGE_IN_PROGRESS",
      "ICON_RAIL_TEXT",
      "ICON_RAIL_ACCENT",
      "ICON_RAIL_ACTIVE",
    ].map(localSwatch),
    {
      file: join(source, "styles.css"),
      selector: "@theme",
      reason:
        "Dispatch owns its feature and page tokens; shared token overrides are still refused.",
    },
    {
      file: join(source, "styles.css"),
      selector: "@theme static",
      reason: "Dispatch owns its chart and presence tokens.",
    },
    {
      file: join(source, "styles.css"),
      selector: "@media (prefers-color-scheme: dark) { :root }",
      reason: "Dispatch owns its feature and page tokens' dark values.",
    },
  ],
};
