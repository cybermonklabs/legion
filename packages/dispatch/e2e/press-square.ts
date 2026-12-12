import { settledValue } from "./settled";
import { expect, type Locator } from "./test";

/**
 * Follows the press-square audit in `header-ask-card.e2e.ts`.
 * Verifies a touch target on a phone using the design's press-square hit geometry: painted
 * design controls draw at 36 px with a 44 x 44 px `::after` press square (`styles.css`), while
 * native inputs and options draw at least 44 px directly. Every target must reach at least
 * 44 x 44 px and receive real `elementFromPoint` hits across its perimeter without a neighbour
 * intercepting them.
 *
 * The target is brought into view as the audit brings each control it reads: centred on the
 * block axis, and on the inline axis scrolled no further than shows it. A phone's issue table
 * pins its Select, Key and Title columns across most of its box (`issues-table-model.ts`), so a
 * later column's control centred in that box stands under them, where no finger reaches it;
 * scrolled the least that shows it, it stands at the box's edge, beside them. The scroll is
 * instant, but what the page does on it - a panel placed again beside its moved anchor
 * (`AnchoredPanel.tsx`), the place a list keeps (`ViewportAnchor.tsx`) - lands in the frames
 * after it, so the square is read once two reads agree (`settledValue`).
 * Each settled reading places the target again because later body growth can move it between
 * readings.
 */
export async function expectPressSquare(locator: Locator): Promise<void> {
  await expect(locator).toBeVisible();
  const result = await settledValue(
    `${locator}'s press square`,
    async () => {
      await locator.evaluate((element) => {
        element.scrollIntoView({ block: "center", inline: "nearest" });
      });
      return readSquare(locator);
    },
    { intervals: [0] }
  );
  expect(result.squareWidth).toBeGreaterThanOrEqual(43.5);
  expect(result.squareHeight).toBeGreaterThanOrEqual(43.5);
  expect(result.boxHeight).toBeGreaterThanOrEqual(result.ownBox ? 43.5 : 35.5);
  if (result.nativeOrOptionHeight !== null) {
    expect(result.nativeOrOptionHeight).toBeGreaterThanOrEqual(44);
  }
  expect(result.misses, `${result.misses.join("; ")} (${result.where})`).toEqual([]);
}

/** The press square of `locator`'s target where the page draws it now, and what each press on
 *  its perimeter lands on. It is read two frames on, in which the page's own handlers of what it
 *  was last given and the render they queue are done (`frames.ts`'s `nextFrames`), so two reads
 *  in a row stand those frames apart. A press that misses names what it landed on, and the
 *  reading says where the square stood, for a reading of what covers it. */
