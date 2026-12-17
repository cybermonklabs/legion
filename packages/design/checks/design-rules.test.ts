import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type DesignViolation, designRuleNames, designViolations, themeTokens } from "./index";

// The design rules over small files written here, compiled against a stylesheet that imports
// Tailwind and the package's theme beside three colour tokens of its own, as an app's does. Each
// row names a file, its text and the rules its findings break, in order.

const STYLESHEET = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);

const PLACED: readonly [string, string, readonly string[]][] = [
  ["scale.tsx", '<div className="p-4 pl-indent gap-2 m-auto -mt-px space-x-reverse" />;', []],
  ["arbitrary-padding.tsx", '<div className="p-[13px]" />;', ["spacing"]],
  ["half-step.tsx", '<div className="gap-1.5" />;', ["spacing"]],
  ["off-step.tsx", '<div className="p-5" />;', ["spacing"]],
  ["safe-area.tsx", '<div className="pb-[env(safe-area-inset-bottom)]" />;', []],
  ["insets.tsx", '<div className="top-full left-1/2 inset-0 -top-1" />;', []],
  ["inset-off-step.tsx", '<div className="bottom-14" />;', ["spacing"]],
  [
    "runtime-choice.tsx",
    'export const Pad = ({ wide }: { wide: boolean }) => <div className={wide ? "p-[13px]" : "p-[15px]"} />;',
    ["spacing", "spacing"],
  ],
  [
    "type-scale.tsx",
    '<p className="text-xs text-sm text-xl leading-prose font-normal font-medium font-semibold" />;',
    [],
  ],
  ["type-size.tsx", '<p className="text-lg" />;', ["type"]],
  ["type-weight.tsx", '<p className="font-bold" />;', ["type"]],
  ["type-leading.tsx", '<p className="leading-6" />;', ["type"]],
  ["type-case.tsx", '<p className="uppercase" />;', ["type"]],
  ["corners.tsx", '<div className="rounded-xs rounded-md rounded-lg rounded-none" />;', []],
  ["corner-xl.tsx", '<div className="rounded-xl" />;', ["radius"]],
  ["corner-bare.tsx", '<div className="rounded" />;', ["radius"]],
  ["dot.tsx", '<span className="size-2 rounded-full" />;', []],
  ["label.tsx", '<span className="rounded-full px-2 text-xs" />;', []],
  ["round.tsx", '<span className="rounded-full" />;', ["round"]],
  ["layer.tsx", '<div className="z-(--layer-popup)" />;', []],
  ["layer-number.tsx", '<div className="z-50" />;', ["layer"]],
  ["layer.css", ".a { z-index: var(--layer-modal); }\n.b { z-index: 10; }", ["layer"]],
  ["raw-class.tsx", '<div className="bg-[#fff]" />;', ["raw"]],
  ["raw-name.tsx", '<div className="text-[red]" />;', ["raw"]],
  ["raw.css", ".a { color: #fff; }", ["raw"]],
  ["tokens.tsx", '<div className="bg-surface text-text" />;', []],
  ["token-opacity.tsx", '<div className="bg-surface/50" />;', []],
  ["palette.tsx", '<div className="bg-red-500" />;', ["outside"]],
  ["palette.css", ".a { color: var(--color-red-500); }", ["outside"]],
  ["focus.tsx", '<a className="outline-focus focus-visible:ring-focus" />;', []],
  ["focus-ring.tsx", '<a className="focus-visible:ring-surface" />;', ["focus"]],
  ["focus-outline.css", ".a:focus-visible { outline: 2px solid var(--color-surface); }", ["focus"]],
  ["control.tsx", '<button className="h-7 md:h-9 min-h-11" />;', []],
  ["control-height.tsx", '<button className="h-8" />;', ["height"]],
  ["check.tsx", '<input type="checkbox" className="size-4" />;', []],
  ["check-size.tsx", '<input type="checkbox" className="size-5" />;', ["height"]],
  ["apply.css", ".a { @apply p-4; }", ["apply"]],
  ["style-key.tsx", '<div style={{ color: "red" }} />;', ["style"]],
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the row's text is source that writes a template.
  ["style-place.tsx", "<div style={{ transform: `translateY(${y}px)` }} />;", []],
  ["style-prop.tsx", "<div style={look} />;", ["styleProp"]],
  ["style-text.ts", 'el.setAttribute("style", "color: red");', ["styleText"]],
  ["style-name.ts", 'el.style[name] = "red";', ["styleName"]],
  ["style-tag.tsx", "<style>{css}</style>;", ["styleTag"]],
  [
    "definitions.css",
    "@theme {\n  --color-paper: #fff;\n}\n:root {\n  --color-ink: #000;\n}\n.a { --edge: #ccc; }",
    ["raw"],
  ],
  [
    "allowed.tsx",
    '// design-allow spacing: the Inbox list keeps its structural minimum\n<div className="p-[13px]" />;',
    [],
  ],
  [
    "allowed-other-rule.tsx",
    '// design-allow type: words\n<div className="p-[13px]" />;',
    ["spacing"],
  ],
  [
    "allowed-no-reason.tsx",
    '// design-allow spacing: -\n<div className="p-[13px]" />;',
    ["design-allow", "spacing"],
  ],
];

let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(
    PLACED.map(([path, text]) => ({ path, text })),
    theme,
    STYLESHEET
  );
}, 60_000);

test.each(PLACED)("%s: %s", (path, _text, rules) => {
  const broken = found.filter((violation) => violation.file === path);
  expect(broken.map((violation) => violation.rule).sort()).toEqual([...rules].sort());
});

test("a finding names the file, the line and the class or text that breaks the rule", () => {
  expect(found.filter((violation) => violation.file === "allowed-other-rule.tsx")).toEqual([
    {
      file: "allowed-other-rule.tsx",
      line: 2,
      text: "p-[13px]",
      rule: "spacing",
      says: expect.any(String),
    },
  ]);
});

test("every rule of the rules directory has a row that breaks it", async () => {
  const names = await designRuleNames();
  expect(names.length).toBeGreaterThan(0);
  const broken = new Set(PLACED.flatMap(([, , rules]) => rules));
  expect(names.filter((name) => !broken.has(name))).toEqual([]);
});
