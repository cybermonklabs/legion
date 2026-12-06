import { beforeAll, expect, test } from "bun:test";
import type { DOMOutputSpec } from "@legion/proof-editor/display";
import { DOMSerializer, type ProseMirrorNode, Schema } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { createElement } from "react";
import { MemoryRouter } from "react-router-dom";

import type { BlockAttributeSchema, BlockTypeSchema } from "../../api/types";
import { BLOCK_NAMES } from "../issue-page/StagedDocument";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskBlockCard } from "./AskBlockCard";
import { compiledBlockSchema } from "./schema";
import {
  type AskBlockHost,
  renderAskBlockShell,
  renderNamedTypedBlock,
  renderTypedBlock,
} from "./typed-block-drawing";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The sentence-case kind word the new issue page draws for each block kind in `blocks.json`. */
const EXPECTED_TYPE_WORDS: Readonly<Record<string, string>> = {
  ask: "Question",
  callout: "Note",
  check: "Check",
  decision: "Decision",
  plan_role: "Plan role",
  plan_task: "Task",
  reading: "Reading",
  requirement: "Statement",
};

/** The sentence-case attribute label the new issue page draws for each author attribute in
 *  `blocks.json` that renders as a `<dt>`/`<dd>` pair (callout's `kind` and `title` draw as a
 *  badge and heading instead). */
const EXPECTED_ATTRIBUTE_WORDS: Readonly<Record<string, string>> = {
  ci_check: "CI check",
  ci_repo: "CI repository",
  from_ask: "From question",
  merges: "Merges",
  model: "Model",
  multiple: "More than one answer",
  needs: "Needs",
  negative_control: "Negative control",
  owner: "Task owner",
  parent: "Stands under",
  program: "Program",
  replaced: "Replaced",
  run: "Run",
  serves: "Serves",
  shaped: "Shaped",
  steps: "Steps",
  subject: "Subject",
  surface: "Surface",
  type: "Type",
  uncertainty: "Uncertainty",
  uncertainty_reason: "Why unsure",
  urgency: "Urgency",
  when: "When",
};

/** One sample value for an attribute declaration in `blocks.json`, so every author attribute of a
 *  block is non-empty and drawn in the header. */
function sampleAttributeValue(name: string, schema: BlockAttributeSchema): unknown {
  if (schema.kind === "block[]") {
    return name === "needs"
      ? ["dispatch://CORE-1/artifact/plan-md#b-t1"]
      : ["dispatch://CORE-1/spec#b-r1"];
  }
  if (schema.kind === "enum") {
    return schema.choices?.[0] ?? "note";
  }
  if (schema.kind === "bool") {
    return true;
  }
  if (name === "title") return "Read this";
  return `sample-${name}`;
}

/** ProseMirror's node spec, read off a node's type: no proof-editor entry names it. */
type NodeSpec = ProseMirrorNode["type"]["spec"];

/** A minimal ProseMirror schema holding every typed block declared in `blocks.json`, with each
 *  block's `blockId` and every attribute its schema declares. */
function buildBlockTestSchema(): Schema {
  const nodes: Record<string, NodeSpec> = {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    bullet_list: { content: "list_item+", group: "block" },
    list_item: { content: "paragraph+" },
  };
  for (const type of compiledBlockSchema.types) {
    const attrs: Record<string, { default: unknown }> = {
      blockId: { default: null },
    };
    for (const [attrName, attrSchema] of Object.entries(type.attributes)) {
      attrs[attrName] = { default: attrSchema.default ?? null };
    }
    nodes[type.name] = {
      attrs,
      content: type.content,
      group: "block",
    };
  }
  return new Schema({ nodes });
}

const pmSchema = buildBlockTestSchema();

function blockTypeOf(name: string): BlockTypeSchema {
  const found = compiledBlockSchema.types.find((candidate) => candidate.name === name);
  if (found === undefined) {
    throw new Error(`blocks.json declares no ${name} block`);
  }
  return found;
}

