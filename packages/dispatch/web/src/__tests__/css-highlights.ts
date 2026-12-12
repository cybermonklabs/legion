/** A `Highlight` that keeps the ranges it was made with, as the browser's does. */
export class TestHighlight {
  readonly ranges: Range[];

  constructor(...ranges: Range[]) {
    this.ranges = ranges;
  }
}

/** The CSS Custom Highlight API, which happy-dom lacks: `CSS.highlights` as a map a row reads, and
 *  `Highlight` as `TestHighlight`. `restore` puts back what the window held before. */
export function installCssHighlights(): {
  readonly highlights: Map<string, TestHighlight>;
  restore(): void;
} {
  const styleApi = window as unknown as {
    CSS?: { highlights?: Map<string, TestHighlight> };
    Highlight?: typeof TestHighlight;
  };
  const originalCss = Object.getOwnPropertyDescriptor(styleApi, "CSS");
  const originalHighlight = Object.getOwnPropertyDescriptor(styleApi, "Highlight");
  const highlights = new Map<string, TestHighlight>();
  Object.defineProperties(styleApi, {
    CSS: { configurable: true, value: { highlights } },
    Highlight: { configurable: true, value: TestHighlight },
  });
  return {
    highlights,
    restore() {
      if (originalHighlight === undefined) {
        delete styleApi.Highlight;
      } else {
        Object.defineProperty(styleApi, "Highlight", originalHighlight);
      }
      if (originalCss === undefined) {
        delete styleApi.CSS;
      } else {
        Object.defineProperty(styleApi, "CSS", originalCss);
      }
    },
  };
}
