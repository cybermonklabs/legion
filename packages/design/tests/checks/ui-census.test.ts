import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  formatCensusReport,
  formatLintLines,
  runUiCensus,
  type UiCensusOptions,
} from "../../src/checks/ui-census";
import * as rules from "../../src/checks/ui-rules";

const scratch = temporaryDirectories("design-ui-census-");

function census(
  files: Readonly<Record<string, string>>,
  options: Omit<UiCensusOptions, "roots" | "baseDir"> = {}
) {
  const root = scratch();
  for (const [file, source] of Object.entries(files)) {
    const path = join(root, file);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, source);
  }
  return runUiCensus({
    roots: [root],
    baseDir: root,
    designSourceDir: join(root, "packages/design/src"),
    ...options,
  });
}

test("a hand-written chip and its pixel padding keep their file and line", () => {
  const result = census({
    "editor/chip.tsx": [
      "export function ChipLike() {",
      '  return <button aria-pressed={on} className="rounded-full p-[7px]" />;',
      "}",
    ].join("\n"),
  });
  expect(result.items).toContainEqual({
    rule: "control",
    file: "editor/chip.tsx",
    line: 2,
    what: "native <button> control",
  });
  expect(result.items).toContainEqual({
    rule: "value",
    file: "editor/chip.tsx",
    line: 2,
    what: "arbitrary value p-[7px]",
  });
});

