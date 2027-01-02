export interface WindowScroll {
  readonly moveTo: (top: number) => void;
  readonly restore: () => void;
  readonly turnWheel: () => void;
}

export function stubWindowScroll(): WindowScroll {
  const before = Object.getOwnPropertyDescriptor(window, "scrollY");
  return {
    moveTo: (top) => {
      Object.defineProperty(window, "scrollY", { configurable: true, value: top });
      document.dispatchEvent(new Event("scroll", { bubbles: true }));
    },
    restore: () => {
      if (before === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", before);
    },
    turnWheel: () => {
      window.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 300 }));
    },
  };
}
