import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { join } from "node:path";
import { collectClassTokens } from "@legion/design/checks/classes-in-build-css";
import {
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import { isRawColorUtility } from "@legion/design/checks/raw-color-pattern";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import type { EditorView, NodeView, ProseMirrorNode } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { designApp } from "../../../scripts/design-app";
import { graphNode } from "../../__tests__/graph-fixture";
import { requirementSchema } from "../../__tests__/requirement-blocks";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installTypedBlocks, type RequirementBlockHost } from "./ask-block";
import { RequirementMarks } from "./requirement-marks";
import { compiledBlockSchema } from "./schema";

// The colours the coverage chrome of the Spec tab draws into a requirement block's slots: each is
// a constant `theme/classes.ts` or `theme/shell-classes.ts` exports, or a `@theme` token of
// `styles.css`, and nothing else.

// The Referenced by panel draws through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** What points at the block, as the Referenced by panel reads it: nothing. */
let getReferences: Mock<typeof api.getReferences>;

beforeEach(() => {
  getReferences = spyOn(api, "getReferences").mockImplementation(async (reference) => ({
    edges: [],
    node: graphNode({ id: reference, kind: "block", ref: reference }),
  }));
});

afterEach(() => {
  getReferences.mockRestore();
});

/** The name of each `--color-*` token an `@theme` block of `styles.css` declares, without its
 *  `--color-`. */
function themeColorTokens(): Set<string> {
  const styles = stylesheetSources(join(import.meta.dir, "..", "..", "styles.css"))
    .map(({ text }) => text)
    .join("\n");
  return new Set(
    topLevelBlocks(withoutComments(styles))
      .filter((block) => /^@theme(?:\s|$)/.test(block.prelude))
      .flatMap((block) => ruleDeclarations(block.body))
      .map(({ property }) => property)
      .filter((property) => property.startsWith("--color-"))
      .map((property) => property.slice("--color-".length))
  );
}

/** The utilities a colour is named in, as `@legion/design/checks/raw-color-pattern` lists them. */
const COLOR_UTILITIES = [
  "text",
  "bg",
  "border",
  ...["x", "y", "s", "e", "t", "r", "b", "l"].map((side) => `border-${side}`),
  "ring",
  "ring-offset",
  "inset-ring",
  "inset-ring-offset",
  "placeholder",
  "divide",
  "outline",
  "caret",
  "accent",
  "decoration",
  "from",
  "via",
  "to",
  "fill",
  "stroke",
  "shadow",
  "inset-shadow",
  "drop-shadow",
  "text-shadow",
];

/** Whether the class `name`, past its variants, its `!` and its opacity, is a colour utility that
 *  names one of `tokens`. */
function namesThemeColor(name: string, tokens: ReadonlySet<string>): boolean {
  const utility = (name.split(":").at(-1) ?? "").replace(/^!/, "").replace(/\/[^/]*$/, "");
  return COLOR_UTILITIES.some(
    (prefix) => utility.startsWith(`${prefix}-`) && tokens.has(utility.slice(prefix.length + 1))
  );
}

/** A requirement's block, as the editor draws it with the slots asked for, in the page; answers
 *  the host its view published. */
async function requirementHost(): Promise<{ host: RequirementBlockHost; view: NodeView }> {
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
  const published: (readonly RequirementBlockHost[])[] = [];
  // A stand-in for the editor's view: `installTypedBlocks` reads its DOM, its props and its
  // schema, and writes its props back.
  installTypedBlocks(
    {
      dom: document.body,
      props,
      setProps: (next: Record<string, unknown>) => Object.assign(props, next),
      state: { schema: requirementSchema },
    } as unknown as EditorView,
    compiledBlockSchema,
    () => {},
    () => () => {},
    undefined,
    undefined,
    { onHostsChange: (hosts) => published.push(hosts) }
  );
  const construct = props.nodeViews?.requirement;
  if (construct === undefined) throw new Error("no requirement node view was installed");
  const view = construct(
    requirementSchema.node("requirement", { blockId: "r2" }, [
      requirementSchema.node("paragraph", null, [
        requirementSchema.text("A requirement nothing serves."),
      ]),
    ])
  );
  document.body.append(view.dom);
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(resolve);
  await promise;
  const host = published.at(-1)?.[0];
  if (host === undefined) throw new Error("the requirement published no host");
  return { host, view };
}

/** Every class of every element in the two slots of `host`, the slots' own among them. */
function slotClasses(host: RequirementBlockHost): string[] {
  return [host.marks, host.references].flatMap((slot) =>
    [slot, ...slot.querySelectorAll("*")].flatMap((element) => [...element.classList])
  );
}

test("every colour the coverage marks draw is an exported constant's or a theme token's", async () => {
  const user = userEvent.setup();
  const { host, view } = await requirementHost();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const drawn = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <RequirementMarks
          hosts={[host]}
          requirements={[
            {
              block_id: "r2",
              checks: 0,
              gaps: ["has no check", "has no plan task"],
              plan_tasks: 0,
              ref: "dispatch://CORE-1/spec#b-r2",
              text: "A requirement nothing serves.",
            },
          ]}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(within(host.marks).getAllByTestId("requirement-gap")).toHaveLength(2);
    const closed = slotClasses(host);
    await user.click(within(host.references).getByRole("button", { name: "Referenced by" }));
    await within(host.references).findByText("Nothing references this yet.");
    const open = slotClasses(host);

    const exported = await collectClassTokens(designApp);
    const tokens = themeColorTokens();
    const colours = [...new Set([...closed, ...open])].filter(
      (name) => isRawColorUtility(name) || namesThemeColor(name, tokens)
    );
    const refused = colours.filter((name) => isRawColorUtility(name) && !exported.has(name));
    expect(refused, "colour classes of neither an exported constant nor a theme token").toEqual([]);
    expect(colours.length, "the colour classes the marks draw").toBeGreaterThan(0);
  } finally {
    drawn.unmount();
    view.dom.remove();
  }
});