describe("free-element props", () => {
  test.each([
    "ReactNode",
    "ReactElement",
    "JSX.Element",
    "React.ReactNode",
    "React.ReactElement",
    "React.JSX.Element",
    "(ReactNode | undefined | null | false)",
    "() => ReactNode",
    "(active: boolean) => (ReactElement | null)",
    "string | ReactNode",
    "ReactElement | string",
    "number | (() => ReactNode) | undefined",
  ])("a drawn prop typed %s is free, but children is not", (type) => {
    const result = census({
      "props.tsx": `interface CardProps { drawn: ${type}; children: ${type}; }`,
    });
    expect(result.counts).toEqual({ control: 0, value: 0, free: 1 });
    expect(result.items[0]).toMatchObject({ rule: "free", file: "props.tsx", line: 1 });
  });

  test("type aliases and inline component parameters expose their drawn props", () => {
    const result = census({
      "props.tsx": [
        "type CardProps = { icon: ReactElement; children?: ReactNode };",
        "function Inline({ label }: { label: JSX.Element; children?: ReactNode }) { return label; }",
        "const Arrow = ({ draw }: { draw: () => ReactNode }) => draw();",
        "interface CardSlots { heading: ReactNode; }",
        "function Card(props: CardSlots) { return props.heading; }",
      ].join("\n"),
    });
    expect(result.counts.free).toBe(4);
    expect(result.items.map(({ line }) => line)).toEqual([1, 2, 3, 4]);
  });

  test("a method, a component and an alias of a free type are free, through imports and re-exports", () => {
    const result = census({
      "app/ask-text.tsx": [
        'import type { ReactNode } from "react";',
        "export type AskTextRenderer = (text: string) => ReactNode;",
      ].join("\n"),
      "app/renderers.ts": [
        'export type { AskTextRenderer as Renderer } from "./ask-text";',
        'export * from "./slots";',
      ].join("\n"),
      "app/slots.ts": "export interface Slot { (open: boolean): JSX.Element }",
      "packages/design/src/components/labels.ts": [
        'import type { ReactNode } from "react";',
        "export type Label = string | ReactNode;",
      ].join("\n"),
      "app/Card.tsx": [
        'import type { ReactNode as Node } from "react";',
        'import type { AskTextRenderer } from "./ask-text";',
        'import type { Renderer, Slot } from "./renderers";',
        'import type { Label } from "@legion/design/components/labels";',
        "type Fill = (content: Node) => Node;",
        "interface CardProps {",
        "  renderText: AskTextRenderer;",
        "  renderAgain?: Renderer;",
        "  slot: Slot;",
        "  label: Label;",
        "  fill: Fill | undefined;",
        "  views: Readonly<Record<string, (() => Node) | undefined>>;",
        "  draw(): Node;",
        "  icon: ComponentType<{ open: boolean }>;",
        "  loop: Loop;",
        "  again: Again;",
        "  rootRef: (element: HTMLDivElement | null) => void | (() => void);",
        "  words: Words;",
        "}",
        "type Words = string;",
        "type Loop = Again | Node;",
        "type Again = Loop;",
      ].join("\n"),
    });
    expect(result.items.map(({ file, line, what }) => `${file}:${line} ${what}`)).toEqual(
      [
        "renderText",
        "renderAgain",
        "slot",
        "label",
        "fill",
        "views",
        "draw",
        "icon",
        "loop",
        "again",
      ].map((prop, index) => `app/Card.tsx:${7 + index} free-element prop ${prop}`)
    );
  });

  test("Bundler .js imports resolve required project declarations", () => {
    const result = census({
      "app/renderer.ts": "export type Renderer = () => React.ReactNode;",
      "app/Card.tsx": [
        'import type { Renderer } from "./renderer.js";',
        "interface CardProps { slot: Renderer }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "app/Card.tsx", line: 2, what: "free-element prop slot" },
    ]);
  });

  test("an inline import type names a free type by its module, React's or the project's", () => {
    const result = census({
      "app/renderer.ts": [
        "export type Renderer = () => React.ReactNode;",
        "export type Count = number;",
      ].join("\n"),
      "app/Card.tsx": [
        "interface CardProps {",
        '  node: import("react").ReactNode;',
        '  element?: import("react").JSX.Element;',
        '  slot: import("./renderer").Renderer;',
        '  views: Array<import("react").ReactElement>;',
        '  count: import("./renderer").Count;',
        '  ref: import("react").RefObject<HTMLDivElement>;',
        "}",
      ].join("\n"),
    });
    expect(result.items.map(({ file, line, what }) => `${file}:${line} ${what}`)).toEqual(
      ["node", "element", "slot", "views"].map(
        (prop, index) => `app/Card.tsx:${2 + index} free-element prop ${prop}`
      )
    );
  });

  test("configured paths and workspace exports resolve required project declarations", () => {
    const result = census({
      "package.json": JSON.stringify({ private: true, workspaces: ["packages/*"] }),
      "tsconfig.json": JSON.stringify({
        compilerOptions: {
          module: "ESNext",
          moduleResolution: "Bundler",
          paths: { "~/*": ["./app/*"] },
        },
      }),
      "packages/kit/package.json": JSON.stringify({
        name: "@fixture/kit",
        exports: { "./renderer": { types: "./src/renderer.ts" } },
      }),
      "packages/kit/src/renderer.ts": "export type Renderer = () => React.ReactNode;",
      "app/types.ts": 'export type { Renderer } from "@fixture/kit/renderer";',
      "app/Card.tsx": [
        'import type { Renderer as PathRenderer } from "~/types";',
        'import type { Renderer as WorkspaceRenderer } from "@fixture/kit/renderer";',
        "interface CardProps {",
        "  path: PathRenderer;",
        "  workspace: WorkspaceRenderer;",
        "}",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "app/Card.tsx", line: 4, what: "free-element prop path" },
      { rule: "free", file: "app/Card.tsx", line: 5, what: "free-element prop workspace" },
    ]);
  });

  test("an unread required project declaration fails at its import instead of passing as nonfree", () => {
    const result = census({
      "tsconfig.json": JSON.stringify({
        compilerOptions: { paths: { "~/*": ["./app/*"] } },
      }),
      "app/data.ts": "export type Present = string;",
      "app/Card.tsx": [
        'import type { Renderer } from "./missing.js";',
        'import type { Absent } from "./data";',
        'import type { Slot } from "~/missing";',
        'import type { Data } from "outside-data";',
        "interface CardProps {",
        "  first: Renderer;",
        "  second: Renderer;",
        "  absent: Absent;",
        "  path: Slot;",
        "  data: Data;",
        "}",
      ].join("\n"),
    });
    expect(result.counts).toEqual({ control: 0, value: 0, free: 3 });
    expect(result.items).toEqual([
      {
        rule: "free",
        file: "app/Card.tsx",
        line: 1,
        what: 'unread required project declaration Renderer from "./missing.js"',
      },
      {
        rule: "free",
        file: "app/Card.tsx",
        line: 2,
        what: 'unread required project declaration Absent from "./data"',
      },
      {
        rule: "free",
        file: "app/Card.tsx",
        line: 3,
        what: 'unread required project declaration Slot from "~/missing"',
      },
    ]);
    expect(formatLintLines(result)[0]).toBe(
      'app/Card.tsx:1 free unread required project declaration Renderer from "./missing.js"'
    );
  });

  test("an unread project declaration used as component props also fails", () => {
    const result = census({
      "Card.tsx": [
        'import type { Options } from "./missing.js";',
        "function Card(props: Options) { return null }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      {
        rule: "free",
        file: "Card.tsx",
        line: 1,
        what: 'unread required project declaration Options from "./missing.js"',
      },
    ]);
  });

  test("an unread project declaration after a free union member reports its barrel location", () => {
    const result = census({
      "types.ts": 'export type { Missing as Renderer } from "./missing.js";',
      "Card.tsx": [
        'import type { Renderer } from "./types";',
        "interface CardProps { slot: React.ReactNode | Renderer }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "Card.tsx", line: 2, what: "free-element prop slot" },
      {
        rule: "free",
        file: "types.ts",
        line: 1,
        what: 'unread required project declaration Missing from "./missing.js"',
      },
    ]);
  });

  test("props identity follows a local alias to its original declaration", () => {
    const result = census({
      "Card.tsx": [
        "interface Slots { slot: React.ReactNode; children?: React.ReactNode }",
        "type CardProps = Slots;",
        "function Card(props: CardProps) { return <>{props.slot}</> }",
        "function AnotherCard(props: CardProps) { return <>{props.slot}</> }",
        "interface Data { ignored: React.ReactNode }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "Card.tsx", line: 1, what: "free-element prop slot" },
    ]);
  });

  test("props identity crosses project imports and inherited interfaces once", () => {
    const result = census({
      "shared/base.ts": [
        "export interface Base {",
        "  badge: React.ReactElement;",
        "  children?: React.ReactNode;",
        "}",
      ].join("\n"),
      "shared/options.ts": [
        'import type { Base } from "./base";',
        "export interface Options extends Base {",
        "  slot: React.ReactNode;",
        "}",
      ].join("\n"),
      "app/Card.tsx": [
        'import type { Options } from "../shared/options.js";',
        "interface CardProps extends Options {}",
        "type OtherOptions = Options;",
        "function Card(props: CardProps) { return <>{props.slot}</> }",
        "function AnotherCard(props: OtherOptions) { return <>{props.badge}</> }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "shared/base.ts", line: 2, what: "free-element prop badge" },
      { rule: "free", file: "shared/options.ts", line: 3, what: "free-element prop slot" },
    ]);
  });

  test("a default-imported project renderer interface is a free prop", () => {
    const result = census({
      "renderer.ts": "export default interface Renderer { (): React.ReactNode }",
      "Card.tsx": [
        'import Renderer from "./renderer";',
        "interface CardProps { slot: Renderer }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "Card.tsx", line: 2, what: "free-element prop slot" },
    ]);
  });

  test("a React type re-exported under a project barrel name stays free", () => {
    const result = census({
      "types.ts": 'export type { ReactNode as Slot } from "react";',
      "Card.tsx": [
        'import type { Slot } from "./types";',
        "interface CardProps { slot: Slot; children?: Slot }",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "Card.tsx", line: 2, what: "free-element prop slot" },
    ]);
  });

  test.each([
    "[() => React.ReactNode]",
    "[draw: () => React.ReactNode]",
    "[(() => React.ReactNode)?]",
    "[draw?: () => React.ReactNode]",
    "[...Array<() => React.ReactNode>]",
    "[...draw: Array<() => React.ReactNode>]",
    "readonly [draw: () => React.ReactNode]",
  ])("a tuple renderer container %s is a free prop", (type) => {
    const result = census({
      "Card.tsx": [
        "interface CardProps {",
        `  views: ${type};`,
        `  children?: ${type};`,
        "  data: [string, number?];",
        "}",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "Card.tsx", line: 2, what: "free-element prop views" },
    ]);
  });

  test("local and imported data bindings shadow import-free React type names", () => {
    const result = census({
      "data.ts": ['export type ReactNode = "note" | "task";', "export type FC = string;"].join(
        "\n"
      ),
      "Card.tsx": [
        'import type { FC } from "./data";',
        'import type * as React from "./data";',
        'type ElementType = "note" | "task";',
        "type ReactElement = string;",
        "interface CardProps {",
        "  kind: ElementType;",
        "  component: FC;",
        "  text: ReactElement;",
        "  value: React.ReactNode;",
        "  drawn: JSX.Element;",
        "}",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      { rule: "free", file: "Card.tsx", line: 10, what: "free-element prop drawn" },
    ]);
  });

  test("nested renderer container: two components that take one named object holding a node", () => {
    const result = census({
      "app/Composer.tsx": [
        'import type { ReactNode } from "react";',
        "interface SharedControls {",
        "  readonly body: string;",
        "  readonly deliveryNotices: ReactNode;",
        "  readonly sending: boolean;",
        "}",
        "function OutlineControls({ controls }: {",
        "  readonly controls: SharedControls;",
        "}) { return controls.deliveryNotices; }",
        "function ComposerControls({ controls, title }: {",
        "  readonly controls: SharedControls;",
        "  readonly title: string;",
        "}) { return title ? controls.deliveryNotices : null; }",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Composer.tsx:8 free free-element prop controls",
      "app/Composer.tsx:11 free free-element prop controls",
    ]);
  });

  test("nested renderer container: an object-literal alias and a method that returns a node", () => {
    const result = census({
      "app/Card.tsx": [
        'import type { ReactElement, ReactNode } from "react";',
        "type Looks = { readonly tone: string; readonly badge: ReactElement };",
        "interface Actions {",
        "  readonly id: string;",
        "  draw(open: boolean): ReactNode;",
        "}",
        "interface CardProps {",
        "  looks: Looks;",
        "  actions: Actions;",
        "  tone: string;",
        "}",
        "export function Card(props: CardProps) { return props.actions.draw(true); }",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Card.tsx:8 free free-element prop looks",
      "app/Card.tsx:9 free free-element prop actions",
    ]);
  });

  test("nested renderer container: index signatures and getters hold nodes, setters and callbacks take them", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        "interface Slots { readonly [name: string]: ReactNode }",
        "interface Labels { get heading(): ReactNode }",
        "interface Words { readonly [name: string]: string }",
        "interface Sinks {",
        "  set heading(value: ReactNode);",
        "  take(node: ReactNode): void;",
        "  readonly onDraw: (node: ReactNode) => void;",
        "}",
        "interface PanelProps {",
        "  slots: Slots;",
        "  labels: Labels;",
        "  words: Words;",
        "  sinks: Sinks;",
        "  inline: { readonly [name: string]: ReactNode };",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:11 free free-element prop slots",
      "app/Panel.tsx:12 free free-element prop labels",
      "app/Panel.tsx:15 free free-element prop inline",
    ]);
  });

  test("nested renderer container: a named object reached through re-exports, aliases and a readonly array", () => {
    const result = census({
      "app/look.ts": [
        'import type { ReactNode } from "react";',
        "export interface OutlineKind {",
        "  readonly kind: string;",
        "  readonly label: ReactNode;",
        "}",
        "export interface OutlineLook {",
        "  readonly names: readonly string[];",
        "  readonly kinds: readonly OutlineKind[];",
        "}",
      ].join("\n"),
      "app/shared.ts": [
        'export type { OutlineLook as Look } from "./look";',
        'export * from "./look";',
      ].join("\n"),
      "app/Outline.tsx": [
        'import type { Look, OutlineKind } from "./shared";',
        'import type { OutlineLook } from "./look.js";',
        "type Neutral = OutlineLook;",
        "interface OutlineProps {",
        "  outline: Look;",
        "  again: Neutral;",
        "  many: ReadonlyArray<OutlineLook>;",
        "  kind: OutlineKind;",
        "  names: readonly string[];",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Outline.tsx:5 free free-element prop outline",
      "app/Outline.tsx:6 free free-element prop again",
      "app/Outline.tsx:7 free free-element prop many",
      "app/Outline.tsx:8 free free-element prop kind",
    ]);
  });

  test("nested renderer container: only a component's own children is exempt, not a prop that wraps children", () => {
    const result = census({
      "app/Frame.tsx": [
        'import type { ReactNode } from "react";',
        "interface Wrapper { readonly children: ReactNode }",
        "interface FrameProps {",
        "  children?: ReactNode;",
        "  slot: Wrapper;",
        "  inline: { readonly children: ReactNode };",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Frame.tsx:5 free free-element prop slot",
      "app/Frame.tsx:6 free free-element prop inline",
    ]);
  });

  test("nested renderer container: object cycles count by their members, whichever is read first", () => {
    const findings = (members: readonly string[]) => {
      const result = census({
        "app/Tree.tsx": [
          'import type { ReactNode } from "react";',
          "interface Tree { readonly label: ReactNode; readonly parent?: Branch }",
          "interface Branch { readonly tree: Tree; readonly items: readonly Branch[] }",
          "interface Entry { readonly name: string; readonly next?: Link }",
          "interface Link { readonly entry: Entry; readonly links: readonly Link[] }",
          "interface TreeProps {",
          ...members,
          "}",
        ].join("\n"),
      });
      return formatLintLines(result);
    };
    const nodeFirst = ["branch: Branch;", "tree: Tree;", "entry: Entry;", "link: Link;"];
    expect(findings(nodeFirst)).toEqual([
      "app/Tree.tsx:7 free free-element prop branch",
      "app/Tree.tsx:8 free free-element prop tree",
    ]);
    const dataFirst = ["link: Link;", "entry: Entry;", "tree: Tree;", "branch: Branch;"];
    expect(findings(dataFirst)).toEqual([
      "app/Tree.tsx:9 free free-element prop tree",
      "app/Tree.tsx:10 free free-element prop branch",
    ]);
  });

  test("nested renderer container: a required project declaration after a node member still fails at its import", () => {
    const result = census({
      "app/parts.ts": [
        'import type { ReactNode } from "react";',
        'import type { Missing } from "./missing.js";',
        "export interface Parts {",
        "  readonly heading: ReactNode;",
        "  readonly rest: Missing;",
        "}",
      ].join("\n"),
      "app/Card.tsx": [
        'import type { Parts } from "./parts";',
        "interface CardProps { parts: Parts }",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Card.tsx:2 free free-element prop parts",
      'app/parts.ts:2 free unread required project declaration Missing from "./missing.js"',
    ]);
  });

  test("nested renderer container: data, handlers, host refs, intrinsic props, unused data and hook inputs are not free", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ComponentProps, ReactNode, RefObject } from "react";',
        "interface Meta { readonly id: string; readonly tags: readonly string[]; at?: Date }",
        "interface Handlers {",
        "  attach(element: HTMLDivElement | null): void | (() => void);",
        "  readonly stop: () => void;",
        "  readonly box: RefObject<HTMLDivElement | null>;",
        '  readonly fieldset: ComponentProps<"fieldset">;',
        "}",
        "interface Drawn { readonly notice: ReactNode }",
        "interface Unused { readonly drawn: Drawn }",
        "function useDraft(options: { readonly drawn: Drawn }) { return options.drawn; }",
        "const usePanel = (drawn: Drawn) => drawn.notice;",
        "interface PanelProps {",
        "  meta: Meta;",
        "  handlers: Handlers;",
        "}",
        "export function Panel(props: PanelProps) { return props.meta.id; }",
      ].join("\n"),
    });
    expect(result.items).toEqual([]);
  });
});

test("a plain button in an editor module is a control", () => {
  const result = census({
    "editor/insert-menu.tsx": "export const Insert = () => <button>Insert</button>;",
  });
  expect(result.counts).toEqual({ control: 1, value: 0, free: 0 });
  expect(result.items[0]?.file).toBe("editor/insert-menu.tsx");
});

test.each([
  'wide ? "10px" : "18px"',
  "wide ? 10 : 18",
  'wide ? measured : "18px"',
  'wide ? "10px" : measured',
  "rect.bottom + 4",
  "y - 8",
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literal this is.
  "`${rect.bottom + 4}px`",
  "-8",
  "`10px`",
])("literal inline style %s is counted", (expression) => {
  const result = census({
    "style.tsx": `export const Box = () => <div style={{ padding: ${expression} }} />;`,
  });
  expect(result.counts).toEqual({ control: 0, value: 1, free: 0 });
});

test("measured viewport height, selection positions, and unit suffixes remain runtime values", () => {
  const result = census({
    "measure.tsx": [
      "export const Box = () => <div style={{",
      "  height: viewportHeight,",
      "  top: rect.top,",
      "  left: selection[0],",
      "  padding: measurePadding(),",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literal this is.
      "  gap: `${gap}px`,",
      "  margin: offset,",
      "}} />;",
    ].join("\n"),
  });
  expect(result.items).toEqual([]);
});

test.each([
  '"0"',
  '"0px"',
  "0",
  '"auto"',
  '"none"',
  '"inherit"',
  '"transparent"',
  '"currentColor"',
  '"var(--space-2)"',
])("inline style token or reset %s is allowed", (value) => {
  expect(
    census({ "style.tsx": `export const Box = () => <div style={{ padding: ${value} }} />;` }).items
  ).toEqual([]);
});

test.each([
  "bg-[#ff0000]",
  "text-red-500",
  "bg-slate-100",
  "border-gray-300",
  "bg-white",
  "text-black",
  "p-5",
  "px-1.5",
  "gap-5",
  "m-10",
  "space-x-7",
  "inset-12",
  "top-0.5",
  "p-[1rem]",
  "m-[2em]",
  "bg-[rgb(255,0,0)]",
  "text-[hsl(0,100%,50%)]",
  "bg-[oklch(0.5_0.2_20)]",
  "bg-[oklab(0.5_0.2_0.1)]",
  "bg-[color:red]",
  "text-xs",
  "text-sm",
  "text-base",
  "text-lg",
  "text-xl",
  "text-2xl",
  "text-9xl",
  "text-[var(--size)]",
  "leading-tight",
  "leading-5",
  "leading-[var(--line-height)]",
  "rounded",
  "rounded-sm",
  "rounded-md",
  "rounded-lg",
  "rounded-xl",
  "rounded-2xl",
  "rounded-3xl",
  "rounded-t-md",
  "rounded-[var(--radius)]",
  "z-10",
  "z-[300]",
  "hover:focus:p-5",
  "dark:bg-red-500/50",
  "bg-[var(--anything)]",
  "bg-(--anything)",
  "bg-[var(--color-unknown)]",
  "text-[var(--color-unknown)]",
  "border-(--color-unknown)",
  "z-[var(--z-random)]",
])("class utility %s is off the shared scale", (utility) => {
  const result = census({
    "classes.tsx": `export const Box = () => <div className=${JSON.stringify(utility)} />;`,
  });
  expect(result.counts).toEqual({ control: 0, value: 1, free: 0 });
});

test("sheet roles, scale steps, named text, radius, and layer utilities are allowed", () => {
  const classes = [
    ...rules.UI_SPACING_STEPS.map((step) => `p-${step}`),
    ...rules.UI_TEXT_STYLES,
    ...rules.UI_RADII,
    ...rules.UI_LAYERS,
    ...rules.UI_SHEET_COLOR_ROLES.map((role) => `bg-${role}`),
    "m-auto",
    "top-px",
    "text-text/70",
    "bg-transparent",
    "border-current",
    "text-inherit",
    "text-left",
    "text-center",
    "text-right",
    "text-justify",
    "text-wrap",
    "text-nowrap",
    "text-ellipsis",
    "text-clip",
    "text-balance",
    "text-pretty",
    "border",
    "border-0",
    "border-2",
    "border-4",
    "border-t",
    "border-b",
    "border-l",
    "border-r",
    "border-x",
    "border-y",
    "border-solid",
    "border-dashed",
    "border-dotted",
    "border-none",
    "border-collapse",
    "bg-none",
    "bg-clip-text",
    "bg-cover",
    "bg-contain",
    "bg-center",
    "bg-no-repeat",
    "bg-fixed",
    "bg-local",
    "bg-scroll",
    "bg-gradient-to-r",
    "bg-linear-to-b",
    "z-[var(--z-popup)]",
    "z-[var(--z-modal)]",
    "z-[var(--z-popup-modal)]",
    "z-[var(--z-notice)]",
    "bg-[var(--color-surface)]",
    "bg-(--color-primary)/50",
    "text-[var(--color-text)]",
    "border-(--color-border-strong)",
  ].join(" ");
  expect(
    census({
      "classes.tsx": `export const Box = () => <div className=${JSON.stringify(classes)} />;`,
    }).items
  ).toEqual([]);
});

test("class attributes, templates, cn, clsx, and class-building branches share the rules", () => {
  const result = census({
    "classes.tsx": [
      'const padding = wide ? "p-5" : "p-4";',
      'const appearance = cn("text-red-500", enabled && "gap-5");',
      'const shape = clsx({ "rounded-md": active });',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literal this is.
      'export const Box = () => <div class="m-10" className={`${padding} ${appearance} ${shape} bg-white`} />;',
    ].join("\n"),
  });
  expect(result.counts.value).toBe(6);
  expect(result.items.map(({ line }) => line)).toEqual([1, 2, 2, 3, 4, 4]);
});

describe("header composition", () => {
  test.each([
    "<Person /><Time />",
    "<AgentName /><Timestamp />",
    "<PersonForm /><TimeForm />",
    "<Chip><AgentName /><Timestamp /></Chip>",
  ])("a byline outside a foundation header is counted: %s", (byline) => {
    const result = census({
      "card.tsx": `import { Person, Time, AgentName, Timestamp, PersonForm, TimeForm, Chip } from "@legion/design"; export function Card() { return <div>${byline}</div>; }`,
    });
    expect(result.counts).toEqual({ control: 1, value: 0, free: 0 });
    expect(result.headerComponents).toEqual([{ component: "Card", file: "card.tsx" }]);
    expect(result.items[0]?.what).toContain("byline");
  });

  test.each(["CardHeader", "Row", "ItemRow", "Attribution", "AttributionForm"])(
    "%s owns its byline",
    (wrapper) => {
      expect(
        census({
          "card.tsx": `import { ${wrapper}, Person, Time } from "@legion/design"; export const Card = () => <${wrapper}><Person /><Time /></${wrapper}>;`,
        }).items
      ).toEqual([]);
    }
  );

  test("a required header entry must render CardHeader or Row", () => {
    const result = census(
      { "features/card.tsx": "export function Card() { return <section>Body</section>; }" },
      {
        headerCards: [
          {
            component: "Card",
            file: "features/card.tsx",
            composition: "card",
            places: ["who", "time"],
            states: ["idle"],
          },
        ],
      }
    );
    expect(result.counts.control).toBe(1);
    expect(result.items[0]).toMatchObject({ rule: "control", file: "features/card.tsx", line: 1 });
    expect(result.items[0]?.what).toContain("Card");
  });

  test("a missing required file or component is not silently dropped", () => {
    const result = census(
      {
        "card.tsx":
          'import { CardHeader } from "@legion/design"; export const Other = () => <CardHeader />;',
      },
      {
        headerCards: [
          { component: "Card", file: "missing.tsx", composition: "row", places: [], states: [] },
        ],
      }
    );
    expect(result.items).toEqual([
      {
        rule: "control",
        file: "missing.tsx",
        line: 1,
        what: "required header Card in missing.tsx renders no CardHeader or Row",
      },
    ]);
  });

  test("required entries match a relative file suffix and accept ItemRow", () => {
    const result = census(
      {
        "web/src/card.tsx":
          'import { ItemRow } from "@legion/design"; export const Card = () => <ItemRow />;',
      },
      {
        headerCards: [
          { component: "Card", file: "src/card.tsx", composition: "row", places: [], states: [] },
        ],
      }
    );
    expect(result.items).toEqual([]);
  });

  test.each([
    "<header><Attribution /></header>",
    "<h2><AttributionForm /></h2>",
    '<div role="banner"><Attribution /></div>',
    '<div role="heading"><Attribution /></div>',
    "<section><h3>Title</h3><Attribution /></section>",
    '<section><div role="heading">Title</div><Attribution /></section>',
    "<article><div><h3>Title</h3></div><div><span><Attribution /></span></div></article>",
    "<Wrapper><Fragment><Title /></Fragment><Wrapper><AttributionForm /></Wrapper></Wrapper>",
    "<div><div data-title>Title</div><div><Attribution /></div></div>",
    '<section><div className="card-title">Title</div><Attribution /></section>',
  ])("unlisted Attribution in a header context is counted: %s", (body) => {
    const result = census({
      "card.tsx": `import { Attribution, AttributionForm } from "@legion/design"; export const UnlistedCard = () => ${body};`,
    });
    expect(result.counts.control).toBe(1);
    expect(result.items[0]?.what).toContain("Attribution in a header context");
    expect(result.headerComponents).toEqual([{ component: "UnlistedCard", file: "card.tsx" }]);
  });

  test.each([...rules.UI_HEADER_SIBLING_COMPONENTS])(
    "Attribution beside %s through wrappers is a header",
    (sibling) => {
      const result = census({
        "card.tsx": `import { Attribution, ${sibling} } from "@legion/design"; export const Card = () => <section><div><${sibling} /></div><div><span><Attribution /></span></div></section>;`,
      });
      expect(result.counts.control).toBe(1);
      expect(result.items[0]?.what).toContain("Attribution in a header context");
    }
  );

  test("Attribution beside a native header action is counted", () => {
    const result = census({
      "card.tsx":
        'import { Attribution } from "@legion/design"; export const Card = () => <section><div><button /></div><div><Attribution /></div></section>;',
    });
    expect(
      result.items.filter(({ what }) => what.includes("Attribution in a header context"))
    ).toHaveLength(1);
  });

  test("table attribution, deletion, retraction, and attribution chips are not headers", () => {
    const result = census({
      "attribution.tsx": [
        'import { Attribution, AttributionForm, Chip, CardHeader, Row, IssueLink } from "@legion/design";',
        "export function MovedThere() { return <table><tr><td><Attribution /></td><td><IssueLink /></td></tr></table>; }",
        "export const DeletedBody = () => <p>Deleted <Attribution /></p>;",
        "export const RetractedBody = function () { return <div>Retracted <span><AttributionForm /></span></div>; };",
        "export const BylineChip = () => <header><Chip><Attribution /></Chip></header>;",
        "export const Header = () => <CardHeader><Title /><Attribution /></CardHeader>;",
        "export const HeaderRow = () => <Row><Title /><AttributionForm /></Row>;",
      ].join("\n"),
    });
    expect(result.items).toEqual([]);
  });

  test("header and tooltip inventories name their actual components", () => {
    const result = census(
      {
        "headers.tsx": [
          'import { CardHeader as H, Row as R, Tooltip as T, Attribution as A, Person as P, Time as Clock } from "@legion/design";',
          'import * as Design from "@legion/design";',
          "export function Card() { return <H><T /></H>; }",
          "export const ARow = () => <R />;",
          "export const AnotherRow = function () { return <Design.ItemRow />; };",
          "export function Body() { return <div />; }",
          "export const Tip = () => <Design.Tooltip />;",
          "export const Byline = () => <A><P /><Clock /></A>;",
        ].join("\n"),
      },
      {
        headerCards: [
          { component: "Card", file: "headers.tsx", composition: "card", places: [], states: [] },
        ],
      }
    );
    expect(result.items).toEqual([]);
    expect(result.headerComponents).toEqual([
      { component: "Card", file: "headers.tsx" },
      { component: "ARow", file: "headers.tsx" },
      { component: "AnotherRow", file: "headers.tsx" },
    ]);
    expect(result.tooltipComponents).toEqual([
      { component: "Card", file: "headers.tsx" },
      { component: "Tip", file: "headers.tsx" },
    ]);
  });

  test("a tooltip drawn in a hook, a render helper or a module's column table is that caller's", () => {
    const result = census({
      "columns.tsx": [
        'import { Tooltip } from "@legion/design";',
        "export function usePRColumns() {",
        '  return [{ cell: () => <Tooltip content="Checks"><span>3</span></Tooltip> }];',
        "}",
        "function renderCellData(value: string) {",
        "  return <Tooltip content={value}><span>{value}</span></Tooltip>;",
        "}",
        'export const COLUMNS = [{ cell: () => <Tooltip content="Place"><span>1</span></Tooltip> }];',
        'export function Table() { return <Tooltip content="Rows"><span>{renderCellData("a")}</span></Tooltip>; }',
      ].join("\n"),
    });
    expect(result.tooltipComponents).toEqual([
      { component: "usePRColumns", file: "columns.tsx" },
      { component: "renderCellData", file: "columns.tsx" },
      { component: "COLUMNS", file: "columns.tsx" },
      { component: "Table", file: "columns.tsx" },
    ]);
  });

  test("local namesakes cannot satisfy headerCards or conceal a legacy header from the inventory", () => {
    const result = census(
      {
        "local.tsx": [
          'import { Person, Time } from "@legion/design";',
          "function CardHeader({ children }) { return <div>{children}</div>; }",
          "function Tooltip() { return <span />; }",
          "export function Card() { return <CardHeader><Person /><Time /><Tooltip /></CardHeader>; }",
        ].join("\n"),
      },
      {
        headerCards: [
          { component: "Card", file: "local.tsx", composition: "card", places: [], states: [] },
        ],
      }
    );
    expect(result.headerComponents).toEqual([{ component: "Card", file: "local.tsx" }]);
    expect(result.tooltipComponents).toEqual([]);
    expect(result.counts).toEqual({ control: 2, value: 0, free: 0 });
    expect(result.items.map(({ what }) => what)).toEqual([
      "person and time byline outside CardHeader, Row, or Attribution",
      "required header Card in local.tsx renders no CardHeader or Row",
    ]);
  });

  test("a local Attribution namesake does not protect a byline", () => {
    const result = census({
      "local.tsx": [
        'import { Person, Time } from "@legion/design";',
        "function Attribution({ children }) { return <div>{children}</div>; }",
        "export const Byline = () => <Attribution><Person /><Time /></Attribution>;",
      ].join("\n"),
    });
    expect(result.counts.control).toBe(1);
    expect(result.items[0]?.what).toContain("byline");
  });

  test("aliased person and time imports still identify a byline outside a foundation header", () => {
    const result = census({
      "byline.tsx": [
        'import { Person as P, Time as Clock } from "@legion/design";',
        "export const Byline = () => <div><P /><Clock /></div>;",
      ].join("\n"),
    });
    expect(result.counts.control).toBe(1);
    expect(result.headerComponents).toEqual([{ component: "Byline", file: "byline.tsx" }]);
    expect(result.items[0]?.what).toContain("byline");
  });

  test("subpath default imports resolve to foundation components", () => {
    const result = census(
      {
        "default.tsx": [
          'import H from "@legion/design/components/CardHeader";',
          'import Tip from "@legion/design/components/Tooltip";',
          'import Input from "@legion/design/components/Field";',
          'import { ComposerPrimitive } from "@assistant-ui/react";',
          "export const Card = () => <H><Tip /><ComposerPrimitive.Input asChild><Input /></ComposerPrimitive.Input></H>;",
        ].join("\n"),
      },
      {
        headerCards: [
          { component: "Card", file: "default.tsx", composition: "card", places: [], states: [] },
        ],
      }
    );
    expect(result.items).toEqual([]);
    expect(result.headerComponents).toEqual([{ component: "Card", file: "default.tsx" }]);
    expect(result.tooltipComponents).toEqual([{ component: "Card", file: "default.tsx" }]);
  });
});

test("the app's one feature theme directly after tokens.css declares allowed colors", () => {
  const result = census(
    {
      "app.css": [
        '@import "@legion/design/css/tokens.css";',
        "/* Feature colors, not a second token table. */",
        "@theme static {",
        "  --color-delivery-ready: oklch(0.7 0.1 120);",
        "  color: red;",
        "}",
        "@media (prefers-color-scheme: dark) {",
        "  :root { --color-delivery-ready: oklch(0.6 0.1 120); }",
        "}",
        ".notice { color: var(--color-delivery-ready); }",
      ].join("\n"),
      "feature.tsx":
        'export const Feature = () => <div className="bg-delivery-ready text-delivery-ready/70 border-delivery-ready bg-[var(--color-delivery-ready)] text-(--color-delivery-ready)" />;',
    },
    { stylesheet: "app.css" }
  );
  expect(result.items).toEqual([]);
});

test("consecutive theme blocks supply feature colors and are all masked until the first other rule", () => {
  const result = census(
    {
      "app.css": [
        '@import "@legion/design/css/tokens.css";',
        "@theme { --color-feature: red; padding: 5px; }",
        "/* A second feature-token block. */",
        "@theme static { --color-ready: blue; margin: 3px; }",
        ".body { padding: 5px; }",
        "@theme { --color-later: green; margin: 3px; }",
      ].join("\n"),
      "feature.tsx":
        'export const Feature = () => <div className="bg-feature bg-ready bg-later bg-[var(--color-ready)]" />;',
    },
    { stylesheet: "app.css" }
  );
  expect(result.items.map(({ file, line, what }) => ({ file, line, what }))).toEqual([
    { file: "app.css", line: 5, what: "literal CSS padding: 5px" },
    { file: "app.css", line: 6, what: "literal CSS margin: 3px" },
    { file: "feature.tsx", line: 1, what: "non-sheet color bg-later" },
  ]);
});

test("tokens declared after an intervening rule are not feature tokens", () => {
  const result = census(
    {
      "app.css":
        '@import "../design/tokens.css"; .body { display: block; } @theme { --color-later: red; }',
      "feature.tsx": 'export const Feature = () => <div className="bg-later" />;',
    },
    { stylesheet: "app.css" }
  );
  expect(result.counts.value).toBe(1);
});

test("a missing optional stylesheet does not prevent scanning", () => {
  expect(
    census({ "body.tsx": "export const Body = () => <div />;" }, { stylesheet: "missing.css" })
      .items
  ).toEqual([]);
});

test("CSS literals retain accurate one-based lines, while token layers and variable calculations pass", () => {
  const result = census({
    "feature.css": [
      ".popup {",
      "  /* popup position */",
      "  z-index: 300;",
      "  padding: 5px;",
      "  color: #fff;",
      "}",
      "@media (min-width: 600px) {",
      "  .other {",
      "    z-index: var(--z-popup);",
      "    padding: calc(var(--space-2) + var(--space-4));",
      "    top: calc(var(--top) + 4px);",
      "  }",
      "}",
    ].join("\n"),
  });
  expect(result.items.map(({ rule, line }) => ({ rule, line }))).toEqual([
    { rule: "value", line: 3 },
    { rule: "value", line: 4 },
    { rule: "value", line: 5 },
    { rule: "value", line: 11 },
  ]);
});

test.each([
  "0",
  "0px",
  "auto",
  "inherit",
  "initial",
  "unset",
  "none",
  "transparent",
  "currentColor",
  "var(--space-2)",
])("CSS reset or token %s is allowed", (value) => {
  expect(census({ "feature.css": `.box { padding: ${value}; }` }).items).toEqual([]);
});

test("CSS var fallbacks must themselves name no literal", () => {
  const result = census({
    "fallbacks.css": [
      ".bad {",
      "  padding: var(--space, 10px);",
      "  color: var(--color, #ff0000);",
      "  margin: var(--space, var(--other, 2px));",
      "  top: calc(var(--top, 4px) + var(--offset));",
      "}",
      ".good {",
      "  padding: var(--space, 0);",
      "  color: var(--color, transparent);",
      "  margin: var(--space, var(--other));",
      "  gap: var(--space, var(--other, 0));",
      "  top: calc(var(--top, 0) + var(--offset));",
      "}",
    ].join("\n"),
  });
  expect(result.items.map(({ line, rule }) => ({ line, rule }))).toEqual([
    { line: 2, rule: "value" },
    { line: 3, rule: "value" },
    { line: 4, rule: "value" },
    { line: 5, rule: "value" },
  ]);
});

test("browser environment measurements keep literal fallbacks and offsets counted", () => {
  const result = census({
    "good.css": [
      ".box {",
      "  padding: calc(var(--space-4) + env(safe-area-inset-bottom, 0px));",
      "  bottom: calc(env(safe-area-inset-bottom) - var(--space-1));",
      "  margin: var(--space-2) env(safe-area-inset-right);",
      "}",
    ].join("\n"),
    "good.tsx":
      'export const Box = () => <div style={{ padding: "calc(env(safe-area-inset-bottom) + var(--space-1))", margin: "env(safe-area-inset-left, 0)" }} />;',
    "bad-fallback.css": ".box { padding: env(safe-area-inset-bottom, 7px); }",
    "bad-nested.css": ".box { margin: env(safe-area-inset-bottom, var(--gap, 7px)); }",
    "bad-offset.css": ".box { bottom: calc(env(safe-area-inset-bottom) + 7px); }",
    "bad-style.tsx":
      'export const Box = () => <div style={{ bottom: "env(safe-area-inset-bottom, 7px)" }} />;',
  });
  expect(result.items.map(({ file }) => file)).toEqual([
    "bad-fallback.css",
    "bad-nested.css",
    "bad-offset.css",
    "bad-style.tsx",
  ]);
});

test("CSS token bounds keep literal arguments counted", () => {
  const result = census({
    "good.css": [
      ".box {",
      "  font-size: max(var(--size-input-font-min), var(--design-type-size));",
      "  padding: min(var(--space-2), var(--space-4));",
      "  gap: clamp(var(--space-1), env(safe-area-inset-bottom), var(--space-4));",
      "}",
    ].join("\n"),
    "bad-max.css": ".box { font-size: max(var(--size-input-font-min), 17px); }",
    "bad-min.css": ".box { padding: min(var(--space-2), 7px); }",
    "bad-clamp.css": ".box { gap: clamp(var(--space-1), 7px, var(--space-4)); }",
  });
  expect(result.items.map(({ file }) => file)).toEqual([
    "bad-clamp.css",
    "bad-max.css",
    "bad-min.css",
  ]);
});

test("hidden inputs and content lists do not create controls", () => {
  const result = census({
    "content.tsx":
      'export const Content = () => <><input type="hidden" /><input type="file" hidden /><ul><li>One</li></ul><ol><li>Two</li></ol></>;',
  });
  expect(result.items).toEqual([]);
});

test.each([
  'open ? "menu" : "listbox"',
  'open && "menu"',
  'role || "combobox"',
  'role ?? "dialog"',
])("runtime role branches are controls: %s", (role) => {
  const result = census({ "roles.tsx": `export const Body = () => <div role={${role}} />;` });
  expect(result.counts.control).toBe(1);
});

test.each([...rules.UI_CONTROL_TAGS])("native %s is a control", (tag) => {
  expect(census({ "native.tsx": `export const Body = () => <${tag} />;` }).counts.control).toBe(1);
});

test.each([...rules.UI_CONTROL_ROLES])("role %s is a control", (role) => {
  expect(
    census({ "roles.tsx": `export const Body = () => <div role="${role}" />;` }).counts.control
  ).toBe(1);
});

test("popover and intrinsic title attributes are native controls", () => {
  const result = census({
    "native.tsx":
      'import { Tooltip } from "@legion/design"; export const Body = () => <><div popover /><span title="Tooltip" /><Tooltip title="Foundation" /></>;',
  });
  expect(result.counts.control).toBe(2);
});

test("DOM-created controls and roles are counted", () => {
  const result = census({
    "editor/insert-menu.ts": [
      'const button = document.createElement("button");',
      'button.setAttribute("role", "menu");',
      'document.createElementNS("http://www.w3.org/1999/xhtml", "select");',
    ].join("\n"),
  });
  expect(result.counts.control).toBe(3);
  expect(result.items.map(({ line }) => line)).toEqual([1, 2, 3]);
});

test("DOM inputs hidden in the same block are exempt, but another block cannot hide one", () => {
  const result = census({
    "inputs.ts": [
      "function upload() {",
      '  const input = document.createElement("input");',
      '  input.type = "file";',
      "  input.hidden = true;",
      "}",
      "function hidden() {",
      '  const input = document.createElement("input");',
      '  input.type = "hidden";',
      "}",
      "function visible() {",
      '  const input = document.createElement("input");',
      "  if (later) { input.hidden = true; }",
      "}",
    ].join("\n"),
  });
  expect(result.counts.control).toBe(1);
  expect(result.items[0]?.line).toBe(11);
});

test("assistant-ui primitives need an imported foundation child or render prop", () => {
  const result = census({
    "assistant.tsx": [
      'import { AssistantRuntimeProvider, ComposerPrimitive, ThreadPrimitive, Unstable_TriggerPopover, MessagePrimitive as Message } from "@assistant-ui/react";',
      'import { Field, Surface } from "@legion/design";',
      'import * as Design from "@legion/design";',
      "function LocalInput() { return <div />; }",
      "export const Composer = () => <>",
      "  <ComposerPrimitive.Input />",
      "  <ComposerPrimitive.Input asChild><LocalInput /></ComposerPrimitive.Input>",
      "  <ComposerPrimitive.Input asChild><Field /></ComposerPrimitive.Input>",
      "  <ComposerPrimitive.Input asChild><Design.Field /></ComposerPrimitive.Input>",
      "  <ComposerPrimitive.Input asChild><input /></ComposerPrimitive.Input>",
      "  <ComposerPrimitive.Input render={<Field />} />",
      "  <ComposerPrimitive.Send render={() => <Surface />} />",
      "  <ComposerPrimitive.Input render={<LocalInput />} />",
      "  <ComposerPrimitive.Input render={<ComposerPrimitive.Cancel />} />",
      "  <Unstable_TriggerPopover />",
      "  <Unstable_TriggerPopover.Trigger />",
      "  <ComposerPrimitive.Unstable_TriggerPopover.HighlightedItem />",
      "  <AssistantRuntimeProvider runtime={runtime}>",
      "    <ThreadPrimitive.Root><ThreadPrimitive.Viewport><ThreadPrimitive.Messages /></ThreadPrimitive.Viewport></ThreadPrimitive.Root>",
      "    <Message.Root><Message.Parts /></Message.Root>",
      "    <ComposerPrimitive.Root />",
      "  </AssistantRuntimeProvider>",
      "</>;",
    ].join("\n"),
  });
  expect(result.items.map(({ line }) => line)).toEqual([6, 7, 10, 10, 13, 14, 14]);
  expect(result.counts.control).toBe(7);
});

test("assistant-ui cannot delegate rendering to a capitalized third-party component", () => {
  const result = census({
    "third-party.tsx": [
      'import { ComposerPrimitive } from "@assistant-ui/react";',
      'import { Field } from "another-library";',
      "export const Composer = () => <ComposerPrimitive.Input asChild><Field /></ComposerPrimitive.Input>;",
    ].join("\n"),
  });
  expect(result.counts.control).toBe(1);
  expect(result.items[0]?.line).toBe(3);
});

test("only the specified library and test files are excluded; in-build source is scanned", () => {
  const bad = 'export const Bad = () => <button className="p-5" />;';
  const result = census({
    "packages/design/src/private.tsx": bad,
    "packages/design/css/private.css": ".box { padding: 5px; }",
    "web/button.test.tsx": bad,
    "web/button.spec.ts": 'document.createElement("button");',
    "web/button.e2e.ts": 'document.createElement("button");',
    "web/button.coverage.ts": 'document.createElement("button");',
    "web/__tests__/button.tsx": bad,
    "web/button-fixture.tsx": bad,
    "web/fixture-button.ts": 'document.createElement("button");',
    "packages/proof-editor/tests/button.tsx": bad,
    "web/button-in-build.ts": 'document.createElement("button");',
  });
  expect(result.items).toEqual([
    {
      rule: "control",
      file: "web/button-in-build.ts",
      line: 1,
      what: "createElement native button control",
    },
  ]);
});

test("the registry has the shared policy, not a file allowlist or a count baseline", () => {
  expect(Object.keys(rules).filter((name) => /allowlist|baseline/i.test(name))).toEqual([]);
  expect(rules.UI_CONTROL_TAGS).toEqual(["button", "select", "textarea", "dialog", "input"]);
  expect(rules.UI_SPACING_STEPS).toEqual(["0", "1", "2", "3", "4", "6", "8"]);
  expect(rules.UI_SHEET_COLOR_ROLES).toHaveLength(16);
  expect(rules.UI_STYLE_PROPERTIES.js.has("fontSize")).toBe(true);
  expect(rules.UI_STYLE_PROPERTIES.css.has("font-size")).toBe(true);
  expect(JSON.stringify(rules.UI_RULES)).toContain("control");
  expect(JSON.stringify(rules.UI_RULES)).toContain("value");
  expect(JSON.stringify(rules.UI_RULES)).toContain("free");
});

test("lint lines have file:line rule what, and clean source has no items", () => {
  const clean = census({
    "clean.tsx": 'export const Body = () => <p className="type-body p-4 bg-surface">Text</p>;',
  });
  expect(clean.items).toEqual([]);
  expect(formatLintLines(clean)).toEqual([]);
  const result = census({ "button.tsx": "export const Body = () => <button />;" });
  expect(formatLintLines(result)).toEqual(["button.tsx:1 control native <button> control"]);
  expect(formatCensusReport(result)).toBe(
    "UI census: control 1; value 0; free 0\nbutton.tsx:1 control native <button> control"
  );
});

describe("control marks moved from one-definition", () => {
  test.each([
    ['type="search"', '<input type="search" />'],
    ['type={"search"}', '<input type={"search"} />'],
    ["spaced search type", '<input type = "search" />'],
    ["object search type", 'const options = { type: "search" };'],
    ["searchbox role", '<div role="searchbox" />'],
    ["text list filter", '<input aria-controls="list" />'],
    ["explicit text list filter", '<input type="text" aria-controls="list" />'],
    ["expression text list filter", '<input type={"url"} aria-controls="list" />'],
    ["combobox role", '<input role={"combobox"} />'],
    ["autocomplete", '<input aria-autocomplete="list" />'],
    ["radio menu item", '<button role="menuitemradio" />'],
    ["check menu item", '<button role={"menuitemcheckbox"} />'],
    ["radio group", '<div role="radiogroup" />'],
    [
      "radio selector",
      `menu.querySelector('[role="menuitemradio"][aria-checked="true"]')?.focus();`,
    ],
    ["check selector", `menu.querySelector('[role="menuitemcheckbox"]');`],
    ["role read", 'const group = element.getAttribute("role") === "radiogroup";'],
    ["data-control attribute", '<div data-control="chip" />'],
    ["dataset property", "const control = element.dataset.control;"],
    ["dataset bracket", 'const control = element.dataset["control"];'],
  ])("%s is counted", (_name, source) => {
    const result = census({ "probe.tsx": source });
    expect(result.counts.control).toBeGreaterThan(0);
    expect(result.items.every(({ file, line }) => file === "probe.tsx" && line === 1)).toBe(true);
  });

  test.each([
    'className="inline-flex rounded-full border px-2"',
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literal this is.
    "className={`inline-flex rounded-full border ${tone}`}",
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
    'className={`inline-flex border ${on ? `rounded-full ${tone}` : ""}`}',
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literals these are.
    "className={`${on ? `px-2` : `px-3`} rounded-full border`}",
  ])("a hand-written chip using %s is counted", (className) => {
    const result = census({
      "chip.tsx": `export const Probe = () => <button aria-pressed={on} onClick={() => toggle(!on)} ${className} />;`,
    });
    expect(result.counts.control).toBeGreaterThan(0);
    expect(result.counts.value).toBe(0);
  });

  test("a longer dataset key and shared controls are not raw marks", () => {
    expect(
      census({
        "shared.tsx":
          "const row = node.dataset.controlRow; export const Shared = () => <><SearchBox /><MultiSelect /><DisplayMenu /><Chip /></>;",
      }).items
    ).toEqual([]);
  });

  test("comments do not create marks and image/* does not hide later source", () => {
    const result = census({
      "comments.tsx": [
        '// const hidden = <button data-control="chip" />;',
        'export const Upload = () => <><input accept="image/*" type="file" /><input type="search" /></>;',
        '/** <button role="menuitemradio" /> */',
      ].join("\n"),
    });
    expect(result.counts.control).toBe(2);
    expect(result.items.every(({ line }) => line === 2)).toBe(true);
  });
});

describe("CSS cascade keywords", () => {
  test("revert and revert-layer are treated as standard CSS keywords, not literals", () => {
    const result = census({
      "reset.css": [
        ".box { background: revert-layer; color: revert; font-size: revert-layer; padding: revert-layer; }",
      ].join("\n"),
    });
    expect(result.items).toEqual([]);
  });
});

describe("local helper function class returns", () => {
  test("arbitrary colour returned by a local function called in className is counted without flagging branch conditions", () => {
    const result = census({
      "tone.tsx": [
        "function stateTone(state: string): string {",
        '  if (state === "p-5") return "text-success";',
        '  return state === "failed" ? "text-[#c10007]" : "text-text-muted";',
        "}",
        // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture is source text, whose template literal this is.
        "export const Probe = ({ state }: { state: string }) => <span className={`size-3 ${stateTone(state)}`} />;",
      ].join("\n"),
    });
    expect(result.items).toEqual([
      {
        rule: "value",
        file: "tone.tsx",
        line: 3,
        what: "arbitrary value text-[#c10007]",
      },
    ]);
  });
});

describe("compound actions", () => {
  function source(children: string, before = "", parameter = "active: boolean") {
    return [
      'import { Button, RowFragment, RowGrid, Status, Person, Time, Tooltip } from "@legion/design";',
      before,
      `export function Header(${parameter}) { return <RowGrid composition="fragments"><RowFragment id="controls" place="actions">`,
      children,
      "</RowFragment></RowGrid>; }",
    ].join("\n");
  }

  test.each(["fold", "mark", "words", "status", "attribution", "context"])(
    "leaves non-action fragment %s children to their own composition rules",
    (place) => {
      const result = census({
        "header.tsx": source("<span>Ordinary field</span>").replace(
          'place="actions"',
          `place="${place}"`
        ),
      });
      expect(result.items).toEqual([]);
    }
  );

  test.each(["<button>Version</button>", "<span>Version</span>"])(
    "rejects %s at its own source location in census and lint",
    (child) => {
      const result = census({ "header.tsx": source(child) });
      const finding = result.items.find(({ what }) => what.includes("compound actions"));
      expect(finding).toMatchObject({ file: "header.tsx", line: 4, rule: "control" });
      expect(formatLintLines(result).join("\n")).toMatch(
        /header\.tsx:4 control .*compound actions/u
      );
    }
  );

  test.each([
    "<Status />",
    "<Person />",
    "<Time />",
    "Version",
    "{controls}",
    "{renderControl()}",
    "{controls.map((control) => control)}",
    "<LocalControl />",
  ])("does not treat %s as a direct foundation action control", (child) => {
    const result = census({
      "header.tsx": source(child, "function LocalControl() { return <Button>Copy</Button>; }"),
    });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
    expect(formatLintLines(result).join("\n")).toMatch(
      /header\.tsx:\d+ control .*compound actions/u
    );
  });

  test("accepts direct controls, import aliases, namespace members and conditional control branches", () => {
    const result = census({
      "header.tsx": source(
        "<><Action>Copy</Action>{active ? <Design.Button>Approve</Design.Button> : null}{active && <Button>Version</Button>}</>",
        'import { Button as Action } from "@legion/design/components/Button"; import * as Design from "@legion/design";'
      ),
    });
    expect(result.items).toEqual([]);
  });

  test("accepts the canonical searchable action control through its public subpath", () => {
    const result = census({
      "header.tsx": source(
        "<VersionPicker />",
        'import { MultiSelect as VersionPicker } from "@legion/design/components/MultiSelect";'
      ),
    });
    expect(result.items).toEqual([]);
  });

  test.each([
    ["<MultiSelect />", 'import { MultiSelect } from "@legion/design";'],
    ["<Design.MultiSelect />", 'import * as Design from "@legion/design";'],
    ["<MultiSelect />", 'import MultiSelect from "@legion/design/components/MultiSelect";'],
    ["<MultiSelect />", 'import { MultiSelect } from "@legion/design/components/Menu";'],
  ])("rejects a nonexistent searchable-control export: %s", (child, before) => {
    const result = census({ "header.tsx": source(child, before) });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
    expect(formatLintLines(result).join("\n")).toMatch(/header\.tsx:4 control .*compound actions/u);
  });

  test.each([
    ["<MultiSelect />", 'import { MultiSelect } from "@legion/design/components/MultiSelect";'],
    [
      "<Picker />",
      'import { MultiSelect as Picker } from "@legion/design/components/MultiSelect";',
    ],
    [
      "<Pickers.MultiSelect />",
      'import * as Pickers from "@legion/design/components/MultiSelect";',
    ],
    ["<CopyButton />", 'import { CopyButton } from "@legion/design/components/CopyButton";'],
    ["<StepButton />", 'import { StepButton } from "@legion/design/components/StepButton";'],
  ])("does not mistake a composite action for a native Tooltip trigger: %s", (child, before) => {
    const result = census({
      "header.tsx": source(
        `<Tooltip keepTrigger content="Control facts">${child}</Tooltip>`,
        before
      ),
    });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
    expect(formatLintLines(result).join("\n")).toMatch(/header\.tsx:4 control .*compound actions/u);
  });

  test("accepts native forwarding controls beneath Tooltip without widening composite permission", () => {
    const result = census({
      "header.tsx": source(
        '<><Tooltip content="Destination"><Link href="/record">Record</Link></Tooltip><Tooltip content="Selection"><Checkbox label="Select record" /></Tooltip></>',
        'import { Link } from "@legion/design/components/forms/Link"; import { Checkbox } from "@legion/design/components/Checkbox";'
      ),
    });
    expect(result.items).toEqual([]);
  });

  test.each([
    ["<Button>Copy</Button>", "", "Button: unknown"],
    [
      "<Design.Button>Copy</Design.Button>",
      'import * as Design from "@legion/design";',
      "Design: unknown",
    ],
    ["<Pretend />", 'import { Person as Pretend } from "@legion/design";', "active: boolean"],
    [
      "<WrongModule />",
      'import { Button as WrongModule } from "@legion/design/components/forms";',
      "active: boolean",
    ],
  ])("checks the actual binding and control kind of %s", (child, before, parameter) => {
    const result = census({ "header.tsx": source(child, before, parameter) });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
  });

  test.each([
    [
      '<Tooltip keepTrigger content={active ? "Approved version 1; current version 2" : undefined}><Button>Approval</Button></Tooltip>',
      "",
    ],
    [
      '<Help keepTrigger content="Approved version 1"><Action>Approval</Action></Help>',
      'import { Tooltip as Help } from "@legion/design/components/Tooltip"; import { Button as Action } from "@legion/design/components/Button";',
    ],
    [
      '<Design.Tooltip keepTrigger content="Approved version 1"><Design.Button>Approval</Design.Button></Design.Tooltip>',
      'import * as Design from "@legion/design";',
    ],
    [
      '<Help keepTrigger content="Approved version 1"><Action>Approval</Action></Help>',
      "const Help = Tooltip; const Action = Button;",
    ],
  ])("accepts one transparent foundation Tooltip control: %s", (child, before) => {
    expect(census({ "header.tsx": source(child, before) }).items).toEqual([]);
  });

  test.each([
    '<Tooltip keepTrigger content="Approval"><span>Approval</span></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><button>Approval</button></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><LocalControl /></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><Status /></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><Person /></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><Time /></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><><Button>Approval</Button></></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><Tooltip content="Nested"><Button>Approval</Button></Tooltip></Tooltip>',
    '<Tooltip keepTrigger content="Approval"><Button>Approval</Button><Button>Version</Button></Tooltip>',
    '<Tooltip keepTrigger content="Approval">{control}</Tooltip>',
    '<Tooltip keepTrigger content="Approval" children={control} />',
    '<Tooltip keepTrigger content="Approval" render={() => <Button>Approval</Button>}><Button>Approval</Button></Tooltip>',
    '<Tooltip keepTrigger content="Approval" {...props}><Button>Approval</Button></Tooltip>',
    "<Tooltip keepTrigger content={false}><span>Approval</span></Tooltip>",
    '<Tooltip keepTrigger disabled content="Approval"><span>Approval</span></Tooltip>',
    '<Tooltip keepTrigger content="Approval" />',
  ])("checks the real child below Tooltip in census and lint: %s", (child) => {
    const result = census({
      "header.tsx": source(child, "function LocalControl() { return <Button>Approval</Button>; }"),
    });
    expect(result.items).toContainEqual(
      expect.objectContaining({
        file: "header.tsx",
        line: 4,
        rule: "control",
        what: expect.stringContaining("compound actions"),
      })
    );
    expect(formatLintLines(result).join("\n")).toMatch(/header\.tsx:4 control .*compound actions/u);
  });

  test.each([
    [
      '<Tooltip keepTrigger content="Approval"><Button>Approval</Button></Tooltip>',
      "",
      "Tooltip: unknown",
    ],
    [
      '<Help keepTrigger content="Approval"><Button>Approval</Button></Help>',
      'import { Tooltip as Help } from "@other/design";',
      "active: boolean",
    ],
    [
      '<LocalTooltip content="Approval"><Button>Approval</Button></LocalTooltip>',
      "function LocalTooltip({ children }) { return children; }",
      "active: boolean",
    ],
    [
      '<Wrapped keepTrigger content="Approval"><Button>Approval</Button></Wrapped>',
      "const registry = { Tooltip }; const Wrapped = registry.Tooltip;",
      "active: boolean",
    ],
  ])("checks Tooltip provenance rather than its spelling: %s", (child, before, parameter) => {
    const result = census({ "header.tsx": source(child, before, parameter) });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
    expect(formatLintLines(result).join("\n")).toMatch(
      /header\.tsx:\d+ control .*compound actions/u
    );
  });

  test.each([
    '<Link href="/record" render={(props) => <AppLink {...props} />}>Record</Link>',
    '<Tooltip content="Record"><Link href="/record" render={(props) => <AppLink {...props} />}>Record</Link></Tooltip>',
  ])("rejects an application renderer on an otherwise canonical control: %s", (child) => {
    const result = census({
      "header.tsx": source(child, 'import { Link } from "@legion/design/components/forms/Link";'),
    });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
    expect(formatLintLines(result).join("\n")).toMatch(/header\.tsx:4 control .*compound actions/u);
  });

  test.each([
    '<RowFragment id="controls" place="actions" children={controls} />',
    '<RowFragment id="controls" place="actions" render={() => <Button />} />',
    '<RowFragment id="controls" place="actions" {...parts} />',
    '<RowFragment id="controls" place={place}><span>Version</span></RowFragment>',
  ])("rejects an opaque actions boundary: %s", (fragment) => {
    const result = census({
      "header.tsx": [
        'import { Button, RowFragment, RowGrid } from "@legion/design";',
        'const place = "actions";',
        `export const Header = () => <RowGrid composition="fragments">${fragment}</RowGrid>;`,
      ].join("\n"),
    });
    expect(result.items.some(({ what }) => what.includes("compound actions"))).toBe(true);
  });
});
