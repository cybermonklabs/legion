import { beforeAll, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import { createElement } from "react";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { joinSplitLinks } from "./joined-links";

/**
 * A link whose words carry a mark draws as one anchor on the new page. Proof's
 * schema ranks `link` first, so the painter draws such a link as one anchor and the join finds
 * nothing to join for it. The join stays as a guard for anchors drawn side by side with the same
 * attributes, which would be several stops of the `f` key and several links read aloud for one:
 * `joinSplitLinks` joins them after each paint, as the row's painter does (`RowText.tsx`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The mark of the element the case paints into, which each paint's pass joins inside. */
const PAINTED = "[data-painted]";

/** `markdown` painted from the server's reading of it, as a row draws a stored text, with each
 *  paint's split links joined, as the row's own pass joins them. */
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

// A mark that holds more than one run of the link's words, such as bold words around a code span,
// is drawn inside the one anchor, as every mark of its words is, so the link is still one stop and
// one link.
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

// A link that opens with such a mark is drawn the same way: the one anchor holds the mark and the
// words after it.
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

/** `html` as the painter draws it, in an element of its own, with its split links joined. */
function joined(html: string): HTMLElement {
  const body = document.createElement("div");
  body.innerHTML = html;
  joinSplitLinks(body);
  return body;
}

// The row also joins from a layout effect, which runs when the row mounts and when its pass
// changes, so it can meet a body the reference pass has not read yet: each `dispatch://` link is
// still Proof's `href=""`, its address in `data-dispatch-href`. Two references side by side are
// two links all the same.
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

// ProseMirror draws two link marks side by side as one anchor only where their attributes are
// equal: two links to one address with different titles are two.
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

// An address of this origin that names a node, such as an issue's spec, is one the reference pass
// rewrites later, and the portal it hands each anchor draws that anchor's words: a join before
// that pass would take two of them off the page.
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

// A page of this dashboard that names no node is an address the reference pass finds no route for,
// so it leaves the anchor as the painter drew it: that link is one anchor, as another site's is.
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

// A row takes its links out of the tab order as each slice of a long text lands
// (`useOutOfTabOrder`), so a piece of a link an earlier slice drew carries a `tabindex` the pieces
// the last slice drew do not carry yet. The pieces are one link all the same.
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