/** Builds a ProseMirror node for `type` with every author attribute populated, plus a `blockId`
 *  (and for `ask`, its server attributes too, which stay hidden). */
function sampleNode(type: BlockTypeSchema): ProseMirrorNode {
  const attrs: Record<string, unknown> = { blockId: `b-${type.name}-1` };
  for (const [attrName, attrSchema] of Object.entries(type.attributes)) {
    if (attrSchema.server === true) {
      if (attrName === "state") attrs[attrName] = "open";
      continue;
    }
    attrs[attrName] = sampleAttributeValue(attrName, attrSchema);
  }
  const paragraph = pmSchema.node("paragraph", undefined, [pmSchema.text(`Body of ${type.name}.`)]);
  if (type.name === "ask") {
    const list = pmSchema.node("bullet_list", undefined, [
      pmSchema.node("list_item", undefined, [
        pmSchema.node("paragraph", undefined, [pmSchema.text("Ship: Release it")]),
      ]),
    ]);
    return pmSchema.node(type.name, attrs, [paragraph, list]);
  }
  return pmSchema.node(type.name, attrs, [paragraph]);
}

function renderSpecToElement(spec: DOMOutputSpec): HTMLElement {
  return DOMSerializer.renderSpec(document, spec).dom as HTMLElement;
}

function drawnAttributePairs(root: HTMLElement): { attribute: string | null; label: string }[] {
  const dts = Array.from(root.querySelectorAll("dl[data-proof-block-attributes] > dt"));
  const dds = Array.from(root.querySelectorAll("dl[data-proof-block-attributes] > dd"));
  expect(dts.length).toBe(dds.length);
  return dts.map((dt, index) => ({
    attribute: dds[index]?.getAttribute("data-proof-block-attribute") ?? null,
    label: dt.textContent ?? "",
  }));
}

