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

  test("nested renderer container: intrinsic children belong to handlers, not the component's own children", () => {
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
    expect(formatLintLines(result)).toEqual(["app/Panel.tsx:15 free free-element prop handlers"]);
  });

  test.each([
    'ComponentProps<"fieldset">',
    'Props<"fieldset">',
    'React.ComponentProps<"fieldset">',
    'ComponentPropsWithRef<"fieldset">',
    'ComponentPropsWithoutRef<"fieldset">',
  ])("nested renderer container: %s holds a renderer at the outer prop", (type) => {
    const result = census({
      "app/Panel.tsx": [
        'import type * as React from "react";',
        'import type { ComponentProps, ComponentProps as Props, ComponentPropsWithRef, ComponentPropsWithoutRef } from "react";',
        `interface Handlers { readonly fieldset: ${type} }`,
        "interface PanelProps {",
        "  handlers: Handlers;",
        `  children?: ${type};`,
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual(["app/Panel.tsx:5 free free-element prop handlers"]);
  });

  test("nested renderer container: intrinsic aliases and project re-exports preserve the outer finding", () => {
    const result = census({
      "app/intrinsic.ts": [
        'import type { ComponentProps as Props } from "react";',
        'type Tag = "fieldset";',
        "export type Fieldset = Props<Tag>;",
        "export interface Handlers extends Props<Tag> {}",
      ].join("\n"),
      "app/shared.ts": [
        'export type { Fieldset, Handlers } from "./intrinsic";',
        'export * from "react";',
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { Fieldset as Imported, Handlers as Options } from "./shared";',
        'import type { ComponentProps as Intrinsic } from "./shared";',
        "type Local = Imported;",
        "interface PanelProps {",
        "  handlers: Options;",
        "  local: Local;",
        "  imported: Imported;",
        '  barrel: Intrinsic<"fieldset">;',
        "  children?: Imported;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:5 free free-element prop handlers",
      "app/Panel.tsx:6 free free-element prop local",
      "app/Panel.tsx:7 free free-element prop imported",
      "app/Panel.tsx:8 free free-element prop barrel",
    ]);
  });

  test("nested renderer container: ComponentProps reads a project component's declared input, not its result", () => {
    const result = census({
      "app/source.tsx": [
        'import type { ReactNode } from "react";',
        "export const Source = (props: {",
        "  readonly children?: ReactNode;",
        "  readonly disabled?: boolean;",
        "  readonly onTake: (node: ReactNode) => void;",
        "}): ReactNode => null;",
      ].join("\n"),
      "app/shared.ts": 'export { Source as Host } from "./source";',
      "app/Panel.tsx": [
        'import type { ComponentProps } from "react";',
        'import { Host } from "./shared";',
        "interface PanelProps {",
        "  host: ComponentProps<typeof Host>;",
        '  scalar: Pick<ComponentProps<typeof Host>, "disabled">;',
        '  sink: Pick<ComponentProps<typeof Host>, "onTake">;',
        "  children?: ComponentProps<typeof Host>;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual(["app/Panel.tsx:4 free free-element prop host"]);
  });

  test("nested renderer container: intrinsic selections inspect retained values, not the ComponentProps token", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ComponentProps } from "react";',
        'type Fieldset = ComponentProps<"fieldset">;',
        'type Disabled = "disabled";',
        "interface PanelProps {",
        "  scalar: Readonly<Partial<Pick<Fieldset, Disabled>>>;",
        "  full: Fieldset;",
        '  selected: Pick<Fieldset, "children">;',
        '  retained: Omit<Fieldset, "disabled">;',
        '  withoutChildren: Omit<Fieldset, "children">;',
        '  callbacks: Pick<Fieldset, "onClick" | "ref">;',
        '  read(): Pick<Fieldset, "disabled">;',
        '  draw(): Pick<Fieldset, "children">;',
        "  children?: Fieldset;",
        '  direct: Pick<ComponentProps<"fieldset">, "disabled">;',
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:6 free free-element prop full",
      "app/Panel.tsx:7 free free-element prop selected",
      "app/Panel.tsx:8 free free-element prop retained",
      "app/Panel.tsx:12 free free-element prop draw",
    ]);
  });

  test("nested renderer container: finite imported keyof selections retain or omit renderer values", () => {
    const result = census({
      "app/key-base.ts": [
        "export interface BaseKeys {",
        "  readonly badge: unknown;",
        "  update(): void;",
        "  readonly parent?: BaseKeys;",
        "}",
      ].join("\n"),
      "app/key-shapes.ts": [
        'import type { BaseKeys } from "./key-base";',
        'export interface RenderKeys extends Readonly<BaseKeys> { readonly ["heading"]: unknown }',
        'export type ExtendedKeys = Readonly<RenderKeys> & { [Key in "temporary"]: unknown };',
        "export type CommonKeys = BaseKeys | { readonly badge: unknown; readonly other: unknown };",
      ].join("\n"),
      "app/keys.ts":
        'export type { RenderKeys as Keys, ExtendedKeys, CommonKeys } from "./key-shapes";',
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        'import type { Keys, ExtendedKeys, CommonKeys } from "./keys";',
        "type Values = { badge: ReactNode; heading: ReactNode; temporary: string; count: number; update: () => void; parent?: boolean };",
        "type LocalKeys = Keys;",
        "interface PanelProps {",
        "  picked: Pick<Values, keyof LocalKeys>;",
        '  omitted: Omit<Values, "temporary" | keyof LocalKeys>;',
        "  retained: Omit<Values, keyof CommonKeys>;",
        "  scalar: Pick<Values, keyof { readonly count: unknown }>;",
        "  extended: Omit<Values, keyof ExtendedKeys>;",
        "  common: Pick<Values, keyof CommonKeys>;",
        "  children?: Values;",
        "  commonScalar: Pick<CommonValues, keyof CommonKeys>;",
        '  closed: Pick<Values, keyof Pick<Record<string, unknown>, "count">>;',
        "}",
        "type CommonValues = { badge: number; update: () => void; parent: ReactNode };",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:6 free free-element prop picked",
      "app/Panel.tsx:8 free free-element prop retained",
      "app/Panel.tsx:11 free free-element prop common",
    ]);
  });

  test("nested renderer container: finite keyof values stay irrelevant but their required imports still report", () => {
    const result = census({
      "app/keys.ts": [
        'import type { ReactNode } from "react";',
        'import type { Missing } from "./missing";',
        "export interface Keys {",
        "  readonly count: ReactNode;",
        "  readonly badge: Missing;",
        "}",
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { Keys } from "./keys";',
        "type Values = { count: number; badge: React.ReactNode };",
        "interface PanelProps {",
        '  scalar: Pick<Values, keyof Pick<Keys, "count">>;',
        "  omitted: Omit<Values, keyof Keys>;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      'app/keys.ts:2 free unread required project declaration Missing from "./missing"',
    ]);
  });

  test("nested renderer container: unread, open and cyclic keyof selections remain failing diagnostics", () => {
    const result = census({
      "app/keys.ts": [
        'import type { MissingBase } from "./missing-base";',
        "export interface Present { readonly badge: unknown }",
        "export interface Unread extends Present, MissingBase { readonly heading: unknown }",
        "export interface Open { readonly [name: string]: unknown }",
        "export type Loop = Again;",
        "export type Again = Loop;",
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        'import type { Unread, Open, Loop } from "./keys";',
        'import type { MissingKeys } from "./missing-keys";',
        "type Values = { badge: ReactNode; heading: ReactNode };",
        "interface PanelProps {",
        "  unread: Omit<Values, keyof Unread>;",
        "  open: Pick<Values, keyof Open>;",
        "  cyclic: Omit<Values, keyof Loop>;",
        "  late: Pick<Values, string | keyof MissingKeys>;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      'app/keys.ts:1 free unread required project declaration MissingBase from "./missing-base"',
      'app/Panel.tsx:3 free unread required project declaration MissingKeys from "./missing-keys"',
      "app/Panel.tsx:6 free unread Omit member selection keyof Unread",
      "app/Panel.tsx:7 free unread Pick member selection keyof Open",
      "app/Panel.tsx:8 free unread Omit member selection keyof Loop",
      "app/Panel.tsx:9 free unread Pick member selection string | keyof MissingKeys",
    ]);
  });

  test("nested renderer container: selected recursive containers terminate without hiding retained children", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        'type Cycle = { readonly children?: ReactNode; readonly parent?: Omit<Cycle, "children"> };',
        'type DataCycle = { readonly id: string; readonly next?: Pick<DataCycle, "id" | "next"> };',
        "interface PanelProps {",
        '  safe: Omit<Cycle, "children">;',
        "  full: Cycle;",
        "  data: DataCycle;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual(["app/Panel.tsx:6 free free-element prop full"]);
  });

  test("nested renderer container: a required import after intrinsic children is still read through a selection", () => {
    const result = census({
      "app/parts.ts": [
        'import type { ComponentProps } from "react";',
        'import type { Missing } from "./missing.js";',
        "export interface Parts {",
        '  readonly fieldset: ComponentProps<"fieldset">;',
        "  readonly rest: Missing;",
        "}",
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { Parts } from "./parts";',
        'interface PanelProps { parts: Pick<Parts, "fieldset"> }',
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:2 free free-element prop parts",
      'app/parts.ts:2 free unread required project declaration Missing from "./missing.js"',
    ]);
  });

  test("retained computed value members use normalized keys", () => {
    const result = census({
      "app/keys.ts": "export interface Keys { heading: unknown }",
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        'import type { Keys } from "./keys";',
        'type Values = { readonly ["heading"]: ReactNode };',
        'type ScalarValues = { readonly ["heading"]: ReactNode; readonly ["disabled"]: boolean };',
        "interface PanelProps {",
        "  picked: Pick<Values, keyof Keys>;",
        '  scalar: Pick<ScalarValues, "disabled">;',
        "  children?: Values;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual(["app/Panel.tsx:6 free free-element prop picked"]);
  });

  test("computed member selections retain getters, methods and index values", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        "interface Values {",
        '  readonly ["heading"]: ReactNode;',
        '  get ["label"](): ReactNode;',
        '  ["draw"](): ReactNode;',
        '  ["take"](node: ReactNode): void;',
        '  set ["write"](node: ReactNode);',
        '  readonly ["disabled"]: boolean;',
        "}",
        "interface Slots { readonly [name: string]: ReactNode }",
        "interface PanelProps {",
        '  heading: Pick<Values, "heading">;',
        '  label: Pick<Values, "label">;',
        '  draw: Pick<Values, "draw">;',
        '  sink: Pick<Values, "take" | "write">;',
        '  scalar: Pick<Values, "disabled">;',
        '  omitted: Omit<Values, "heading" | "label" | "draw">;',
        '  indexed: Pick<Slots, "heading">;',
        '  readonly ["children"]?: Values;',
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:12 free free-element prop heading",
      "app/Panel.tsx:13 free free-element prop label",
      "app/Panel.tsx:14 free free-element prop draw",
      "app/Panel.tsx:18 free free-element prop indexed",
    ]);
  });

  test("retained inherited member projections exclude discarded values", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ReactNode } from "react";',
        "interface Values { disabled: boolean; children?: ReactNode }",
        "interface Inherited extends Readonly<Values> {}",
        "interface PanelProps {",
        '  scalar: Pick<Inherited, "disabled">;',
        '  retained: Pick<Inherited, "children">;',
        "  children?: Inherited;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual(["app/Panel.tsx:6 free free-element prop retained"]);
  });

  test("inherited projections compose project aliases and structural wrappers without counting callbacks or host refs", () => {
    const result = census({
      "app/values.ts": [
        'import type { ReactNode, RefObject } from "react";',
        "export interface Values {",
        "  readonly disabled: boolean;",
        "  children?: ReactNode;",
        "  readonly heading: ReactNode;",
        "  draw(): ReactNode;",
        "  onTake(node: ReactNode): void;",
        "  readonly rootRef: (host: HTMLDivElement | null) => void | (() => void);",
        "  readonly box: RefObject<HTMLDivElement | null>;",
        "}",
        "export type Layer = Required<Partial<Readonly<Values>>>;",
      ].join("\n"),
      "app/layers.ts": [
        'import type { Layer } from "./values";',
        "export interface Inherited extends Readonly<Layer> {}",
        "export interface Nested extends Partial<Required<Inherited>> {}",
        'type Drawn = Pick<Nested, "heading" | "draw">;',
        "export interface Selected extends Readonly<Drawn> {}",
        'type Safe = Omit<Nested, "children" | "heading" | "draw">;',
        "export interface SafeInherited extends Required<Partial<Safe>> {}",
        'export interface DirectPicked extends Pick<Nested, "disabled" | "onTake"> {}',
        'export interface DirectOmitted extends Omit<Nested, "children" | "heading" | "draw"> {}',
        'export interface DirectDrawn extends Pick<Nested, "heading"> {}',
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { DirectDrawn, DirectOmitted, DirectPicked, Inherited, Nested, SafeInherited, Selected } from "./layers";',
        "interface PanelProps {",
        '  scalar: Pick<Inherited, "disabled">;',
        '  callback: Pick<Nested, "onTake">;',
        '  refs: Pick<Inherited, "rootRef" | "box">;',
        "  safe: Readonly<SafeInherited>;",
        '  title: Pick<Nested, "heading">;',
        '  method: Pick<Selected, "draw">;',
        '  retained: Omit<Inherited, "disabled" | "children">;',
        "  children?: Nested;",
        "  directPicked: DirectPicked;",
        "  directOmitted: DirectOmitted;",
        "  directDrawn: DirectDrawn;",
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:7 free free-element prop title",
      "app/Panel.tsx:8 free free-element prop method",
      "app/Panel.tsx:9 free free-element prop retained",
      "app/Panel.tsx:13 free free-element prop directDrawn",
    ]);
  });

  test("inherited projections keep renderer-bearing generic payloads in project and opaque containers", () => {
    const result = census({
      "app/containers.ts": [
        'import type { ReactNode } from "react";',
        "interface Payload { readonly heading: ReactNode }",
        "interface SafePayload { readonly disabled: boolean; take(node: ReactNode): void; readonly rootRef: (host: HTMLElement | null) => void | (() => void) }",
        "interface Envelope<T> { readonly payload: T }",
        "export interface ProjectBox extends Envelope<Payload> {}",
        "export interface OpaqueBox extends ReadonlyMap<string, Payload> {}",
        "type PayloadMap = ReadonlyMap<string, Payload>;",
        "export interface AliasedOpaqueBox extends PayloadMap {}",
        "export interface SafeProjectBox extends Envelope<SafePayload> {}",
        "export interface SafeOpaqueBox extends ReadonlyMap<string, SafePayload> {}",
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { AliasedOpaqueBox, OpaqueBox, ProjectBox, SafeOpaqueBox, SafeProjectBox } from "./containers";',
        "interface PanelProps {",
        '  project: Pick<ProjectBox, "payload">;',
        '  opaque: Pick<OpaqueBox, "get">;',
        '  aliasedOpaque: Pick<AliasedOpaqueBox, "get">;',
        '  safeProject: Pick<SafeProjectBox, "payload">;',
        '  safeOpaque: Pick<SafeOpaqueBox, "get">;',
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      "app/Panel.tsx:3 free free-element prop project",
      "app/Panel.tsx:4 free free-element prop opaque",
      "app/Panel.tsx:5 free free-element prop aliasedOpaque",
    ]);
  });

  test("computed and inherited projections still read excluded members and key declarations", () => {
    const result = census({
      "app/keys.ts": [
        'import type { MissingKey } from "./missing-key";',
        "export interface Keys { readonly disabled: React.ReactNode; readonly heading: unknown; readonly unused: MissingKey }",
      ].join("\n"),
      "app/values.ts": [
        'import type { ReactNode } from "react";',
        'import type { MissingValue } from "./missing-value";',
        'export interface Values { readonly disabled: boolean; readonly ["heading"]: ReactNode; readonly unused: MissingValue; children?: ReactNode }',
        "type Alias = Partial<Required<Values>>;",
        "export interface Inherited extends Readonly<Alias> {}",
      ].join("\n"),
      "app/Panel.tsx": [
        'import type { Keys } from "./keys";',
        'import type { Inherited } from "./values";',
        "interface PanelProps {",
        '  renderer: Pick<Inherited, keyof Pick<Keys, "heading">>;',
        '  scalar: Pick<Inherited, keyof Pick<Keys, "disabled">>;',
        "}",
      ].join("\n"),
    });
    expect(formatLintLines(result)).toEqual([
      'app/keys.ts:1 free unread required project declaration MissingKey from "./missing-key"',
      "app/Panel.tsx:4 free free-element prop renderer",
      'app/values.ts:2 free unread required project declaration MissingValue from "./missing-value"',
    ]);
  });

  test("inherited projections remain cycle-order independent", () => {
    const findings = (members: readonly string[]) =>
      formatLintLines(
        census({
          "app/Panel.tsx": [
            'import type { ReactNode } from "react";',
            "interface Values { readonly disabled: boolean; readonly heading: ReactNode; readonly next?: Inherited }",
            "type Alias = Readonly<Values>;",
            "interface Inherited extends Partial<Required<Alias>> {}",
            "interface PanelProps {",
            ...members,
            "  children?: Inherited;",
            "}",
          ].join("\n"),
        })
      );
    expect(findings(['scalar: Pick<Inherited, "disabled">;', "full: Inherited;"])).toEqual([
      "app/Panel.tsx:7 free free-element prop full",
    ]);
    expect(findings(["full: Inherited;", 'scalar: Pick<Inherited, "disabled">;'])).toEqual([
      "app/Panel.tsx:6 free free-element prop full",
    ]);
  });

  test("nested renderer container: data, handlers, host refs, unused data and lowercase hook inputs are not free", () => {
    const result = census({
      "app/Panel.tsx": [
        'import type { ComponentProps, ReactNode, RefObject } from "react";',
        "interface Meta { readonly id: string; readonly tags: readonly string[]; at?: Date }",
        "interface Handlers {",
        "  attach(element: HTMLDivElement | null): void | (() => void);",
        "  readonly stop: () => void;",
        "  readonly box: RefObject<HTMLDivElement | null>;",
        '  take(props: ComponentProps<"fieldset">): void;',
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

  test("local namesakes do not satisfy headerCards, populate inventories, or protect a byline", () => {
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
    expect(result.headerComponents).toEqual([]);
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

test("standalone stylesheet cascade resets accept whole normalized declarations", () => {
  const result = census({
    "feature.css": [
      ".resets {",
      "  padding: revert;",
      "  margin: revert-layer;",
      "  color: ReVeRt;",
      "  background: REVERT-LAYER !IMPORTANT;",
      "  border-radius: /* before */ revert /* after */;",
      "  font-size: revert-layer/**/!important;",
      "  line-height:   ReVeRt-LaYeR /* reset */ !ImPoRtAnT   ;",
      "}",
    ].join("\n"),
    "nested.css": [
      "@layer nested {",
      "  @media (min-width: 600px) {",
      "    .resets {",
      "      padding: /* before */ REVERT /* after */!important;",
      "      margin: revert-layer",
      "        !important;",
      "    }",
      "  }",
      "}",
    ].join("\n"),
  });
  expect(result.items).toEqual([]);
});

test("stylesheet cascade reset boundaries reject compounds expressions and literals", () => {
  const declarations = [
    ["padding", "revert-layer revert-layer"],
    ["padding", "revert-layer 3px"],
    ["padding", "revert revert"],
    ["padding", "revert-layer, revert-layer"],
    ["padding", "revert-layer var(--space)"],
    ["padding", "var(--space, revert)"],
    ["padding", "var(--space, revert-layer)"],
    ["padding", "var(--space, var(--other, ReVeRt-LaYeR))"],
    ["padding", "calc(var(--space, revert-layer) + var(--other))"],
    ["padding", "calc(var(--space) + revert)"],
    ["padding", "calc(var(--space) + revert-layer)"],
    ["padding", "reverted"],
    ["padding", "revert-layers"],
    ["padding", "revert-rule"],
    ["padding", "default"],
    ["padding", '"revert"'],
    ["padding", "revert\\-layer"],
    ["padding", "revert-layer !important junk"],
    ["padding", "revert !important !important"],
    ["padding", "3px"],
    ["color", "#fff"],
    ["border-radius", "7px"],
    ["z-index", "300"],
  ] as const;
  const result = census({
    "reset-boundaries.css": [
      ".box {",
      ...declarations.map(([property, value]) => `  ${property}: ${value};`),
      "}",
    ].join("\n"),
  });
  expect(result.items).toEqual(
    declarations.map(([property, value], index) => ({
      rule: "value",
      file: "reset-boundaries.css",
      line: index + 2,
      what: `literal CSS ${property}: ${value}`,
    }))
  );
});

test("stylesheet cascade reset boundaries do not change inline styles", () => {
  const values = [
    "revert",
    "revert-layer",
    "ReVeRt",
    "REVERT-LAYER !important",
    "var(--space, revert)",
    "var(--space, revert-layer)",
    "var(--space, var(--other, revert-layer))",
    "calc(var(--space) + revert-layer)",
  ];
  const result = census({
    "inline.tsx": [
      ...values.map(
        (value, index) =>
          `export const Box${index} = () => <div style={{ padding: ${JSON.stringify(value)} }} />;`
      ),
      'export const Safe = () => <div style={{ padding: "var(--space, 0)" }} />;',
    ].join("\n"),
  });
  expect(result.items).toEqual(
    values.map((_, index) => ({
      rule: "value",
      file: "inline.tsx",
      line: index + 1,
      what: "literal inline style padding",
    }))
  );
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
    ["AnchoredPanel import", 'import { AnchoredPanel } from "../../components/AnchoredPanel.js";'],
    [
      "aliased AnchoredPanel import",
      'import { AnchoredPanel as Panel } from "@legion/design/components/AnchoredPanel";',
    ],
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
