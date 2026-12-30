import { type ComponentType, lazy } from "react";

export interface PreloadableComponent<Props> {
  readonly component: ComponentType<Props>;
  readonly preload: () => Promise<ComponentType<Props>>;
}

export function preloadableLazy<Props extends object>(
  load: () => Promise<ComponentType<Props>>
): PreloadableComponent<Props> {
  let loading: Promise<ComponentType<Props>> | undefined;
  let loaded: ComponentType<Props> | undefined;
  const preload = (): Promise<ComponentType<Props>> => {
    if (loading === undefined) {
      loading = load();
      loading.then(
        (component) => {
          loaded = component;
        },
        () => undefined
      );
    }
    return loading;
  };
  const component = lazy(() => {
    const answer = loaded;
    if (answer === undefined) return preload().then((module) => ({ default: module }));
    const answered = {
      // biome-ignore lint/suspicious/noThenProperty: a thenable is what `lazy` reads, and one that answers inside `then` is what lets it draw the loaded component in the same render.
      then: (onLoaded: (module: { default: ComponentType<Props> }) => void) =>
        onLoaded({ default: answer }),
    };
    return answered as unknown as Promise<{ default: ComponentType<Props> }>;
  });
  return { component, preload };
}
