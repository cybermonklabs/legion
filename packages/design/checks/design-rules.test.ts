import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { type DesignViolation, designRuleNames, designViolations, themeTokens } from "./index";

// The design rules over small files written here, compiled against a stylesheet that imports
// Tailwind and the package's theme beside three colour tokens of its own, as an app's does. Each
// row names a file, its text and the rules its findings break.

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
  ["control.tsx", '<button className="h-9 md:h-7 min-h-11" />;', ["nativeControl"]],
  ["control-height.tsx", '<button className="h-8" />;', ["height", "nativeControl"]],
  ["check.tsx", '<input type="checkbox" className="size-4" />;', ["nativeControl"]],
  ["check-size.tsx", '<input type="checkbox" className="size-5" />;', ["height", "nativeControl"]],
  ["native-select.tsx", "<select>{options}</select>;", ["nativeControl"]],
  ["drawn-menu.tsx", '<div role="menu" />;', ["dialog"]],
  [
    "native-input.tsx",
    '<input type={kind} />;\n<input type={"hidden"} />;\n<input type="file" />;',
    ["nativeControl"],
  ],
  [
    "native-made.ts",
    'document.createElement("button");\ndocument.createElement("div");',
    ["nativeControl"],
  ],
  [
    "native-made-bare.ts",
    'import { createElement } from "react";\ncreateElement("button", null);',
    ["nativeControl"],
  ],
  [
    "free-element.tsx",
    `import type { ReactNode } from "react";
export const Card = ({ badge }: { badge: ReactNode }) => <div>{badge}</div>;`,
    ["freeElement"],
  ],
  ["render-element.tsx", '<Trigger render={<button type="button" />} />;', []],
  ["render-function.tsx", "<Trigger render={(props) => <input {...props} />} />;", []],
  ["render-inner.tsx", "<Trigger render={<span><button /></span>} />;", ["nativeControl"]],
  [
    "render-returned.tsx",
    "<Trigger render={(props) => {\n  if (wide) return <button {...props} />;\n  return open ? <input {...props} /> : (<textarea {...props} />);\n}} />;",
    [],
  ],
  [
    "render-held.tsx",
    "<Trigger render={(props) => {\n  const inner = <button />;\n  return <span {...props}>{inner}</span>;\n}} />;",
    ["nativeControl"],
  ],
  [
    "render-mapped.tsx",
    "<Trigger render={() => items.map((item) => <input key={item} />)} />;",
    ["nativeControl"],
  ],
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
    ["token", "raw", "token", "raw", "raw"],
  ],
  ["theme-source.css", ":root {\n  --color-ink: #000;\n}\n.a { padding: 13px; }", ["spacing"]],
  [
    "spacing.css",
    ".a { padding: 13px; margin: 0 auto; gap: 8px; }\n.b { padding: 6px 12px; top: 50%; }",
    ["spacing", "spacing"],
  ],
  [
    "type.css",
    ".a { font-size: 15px; line-height: 19px; text-transform: uppercase; font-weight: 600; }",
    ["type", "type", "type"],
  ],
  ["font-face.css", "@font-face { font-family: X; font-weight: 100 900; }", []],
  [
    "arbitrary-property.tsx",
    '<div className="[padding:13px] [gap:6px] [margin-top:5px] [padding:8px]" />;',
    ["spacing", "spacing", "spacing"],
  ],
  [
    "token-class.tsx",
    '<div className="[--spacing:3.25px] p-4 [--radius-md:13px] rounded-md" />;',
    ["token", "token"],
  ],
  [
    "token.css",
    ":root { --layer-popup: 50; }\n@theme { --radius-md: 13px; }\n.v { --spacing: 3.25px; }",
    ["token", "token", "token"],
  ],
  [
    "built-class.tsx",
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the row's text is source that writes a template.
    "export const Pad = ({ wide }: { wide: boolean }) => <div className={`p-${wide ? 5 : 7}`} />;",
    ["classBuilt"],
  ],
  ["built-join.tsx", '<div className={["gap", "1.5"].join("-")} />;', ["classBuilt"]],
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the row's text is source that writes a template.
  ["built-whole.tsx", "<div className={`${base} p-4`} />;", []],
  [
    "keyframes.css",
    "@keyframes k {\n  to { background-color: #ff0000; z-index: 50; }\n}",
    ["raw", "layer"],
  ],
  ["env-fallback.tsx", '<div className="p-[env(nothing,13px)]" />;', ["spacing"]],
  [
    "style-alias.ts",
    'const s = el.style;\ns.padding = "13px";\ns.zIndex = "50";',
    ["style", "style"],
  ],
  ["tw-fallback.tsx", '<div className="bg-(--tw-x,#f00)" />;', ["raw"]],
  [
    "svg-fill.tsx",
    '<svg><rect fill="#123456" stroke="red" /><path fill="currentColor" stroke="none" /></svg>;',
    ["raw", "raw"],
  ],
  ["canvas.ts", 'ctx.fillStyle = "#123456";\nctx.strokeStyle = colour;', ["raw"]],
  ["style-element.ts", 'const tag = document.createElement("style");', ["styleTag"]],
  [
    "size.tsx",
    '<div className="w-[137px] size-[18px] w-64 w-px max-w-md w-1/2 h-[calc(100vh-56px)]" />;',
    ["size", "size", "size"],
  ],
  [
    "size-steps.tsx",
    '<div className="w-80 h-96 min-w-64 w-[calc(var(--spacing)*80)] w-4 h-7 size-5 min-h-11 h-10 min-w-45" />;',
    ["size", "size", "size", "size"],
  ],
  [
    "size.css",
    ".a { width: 16px; max-width: calc(100% - 24px); }\n.b { width: calc(var(--spacing) * 80); }",
    ["size"],
  ],
  ["size-max.css", ".a { max-width: 180px; min-width: 180px; }", ["size"]],
  ["size-var.tsx", '<div className="[--pw:320px] w-(--pw) [--edge:1px]" />;', ["size"]],
  ["size-var.css", ".x { --probe-w: 20rem; width: var(--probe-w); --gap-zero: 0; }", ["size"]],
  [
    "size-fallback.tsx",
    '<div className="w-(--nope,320px) w-[calc(var(--x)+300px)] max-w-[max(var(--x),320px)]" />;',
    ["size", "size", "size"],
  ],
  [
    "size-fallback.css",
    ".a { width: var(--nope, 320px); min-width: calc(var(--bar) + 2px); }",
    ["size", "size"],
  ],
  [
    "size-room-var.tsx",
    '<div className="w-(--container-md) min-h-(--copy-box) h-[calc(100dvh-var(--x,0px))] max-w-md" />;',
    [],
  ],
  [
    "safe-area-var.css",
    ".e { --sab: env(safe-area-inset-bottom, 0px); --far: env(safe-area-inset-top, 13px); }",
    ["size"],
  ],
  ["tw-var.tsx", '<div className="[--tw-pw:320px] w-(--tw-pw) ring-offset-2" />;', ["size"]],
  ["tw-var.css", ".t { --tw-gap: 20rem; }", ["size"]],
  ["svg-path.tsx", 'const P = { image: "M2 3 h12 v10 h-12 Z" };\n<path d="M1 1 h-14 v2" />;', []],
  [
    "comment-class.tsx",
    '// a w-80 column\n/* h-96 */\n<div className="p-4">{/* min-w-64 */}</div>;',
    [],
  ],
  ["star-consts.ts", "export const STAR = 13;", []],
  ["star-index.ts", 'export * from "./star-consts";', []],
  [
    "star-use.tsx",
    'import { STAR } from "./star-index";\n<div style={{ padding: STAR }} />;',
    ["style"],
  ],
  ["textarea.tsx", '<textarea className="h-8" />;', ["nativeControl"]],
  [
    "hand-header.tsx",
    'import { Button } from "@legion/design/ui";\n<header><h3>Card title</h3><span><Button>Open</Button></span></header>;',
    ["handHeader"],
  ],
  [
    "path-like-class.tsx",
    '<div className="m-5 h-10 z-50" />;\nconst classes = "m-5 -mt-3";',
    ["layer", "spacing", "spacing"],
  ],
  ["path-like-hr.tsx", '<hr className="m-5" />;', ["spacing"]],
  ["path-like-size.tsx", '<div className="m-5 h-12" />;', ["size", "spacing"]],
  ["path-like-cn.ts", 'cn("m-2.5", "p-4");', ["spacing"]],
  ["path-like-decimal.tsx", '<div className="m-1.5" />;\n<path d="M1.5.5 h2" />;', ["spacing"]],
  ["dot-cn.ts", 'cn("size-2", "rounded-full");', []],
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the row's text is source that writes a template.
  ["measured.ts", "el.style.height = `${viewport.height}px`;\nel.style.top = rect.top + 'px';", []],
  [
    "style-choice.tsx",
    "<div style={{ padding: wide ? 13 : 15, zIndex: 5 }} />;",
    ["style", "style"],
  ],
  ["probe-consts.ts", "export const PAD = 13;\nexport const PADS = { s: 13, l: 15 } as const;", []],
  [
    "imported-const.tsx",
    'import { PAD, PADS as P } from "./probe-consts";\n<div style={{ padding: PAD, margin: P.l }} />;',
    ["style", "style"],
  ],
  [
    "member-const.tsx",
    "const BASE = 13;\nconst PADS = { s: BASE, l: BASE } as const;\n<div style={{ padding: PADS.s, margin: PADS[k] }} />;",
    ["style", "style"],
  ],
  [
    "arithmetic.ts",
    'el.style.padding = 13 + "px";\nconst GAP = 13;\nel.style.gap = GAP + GAP + "px";',
    ["style", "style"],
  ],
  [
    "cleared.ts",
    'el.style.paddingBottom = "";\nel.style.padding = open ? 13 : "";\nel.style.margin = null;\nel.style.gap = undefined;',
    ["style"],
  ],
  [
    "measured-table.ts",
    "const sizes = { a: el.offsetHeight };\nel.style.height = sizes.a + 'px';\nel.style.width = sizes[k];",
    [],
  ],
  [
    "mark-in-string.tsx",
    'const s = "// design-allow spacing: a reason";\n<div className="p-[13px]" />;',
    ["spacing"],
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
    STYLESHEET,
    ["theme-source.css"]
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

test("a native control's finding names the package's control to use", () => {
  expect(
    found
      .filter(({ rule }) => rule === "nativeControl")
      .filter(({ file }) =>
        [
          "native-select.tsx",
          "native-made.ts",
          "native-made-bare.ts",
          "render-held.tsx",
          "render-mapped.tsx",
          "check.tsx",
        ].includes(file)
      )
      .map(({ file, line, text }) => [file, line, text])
      .sort(([one], [other]) => String(one).localeCompare(String(other)))
  ).toEqual([
    ["check.tsx", 1, "<input>: use Input, Checkbox, Radio or Switch"],
    ["native-made-bare.ts", 2, "<button>: use Button or IconButton"],
    ["native-made.ts", 1, "<button>: use Button or IconButton"],
    ["native-select.tsx", 1, "<select>: use Select"],
    ["render-held.tsx", 2, "<button>: use Button or IconButton"],
    ["render-mapped.tsx", 1, "<input>: use Input, Checkbox, Radio or Switch"],
  ]);
});

test("every rule of the rules directory has a row that breaks it", async () => {
  const names = await designRuleNames();
  expect(names.length).toBeGreaterThan(0);
  const broken = new Set(PLACED.flatMap(([, , rules]) => rules));
  expect(names.filter((name) => !broken.has(name))).toEqual([]);
});

test("a stylesheet that gives the classes no utility is UNKNOWN, not clean", async () => {
  await expect(
    designViolations(
      [{ path: "box.tsx", text: '<div className="p-5" />;' }],
      theme,
      join(import.meta.dir, "fixtures/no-utilities.css")
    )
  ).rejects.toThrow(/compiled no utility/);
});