// One unit row per typed block kind in `blocks.json`: the new issue page draws every kind and
// author attribute in sentence case from `page-words.ts`, while keeping the schema's own tokens on
// `data-proof-block-type` and `data-proof-block-attribute`.
for (const type of compiledBlockSchema.types) {
  if (type.name === "ask") {
    test("the new page draws an ask typed block through AskBlockCard and names ask in sentence case", () => {
      const node = sampleNode(type);
      const section = renderSpecToElement(renderAskBlockShell(node));
      const header = section.querySelector<HTMLElement>("[data-dispatch-ask-header]");
      const footer = section.querySelector<HTMLElement>("[data-dispatch-ask-footer]");
      if (header === null || footer === null) {
        throw new Error("ask block shell rendered without header or footer slot");
      }
      document.body.append(section);
      const host: AskBlockHost = { footer, header, key: 1, node };
      const queryClient = new QueryClient({
        defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
      });
      const view = render(
        createElement(
          MemoryRouter,
          { future: { v7_relativeSplatPath: true, v7_startTransition: true } },
          createElement(
            QueryClientProvider,
            { client: queryClient },
            createElement(AskBlockCard, {
              ask: undefined,
              host,
              inBody: false,
              owner: undefined,
              readOnly: false,
              rowResolution: false,
            })
          )
        )
      );
      try {
        // The schema's token stays on the shell's data attribute.
        expect(section.getAttribute("data-proof-block-type")).toBe("ask");
        // `nameTypedBlocks` leaves `ask` to `AskBlockCard`, whose header names the block kind.
        const cardKind = header.querySelector("strong")?.textContent ?? "";
        expect(cardKind).toBe("Decision");
        expect(cardKind).not.toBe("ask");

        // The new page's word list still gives sentence-case words for `ask` and its author
        // attributes.
        const expectedType = EXPECTED_TYPE_WORDS.ask;
        const drawnType = BLOCK_NAMES.type("ask");
        expect(drawnType, `the new page draws ${drawnType}, not ${expectedType}`).toBe(
          expectedType
        );
        for (const [attrName, attrSchema] of Object.entries(type.attributes)) {
          if (attrSchema.server === true) continue;
          const expectedAttr = EXPECTED_ATTRIBUTE_WORDS[attrName];
          expect(expectedAttr, `missing expected word for ask.${attrName}`).toBeDefined();
          const drawnAttr = BLOCK_NAMES.attribute(attrName);
          expect(
            drawnAttr,
            `the new page draws ${drawnAttr} for ${attrName}, not ${expectedAttr}`
          ).toBe(expectedAttr);
        }
      } finally {
        view.unmount();
        section.remove();
      }
    });
    continue;
  }

  test(`the new page draws a ${type.name} typed block with sentence-case kind and attribute words`, () => {
    const expectedType = EXPECTED_TYPE_WORDS[type.name];
    expect(expectedType, `missing expected word for block kind ${type.name}`).toBeDefined();

    const node = sampleNode(type);
    const dom = renderSpecToElement(renderNamedTypedBlock(node, type, BLOCK_NAMES));

    expect(dom.getAttribute("data-proof-block-type")).toBe(type.name);
    const eyebrowEl = dom.querySelector("[data-proof-block-name]");
    expect(eyebrowEl).not.toBeNull();
    expect(eyebrowEl?.getAttribute("data-proof-block-name")).toBe("");
    const eyebrow = eyebrowEl?.textContent ?? "";
    expect(eyebrow, `the new page draws ${eyebrow}, not ${expectedType}`).toBe(expectedType);

    const authorAttrs = Object.entries(type.attributes)
      .filter(([, attrSchema]) => attrSchema.server !== true)
      .map(([name]) => name);

    if (type.name === "callout") {
      // `callout`'s `kind` and `title` draw as a badge and a heading, keeping the schema's names
      // on `data-proof-block-attribute`.
      expect(
        dom.querySelector("[data-proof-block-badge]")?.getAttribute("data-proof-block-attribute")
      ).toBe("kind");
      expect(
        dom.querySelector("[data-proof-block-title]")?.getAttribute("data-proof-block-attribute")
      ).toBe("title");
      expect(drawnAttributePairs(dom)).toEqual([]);
    } else {
      const pairs = drawnAttributePairs(dom);
      expect(pairs.map((pair) => pair.attribute)).toEqual(authorAttrs);
      for (const { attribute, label } of pairs) {
        if (attribute === null) throw new Error("missing data-proof-block-attribute");
        const expectedLabel = EXPECTED_ATTRIBUTE_WORDS[attribute];
        expect(expectedLabel, `missing expected word for ${type.name}.${attribute}`).toBeDefined();
        expect(label, `the new page draws ${label} for ${attribute}, not ${expectedLabel}`).toBe(
          expectedLabel
        );
      }
    }
  });
}

// Today's pages call `renderTypedBlock` without names and draw the schema's tokens unchanged.
test("today's page draws a plan_task typed block with the schema's tokens", () => {
  const planTaskType = blockTypeOf("plan_task");
  const node = sampleNode(planTaskType);
  const dom = renderSpecToElement(renderTypedBlock(node, planTaskType));

  expect(dom.getAttribute("data-proof-block-type")).toBe("plan_task");
  const eyebrow = dom.querySelector("[data-proof-block-name]")?.textContent ?? "";
  expect(eyebrow, `today's page draws ${eyebrow}, not plan_task`).toBe("plan_task");

  const authorAttrs = Object.entries(planTaskType.attributes)
    .filter(([, attrSchema]) => attrSchema.server !== true)
    .map(([name]) => name);
  const pairs = drawnAttributePairs(dom);
  expect(pairs.map((pair) => pair.attribute)).toEqual(authorAttrs);
  for (const { attribute, label } of pairs) {
    if (attribute === null) throw new Error("missing data-proof-block-attribute");
    expect(label, `today's page draws ${label}, not ${attribute}`).toBe(attribute);
  }
});
