import type { Locator, Page } from "@playwright/test";

export interface TooltipVisit<Scene> {
  readonly path: (scene: Scene) => string;
  readonly trigger: (page: Page, scene: Scene) => Locator;
  readonly prepare?: (page: Page, scene: Scene) => Promise<void>;
}

export interface TooltipCaller<Scene> {
  readonly name: string;
  readonly visit: TooltipVisit<Scene>;
  readonly suppressed?: TooltipVisit<Scene> & {
    readonly keyboardReveal: (page: Page, scene: Scene) => Promise<Locator>;
    readonly words: (scene: Scene) => string;
  };
}

export interface TooltipPage<Scene> {
  readonly seed: () => Promise<Scene>;
  readonly callers: readonly TooltipCaller<Scene>[];
}
