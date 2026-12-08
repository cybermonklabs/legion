import { join } from "node:path";
import type { DesignApp } from "@legion/design/checks/design-app";
import { inputClasses } from "@legion/design/theme/shell-classes";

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
  functionBranches: [
    {
      inputClasses: [
        ["true", inputClasses(true)],
        ["false", inputClasses(false)],
      ],
    },
  ],
  exemptions: {
    rawColorDirectories: [join(source, "theme")],
    literalFiles: [join(source, "theme/palette.ts")],
    tokenExcludeRoots: [join(import.meta.dir, "../../e2e")],
    textIdentifiers: ["checkboxAccent", "disclosureButtonText"],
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
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_PAPER",
      reason: "The issue page owns this swatch in both schemes.",
    },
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
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_INK",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_WORDS",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_MUTED",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_QUIET",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_LINE",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_HAIR",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_PANE",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_MARK",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_GUIDE",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_BULLET",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_QUESTION",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_QUESTION_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_PERSON_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_DECISION",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_DECISION_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_STATEMENT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_STATEMENT_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_CHECK",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_CHECK_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_STEP",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_STEP_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_CHILD",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_CHILD_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_LENS",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_LENS_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_AGENT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_ISSUE",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_WAITING",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_WAITING_TINT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_WAITING_TEXT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_PASSED",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_FAILED",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_NOT_RUN",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "PAGE_IN_PROGRESS",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "ICON_RAIL_TEXT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "ICON_RAIL_ACCENT",
      reason: "The issue page owns this swatch in both schemes.",
    },
    {
      file: join(source, "theme/palette.ts"),
      symbol: "ICON_RAIL_ACTIVE",
      reason: "The issue page owns this swatch in both schemes.",
    },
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
