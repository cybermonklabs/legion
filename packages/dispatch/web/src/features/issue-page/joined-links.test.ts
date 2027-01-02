import { beforeAll, expect, test } from "bun:test";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { waitFor } from "@testing-library/react";
import { createElement } from "react";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildEngine } from "../refs/markdown-serializer";
import { WHOLE_TEXT } from "../refs/task-comments";
import { selectionMarkdown } from "../threads/selection-markdown";
import { joinSplitLinks } from "./joined-links";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PAINTED = "[data-painted]";

async function painted(markdown: string): Promise<{ body: HTMLElement; unmount: () => void }> {
  const view = render(
    createElement(
      "div",
      { "data-painted": "" },
      createElement(MarkdownBody, {
        markdown,
        onRendered: () => {
          const element = document.querySelector(PAINTED);
          if (element !== null) joinSplitLinks(element);
        },
        referenceText: "",
        taskComments: WHOLE_TEXT,
        tree: displayTree(markdown),
      })
    )
  );
  const body = await waitFor(() => {
    const element = view.container.querySelector<HTMLElement>(PAINTED);
    expect(element?.textContent, "the text was never painted").toBeTruthy();
    return element as HTMLElement;
  });
  return { body, unmount: () => view.unmount() };
}

test("a link whose words carry a mark is one anchor", async () => {
  const { body, unmount } = await painted("[the **HTTP** rule](https://example.com/x)");
  try {
    const anchors = [...body.querySelectorAll("a")];
    expect(
      anchors.map((anchor) => anchor.outerHTML),
      "the marked link was drawn as more than one anchor"
    ).toHaveLength(1);
    const [anchor] = anchors;
    expect(anchor).toHaveAttribute("href", "https://example.com/x");
    expect(anchor?.textContent).toBe("the HTTP rule");
    expect(anchor?.querySelector("strong")?.textContent, "the anchor lost its mark").toBe("HTTP");
  } finally {
    unmount();
  }
});

test("a link whose marked words hold a second mark is one anchor", async () => {
  const { body, unmount } = await painted("[s **t `u`** v](https://example.com/v)");
  try {
    const anchors = [...body.querySelectorAll("a")];
    expect(
      anchors.map((anchor) => anchor.outerHTML),
      "the link whose marked words hold a second mark was drawn as more than one anchor"
    ).toHaveLength(1);
    const [anchor] = anchors;
    expect(anchor).toHaveAttribute("href", "https://example.com/v");
    expect(anchor?.textContent).toBe("s t u v");
    expect(anchor?.querySelector("strong code")?.textContent, "the anchor lost its marks").toBe(
      "u"
    );
  } finally {
    unmount();
  }
});

test("a link that opens with marked words holding a second mark is one anchor", async () => {
  const { body, unmount } = await painted("[**p `q`** r](https://example.com/w)");
  try {
    const anchors = [...body.querySelectorAll("a")];
    expect(
      anchors.map((anchor) => anchor.outerHTML),
      "the link that opens with marked words holding a second mark was drawn as more than one anchor"
    ).toHaveLength(1);
    const [anchor] = anchors;
    expect(anchor).toHaveAttribute("href", "https://example.com/w");
    expect(anchor?.textContent).toBe("p q r");
    expect(anchor?.querySelector("strong code")?.textContent, "the anchor lost its marks").toBe(
      "q"
    );
  } finally {
    unmount();
  }
});

test("two links to the same address split by plain words stay two", async () => {
  const { body, unmount } = await painted(
    "[one](https://example.com/x) and [two](https://example.com/x)"
  );
  try {
    expect([...body.querySelectorAll("a")].map((anchor) => anchor.textContent)).toEqual([
      "one",
      "two",
    ]);
  } finally {
    unmount();
  }
});

function joined(html: string): HTMLElement {
  const body = document.createElement("div");
  body.innerHTML = html;
  joinSplitLinks(body);
  return body;
}

test("two references to different targets side by side stay two links", () => {
  const body = joined(
    '<p><a href="" data-dispatch-href="dispatch://CORE-1/spec">one</a>' +
      '<strong><a href="" data-dispatch-href="dispatch://CORE-2">two</a></strong></p>'
  );
  expect(
    [...body.querySelectorAll("a")].map((anchor) => [
      anchor.getAttribute("data-dispatch-href"),
      anchor.textContent,
    ]),
    `the two references were drawn as ${body.innerHTML}`
  ).toEqual([
    ["dispatch://CORE-1/spec", "one"],
    ["dispatch://CORE-2", "two"],
  ]);
});

