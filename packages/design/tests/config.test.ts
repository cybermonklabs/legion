import { beforeAll, expect, jest, test } from "bun:test";
import { join } from "node:path";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, createElement as h, useRef, useState } from "react";
import { armHandOff, holdHandOff, pressArmed, useFocusPlace } from "../src/components/focus-place";
import { SearchBox } from "../src/components/SearchBox";
import { configureDesign } from "../src/config";
import { ViewportAnchor } from "../src/shell/ViewportAnchor";
import { disarm } from "../src/testing/armed-press";
import { nextFrame } from "../src/testing/frames";

let card: HTMLElement | null = null;
let owner: Element | null = null;
let contains = true;
beforeAll(() =>
  configureDesign({
    actionBounds: { sendMs: 40, requestMs: 80 },
    searchMaxLength: 4,
    hoverCard: {
      contains: (target: EventTarget | null) => contains && target === card,
      openedIn: (row: Element) => row === owner,
    },
  })
);

test("an unconfigured press reports DesignNotConfigured before it changes focus", async () => {
  const packageRoot = join(import.meta.dir, "..");
  const code = `
    import { armHandOff, pressArmed } from ${JSON.stringify(join(packageRoot, "src/components/focus-place.ts"))};
    const before = document.createElement("button");
    const pressed = document.createElement("button");
    document.body.append(before, pressed); before.focus();
    let error = "none";
    try { armHandOff(pressed); } catch (caught) { error = caught.name; }
    console.log(JSON.stringify({ error, unchangedFocus: document.activeElement === before, armed: pressArmed() }));
  `;
  const child = Bun.spawn(
    [process.execPath, "--preload", "./tests/preload/register-dom.ts", "--eval", code],
    { cwd: packageRoot, stdout: "pipe", stderr: "pipe", timeout: 30_000 }
  );
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ exit, stderr }).toEqual({ exit: 0, stderr: "" });
  expect(JSON.parse(stdout)).toEqual({
    error: "DesignNotConfigured",
    unchangedFocus: true,
    armed: false,
  });
});

function Line({ labels }: { labels: string[] }) {
  const line = useRef<HTMLDivElement>(null);
  const focus = useFocusPlace(
    (element) => (line.current?.contains(element) ? line.current : null),
    () => null
  );
  return h(
    "div",
    { ref: line, onFocus: focus },
    labels.map((label) => h("button", { key: label, type: "button" }, label))
  );
}

test("a held press retains its hand-off at the configured bound minus one millisecond and releases it at the bound", async () => {
  jest.useFakeTimers();
  try {
    for (const elapsed of [119, 120]) {
      const view = render(h(Line, { labels: ["One", "Two", "Three"] }));
      let release = () => {};
      try {
        const two = view.getByRole("button", { name: "Two" });
        act(() => {
          two.focus();
          armHandOff(two, view.container);
          release = holdHandOff();
        });
        act(() => jest.advanceTimersByTime(elapsed));
        if (elapsed === 120) {
          await act(nextFrame);
          act(() => jest.advanceTimersByTime(0));
        }
        expect(pressArmed()).toBe(elapsed === 119);
        view.rerender(h(Line, { labels: ["One", "Three"] }));
        expect(document.activeElement).toBe(
          elapsed === 119 ? view.getByRole("button", { name: "Three" }) : document.body
        );
      } finally {
        act(release);
        act(disarm);
        view.unmount();
      }
    }
  } finally {
    jest.useRealTimers();
  }
});

function Search() {
  const [value, setValue] = useState("");
  return h(SearchBox, { label: "Search samples", value, onChange: setValue });
}
test("typing past the configured search maximum keeps only the allowed text", async () => {
  const view = render(h(Search));
  const box = view.getByRole("searchbox", { name: "Search samples" });
  await userEvent.setup().type(box, "abcdef");
  expect(box).toHaveValue("abcd");
  view.unmount();
});

test("a hover card holds a row only when its predicates identify that row", async () => {
  for (const mode of ["matching", "outside", "other-row", "closed"] as const) {
    const ref = createRef<ViewportAnchor>();
    const view = render(
      h(ViewportAnchor, {
        ref,
        item: "data-row",
        group: "data-group",
        children: [
          h(
            "div",
            { key: "one", "data-row": "one", "data-group": "all" },
            h("button", { type: "button" }, "One")
          ),
          h(
            "div",
            { key: "two", "data-row": "two", "data-group": "all" },
            h("button", { type: "button" }, "Two")
          ),
        ],
      })
    );
    card = document.createElement("aside");
    document.body.append(card);
    try {
      const reference = view.getByRole("button", { name: "One" });
      owner =
        mode === "other-row"
          ? view.getByRole("button", { name: "Two" }).parentElement
          : reference.parentElement;
      contains = mode !== "outside";
      await userEvent.setup().hover(reference);
      expect(ref.current?.interacted()?.id).toBe("one");
      act(() =>
        reference.dispatchEvent(
          new PointerEvent("pointerout", {
            bubbles: true,
            relatedTarget: card,
            clientX: 30,
            clientY: 30,
          })
        )
      );
      if (mode === "closed") owner = null;
      expect(ref.current?.interacted()?.id ?? null).toBe(mode === "matching" ? "one" : null);
    } finally {
      view.unmount();
      card.remove();
      card = null;
      owner = null;
      contains = true;
    }
  }
});
