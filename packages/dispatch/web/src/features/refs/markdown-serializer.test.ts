import { expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";

import { releaseHeldImages } from "./held-markdown";
import { buildEngine } from "./markdown-serializer";

for (const { name, markdown, href } of [
  {
    name: "an unlinked image",
    markdown: '![chart](https://images.example/chart.png "image title")\n',
    href: null,
  },
  {
    name: "an image linked to an external page",
    markdown:
      '[![chart](https://images.example/chart.png "image title")](https://docs.example/chart "link title")\n',
    href: "https://docs.example/chart",
  },
  {
    name: "an image whose link cannot be opened",
    markdown:
      '[![chart](https://images.example/chart.png "image title")](javascript:alert "link title")\n',
    href: null,
  },
]) {
  test(`held serialization of ${name} inserts no loadable image source`, async () => {
    const engine = buildEngine(await createHeadlessProof());
    const parsed = engine.parse(markdown);
    if (parsed === undefined) throw new Error("the image Markdown did not parse");
    const root = document.createElement("div");
    root.append(engine.heldSerializer.serializeFragment(parsed.content, { document }));
    document.body.append(root);
    try {
      const image = root.querySelector("img");
      if (image === null) throw new Error("the serialized document holds no image");
      expect(image.getAttribute("src")).toBeNull();
      expect(image.getAttribute("data-held-image-src")).toBe("https://images.example/chart.png");
      expect(image.getAttribute("alt")).toBe("chart");
      expect(image.getAttribute("title")).toBe("image title");
      expect(image.closest("a")?.getAttribute("href") ?? null).toBe(href);
      if (href !== null) expect(image.closest("a")?.getAttribute("title")).toBe("link title");

      releaseHeldImages(root);
      expect(image.getAttribute("src")).toBe("https://images.example/chart.png");
      expect(image.hasAttribute("data-held-image-src")).toBe(false);
      expect(image.closest("a")?.getAttribute("href") ?? null).toBe(href);
      expect(engine.parse(engine.serialize(parsed))?.firstChild?.firstChild?.attrs).toEqual(
        parsed.firstChild?.firstChild?.attrs
      );

      const ordinary = document.createElement("div");
      ordinary.append(engine.serializer.serializeFragment(parsed.content, { document }));
      expect(ordinary.querySelector("img")?.getAttribute("src")).toBe(
        "https://images.example/chart.png"
      );
      expect(ordinary.querySelector("a")?.getAttribute("href") ?? null).toBe(href);
    } finally {
      root.remove();
    }
  });
}

for (const { name, markdown, href } of [
  {
    name: "an unlinked artifact picture",
    markdown: '![chart](dispatch://CORE-1/artifact/chart-png@v1 "image title")\n',
    href: "/issues/CORE-1/artifacts/chart-png?v=1",
  },
  {
    name: "an artifact picture linked to an external page",
    markdown:
      '[![chart](dispatch://CORE-1/artifact/chart-png@v1 "image title")](https://docs.example/chart "link title")\n',
    href: "https://docs.example/chart",
  },
  {
    name: "an artifact picture linked to a Dispatch reference",
    markdown:
      '[![chart](dispatch://CORE-1/artifact/chart-png@v1 "image title")](dispatch://CORE-2/spec "link title")\n',
    href: "",
  },
]) {
  test(`serialization of ${name} keeps its title without loading the artifact`, async () => {
    const engine = buildEngine(await createHeadlessProof());
    const parsed = engine.parse(markdown);
    if (parsed === undefined) throw new Error("the artifact picture Markdown did not parse");
    for (const serializer of [engine.serializer, engine.heldSerializer]) {
      const root = document.createElement("div");
      root.append(serializer.serializeFragment(parsed.content, { document }));
      const placeholder = root.querySelector("[data-dispatch-picture]");
      expect(placeholder?.getAttribute("data-dispatch-picture")).toBe(
        "dispatch://CORE-1/artifact/chart-png@v1"
      );
      expect(placeholder?.getAttribute("data-picture-caption")).toBe("chart");
      expect(placeholder?.getAttribute("data-picture-title")).toBe("image title");
      expect(root.querySelector("img")).toBeNull();
      expect(root.querySelector("a")?.getAttribute("href")).toBe(href);
      if (name !== "an unlinked artifact picture") {
        expect(root.querySelector("a")?.getAttribute("title")).toBe("link title");
      }
      releaseHeldImages(root);
      expect(root.querySelector("img")).toBeNull();
      expect(placeholder?.getAttribute("data-picture-title")).toBe("image title");
    }
  });
}

for (const { name, alt, caption } of [
  { name: "empty", alt: "", caption: "chart-png" },
  { name: "padded", alt: "  chart  ", caption: "chart" },
]) {
  test(`an artifact placeholder keeps ${name} authored alt separate from its display caption`, async () => {
    const engine = buildEngine(await createHeadlessProof());
    const parsed = engine.parse(
      `[![${alt}](dispatch://CORE-1/artifact/chart-png@v1 "image title")](https://docs.example/chart "link title")`
    );
    if (parsed === undefined) throw new Error("the artifact picture Markdown did not parse");
    for (const serializer of [engine.serializer, engine.heldSerializer]) {
      const root = document.createElement("div");
      root.append(serializer.serializeFragment(parsed.content, { document }));
      const placeholder = root.querySelector("[data-dispatch-picture]");
      expect(placeholder?.getAttribute("data-picture-alt")).toBe(alt);
      expect(placeholder?.getAttribute("data-picture-caption")).toBe(caption);
      expect(placeholder?.getAttribute("data-picture-title")).toBe("image title");
      expect(root.querySelector("img")).toBeNull();
      expect(root.querySelector("a")?.getAttribute("href")).toBe("https://docs.example/chart");
      expect(root.querySelector("a")?.getAttribute("title")).toBe("link title");
    }
  });
}
