import { type LazyExoticComponent, lazy } from "react";

import { importWhenOnline } from "../shell/DeploymentResilience";
import type { AskThread } from "./AskThread";
import type { AskThreadDisclosure } from "./AskThreadDisclosure";

export interface AskThreadViews {
  readonly AskThread: typeof AskThread;
  readonly AskThreadDisclosure: typeof AskThreadDisclosure;
}

let loading: Promise<AskThreadViews> | undefined;
let loaded: AskThreadViews | undefined;

export function provideAskThreadViews(views: AskThreadViews): void {
  loaded = views;
  loading ??= Promise.resolve(views);
}

export function loadAskThreadViews(): Promise<AskThreadViews> {
  loading ??= importWhenOnline(() => import("./ask-thread-views")).then((views) => {
    loaded = views;
    return views;
  });
  return loading;
}

function threadView<K extends keyof AskThreadViews>(
  key: K
): LazyExoticComponent<AskThreadViews[K]> {
  return lazy(() => {
    const views = loaded;
    if (views === undefined) {
      return loadAskThreadViews().then((arrived) => ({ default: arrived[key] }));
    }
    const answered = {
      // biome-ignore lint/suspicious/noThenProperty: a thenable is what `lazy` reads, and one that answers inside `then` draws views that are already here in the same render.
      then: (onLoaded: (module: { default: AskThreadViews[K] }) => void) =>
        onLoaded({ default: views[key] }),
    };
    return answered as unknown as Promise<{ default: AskThreadViews[K] }>;
  });
}

export const LazyAskThread = threadView("AskThread");
export const LazyAskThreadDisclosure = threadView("AskThreadDisclosure");
