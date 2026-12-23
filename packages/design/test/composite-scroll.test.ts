import { describe, expect, spyOn, test } from "bun:test";
import { createRequire } from "node:module";
import { scrollIntoViewIfNeeded } from "@base-ui/react/internals/composite";

const required: { scrollIntoViewIfNeeded: typeof scrollIntoViewIfNeeded } = createRequire(
  import.meta.url
)("@base-ui/react/internals/composite");

type ScrollCase = {
  name: string;
  tag?: "html" | "body";
  orientation?: "horizontal" | "vertical" | "both";
  style?: string;
  box?: Partial<
    Record<
      "clientWidth" | "clientHeight" | "scrollWidth" | "scrollHeight" | "scrollLeft" | "scrollTop",
      number
    >
  >;
  item?: Partial<Record<"offsetLeft" | "offsetTop" | "offsetWidth" | "offsetHeight", number>>;
  target: { left: number; top: number } | null;
};

const cases: readonly ScrollCase[] = [
  {
    name: "equal target on a plain div skips scrollTo",
    target: null,
  },
  {
    name: "equal target with inline longhand overflow-x auto keeps scrollTo",
    style: "overflow-x: auto;",
    target: { left: 12, top: 23 },
  },
  {
    name: "equal target with inline shorthand overflow auto keeps scrollTo",
    style: "overflow: auto;",
    target: { left: 12, top: 23 },
  },
  {
    name: "an unequal horizontal target on a plain div keeps scrollTo",
    orientation: "horizontal",
    box: { scrollWidth: 300 },
    item: { offsetLeft: 180, offsetWidth: 30 },
    target: { left: 110, top: 23 },
  },
  {
    name: "an unequal vertical target on a plain div keeps scrollTo",
    orientation: "vertical",
    box: { scrollHeight: 300 },
    item: { offsetTop: 180, offsetHeight: 30 },
    target: { left: 12, top: 110 },
  },
  {
    name: "an equal target on html keeps scrollTo",
    tag: "html",
    target: { left: 12, top: 23 },
  },
  {
    name: "an equal target on body keeps scrollTo",
    tag: "body",
    target: { left: 12, top: 23 },
  },
];

for (const [entry, scroll] of [
  ["import", scrollIntoViewIfNeeded],
  ["require", required.scrollIntoViewIfNeeded],
] as const) {
  describe(`composite scrollIntoViewIfNeeded (${entry})`, () => {
    for (const row of cases) {
      test(row.name, () => {
        // Separate roots exercise html/body without changing the test process's document roots.
        const owner = document.implementation.createHTMLDocument();
        const container =
          row.tag === "html"
            ? owner.documentElement
            : row.tag === "body"
              ? owner.body
              : document.createElement("div");
        const item = document.createElement("button");
        container.append(item);
        if (row.tag === undefined) document.body.append(container);
        container.style.cssText = row.style ?? "";
        const box = {
          clientWidth: 100,
          clientHeight: 100,
          scrollWidth: 100,
          scrollHeight: 100,
          scrollLeft: 12,
          scrollTop: 23,
          ...row.box,
        };
        const offsets = {
          offsetLeft: 0,
          offsetTop: 0,
          offsetWidth: 20,
          offsetHeight: 20,
          ...row.item,
        };
        for (const [property, value] of Object.entries(box)) {
          Object.defineProperty(container, property, { configurable: true, value });
        }
        for (const [property, value] of Object.entries(offsets)) {
          Object.defineProperty(item, property, { configurable: true, value });
        }
        Object.defineProperty(item, "offsetParent", { configurable: true, value: container });
        const scrollTo = spyOn(Element.prototype, "scrollTo").mockImplementation(() => {});
        try {
          scroll(container, item, "ltr", row.orientation ?? "both");
          if (row.target === null) {
            expect(scrollTo).not.toHaveBeenCalled();
          } else {
            expect(scrollTo).toHaveBeenCalledTimes(1);
            expect(scrollTo).toHaveBeenCalledWith({ ...row.target, behavior: "auto" });
          }
        } finally {
          scrollTo.mockRestore();
          container.remove();
        }
      });
    }
  });
}