test("two pieces of a link with different titles stay two anchors", async () => {
  const { body, unmount } = await painted(
    '[a](https://example.com/u "t1")**[b](https://example.com/u "t2")**'
  );
  try {
    expect(
      [...body.querySelectorAll("a")].map((anchor) => [
        anchor.getAttribute("title"),
        anchor.textContent,
      ]),
      `the two links were drawn as ${body.innerHTML}`
    ).toEqual([
      ["t1", "a"],
      ["t2", "b"],
    ]);
  } finally {
    unmount();
  }
});

test("a dashboard link painted before the reference pass stays three anchors", () => {
  const address = `${window.location.origin}/issues/CORE-1/spec`;
  const body = joined(
    `<p><a href="${address}">the </a><strong><a href="${address}">spec</a></strong>` +
      `<a href="${address}"> rule</a></p>`
  );
  expect(
    [...body.querySelectorAll("a")].map((anchor) => anchor.textContent),
    `the dashboard link was drawn as ${body.innerHTML}`
  ).toEqual(["the ", "spec", " rule"]);
});

test("a link to a page of this dashboard that names no node is one anchor", async () => {
  const { body, unmount } = await painted("[the **settings** page](/settings)");
  try {
    const anchors = [...body.querySelectorAll("a")];
    expect(
      anchors.map((anchor) => anchor.outerHTML),
      "the link to the settings page was drawn as more than one anchor"
    ).toHaveLength(1);
    const [anchor] = anchors;
    expect(anchor).toHaveAttribute("href", "/settings");
    expect(anchor?.textContent).toBe("the settings page");
    expect(anchor?.querySelector("strong")?.textContent, "the anchor lost its mark").toBe(
      "settings"
    );
  } finally {
    unmount();
  }
});

test("a link whose pieces differ only in their tabindex is one anchor", () => {
  const body = joined(
    '<p><a href="https://example.com/x" tabindex="-1">the </a>' +
      '<strong><a href="https://example.com/x">HTTP</a></strong>' +
      '<a href="https://example.com/x"> rule</a></p>'
  );
  const anchors = [...body.querySelectorAll("a")];
  expect(
    anchors.map((anchor) => anchor.outerHTML),
    "the link whose pieces differ in their tabindex was drawn as more than one anchor"
  ).toHaveLength(1);
  expect(anchors[0]?.textContent).toBe("the HTTP rule");
  expect(anchors[0]?.querySelector("strong")?.textContent, "the anchor lost its mark").toBe("HTTP");
});

for (const { name, first, second } of [
  {
    name: "artifact",
    first: "dispatch://CORE-1/artifact/a-png@v1",
    second: "dispatch://CORE-1/artifact/b-png@v1",
  },
  {
    name: "web",
    first: "https://images.example/a.png",
    second: "https://images.example/b.png",
  },
]) {
  test(`adjacent whole ${name} picture links retain separate ownership when text links join`, async () => {
    const proof = await createHeadlessProof();
    const engine = buildEngine(proof);
    const markdown = `[![A](${first} "a")](https://u.test "L")[![B](${second} "b")](https://u.test "L")`;
    const parsed = proof.parseMarkdown(markdown);
    const body = document.createElement("div");
    body.className = "dispatch-markdown";
    body.append(engine.serializer.serializeFragment(parsed.content, { document }));
    document.body.append(body);
    try {
      joinSplitLinks(body);
      const anchors = body.querySelectorAll("a");
      expect(anchors).toHaveLength(2);
      for (const anchor of anchors) {
        expect(anchor.childNodes).toHaveLength(1);
        expect(anchor).toHaveAttribute("href", "https://u.test");
        expect(anchor).toHaveAttribute("title", "L");
      }
      const range = document.createRange();
      range.selectNodeContents(body);
      const quoted = proof.parseMarkdown(selectionMarkdown(range, body).join("\n\n"));
      expect(quoted.firstChild?.childCount).toBe(2);
      expect(quoted.firstChild?.child(0).attrs).toEqual({
        alt: "A",
        link: "https://u.test",
        linkTitle: null,
        src: first,
        title: null,
      });
      expect(quoted.firstChild?.child(1).attrs).toEqual({
        alt: "B",
        link: "https://u.test",
        linkTitle: null,
        src: second,
        title: null,
      });
    } finally {
      body.remove();
    }
  });
}
