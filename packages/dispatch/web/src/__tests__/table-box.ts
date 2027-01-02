import { spyOn } from "bun:test";

const isBox = (element: Element): boolean =>
  element.getAttribute("data-testid")?.endsWith("-table-scroll") === true;

export function installTableBox(width = 1000): () => void {
  const sizes = (["clientHeight", "offsetHeight"] as const).map((name) => {
    const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return isBox(this) ? 6000 : 40;
      },
    });
    return () => {
      if (own) Object.defineProperty(HTMLElement.prototype, name, own);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    };
  });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return new DOMRect(0, 0, isBox(this) ? width : 100, 40);
  });
  return () => {
    rect.mockRestore();
    for (const restore of sizes) restore();
  };
}