function readSquare(locator: Locator) {
  return locator.evaluate(async (element) => {
    const drawn = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => drawn.resolve()));
    await drawn.promise;
    const owner =
      element.closest("label.ds-control, .ds-press") ?? element.closest("label") ?? element;
    const box = owner.getBoundingClientRect();
    const parts = [box];
    const after = getComputedStyle(owner, "::after");
    const px = (value: string, whole: number) =>
      value.endsWith("%") ? (Number.parseFloat(value) / 100) * whole : Number.parseFloat(value);
    if (after.content !== "none" && after.position === "absolute") {
      const width = px(after.width, box.width);
      const height = px(after.height, box.height);
      if (Number.isFinite(width) && Number.isFinite(height)) {
        const left =
          after.left !== "auto"
            ? box.left + px(after.left, box.width)
            : after.right !== "auto"
              ? box.right - px(after.right, box.width) - width
              : box.left;
        const top =
          after.top !== "auto"
            ? box.top + px(after.top, box.height)
            : after.bottom !== "auto"
              ? box.bottom - px(after.bottom, box.height) - height
              : box.top;
        let moveX = 0;
        let moveY = 0;
        if (/^matrix\(([^)]*)\)$/.test(after.transform)) {
          const values = after.transform.slice("matrix(".length, -1).split(",").map(Number);
          moveX += values[4] ?? 0;
          moveY += values[5] ?? 0;
        }
        const translate = after.getPropertyValue("translate");
        if (translate !== "" && translate !== "none") {
          const [txRaw, tyRaw] = translate.trim().split(/\s+/);
          const tx = txRaw ? px(txRaw, width) : 0;
          const ty = tyRaw ? px(tyRaw, height) : 0;
          if (Number.isFinite(tx)) moveX += tx;
          if (Number.isFinite(ty)) moveY += ty;
        }
        parts.push(new DOMRect(left + moveX, top + moveY, width, height));
      }
    }
    const left = Math.min(...parts.map((part) => part.left));
    const top = Math.min(...parts.map((part) => part.top));
    const right = Math.max(...parts.map((part) => part.right));
    const bottom = Math.max(...parts.map((part) => part.bottom));
    const square = new DOMRect(left, top, right - left, bottom - top);
    const ownBox = square.width <= box.width + 0.5 && square.height <= box.height + 0.5;
    const edges = getComputedStyle(owner, ownBox ? undefined : "::after");
    const cornerInset = (corner: string) => {
      const radius = Number.parseFloat(edges.getPropertyValue(`border-${corner}-radius`));
      const held = Math.min(
        Number.isFinite(radius) ? radius : 0,
        square.width / 2,
        square.height / 2
      );
      return held * (1 - 1 / Math.SQRT2) + 1;
    };
    const middleX = (square.left + square.right) / 2;
    const middleY = (square.top + square.bottom) / 2;
    const topLeft = cornerInset("top-left");
    const topRight = cornerInset("top-right");
    const bottomLeft = cornerInset("bottom-left");
    const bottomRight = cornerInset("bottom-right");
    const misses: string[] = [];
    const bounds = (rect: DOMRect) => {
      const sides = [rect.left, rect.top, rect.right, rect.bottom];
      return sides.map((side) => Math.round(side)).join(",");
    };
    // What a press that misses lands on: its element, the control or role around it with that
    // one's name, and the table column it stands in, with that column's bounds.
    const named = (node: Element) => {
      const control = node.closest("a, button, input, select, textarea, [role]") ?? node;
      const words =
        control.getAttribute("aria-label") ?? control.getAttribute("title") ?? control.textContent;
      const name = (words ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
      const within = control === node ? "" : ` in ${control.tagName}`;
      const column = node.closest("[data-column]");
      let inColumn = "";
      if (column !== null) {
        const at = bounds(column.getBoundingClientRect());
        inColumn = ` in column ${column.getAttribute("data-column")} at ${at}`;
      }
      return `${node.tagName}${within} "${name}"${inColumn}`;
    };
    for (const [x, y] of [
      [square.left + topLeft, square.top + topLeft],
      [square.right - topRight, square.top + topRight],
      [square.left + bottomLeft, square.bottom - bottomLeft],
      [square.right - bottomRight, square.bottom - bottomRight],
      [middleX, square.top + 1],
      [middleX, square.bottom - 1],
      [square.left + 1, middleY],
      [square.right - 1, middleY],
    ]) {
      const hit = document.elementFromPoint(x, y);
      if (hit === null || !(owner.contains(hit) || hit.contains(owner))) {
        misses.push(
          `press at ${Math.round(x)},${Math.round(y)} landed on ${hit === null ? "nothing" : named(hit)}`
        );
      }
    }
    // Where the square stood: its bounds, its own table column, and each box around it that
    // scrolls, with how far it is scrolled of how far it can be.
    const ports: string[] = [];
    for (let node = owner.parentElement; node !== null; node = node.parentElement) {
      const style = getComputedStyle(node);
      const overflows = [style.overflowX, style.overflowY];
      const scrolls =
        node === document.scrollingElement ||
        overflows.some((overflow) => overflow === "auto" || overflow === "scroll");
      const room = [node.scrollWidth - node.clientWidth, node.scrollHeight - node.clientHeight];
      if (!scrolls || room.every((each) => each <= 0)) continue;
      const at = bounds(node.getBoundingClientRect());
      const scrolled = [node.scrollLeft, node.scrollTop].map((each) => Math.round(each));
      ports.push(`${node.tagName} at ${at} scrolled ${scrolled.join(",")} of ${room.join(",")}`);
    }
    const column = owner.closest("[data-column]");
    const own = column === null ? "" : ` in column ${column.getAttribute("data-column")}`;
    const around = ports.length === 0 ? "no box around it scrolls" : ports.join("; ");
    const place = `${bounds(square)}${own} in a ${innerWidth} by ${innerHeight} window`;
    return {
      boxHeight: box.height,
      misses,
      nativeOrOptionHeight: element.matches('input, textarea, select, [role="option"]')
        ? element.getBoundingClientRect().height
        : null,
      ownBox,
      squareHeight: square.height,
      squareWidth: square.width,
      where: `the square at ${place}; ${around}`,
    };
  });
}
